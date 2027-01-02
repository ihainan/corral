package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
)

func TestIdentifyBgCLI(t *testing.T) {
	argv := func(parts ...string) string { return strings.Join(parts, "\x01") + "\x01" }
	cases := []struct {
		name string
		comm string
		exe  string
		argv string
		want string
	}{
		{
			name: "agy -p with model",
			comm: "agy",
			exe:  "/home/u/.local/bin/agy",
			argv: argv("agy", "-p", "Run Neon on WP1", "--model", "gemini-4-neon-high"),
			want: "agy",
		},
		{
			name: "agy -p prompt mentioning utility words",
			comm: "agy",
			exe:  "/home/u/.local/bin/agy",
			argv: argv("agy", "-p", "help me update mcp config"),
			want: "agy",
		},
		{
			name: "agy utility subcommand rejected",
			comm: "agy",
			exe:  "/home/u/.local/bin/agy",
			argv: argv("agy", "models"),
			want: "",
		},
		{
			name: "agy --help rejected",
			comm: "agy",
			exe:  "/home/u/.local/bin/agy",
			argv: argv("agy", "--help"),
			want: "",
		},
		{
			name: "claude native binary -p",
			comm: "claude",
			exe:  "/home/u/.local/share/claude/versions/2.1.331",
			argv: argv("claude", "-p", "review diff"),
			want: "claude",
		},
		{
			name: "claude node cli.js -p",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "--max-old-space-size=4096", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "-p", "check tests"),
			want: "claude",
		},
		{
			name: "claude -p --no-session-persistence rejected",
			comm: "claude",
			exe:  "/home/u/.local/bin/claude",
			argv: argv("claude", "-p", "--no-session-persistence", "hello"),
			want: "",
		},
		{
			name: "claude utility subcommand rejected",
			comm: "claude",
			exe:  "/home/u/.local/bin/claude",
			argv: argv("claude", "mcp", "list"),
			want: "",
		},
		{
			name: "codex exec",
			comm: "codex",
			exe:  "/home/u/.nvm/versions/node/v20/lib/node_modules/@openai/codex/vendor/codex",
			argv: argv("codex", "exec", "fix failing tests"),
			want: "codex",
		},
		{
			name: "codex exec --ephemeral rejected",
			comm: "codex",
			exe:  "/usr/local/bin/codex",
			argv: argv("codex", "exec", "--ephemeral", "quick check"),
			want: "",
		},
		{
			name: "codex app-server rejected",
			comm: "codex",
			exe:  "/usr/local/bin/codex",
			argv: argv("codex", "app-server"),
			want: "",
		},
		{
			name: "grep claude is NOT an agent",
			comm: "grep",
			exe:  "/usr/bin/grep",
			argv: argv("grep", "-rn", "claude", "README.md"),
			want: "",
		},
		{
			name: "cat claude.md is NOT an agent",
			comm: "cat",
			exe:  "/bin/cat",
			argv: argv("cat", "claude.md"),
			want: "",
		},
		{
			name: "node arbitrary script with claude arg is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "/home/u/scripts/check.js", "claude"),
			want: "",
		},
		{
			name: "node -e eval mentioning claude is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "-e", "console.log('claude')"),
			want: "",
		},
		{
			name: "node --eval=code with claude path arg is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "--eval=console.log(1)", "/usr/local/bin/claude"),
			want: "",
		},
		{
			name: "node -ecode with claude path arg is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "-econsole.log(1)", "/usr/local/bin/claude"),
			want: "",
		},
		{
			name: "node --print=1 with claude path arg is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "--print=1", "/usr/local/bin/claude"),
			want: "",
		},
		{
			name: "node -p1 / -pe with claude path arg is NOT an agent",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "-pe", "1", "/usr/local/bin/claude"),
			want: "",
		},
		{
			name: "node -r preload then claude cli.js IS claude",
			comm: "node",
			exe:  "/usr/bin/node",
			argv: argv("node", "-r", "/tmp/preload.js", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "-p", "hi"),
			want: "claude",
		},
		{
			name: "shell wrapper script named agy IS agy",
			comm: "agy",
			exe:  "/bin/dash",
			argv: argv("/bin/sh", "/tmp/bin/agy", "-p", "WP1"),
			want: "agy",
		},
		{
			name: "sh -c running agy is NOT itself an agent",
			comm: "sh",
			exe:  "/bin/dash",
			argv: argv("/bin/sh", "-c", "agy -p WP1"),
			want: "",
		},
		{
			name: "sh script not named agy/claude/codex is NOT an agent",
			comm: "helper.sh",
			exe:  "/bin/dash",
			argv: argv("/bin/sh", "/tmp/helper.sh", "claude"),
			want: "",
		},
		{
			name: "wrapper sh/timeout/env themselves are NOT agents",
			comm: "timeout",
			exe:  "/usr/bin/timeout",
			argv: argv("timeout", "300", "env", "FOO=1", "agy", "-p", "hi"),
			want: "",
		},
		{
			name: "spoofed comm on non-agent exe rejected",
			comm: "claude",
			exe:  "/usr/bin/grep",
			argv: argv("claude", "foo"),
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := identifyBgCLI(tc.comm, tc.exe, tc.argv); got != tc.want {
				t.Errorf("identifyBgCLI(%q, %q, %q) = %q, want %q", tc.comm, tc.exe, tc.argv, got, tc.want)
			}
		})
	}
}

func TestParseCmdScanBgCLI(t *testing.T) {
	const (
		agySID1   = "11111111-2222-4333-8444-555555555551"
		agySID2   = "11111111-2222-4333-8444-555555555552"
		claudeSID = "22222222-3333-4444-8555-666666666661"
		codexSID  = "33333333-4444-4555-8666-777777777771"
		codexSID2 = "33333333-4444-4555-8666-777777777772"
	)
	agyLog1 := "/home/u/.gemini/antigravity-cli/brain/" + agySID1 + "/.system_generated/logs/transcript_full.jsonl"
	agyLog2 := "/home/u/.gemini/antigravity-cli/brain/" + agySID2 + "/.system_generated/logs/transcript_full.jsonl"
	claudeLog := "/home/u/.claude/projects/-home-u-proj/" + claudeSID + ".jsonl"
	codexLog := "/home/u/.codex/sessions/2026/11/27/rollout-2026-11-27T09-00-00-" + codexSID + ".jsonl"
	codexLog2 := "/home/u/.codex/sessions/2026/11/27/rollout-2026-11-27T09-01-00-" + codexSID2 + ".jsonl"
	dir := "/tmp/claude-1000/-home-u-proj/" + cmdSess + "/tasks/"
	argv := func(parts ...string) string { return strings.Join(parts, "\x01") + "\x01" }

	out := strings.Join([]string{
		"clock\t1700000000\t100",
		// 1. agy with session
		"cmd\t101\t4000\t" + dir + "b1.output\tagy -p 'WP1' --model gemini-4-neon-high' < /dev/null",
		"desc\t" + cmdSess + "\tb1\t{\"description\":\"Run Neon on WP1\"}",
		"cli\t101\t102\tagy\t/home/u/.local/bin/agy\t" + agySID1 + "\t" + agyLog1 + "\t" + argv("agy", "-p", "WP1", "--model", "gemini-4-neon-high"),
		// 2. agy without session -> falls back to normal bg command
		"cmd\t110\t4100\t" + dir + "b2.output\tagy -p 'WP2'' < /dev/null",
		"desc\t" + cmdSess + "\tb2\t{\"description\":\"Run Neon on WP2\"}",
		"cli\t110\t111\tagy\t/home/u/.local/bin/agy\t\t\t" + argv("agy", "-p", "WP2"),
		// 3. Claude Code -p with session
		"cmd\t120\t4200\t" + dir + "b3.output\tclaude -p 'audit auth'' < /dev/null",
		"desc\t" + cmdSess + "\tb3\t{\"description\":\"Audit auth module\"}",
		"cli\t120\t121\tclaude\t/home/u/.local/share/claude/versions/2.1.331\t" + claudeSID + "\t" + claudeLog + "\t" + argv("claude", "-p", "audit auth"),
		// 4. Codex exec with session
		"cmd\t130\t4300\t" + dir + "b4.output\tcodex exec 'write tests'' < /dev/null",
		"desc\t" + cmdSess + "\tb4\t{\"description\":\"Write unit tests\"}",
		"cli\t130\t131\tcodex\t/usr/local/bin/codex\t" + codexSID + "\t" + codexLog + "\t" + argv("codex", "exec", "write tests"),
		// 5. Wrapped in sh -c / timeout / env -> wrappers ignored, inner agy recognized
		"cmd\t140\t4400\t" + dir + "b5.output\ttimeout 600 env FOO=1 sh -c 'agy -p WP5'' < /dev/null",
		"desc\t" + cmdSess + "\tb5\t{\"description\":\"Wrapped Neon WP5\"}",
		"cli\t140\t141\ttimeout\t/usr/bin/timeout\t\t\t" + argv("timeout", "600", "env", "FOO=1", "sh", "-c", "agy -p WP5"),
		"cli\t140\t142\tenv\t/usr/bin/env\t\t\t" + argv("env", "FOO=1", "sh", "-c", "agy -p WP5"),
		"cli\t140\t143\tsh\t/bin/sh\t\t\t" + argv("sh", "-c", "agy -p WP5"),
		"cli\t140\t144\tagy\t/home/u/.local/bin/agy\t" + agySID2 + "\t" + agyLog2 + "\t" + argv("agy", "-p", "WP5"),
		// 6. Command line mentions claude but is grep / cat -> NOT an agent
		"cmd\t150\t4500\t" + dir + "b6.output\tgrep -rn claude . && cat claude.md' < /dev/null",
		"desc\t" + cmdSess + "\tb6\t{\"description\":\"Search claude refs\"}",
		"cli\t150\t151\tgrep\t/usr/bin/grep\t" + claudeSID + "\t" + claudeLog + "\t" + argv("grep", "-rn", "claude", "."),
		"cli\t150\t152\tcat\t/bin/cat\t" + claudeSID + "\t" + claudeLog + "\t" + argv("cat", "claude.md"),
		// 7. Multiple agent CLIs under the same background command
		"cmd\t160\t4600\t" + dir + "b7.output\tagy -p 'part A' & codex exec 'part B' & wait' < /dev/null",
		"desc\t" + cmdSess + "\tb7\t{\"description\":\"Parallel review\"}",
		"cli\t160\t161\tagy\t/home/u/.local/bin/agy\t" + agySID1 + "\t" + agyLog1 + "\t" + argv("agy", "-p", "part A"),
		"cli\t160\t162\tcodex\t/usr/local/bin/codex\t" + codexSID2 + "\t" + codexLog2 + "\t" + argv("codex", "exec", "part B"),
		// 8. Self-reference guard: child somehow pointing at parent session ID is rejected
		"cmd\t170\t4700\t" + dir + "b8.output\tclaude -p 'self'' < /dev/null",
		"cli\t170\t171\tclaude\t/home/u/.local/bin/claude\t" + cmdSess + "\t/home/u/.claude/projects/-home-u-proj/" + cmdSess + ".jsonl\t" + argv("claude", "-p", "self"),
		// 9. Traversal / invalid log path is rejected
		"cmd\t180\t4800\t" + dir + "b9.output\tagy -p 'badlog'' < /dev/null",
		"cli\t180\t181\tagy\t/home/u/.local/bin/agy\t" + agySID1 + "\t/home/u/../../etc/passwd\t" + argv("agy", "-p", "badlog"),
	}, "\n") + "\n"

	got, whole := parseCmdScan(out)
	if !whole {
		t.Fatal("expected whole=true")
	}
	all := got[cmdSess]
	if len(all) != 9 {
		t.Fatalf("expected 9 parsed commands, got %d: %+v", len(all), all)
	}

	plain, cliAgents := splitBgCmds(all)

	// Plain commands should be: b2 (agy no session), b6 (grep/cat claude), b8 (self-ref), b9 (bad log).
	var plainTasks []string
	for _, c := range plain {
		plainTasks = append(plainTasks, c.Task)
	}
	wantPlain := []string{"b2", "b6", "b8", "b9"}
	if strings.Join(plainTasks, ",") != strings.Join(wantPlain, ",") {
		t.Fatalf("plain tasks = %v, want %v", plainTasks, wantPlain)
	}

	// Promoted CLI subagents: b1 (agySID1), b3 (claudeSID), b4 (codexSID), b5 (agySID2), b7 (codexSID2; agySID1 deduped across session).
	// Wait: test multiple agents in ONE command in isolation too so dedupe across b1/b7 doesn't hide b7's first agent.
	if len(cliAgents) != 5 {
		t.Fatalf("expected 5 unique CLI agents, got %d: %+v", len(cliAgents), cliAgents)
	}
	if cliAgents[0].Agent != "agy" || cliAgents[0].ID != agySID1 || cliAgents[0].What != "Run Neon on WP1" || cliAgents[0].Task != "b1" || cliAgents[0].log != agyLog1 {
		t.Errorf("cliAgents[0] = %+v", cliAgents[0])
	}
	if cliAgents[1].Agent != "claude" || cliAgents[1].ID != claudeSID || cliAgents[1].What != "Audit auth module" || cliAgents[1].Task != "b3" {
		t.Errorf("cliAgents[1] = %+v", cliAgents[1])
	}
	if cliAgents[2].Agent != "codex" || cliAgents[2].ID != codexSID || cliAgents[2].What != "Write unit tests" || cliAgents[2].Task != "b4" {
		t.Errorf("cliAgents[2] = %+v", cliAgents[2])
	}
	if cliAgents[3].Agent != "agy" || cliAgents[3].ID != agySID2 || cliAgents[3].What != "Wrapped Neon WP5" || cliAgents[3].Task != "b5" {
		t.Errorf("cliAgents[3] = %+v", cliAgents[3])
	}
	if cliAgents[4].Agent != "codex" || cliAgents[4].ID != codexSID2 || cliAgents[4].Task != "b7" {
		t.Errorf("cliAgents[4] = %+v", cliAgents[4])
	}

	// Explicitly test multiple distinct agents inside a single command (both retained).
	multiPlain, multiCLIs := splitBgCmds([]bgCmd{all[6]})
	if len(multiPlain) != 0 || len(multiCLIs) != 2 {
		t.Fatalf("single command with 2 CLIs: plain=%+v clis=%+v", multiPlain, multiCLIs)
	}
	if multiCLIs[0].Agent != "agy" || multiCLIs[0].ID != agySID1 || multiCLIs[1].Agent != "codex" || multiCLIs[1].ID != codexSID2 {
		t.Errorf("unexpected multi CLIs: %+v", multiCLIs)
	}

	// upgradeRunningWithCLIs replaces the single running cmd b7 with both CLI agents.
	upgraded := upgradeRunningWithCLIs([]convo.Running{
		{ID: "b7", Kind: "cmd", What: "Parallel review", Cmd: "agy -p 'part A' & codex exec 'part B' & wait"},
		{ID: "b2", Kind: "cmd", What: "Run Neon on WP2", Cmd: "agy -p 'WP2'"},
	}, multiCLIs)
	if len(upgraded) != 3 {
		t.Fatalf("upgraded len=%d, want 3: %+v", len(upgraded), upgraded)
	}
	if upgraded[0].Kind != "agent" || upgraded[0].Agent != "agy" || upgraded[0].ID != agySID1 || upgraded[0].Task != "b7" {
		t.Errorf("upgraded[0] = %+v", upgraded[0])
	}
	if upgraded[1].Kind != "agent" || upgraded[1].Agent != "codex" || upgraded[1].ID != codexSID2 || upgraded[1].Task != "b7" {
		t.Errorf("upgraded[1] = %+v", upgraded[1])
	}
	if upgraded[2].Kind != "cmd" || upgraded[2].ID != "b2" {
		t.Errorf("upgraded[2] = %+v", upgraded[2])
	}
}

func TestCmdProberDecorateBgCLI(t *testing.T) {
	const agySID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	agyLog := "/home/u/.gemini/antigravity-cli/brain/" + agySID + "/.system_generated/logs/transcript_full.jsonl"

	p := newCmdSubProber(nil)
	now := time.Now()
	p.at = now
	p.cmds = map[string][]bgCmd{
		cmdSess: {
			{
				Task:  "b1",
				Title: "agy -p 'WP1'",
				Desc:  "Run Neon on WP1",
				Since: 1700000040000,
				clis:  []bgCLI{{Agent: "agy", Session: agySID, Log: agyLog}},
			},
			{
				Task:  "b2",
				Title: "npm run dev",
				Desc:  "Start dev server",
				Since: 1700000050000,
			},
		},
	}
	p.bgIDs = map[string]map[string]bool{cmdSess: {"b1": true, "b2": true}}
	p.recordCLILogsLocked(p.cmds, now)
	p.consider("w1:p1", "claude", "done", cmdSess)
	p.at = time.Now() // scan after ended.from

	// Even when bgProber says bg=none (no native Claude Task subagents),
	// promoted CLI subagents MUST appear in BgAgentList and NOT count in BgCmds.
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "done", Session: cmdSess, Bg: bgNone}},
		}},
	}
	p.decorate(&sum)
	a := sum.Workspaces[0].Agents[0]
	if a.BgCmds != 1 || len(a.BgCmdList) != 1 || a.BgCmdList[0].Task != "b2" {
		t.Fatalf("expected only plain cmd b2 in BgCmds, got BgCmds=%d list=%+v", a.BgCmds, a.BgCmdList)
	}
	if len(a.BgAgentList) != 1 || a.BgAgentList[0].Agent != "agy" || a.BgAgentList[0].ID != agySID || a.BgAgentList[0].What != "Run Neon on WP1" || a.BgAgentList[0].Task != "b1" {
		t.Fatalf("expected promoted agy subagent in BgAgentList, got %+v", a.BgAgentList)
	}

	// If the background command finishes on the next scan, it disappears from
	// BgAgentList immediately while its verified log remains readable briefly.
	p.cmds = map[string][]bgCmd{}
	sum2 := herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "done", Session: cmdSess, Bg: bgNone}},
		}},
	}
	p.decorate(&sum2)
	if len(sum2.Workspaces[0].Agents[0].BgAgentList) != 0 || sum2.Workspaces[0].Agents[0].BgCmds != 0 {
		t.Fatalf("expected finished CLI command to disappear, got %+v", sum2.Workspaces[0].Agents[0])
	}
	if logPath, ok := p.cliLog("agy", agySID); !ok || logPath != agyLog {
		t.Fatalf("expected cliLog cache to keep %q briefly after exit, got (%q, %v)", agyLog, logPath, ok)
	}
}

func TestAgyBgFdsDBFallback(t *testing.T) {
	const sid = "99999999-8888-4777-8666-555555555555"
	tmp := t.TempDir()
	base := filepath.Join(tmp, ".gemini", "antigravity-cli")
	convDir := filepath.Join(base, "conversations")
	logsDir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
	procFD := filepath.Join(tmp, "proc", "42", "fd")
	for _, d := range []string{convDir, logsDir, procFD} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dbFile := filepath.Join(convDir, sid+".db")
	logFile := filepath.Join(logsDir, "transcript_full.jsonl")
	if err := os.WriteFile(dbFile, []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logFile, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Only conversations/<sid>.db-wal open (no presence lock): production agyBgFdsSh must resolve it.
	if err := os.Symlink(dbFile+"-wal", filepath.Join(procFD, "7")); err != nil {
		t.Fatal(err)
	}
	script := agyFdsSh + agyBgFdsSh + "\nagy_bg_fds \"$1\"\nprintf '%s\\t%s' \"$agysid\" \"$agylog\"\n"
	out, err := exec.Command("sh", "-c", script, "sh", filepath.Join(tmp, "proc", "42")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != sid+"\t"+logFile {
		t.Fatalf("agy_bg_fds = %q, want %q", string(out), sid+"\t"+logFile)
	}
	// If transcript_full.jsonl does not exist, agy_bg_fds returns empty so caller falls back.
	if err := os.Remove(logFile); err != nil {
		t.Fatal(err)
	}
	out2, err := exec.Command("sh", "-c", script, "sh", filepath.Join(tmp, "proc", "42")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out2) != "\t" {
		t.Fatalf("agy_bg_fds without transcript = %q, want empty", string(out2))
	}
}

func TestCheckBgCLILogSFTP(t *testing.T) {
	c := sftpOf(t)
	tmp := t.TempDir()
	const (
		agySID    = "11111111-2222-4333-8444-555555555551"
		claudeSID = "22222222-3333-4444-8555-666666666662"
		codexSID  = "33333333-4444-4555-8666-777777777763"
	)

	// 1. Valid agy transcript
	agyLog := filepath.Join(tmp, ".gemini", "antigravity-cli", "brain", agySID, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(agyLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyLog, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBgCLILog(c, "agy", agyLog, agySID); err != nil {
		t.Fatalf("valid agy log rejected: %v", err)
	}

	// 2. Valid claude -p log
	claudeLog := filepath.Join(tmp, ".claude", "projects", "-home-u-proj", claudeSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(claudeLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeLog, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBgCLILog(c, "claude", claudeLog, claudeSID); err != nil {
		t.Fatalf("valid claude log rejected: %v", err)
	}

	// 3. Valid codex exec rollout log
	codexLog := filepath.Join(tmp, ".codex", "sessions", "2026", "11", "27", "rollout-2026-11-27T09-00-00-"+codexSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(codexLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexLog, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBgCLILog(c, "codex", codexLog, codexSID); err != nil {
		t.Fatalf("valid codex log rejected: %v", err)
	}

	// 4. Symlinked log file must be refused with errSubagentFile.
	if err := os.Rename(claudeLog, claudeLog+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(claudeLog+".real", claudeLog); err != nil {
		t.Fatal(err)
	}
	if err := checkBgCLILog(c, "claude", claudeLog, claudeSID); !errors.Is(err, errSubagentFile) {
		t.Fatalf("symlinked claude log got %v, want errSubagentFile", err)
	}
}

func TestConvoStateParserForStandaloneClaudeBgCLI(t *testing.T) {
	// Standalone claude -p (sub=true, sidechain=false) uses NewClaude (ignores sidechain rows),
	// whereas native Claude Task subagent (sub=true, sidechain=true) uses NewClaudeSub.
	lineMain := []byte(`{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"main output"}]}}` + "\n")
	lineSide := []byte(`{"type":"assistant","uuid":"a2","isSidechain":true,"message":{"content":[{"type":"text","text":"sidechain output"}]}}` + "\n")

	cliState := &convoState{sub: true, sidechain: false, agent: "claude"}
	pCLI := cliState.newParser()
	pCLI.Feed(lineMain)
	pCLI.Feed(lineSide)
	if entries := pCLI.Since(0); len(entries) != 1 {
		t.Fatalf("standalone claude -p parser kept sidechain rows: got %d entries", len(entries))
	}

	subState := &convoState{sub: true, sidechain: true, agent: "claude"}
	pSub := subState.newParser()
	pSub.Feed(lineSide)
	if entries := pSub.Since(0); len(entries) != 1 {
		t.Fatalf("native claude subagent parser dropped sidechain row: got %d entries", len(entries))
	}
}

// Backend review #3: Codex and agy parents emit synthetic task IDs (codex-<pid>,
// agy-<pid>) while their log parsers emit tool-call / background-task IDs.
// upgradeRunningWithCLIs must match them by command text and upgrade them.
func TestUpgradeRunningWithCLIsSyntheticParent(t *testing.T) {
	const (
		agySID    = "11111111-2222-4333-8444-555555555501"
		claudeSID = "22222222-3333-4444-8555-666666666602"
		codexSID  = "33333333-4444-4555-8666-777777777703"
	)
	cliAgents := []bgAgent{
		{ID: agySID, Agent: "agy", Task: "codex-8597", Cmd: "agy -p 'WP1' --model gemini-4-neon-high", What: "agy -p 'WP1' --model gemini-4-neon-high", Since: 1700000010000},
		{ID: codexSID, Agent: "codex", Task: "codex-8597", Cmd: "agy -p 'WP1' --model gemini-4-neon-high", What: "agy -p 'WP1' --model gemini-4-neon-high", Since: 1700000010000},
		{ID: claudeSID, Agent: "claude", Task: "agy-9001", Cmd: "claude -p 'audit auth'", What: "claude -p 'audit auth'", Since: 1700000020000},
	}
	running := []convo.Running{
		{ID: "call_codex_1", Kind: "cmd", What: "agy -p 'WP1' --model gemini-4-neon-high", Cmd: "agy -p 'WP1' --model gemini-4-neon-high"},
		{ID: "agy-task-9", Kind: "cmd", What: "Audit auth module", Cmd: "claude -p 'audit auth'"},
		{ID: "call_plain_2", Kind: "cmd", What: "go test ./...", Cmd: "go test ./..."},
	}
	got := upgradeRunningWithCLIs(running, cliAgents)
	if len(got) != 4 {
		t.Fatalf("upgraded len = %d, want 4: %+v", len(got), got)
	}
	if got[0].Kind != "agent" || got[0].Agent != "agy" || got[0].ID != agySID || got[0].Task != "codex-8597" {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].Kind != "agent" || got[1].Agent != "codex" || got[1].ID != codexSID || got[1].Task != "codex-8597" {
		t.Errorf("got[1] = %+v", got[1])
	}
	if got[2].Kind != "agent" || got[2].Agent != "claude" || got[2].ID != claudeSID || got[2].Task != "agy-9001" || got[2].What != "Audit auth module" {
		t.Errorf("got[2] = %+v", got[2])
	}
	if got[3].Kind != "cmd" || got[3].ID != "call_plain_2" {
		t.Errorf("got[3] = %+v", got[3])
	}
}

// Round 3 review #3: synthetic task matching MUST require exact normalized
// command equality and 1-to-1 uniqueness — never substring containment (e.g.
// plain "sleep 30" must never match "sleep 30; agy -p audit") or ambiguous
// multi-candidate matches.
func TestUpgradeRunningWithCLIsStrictExactAndUnique(t *testing.T) {
	const (
		agySID1 = "11111111-2222-4333-8444-555555555601"
		agySID2 = "11111111-2222-4333-8444-555555555602"
		agySID3 = "11111111-2222-4333-8444-555555555603"
	)

	// 1. Plain "sleep 30" appears BEFORE "sleep 30; agy -p audit": must NOT be
	// falsely upgraded; only the exact match upgrades.
	got := upgradeRunningWithCLIs(
		[]convo.Running{
			{ID: "call_1", Kind: "cmd", What: "sleep 30", Cmd: "sleep 30"},
			{ID: "call_2", Kind: "cmd", What: "sleep 30; agy -p audit", Cmd: "sleep 30; agy -p audit"},
		},
		[]bgAgent{
			{ID: agySID1, Agent: "agy", Task: "codex-901", Cmd: "sleep 30; agy -p audit", What: "sleep 30; agy -p audit"},
		},
	)
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2: %+v", len(got), got)
	}
	if got[0].Kind != "cmd" || got[0].ID != "call_1" {
		t.Fatalf("plain sleep 30 was wrongly upgraded: %+v", got[0])
	}
	if got[1].Kind != "agent" || got[1].Agent != "agy" || got[1].ID != agySID1 || got[1].Task != "codex-901" {
		t.Fatalf("exact match failed to upgrade: %+v", got[1])
	}

	// 2. Ambiguous running commands (two identical commands, one synthetic CLI):
	// neither is upgraded.
	ambigRun := upgradeRunningWithCLIs(
		[]convo.Running{
			{ID: "call_a", Kind: "cmd", What: "agy -p audit", Cmd: "agy -p audit"},
			{ID: "call_b", Kind: "cmd", What: "agy -p audit", Cmd: "agy -p audit"},
		},
		[]bgAgent{
			{ID: agySID1, Agent: "agy", Task: "codex-902", Cmd: "agy -p audit"},
		},
	)
	if ambigRun[0].Kind != "cmd" || ambigRun[1].Kind != "cmd" {
		t.Fatalf("ambiguous running candidates should not upgrade: %+v", ambigRun)
	}

	// 3. Ambiguous synthetic CLI tasks (one running command, two synthetic tasks
	// with the same command text): must not upgrade.
	ambigSynth := upgradeRunningWithCLIs(
		[]convo.Running{
			{ID: "call_c", Kind: "cmd", What: "agy -p audit", Cmd: "agy -p audit"},
		},
		[]bgAgent{
			{ID: agySID2, Agent: "agy", Task: "codex-903", Cmd: "agy -p audit"},
			{ID: agySID3, Agent: "agy", Task: "codex-904", Cmd: "agy -p audit"},
		},
	)
	if ambigSynth[0].Kind != "cmd" {
		t.Fatalf("ambiguous synthetic candidates should not upgrade: %+v", ambigSynth)
	}

	// 4. Round 3 P2-3: Long commands (> 80 chars, <= 4 KiB) keep their display
	// Title truncated at 80 chars, yet upgrade 1-to-1 via their full matchCmd.
	const parentThread = "01a1dd7f-4856-7042-8ad2-f46c56372e85"
	longCmd := "agy -p 'Run comprehensive security audit across authentication and session token rotation pipeline' --model gemini-4-neon-high --output-format json"
	if len(longCmd) <= 80 {
		t.Fatalf("test command must exceed 80 chars, got %d", len(longCmd))
	}
	agyLog := "/home/u/.gemini/antigravity-cli/brain/" + agySID1 + "/.system_generated/logs/transcript_full.jsonl"
	argv := strings.Join([]string{"agy", "-p", "audit"}, "\x01") + "\x01"
	scanOut := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t8597\t4000\tcodex:" + parentThread + "\t" + longCmd,
		"cli\t8597\t8598\tagy\t/home/u/.local/bin/agy\t" + agySID1 + "\t" + agyLog + "\t" + argv,
	}, "\n") + "\n"
	parsed, whole, budgetCut := parseCmdScanDetail(scanOut)
	if !whole || budgetCut || len(parsed[parentThread]) != 1 {
		t.Fatalf("parseCmdScanDetail = whole:%v budgetCut:%v len:%d", whole, budgetCut, len(parsed[parentThread]))
	}
	if len([]rune(parsed[parentThread][0].Title)) > 80 {
		t.Fatalf("display Title was not truncated to 80 runes: %q", parsed[parentThread][0].Title)
	}
	_, longCLIs := splitBgCmds(parsed[parentThread])
	if len(longCLIs) != 1 || longCLIs[0].Cmd != parsed[parentThread][0].Title {
		t.Fatalf("splitBgCmds longCLIs = %+v", longCLIs)
	}
	upgradedLong := upgradeRunningWithCLIs(
		[]convo.Running{
			{ID: "call_long_1", Kind: "cmd", What: longCmd, Cmd: longCmd},
			{ID: "call_other_2", Kind: "cmd", What: "sleep 30", Cmd: "sleep 30"},
		},
		longCLIs,
	)
	if len(upgradedLong) != 2 || upgradedLong[0].Kind != "agent" || upgradedLong[0].Agent != "agy" || upgradedLong[0].ID != agySID1 || upgradedLong[0].Task != "codex-8597" {
		t.Fatalf("long >80-char command failed to upgrade 1-to-1: %+v", upgradedLong)
	}
	if upgradedLong[1].Kind != "cmd" || upgradedLong[1].ID != "call_other_2" {
		t.Fatalf("unrelated command wrongly upgraded: %+v", upgradedLong[1])
	}

	// 5. Round 4 #3 & #4: Oversized (> 4 KiB) synthetic command stays in plain
	// (0 promoted CLI subagents) and does NOT upgrade, so there is never both a
	// plain command and a CLI subagent shown simultaneously.
	hugeCmd := "agy -p '" + strings.Repeat("z", maxBgCmdMatchBytes+32) + "'"
	hugeScan := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t8599\t4100\tcodex:" + parentThread + "\t" + hugeCmd,
		"cli\t8599\t8600\tagy\t/home/u/.local/bin/agy\t" + agySID2 + "\t/home/u/.gemini/antigravity-cli/brain/" + agySID2 + "/.system_generated/logs/transcript_full.jsonl\t" + argv,
	}, "\n") + "\n"
	parsedHuge, _, _ := parseCmdScanDetail(hugeScan)
	hugePlain, hugeCLIs := splitBgCmds(parsedHuge[parentThread])
	if len(hugePlain) != 1 || len(hugeCLIs) != 0 {
		t.Fatalf(">4 KiB synthetic cmd must stay plain with 0 CLI subagents: plain=%+v clis=%+v", hugePlain, hugeCLIs)
	}
	upgradedHuge := upgradeRunningWithCLIs(
		[]convo.Running{{ID: "call_huge", Kind: "cmd", What: hugeCmd, Cmd: hugeCmd, CmdCut: true}},
		hugeCLIs,
	)
	if len(upgradedHuge) != 1 || upgradedHuge[0].Kind != "cmd" {
		t.Fatalf(">4 KiB command should not participate in synthetic upgrade: %+v", upgradedHuge)
	}
}

// Round 4 #3 & #4: End-to-end test through the real convo.Codex parser and
// Monitor host-scan parser:
//  1. A 301..4096-byte Codex background command populates Running.Cmd with
//     CmdCut=false and upgrades 1-to-1 (never relying on 300-byte r.What).
//  2. An oversized (> 4 KiB) Codex background command sets Running.CmdCut=true
//     on the parser side AND matchCut=true on the host side, so it is NOT
//     upgraded and NOT promoted to BgAgentList (zero plain + CLI duplication).
//  3. A Monitor (> 400 bytes, <= 4 KiB) command upgrades 1-to-1, while a > 4 KiB
//     Monitor command stays plain and never matches a truncated prefix.
func TestOversizedCodexAndMonitorRealParserNoUpgradeNoDuplicate(t *testing.T) {
	const (
		parentThread = "01a1dd7f-4856-7042-8ad2-f46c56372e85"
		agySIDMid    = "11111111-2222-4333-8444-555555555701"
		agySIDHuge   = "11111111-2222-4333-8444-555555555702"
		agySIDMon    = "11111111-2222-4333-8444-555555555703"
	)
	argv := strings.Join([]string{"agy", "-p", "run"}, "\x01") + "\x01"
	logOf := func(id string) string {
		return "/home/u/.gemini/antigravity-cli/brain/" + id + "/.system_generated/logs/transcript_full.jsonl"
	}

	// 1. Real convo.Codex parser with a 500-byte command (exceeds old 300-byte What limit, <= 4096B).
	midCmd := "agy -p '" + strings.Repeat("m", 460) + "' --model gemini-4-neon-high"
	pMid := convo.NewCodex()
	pMid.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-11-27T10:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_mid_1","arguments":"{\"cmd\":\"` + midCmd + `\"}"}}`,
		`{"timestamp":"2026-11-27T10:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_mid_1","output":"Chunk ID: fca447\nWall time: 1.0014 seconds\nProcess running with session ID 42\nOriginal token count: 0\nOutput:\n"}}`,
	}, "\n") + "\n"))
	midRunning := pMid.Running()
	if len(midRunning) != 1 || midRunning[0].Kind != "cmd" || midRunning[0].Cmd != midCmd || midRunning[0].CmdCut {
		t.Fatalf("real Codex 500B running = %+v, want full Cmd and CmdCut=false", midRunning)
	}
	midScan := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t7001\t4000\tcodex:" + parentThread + "\t" + midCmd,
		"cli\t7001\t7002\tagy\t/home/u/.local/bin/agy\t" + agySIDMid + "\t" + logOf(agySIDMid) + "\t" + argv,
	}, "\n") + "\n"
	midParsed, _, _ := parseCmdScanDetail(midScan)
	midPlain, midCLIs := splitBgCmds(midParsed[parentThread])
	if len(midPlain) != 0 || len(midCLIs) != 1 {
		t.Fatalf("500B codex cmd splitBgCmds: plain=%+v clis=%+v", midPlain, midCLIs)
	}
	midUp := upgradeRunningWithCLIs(midRunning, midCLIs)
	if len(midUp) != 1 || midUp[0].Kind != "agent" || midUp[0].Agent != "agy" || midUp[0].ID != agySIDMid || midUp[0].Task != "codex-7001" {
		t.Fatalf("500B codex cmd failed to upgrade through real parser: %+v", midUp)
	}

	// 2. Real convo.Codex parser with an oversized (> 4 KiB) command (both exec_command and code-mode exec).
	hugeCmd := "agy -p '" + strings.Repeat("q", maxBgCmdMatchBytes+200) + "'"
	pHuge := convo.NewCodex()
	pHuge.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-11-27T10:01:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_huge_1","arguments":"{\"cmd\":\"` + hugeCmd + `\"}"}}`,
		`{"timestamp":"2026-11-27T10:01:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_huge_1","output":"Chunk ID: fca448\nWall time: 1.0014 seconds\nProcess running with session ID 99\nOriginal token count: 0\nOutput:\n"}}`,
	}, "\n") + "\n"))
	hugeRunning := pHuge.Running()
	if len(hugeRunning) != 1 || hugeRunning[0].Kind != "cmd" || !hugeRunning[0].CmdCut {
		t.Fatalf("real Codex >4KiB running = %+v, want Kind=cmd and CmdCut=true", hugeRunning)
	}
	pCodeHuge := convo.NewCodex()
	pCodeHuge.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-11-27T10:01:00Z","type":"response_item","payload":{"type":"custom_tool_call","status":"completed","call_id":"call_cm_1","name":"exec","input":"await tools.exec_command({cmd:\"` + hugeCmd + `\"})"}}`,
		`{"timestamp":"2026-11-27T10:01:01Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_cm_1","output":[{"type":"input_text","text":"{\"chunk_id\":\"659348\",\"wall_time_seconds\":0.5,\"session_id\":37552,\"output\":\"\"}"}]}}`,
	}, "\n") + "\n"))
	codeHugeRunning := pCodeHuge.Running()
	if len(codeHugeRunning) != 1 || codeHugeRunning[0].Kind != "cmd" || !codeHugeRunning[0].CmdCut {
		t.Fatalf("real Codex code-mode >4KiB running = %+v, want Kind=cmd and CmdCut=true", codeHugeRunning)
	}
	hugeScan := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t7010\t4100\tcodex:" + parentThread + "\t" + hugeCmd,
		"cli\t7010\t7011\tagy\t/home/u/.local/bin/agy\t" + agySIDHuge + "\t" + logOf(agySIDHuge) + "\t" + argv,
	}, "\n") + "\n"
	hugeParsed, _, _ := parseCmdScanDetail(hugeScan)
	if len(hugeParsed[parentThread]) != 1 || !hugeParsed[parentThread][0].matchCut {
		t.Fatalf("host parseCmdScanDetail did not mark >4KiB cmd matchCut=true: %+v", hugeParsed[parentThread])
	}
	hugePlain, hugeCLIs := splitBgCmds(hugeParsed[parentThread])
	if len(hugePlain) != 1 || len(hugeCLIs) != 0 {
		t.Fatalf(">4KiB codex cmd must stay plain (0 cliAgents to prevent duplicate display): plain=%+v clis=%+v", hugePlain, hugeCLIs)
	}
	hugeUp := upgradeRunningWithCLIs(hugeRunning, hugeCLIs)
	if len(hugeUp) != 1 || hugeUp[0].Kind != "cmd" || hugeUp[0].ID != "call_huge_1" {
		t.Fatalf(">4KiB codex cmd must remain plain cmd, got %+v", hugeUp)
	}
	// Even if a synthetic bgAgent with matchCut=false were somehow paired against
	// a log-side truncated Running (CmdCut=true), exactBgCmdMatch must still refuse.
	refusedByLogCut := upgradeRunningWithCLIs(hugeRunning, []bgAgent{
		{ID: agySIDHuge, Agent: "agy", Task: "codex-7010", Cmd: hugeRunning[0].Cmd, matchCmd: hugeRunning[0].Cmd},
	})
	if len(refusedByLogCut) != 1 || refusedByLogCut[0].Kind != "cmd" {
		t.Fatalf("CmdCut=true on log side must prevent synthetic upgrade: %+v", refusedByLogCut)
	}

	// 3. Monitor (> 400 bytes, <= 4 KiB) upgrades cleanly, whereas > 4 KiB Monitor stays plain.
	mon500 := "agy -p '" + strings.Repeat("w", 460) + "'"
	monScan := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t7020\t4200\tmonitor:" + cmdSess + "\t" + mon500,
		"cli\t7020\t7021\tagy\t/home/u/.local/bin/agy\t" + agySIDMon + "\t" + logOf(agySIDMon) + "\t" + argv,
		"cmd\t7022\t4201\tmonitor:" + cmdSess + "\t" + hugeCmd,
		"cli\t7022\t7023\tagy\t/home/u/.local/bin/agy\t" + agySIDHuge + "\t" + logOf(agySIDHuge) + "\t" + argv,
	}, "\n") + "\n"
	monParsed, _, _ := parseCmdScanDetail(monScan)
	monPlain, monCLIs := splitBgCmds(monParsed[cmdSess])
	if len(monPlain) != 1 || monPlain[0].Task != "monitor-7022" || len(monCLIs) != 1 || monCLIs[0].Task != "monitor-7020" {
		t.Fatalf("monitor split: plain=%+v clis=%+v", monPlain, monCLIs)
	}
	monUp := upgradeRunningWithCLIs([]convo.Running{
		{ID: "mon_1", Kind: "cmd", What: "Watch", Cmd: mon500},
		{ID: "mon_2", Kind: "cmd", What: "Watch huge", Cmd: hugeCmd[:400], CmdCut: true},
	}, monCLIs)
	if len(monUp) != 2 || monUp[0].Kind != "agent" || monUp[0].ID != agySIDMon || monUp[1].Kind != "cmd" || monUp[1].ID != "mon_2" {
		t.Fatalf("monitor upgrade result = %+v", monUp)
	}

	// 4. Round 5 #2: Codex code-mode multi-command script leaves one process
	// running with empty Cmd and CmdCut=true, while host scan finds a short
	// complete synthetic CLI (codex-7030). reconcileRunningWithCLIs must keep
	// only the plain command and drop the unmatched synthetic CLI from keptCLIs
	// so the UI never displays both a plain command and a CLI subagent.
	pMulti := convo.NewCodex()
	pMulti.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-11-27T10:02:00Z","type":"response_item","payload":{"type":"custom_tool_call","status":"completed","call_id":"call_cm_multi","name":"exec","input":"await tools.exec_command({cmd:\"echo prep\"}); await tools.exec_command({cmd:\"agy -p audit\"})"}}`,
		`{"timestamp":"2026-11-27T10:02:01Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_cm_multi","output":[{"type":"input_text","text":"{\"chunk_id\":\"659349\",\"wall_time_seconds\":0.5,\"session_id\":37553,\"output\":\"\"}"}]}}`,
	}, "\n") + "\n"))
	multiRunning := pMulti.Running()
	if len(multiRunning) != 1 || multiRunning[0].Kind != "cmd" || multiRunning[0].Cmd != "" || !multiRunning[0].CmdCut {
		t.Fatalf("real Codex code-mode multi-cmd running = %+v, want Cmd=\"\" and CmdCut=true", multiRunning)
	}
	multiScan := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t7030\t4300\tcodex:" + parentThread + "\tagy -p audit",
		"cli\t7030\t7031\tagy\t/home/u/.local/bin/agy\t" + agySIDMid + "\t" + logOf(agySIDMid) + "\t" + argv,
	}, "\n") + "\n"
	multiParsed, _, _ := parseCmdScanDetail(multiScan)
	_, multiCLIs := splitBgCmds(multiParsed[parentThread])
	if len(multiCLIs) != 1 {
		t.Fatalf("expected 1 host CLI for short command, got %+v", multiCLIs)
	}
	reconciledRun, keptCLIs := reconcileRunningWithCLIs(multiRunning, multiCLIs)
	if len(reconciledRun) != 1 || reconciledRun[0].Kind != "cmd" || len(keptCLIs) != 0 {
		t.Fatalf("opaque Codex multi-cmd must keep plain cmd only and drop synthetic CLI: run=%+v keptCLIs=%+v", reconciledRun, keptCLIs)
	}
}

// Round 3 review #2 & #5:
//   - On sshx.ErrOutputTooLarge, cmdProber.run keeps the previous cmds & subs
//     lists instead of wiping them out.
//   - When > maxCmdsShown plain commands exist, decorate emits BgCmdTasks with
//     all plain task IDs so the frontend can safely adjust overflow counts.
func TestCmdProberOverflowKeepsPrevious(t *testing.T) {
	const agySID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeee99"
	agyLog := "/home/u/.gemini/antigravity-cli/brain/" + agySID + "/.system_generated/logs/transcript_full.jsonl"

	var mode atomic.Int32 // 0=ok, 1=ErrOutputTooLarge, 2=errScanBudget ("budget"), 3=incomplete ("more")
	scans := make(chan struct{}, 8)
	p := newCmdSubProber(func(context.Context, []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		defer func() { scans <- struct{}{} }()
		switch mode.Load() {
		case 1:
			return nil, nil, nil, false, sshx.ErrOutputTooLarge
		case 2:
			_, _, budgetCut := parseCmdScanDetail("clock\t1700000000\t100\nbudget\n")
			if !budgetCut {
				return nil, nil, nil, false, errors.New("expected budgetCut=true")
			}
			return nil, nil, nil, false, errScanBudget
		case 3:
			got, whole, _ := parseCmdScanDetail("clock\t1700000000\t100\nmore\n")
			return got, nil, nil, whole, nil
		}
		cmds := make([]bgCmd, 0, 10)
		for i := 1; i <= 9; i++ {
			cmds = append(cmds, bgCmd{Task: fmt.Sprintf("b%d", i), Title: fmt.Sprintf("cmd %d", i)})
		}
		cmds = append(cmds, bgCmd{
			Task:  "bcli",
			Title: "agy -p WP1",
			Desc:  "Run Neon on WP1",
			clis:  []bgCLI{{Agent: "agy", Session: agySID, Log: agyLog}},
		})
		subs := map[string][]bgAgent{
			cmdSess: {{ID: "subnative1", What: "Explore repo", Since: 1700000000000}},
		}
		return map[string][]bgCmd{cmdSess: cmds}, subs, nil, true, nil
	})
	p.every = 40 * time.Millisecond
	p.soonBy = 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.run(ctx)

	p.consider("w1:p1", "claude", "done", cmdSess)
	<-scans
	// Wait until p.at is recorded.
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		ready := !p.at.IsZero()
		p.mu.Unlock()
		if ready || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	readSummary := func() herdrAgent {
		s := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: "done", Session: cmdSess}}}}}
		p.decorate(&s)
		return s.Workspaces[0].Agents[0]
	}

	before := readSummary()
	if before.BgCmds != 9 || len(before.BgCmdList) != maxCmdsShown || len(before.BgCmdTasks) != 9 || before.BgCmdTasks[8] != "b9" {
		t.Fatalf("before overflow: BgCmds=%d list=%d tasks=%v", before.BgCmds, len(before.BgCmdList), before.BgCmdTasks)
	}
	if len(before.BgAgentList) != 2 {
		t.Fatalf("before overflow: BgAgentList=%+v, want 2 (1 native + 1 cli)", before.BgAgentList)
	}

	// 1. Simulate scan output exceeding cmdScanMax (ErrOutputTooLarge): keep previous.
	mode.Store(1)
	<-scans
	time.Sleep(20 * time.Millisecond)
	after := readSummary()
	if after.BgCmds != 9 || len(after.BgCmdList) != maxCmdsShown || len(after.BgCmdTasks) != 9 || len(after.BgAgentList) != 2 {
		t.Fatalf("ErrOutputTooLarge wiped previous state: BgCmds=%d list=%d tasks=%v agents=%+v", after.BgCmds, len(after.BgCmdList), after.BgCmdTasks, after.BgAgentList)
	}

	// 2. Round 3 P2-4: Simulate script unified budget truncation ("budget" -> errScanBudget): keep previous.
	mode.Store(2)
	<-scans
	time.Sleep(20 * time.Millisecond)
	afterBudget := readSummary()
	if afterBudget.BgCmds != 9 || len(afterBudget.BgCmdList) != maxCmdsShown || len(afterBudget.BgCmdTasks) != 9 || len(afterBudget.BgAgentList) != 2 {
		t.Fatalf("budget truncation wiped previous state: BgCmds=%d list=%d tasks=%v agents=%+v", afterBudget.BgCmds, len(afterBudget.BgCmdList), afterBudget.BgCmdTasks, afterBudget.BgAgentList)
	}

	// 3. Genuine non-budget incomplete scan ("more"): still clears stale lists as before.
	mode.Store(3)
	<-scans
	time.Sleep(20 * time.Millisecond)
	afterMore := readSummary()
	if afterMore.BgCmds != 0 || len(afterMore.BgAgentList) != 0 {
		t.Fatalf("non-budget 'more' scan should clear lists, got BgCmds=%d agents=%+v", afterMore.BgCmds, afterMore.BgAgentList)
	}
}

// End-to-end real script test on Linux /proc:
//  1. Spawns a fake `claude` parent whose background task runs a fake `agy`
//     executable script holding conversations/<uuid>.db open with a matching
//     brain/<uuid>/.system_generated/logs/transcript_full.jsonl, runs the real
//     `sh -c cmdScanCommand(...)`, and verifies parseCmdScan discovers the agy
//     CLI subagent (deleting `scan_cmd_tree` fails this test).
//  2. Verifies CLI byte budget cap (cmdScanCommandWithBudget) drops CLI lines
//     when exceeded without emitting `more` or losing plain `cmd` lines.
//  3. Verifies a log path containing a literal tab is never rewritten to spaces
//     to alias onto another directory.
func TestCmdScanRealFakeAgyProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	const (
		realSess = "99999999-1111-4222-8333-444444444444"
		agySID   = "44444444-5555-4666-8777-888888888881"
	)
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	tasksDir := filepath.Join(home, "tmp", "claude-1000", "-home-u-proj", realSess, "tasks")
	agyBase := filepath.Join(home, ".gemini", "antigravity-cli")
	agyConv := filepath.Join(agyBase, "conversations")
	agyLogDir := filepath.Join(agyBase, "brain", agySID, ".system_generated", "logs")
	for _, d := range []string{binDir, tasksDir, agyConv, agyLogDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dbFile := filepath.Join(agyConv, agySID+".db")
	logFile := filepath.Join(agyLogDir, "transcript_full.jsonl")
	if err := os.WriteFile(dbFile, []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logFile, []byte(`{"step_index":1,"type":"USER_INPUT","content":"hello"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake `claude` parent and fake `agy` executable script that keeps dbFile open on fd 3.
	fakeClaude := filepath.Join(binDir, "claude")
	if err := os.Symlink(sh, fakeClaude); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	agyScript := "#!/bin/sh\necho \"$$\" > \"$2\"\nexec 3<\"$1\"\nsleep 30 &\n_sp=$!\ntrap 'kill $_sp 2>/dev/null; exit 0' TERM INT\nwait $_sp\n"
	if err := os.WriteFile(fakeAgy, []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}
	killPidFile := func(pidFile string) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}

	outFile := filepath.Join(tasksDir, "breal0001.output")
	pidFile1 := filepath.Join(home, "agy1.pid")
	// Spawn fake claude -> child sh writing to tasks/breal0001.output -> fake agy opening dbFile.
	proc := exec.Command(fakeClaude, "-c", `sh -c '"$1" "$2" "$3" -p WP1' bgwrap "$1" "$2" "$3" > "$4" & wait`, "claude", fakeAgy, dbFile, pidFile1, outFile)
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		killPidFile(pidFile1)
		_ = proc.Process.Kill()
		_ = proc.Wait()
	})

	// Wait until the grandchild `agy` has opened dbFile and cmdScanCommand sees it.
	fakeProc := t.TempDir()
	stubBin := filepath.Join(home, "stubbin")
	writeStubPgrep(t, stubBin)
	env1 := isolatedCmdScanEnv(home, stubBin, proc.Process.Pid)
	var foundCmd bgCmd
	var lastOut string
	for i := 0; i < 40; i++ {
		time.Sleep(50 * time.Millisecond)
		cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+realSess), fakeProc))
		cmd.Env = env1
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		lastOut = string(out)
		got, whole := parseCmdScan(lastOut)
		if !whole {
			t.Fatalf("scan not whole:\n%s", lastOut)
		}
		for _, c := range got[realSess] {
			if c.Task == "breal0001" && len(c.clis) > 0 {
				foundCmd = c
				break
			}
		}
		if len(foundCmd.clis) > 0 {
			break
		}
	}
	if len(foundCmd.clis) != 1 || foundCmd.clis[0].Agent != "agy" || foundCmd.clis[0].Session != agySID || foundCmd.clis[0].Log != logFile {
		t.Fatalf("real cmdScanCommand did not recognize fake agy: found=%+v\noutput:\n%s", foundCmd, lastOut)
	}

	// Subtest (Round 4 #5): tiny CLI byte budget drops the required cli line,
	// preserves plain cmd, and emits "budget" (whole=false, budgetCut=true) so
	// cmdProber keeps previous lists instead of treating dropped CLIs as ended.
	budgetCmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommandWithBudget(16, "s:"+realSess), fakeProc))
	budgetCmd.Env = env1
	budgetOut, err := budgetCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(budgetOut), "\ncli\t") {
		t.Fatalf("expected cli line to be dropped under 16-byte budget:\n%s", budgetOut)
	}
	bgot, bwhole, bcut := parseCmdScanDetail(string(budgetOut))
	if bwhole || !bcut {
		t.Fatalf("dropping a required cli line must report whole=false, budgetCut=true, got whole=%v budgetCut=%v:\n%s", bwhole, bcut, budgetOut)
	}
	if len(bgot[realSess]) != 1 || bgot[realSess][0].Task != "breal0001" || len(bgot[realSess][0].clis) != 0 {
		t.Fatalf("expected plain cmd preserved when CLI budget exhausted, got %+v", bgot[realSess])
	}

	// Subtest (Round 3 P2-4): when even plain cmd lines exceed totalBudget, the
	// script emits "budget" (not "more") so parseCmdScanDetail reports budgetCut=true.
	tinyCmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommandWithBudgets(40, cliScanBudget, "s:"+realSess), fakeProc))
	tinyCmd.Env = env1
	tinyOut, err := tinyCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	_, tinyWhole, tinyBudgetCut := parseCmdScanDetail(string(tinyOut))
	if tinyWhole || !tinyBudgetCut {
		t.Fatalf("expected whole=false, budgetCut=true on 40-byte total budget, got whole=%v budgetCut=%v\n%s", tinyWhole, tinyBudgetCut, tinyOut)
	}

	// Subtest (Backend review #1): a log directory containing a literal TAB must
	// NOT be rewritten to spaces to alias onto a sibling space-named directory.
	const tabSID = "55555555-6666-4777-8888-999999999991"
	tabBase := filepath.Join(home, "dir\twith\ttab", ".gemini", "antigravity-cli")
	spaceBase := filepath.Join(home, "dir with tab", ".gemini", "antigravity-cli")
	for _, b := range []string{tabBase, spaceBase} {
		for _, sub := range []string{"conversations", filepath.Join("brain", tabSID, ".system_generated", "logs")} {
			if err := os.MkdirAll(filepath.Join(b, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(b, "conversations", tabSID+".db"), []byte("sqlite"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b, "brain", tabSID, ".system_generated", "logs", "transcript_full.jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tabOut := filepath.Join(tasksDir, "btab00001.output")
	pidFile2 := filepath.Join(home, "agy2.pid")
	tabProc := exec.Command(fakeClaude, "-c", `sh -c '"$1" "$2" "$3" -p tab' bgwrap "$1" "$2" "$3" > "$4" & wait`, "claude", fakeAgy, filepath.Join(tabBase, "conversations", tabSID+".db"), pidFile2, tabOut)
	if err := tabProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		killPidFile(pidFile2)
		_ = tabProc.Process.Kill()
		_ = tabProc.Wait()
	})
	// Wait until btab00001 appears in scan output, then verify it has NO cli promoted onto spaceBase.
	env2 := isolatedCmdScanEnv(home, stubBin, proc.Process.Pid, tabProc.Process.Pid)
	seenTabTask := false
	for i := 0; i < 30; i++ {
		time.Sleep(50 * time.Millisecond)
		cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+realSess), fakeProc))
		cmd.Env = env2
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		got, _ := parseCmdScan(string(out))
		for _, c := range got[realSess] {
			if c.Task == "btab00001" {
				seenTabTask = true
				if len(c.clis) != 0 {
					t.Fatalf("tab-containing path was aliased into CLI subagent: %+v\n%s", c.clis, out)
				}
			}
		}
		if seenTabTask {
			break
		}
	}
	if !seenTabTask {
		t.Fatal("btab00001 did not appear in scan")
	}
}

// isolateCmdScanProc redirects all /proc/<pid> enumeration loops in a
// cmdScanCommand script to procDir (leaving /proc/stat intact for clock/btime)
// so subagent budget/cap tests are unaffected by concurrent test processes or
// live agent CLIs on the host.
func isolateCmdScanProc(t *testing.T, cmd, procDir string) string {
	t.Helper()
	if strings.ContainsAny(procDir, "'\"$`\\\n") {
		t.Fatalf("unsupported characters in procDir %q", procDir)
	}
	replacements := []string{
		"for _p in /proc/[0-9]*; do",
		"for _dp_d in /proc/[0-9]*; do",
		"for d in /proc/[0-9]*; do",
	}
	for _, want := range replacements {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected %q in cmdScanCommand script", want)
		}
		rep := strings.Replace(want, "/proc/[0-9]*", `"`+procDir+`"/[0-9]*`, 1)
		cmd = strings.ReplaceAll(cmd, want, rep)
	}
	// When procDir holds symlinks to specific /proc/<pid> entries, strip the
	// directory prefix with ##*/ instead of #/proc/ so the PID is preserved.
	for _, pair := range [][2]string{
		{"_dp=${_dp_d#/proc/}", "_dp=${_dp_d##*/}"},
		{"${d#/proc/}", "${d##*/}"},
	} {
		if !strings.Contains(cmd, pair[0]) {
			t.Fatalf("expected %q in cmdScanCommand script", pair[0])
		}
		cmd = strings.ReplaceAll(cmd, pair[0], pair[1])
	}
	return cmd
}

// writeStubPgrep installs a stub pgrep in dir that only reports PIDs listed in
// CORRAL_TEST_CLAUDE_PIDS (when invoked with `-x claude`), ignoring unrelated
// processes from parallel tests or live agent CLIs on the host.
func writeStubPgrep(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pFallback := ""
	if realPgrep, err := exec.LookPath("pgrep"); err == nil && realPgrep != "" {
		pFallback = "if [ \"$1\" = -P ]; then exec " + sshx.QuoteShell(realPgrep) + " \"$@\"; fi\n"
	}
	script := "#!/bin/sh\n" +
		pFallback +
		"if [ \"$1\" = -x ] && [ \"$2\" = claude ] && [ -n \"$CORRAL_TEST_CLAUDE_PIDS\" ]; then\n" +
		"  printf '%s\\n' $CORRAL_TEST_CLAUDE_PIDS\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "pgrep"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func isolatedCmdScanEnv(home, stubBin string, claudePIDs ...int) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "PATH=") ||
			strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(kv, "CORRAL_TEST_CLAUDE_PIDS=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "PATH="+stubBin+":"+os.Getenv("PATH"))
	if len(claudePIDs) > 0 {
		parts := make([]string, len(claudePIDs))
		for i, pid := range claudePIDs {
			parts[i] = strconv.Itoa(pid)
		}
		env = append(env, "CORRAL_TEST_CLAUDE_PIDS="+strings.Join(parts, " "))
	}
	return env
}

// Round 4 #5 & #6: Standalone real-script test for subagent budget & candidate cap:
//  1. Omitting ONLY subagent description text still counts as complete (whole=true, budgetCut=false).
//  2. Dropping a required sub line emits "budget" (whole=false, budgetCut=true).
//  3. Candidates are scanned newest-first by mtime (20 -> newest 16 with whole=true).
//  4. Hitting subCandPerSession emits "budget" (whole=false, budgetCut=true) so
//     cmdProber retains previous lists instead of treating unscanned active subagents as done.
func TestCmdScanSubagentBudgetAndCap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	const (
		budgetSess = "99999999-1111-4222-8333-444444444488"
		capSess    = "99999999-1111-4222-8333-444444444499"
	)
	if strings.Contains(cmdScanCommand("s:"+budgetSess), "_sc_subf=$(") {
		t.Fatalf("cmdScanCommand must stream find output instead of buffering into a shell variable")
	}

	home := t.TempDir()
	fakeProc := t.TempDir()
	// Stub pgrep so Priority 1 does not pick up fake claude/codex/agy processes
	// spawned by other parallel test processes on the same host.
	stubBin := filepath.Join(home, "stubbin")
	if err := os.MkdirAll(stubBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stubBin, "pgrep"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeEnv := func(extraPath ...string) []string {
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
				continue
			}
			env = append(env, kv)
		}
		pathParts := append(append([]string{}, extraPath...), stubBin, os.Getenv("PATH"))
		return append(env, "HOME="+home, "PATH="+strings.Join(pathParts, ":"))
	}
	scanEnv := makeEnv()
	runScan := func(script string, env []string) []byte {
		t.Helper()
		cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, script, fakeProc))
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	budgetSubDir := filepath.Join(home, ".claude", "projects", "-home-u-proj", budgetSess, "subagents")
	if err := os.MkdirAll(budgetSubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// (Subagents are read only beside the session's sole log.)
	if err := os.WriteFile(filepath.Join(filepath.Dir(budgetSubDir), "..", budgetSess+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(budgetSubDir, "agent-subbudget1.jsonl"), []byte(`{"version":"2.1.331"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	longDesc := strings.Repeat("x", 580)
	if err := os.WriteFile(filepath.Join(budgetSubDir, "agent-subbudget1.meta.json"), []byte(`{"requestShape":"background","description":"`+longDesc+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Measure exact isolated baseline without watched subagents (only clock line).
	baseOut := runScan(cmdScanCommandWithBudgets(cmdScanTotalBudget, cliScanBudget), scanEnv)
	if lines := strings.Split(strings.TrimSuffix(string(baseOut), "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "clock\t") {
		t.Fatalf("expected isolated baseline to contain only clock line, got:\n%s", baseOut)
	}

	// 1. Budget fits baseline + description-less sub (~80B), but NOT the 580B description -> whole=true, budgetCut=false.
	descOnlyTotal := len(baseOut) + 120
	tightOut := runScan(cmdScanCommandWithBudgets(descOnlyTotal, cliScanBudget, "s:"+budgetSess), scanEnv)
	if len(tightOut) > descOnlyTotal {
		t.Fatalf("unified budget exceeded: len=%d > budget=%d\n%s", len(tightOut), descOnlyTotal, tightOut)
	}
	_, tWhole, tCut := parseCmdScanDetail(string(tightOut))
	if !tWhole || tCut {
		t.Fatalf("omitting only sub description must stay whole=true, budgetCut=false; got whole=%v budgetCut=%v:\n%s", tWhole, tCut, tightOut)
	}
	tSubs := parseBgSubScan(string(tightOut))
	if len(tSubs[budgetSess]) != 1 || tSubs[budgetSess][0].ID != "subbudget1" || tSubs[budgetSess][0].What != "" {
		t.Fatalf("expected sub preserved with description omitted under tight budget, got %+v\n%s", tSubs[budgetSess], tightOut)
	}

	// 2. Budget fits baseline, but NOT even a description-less sub line -> whole=false, budgetCut=true.
	dropSubTotal := len(baseOut) + 10
	dropSubOut := runScan(cmdScanCommandWithBudgets(dropSubTotal, cliScanBudget, "s:"+budgetSess), scanEnv)
	_, dsWhole, dsCut := parseCmdScanDetail(string(dropSubOut))
	if dsWhole || !dsCut {
		t.Fatalf("dropping a required sub line must report whole=false, budgetCut=true; got whole=%v budgetCut=%v:\n%s", dsWhole, dsCut, dropSubOut)
	}

	// 3. Newest-first mtime ordering (20 recent active subagents -> newest 16, whole=true, budgetCut=false).
	capSubDir := filepath.Join(home, ".claude", "projects", "-home-u-proj", capSess, "subagents")
	if err := os.MkdirAll(capSubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// (Subagents are read only beside the session's sole log.)
	if err := os.WriteFile(filepath.Join(filepath.Dir(capSubDir), "..", capSess+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Now().Add(-2 * time.Minute)
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("subord%02d", i)
		jp := filepath.Join(capSubDir, "agent-"+id+".jsonl")
		mp := filepath.Join(capSubDir, "agent-"+id+".meta.json")
		if err := os.WriteFile(jp, []byte(`{"version":"2.1.331"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mp, []byte(`{"requestShape":"background","description":"Task"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := baseTime.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(jp, mt, mt); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(mp, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	ordOut := runScan(cmdScanCommand("s:"+capSess), scanEnv)
	_, ordWhole, ordCut := parseCmdScanDetail(string(ordOut))
	if !ordWhole || ordCut {
		t.Fatalf("20 candidates (< %d cap) must complete with whole=true, budgetCut=false; got whole=%v cut=%v\n%s", subCandPerSession, ordWhole, ordCut, ordOut)
	}
	ordSubs := parseBgSubScan(string(ordOut))
	if len(ordSubs[capSess]) != subsScanned {
		t.Fatalf("newest-first subagent scan got %d subs, want %d", len(ordSubs[capSess]), subsScanned)
	}
	seenSub := map[string]bool{}
	for _, s := range ordSubs[capSess] {
		seenSub[s.ID] = true
	}
	for i := 4; i < 20; i++ {
		id := fmt.Sprintf("subord%02d", i)
		if !seenSub[id] {
			t.Fatalf("newest-first scan missed newer subagent %s (got %+v)", id, ordSubs[capSess])
		}
	}

	// 4. Exceeding subCandPerSession with finished noise files: newest-first
	//    per-session truncation keeps the batch healthy (whole=true,
	//    budgetCut=false) so one noisy Claude session never blocks other
	//    sessions or Codex/agy commands in the same scan batch from refreshing.
	for i := 0; i < subCandPerSession+5; i++ {
		id := fmt.Sprintf("subdone%04d", i)
		if err := os.WriteFile(filepath.Join(capSubDir, "agent-"+id+".jsonl"), []byte(`{"version":"2.1.331"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(capSubDir, "agent-"+id+".meta.json"), []byte(`{"requestShape":"background","finished":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const peerSess = "99999999-1111-4222-8333-444444444466"
	peerSubDir := filepath.Join(home, ".claude", "projects", "-home-u-proj", peerSess, "subagents")
	if err := os.MkdirAll(peerSubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(peerSubDir), "..", peerSess+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerSubDir, "agent-peer01.jsonl"), []byte(`{"version":"2.1.331"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerSubDir, "agent-peer01.meta.json"), []byte(`{"requestShape":"background","description":"Peer task"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	capOut := runScan(cmdScanCommand("s:"+capSess, "s:"+peerSess), scanEnv)
	_, capWhole, capCut := parseCmdScanDetail(string(capOut))
	if !capWhole || capCut {
		t.Fatalf("exceeding subCandPerSession (%d) on one session must truncate per-session without global budget cut; got whole=%v cut=%v\n%s", subCandPerSession, capWhole, capCut, capOut)
	}
	peerSubs := parseBgSubScan(string(capOut))[peerSess]
	if len(peerSubs) != 1 || peerSubs[0].ID != "peer01" {
		t.Fatalf("noisy session exceeding subCandPerSession must not starve peer session subagents, got %+v\n%s", peerSubs, capOut)
	}

	// 5. Round 5 #4: BusyBox-style find without -printf support:
	//    - <= 16 candidates -> whole=true, budgetCut=false (all 16 returned)
	//    - > 16 candidates -> whole=false, budgetCut=true (keep old state)
	realFind, err := exec.LookPath("find")
	if err != nil {
		t.Skip("no find")
	}
	fakeBin := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeFind := filepath.Join(fakeBin, "find")
	fakeFindScript := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = -printf ] && exit 1; done\nexec " + sshx.QuoteShell(realFind) + " \"$@\"\n"
	if err := os.WriteFile(fakeFind, []byte(fakeFindScript), 0o755); err != nil {
		t.Fatal(err)
	}
	const busySess = "99999999-1111-4222-8333-444444444477"
	busyDir := filepath.Join(home, ".claude", "projects", "-home-u-proj", busySess, "subagents")
	if err := os.MkdirAll(busyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// (Subagents are read only beside the session's sole log.)
	if err := os.WriteFile(filepath.Join(filepath.Dir(busyDir), "..", busySess+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSub := func(idx int) {
		id := fmt.Sprintf("subbusy%02d", idx)
		if err := os.WriteFile(filepath.Join(busyDir, "agent-"+id+".jsonl"), []byte(`{"version":"2.1.331"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(busyDir, "agent-"+id+".meta.json"), []byte(`{"requestShape":"background","description":"Task"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < subsScanned; i++ {
		writeSub(i)
	}
	busyEnv := makeEnv(fakeBin)
	busy16Out := runScan(cmdScanCommand("s:"+busySess), busyEnv)
	_, b16Whole, b16Cut := parseCmdScanDetail(string(busy16Out))
	if !b16Whole || b16Cut {
		t.Fatalf("BusyBox fallback with 16 candidates must be whole=true, budgetCut=false; got whole=%v cut=%v\n%s", b16Whole, b16Cut, busy16Out)
	}
	if got := parseBgSubScan(string(busy16Out))[busySess]; len(got) != subsScanned {
		t.Fatalf("BusyBox fallback with 16 candidates got %d subs, want %d", len(got), subsScanned)
	}
	writeSub(subsScanned) // 17th candidate
	busy17Out := runScan(cmdScanCommand("s:"+busySess), busyEnv)
	_, b17Whole, b17Cut := parseCmdScanDetail(string(busy17Out))
	if b17Whole || !b17Cut {
		t.Fatalf("BusyBox fallback with 17 candidates (>16) must report whole=false, budgetCut=true; got whole=%v cut=%v\n%s", b17Whole, b17Cut, busy17Out)
	}
}

// Round 5 #3: scan_cmd_tree hitting either its 16-level depth cap or 64-node
// cap with unvisited processes remaining MUST emit "budget" (whole=false,
// budgetCut=true) so cmdProber retains previous CLI subagent state.
func TestCmdScanTreeLimitMarksBudgetCut(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	runCase := func(t *testing.T, sessID, taskID, body string, expectedLines int) {
		t.Helper()
		home := t.TempDir()
		binDir := filepath.Join(home, "bin")
		tasksDir := filepath.Join(home, "tmp", "claude-1000", "-home-u-proj", sessID, "tasks")
		for _, d := range []string{binDir, tasksDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		fakeClaude := filepath.Join(binDir, "claude")
		if err := os.Symlink(sh, fakeClaude); err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(tasksDir, taskID+".output")
		pidFile := filepath.Join(home, "pids.txt")
		proc := exec.Command(fakeClaude, "-c", `sh -c "$1" bgwrap "$2" > "$3" & wait`, "claude", body, pidFile, outFile)
		if err := proc.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if b, err := os.ReadFile(pidFile); err == nil {
				for _, f := range strings.Fields(string(b)) {
					if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			}
			_ = proc.Process.Kill()
			_ = proc.Wait()
		})
		// Wait until all spawned PIDs have recorded themselves.
		for i := 0; i < 60; i++ {
			if b, err := os.ReadFile(pidFile); err == nil && len(strings.Fields(string(b))) >= expectedLines {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		fakeProc := t.TempDir()
		stubBin := filepath.Join(home, "stubbin")
		writeStubPgrep(t, stubBin)
		scanEnv := isolatedCmdScanEnv(home, stubBin, proc.Process.Pid)
		var lastOut string
		var whole, budgetCut, treeBudgetCut bool
		for i := 0; i < 20; i++ {
			cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+sessID), fakeProc))
			cmd.Env = scanEnv
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			lastOut = string(out)
			got, w, bc, tc := parseCmdScanFull(lastOut)
			whole, budgetCut, treeBudgetCut = w, bc, tc
			if whole && !budgetCut && treeBudgetCut {
				for _, c := range got[sessID] {
					if c.TreeCut {
						return
					}
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("expected scan_cmd_tree limit to report whole=true, budgetCut=false, treeBudgetCut=true (TreeCut on bgCmd); got whole=%v budgetCut=%v treeBudgetCut=%v\n%s", whole, budgetCut, treeBudgetCut, lastOut)
	}

	t.Run("depth_gt_16", func(t *testing.T) {
		// Recursive helper script creates an 18-level process chain (depth > 16).
		chainPath := filepath.Join(t.TempDir(), "chain.sh")
		chainScript := "#!/bin/sh\necho $$ >> \"$2\"\nif [ \"$1\" -le 0 ]; then\n  sleep 30 & echo $! >> \"$2\"\n  wait\nelse\n  \"$0\" $(($1 - 1)) \"$2\" & wait\nfi\n"
		if err := os.WriteFile(chainPath, []byte(chainScript), 0o755); err != nil {
			t.Fatal(err)
		}
		body := `echo $$ >> "$1"; ` + sshx.QuoteShell(chainPath) + ` 17 "$1" & wait`
		runCase(t, "99999999-1111-4222-8333-444444444501", "bdepth01", body, 20)
	})

	t.Run("nodes_gt_64", func(t *testing.T) {
		// Spawn 66 sleep children under the background shell (total nodes = 67 > 64).
		body := `echo $$ >> "$1"; i=0; while [ "$i" -lt 66 ]; do sleep 30 & echo $! >> "$1"; i=$((i + 1)); done; wait`
		runCase(t, "99999999-1111-4222-8333-444444444502", "bnodes01", body, 67)
	})
}

// HTTP + SFTP integration test for GET /api/sessions/{id}/conversation/subagent:
//   - First-level scan-registered background CLIs (agy, claude, codex) return 200 OK.
//   - Unregistered UUIDs return 404 Not Found.
//   - Any request carrying cli_parent or cli_chain is rejected with 400 Bad Request
//     (nested CLI subagent traversal is intentionally unsupported).
func TestApiConversationSubagentBgCLI(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	me := admin.do("GET", "/api/me", nil)
	adminID := int64(me.json()["id"].(float64))
	sess, err := h.terms.Get(adminID, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	sess.SetPersistence("herdr")

	const (
		agySID      = "66666666-7777-4888-8999-aaaaaaaaaaa1"
		claudeSID   = "77777777-8888-4999-8aaa-bbbbbbbbbbb2"
		codexSID    = "01a1dd7f-4856-7042-8ad2-f46c56372e01"
		nestedSubID = "a987654321"
		unknownUUID = "88888888-9999-4aaa-8bbb-ccccccccccc3"
	)

	// 1. Write a real agy transcript_full.jsonl.
	agyLog := filepath.Join(home, ".gemini", "antigravity-cli", "brain", agySID, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(agyLog), 0o755); err != nil {
		t.Fatal(err)
	}
	agyContent := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","content":"<USER_REQUEST>\nRun WP1\n</USER_REQUEST>"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"WP1 complete."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(agyLog, []byte(agyContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Write a real claude -p log.
	claudeLog := filepath.Join(home, ".claude", "projects", "-home-u-proj", claudeSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(claudeLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeLog, []byte(`{"type":"assistant","uuid":"m1","message":{"content":[{"type":"text","text":"claude bg main reply"}]}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Write a real codex exec rollout log.
	codexLog := filepath.Join(home, ".codex", "sessions", "2026", "11", "27", "rollout-2026-11-27T09-00-00-"+codexSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(codexLog), 0o755); err != nil {
		t.Fatal(err)
	}
	codexContent := strings.Join([]string{
		`{"timestamp":"2026-11-27T09:00:00Z","type":"session_meta","payload":{"id":"` + codexSID + `"}}`,
		`{"timestamp":"2026-11-27T09:00:01Z","type":"response_item","payload":{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"codex bg main reply"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(codexLog, []byte(codexContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed cmdProber with verified host-scanned CLI logs.
	p := newCmdSubProber(nil)
	p.recordCLILogsLocked(map[string][]bgCmd{
		cmdSess: {
			{Task: "b1", clis: []bgCLI{{Agent: "agy", Session: agySID, Log: agyLog}}},
			{Task: "b2", clis: []bgCLI{{Agent: "claude", Session: claudeSID, Log: claudeLog}}},
			{Task: "b3", clis: []bgCLI{{Agent: "codex", Session: codexSID, Log: codexLog}}},
		},
	}, time.Now())
	h.srv.herdrSocks.setCmds(sessID, p)

	// 1. Verified first-level agy, claude, codex background CLI conversations succeed.
	resAgy := admin.do("GET", "/api/sessions/"+sessID+"/conversation/subagent?pane=w1:p1&agent="+agySID+"&cli=agy&gen=0&rev=0", nil)
	mustStatus(t, resAgy, http.StatusOK, "read agy bg cli")
	if !strings.Contains(string(resAgy.Body), "WP1 complete.") {
		t.Fatalf("expected parsed agy reply in body, got: %s", resAgy.Body)
	}

	resClaude := admin.do("GET", "/api/sessions/"+sessID+"/conversation/subagent?pane=w1:p1&agent="+claudeSID+"&cli=claude&gen=0&rev=0", nil)
	mustStatus(t, resClaude, http.StatusOK, "read claude bg cli")
	if !strings.Contains(string(resClaude.Body), "claude bg main reply") {
		t.Fatalf("expected parsed claude reply in body, got: %s", resClaude.Body)
	}

	resCodex := admin.do("GET", "/api/sessions/"+sessID+"/conversation/subagent?pane=w1:p1&agent="+codexSID+"&cli=codex&gen=0&rev=0", nil)
	mustStatus(t, resCodex, http.StatusOK, "read codex bg cli")
	if !strings.Contains(string(resCodex.Body), "codex bg main reply") {
		t.Fatalf("expected parsed codex reply in body, got: %s", resCodex.Body)
	}

	// 2. Unverified UUID is rejected with 404.
	res404 := admin.do("GET", "/api/sessions/"+sessID+"/conversation/subagent?pane=w1:p1&agent="+unknownUUID+"&cli=agy&gen=0&rev=0", nil)
	mustStatus(t, res404, http.StatusNotFound, "unverified agy sid")

	// 3. Any request with cli_parent or cli_chain (including empty or repeated
	//    with empty first value) MUST return 400 Bad Request.
	for _, tc := range []struct {
		name string
		q    string
	}{
		{"cli_parent with cli=claude", "pane=w1:p1&agent=" + nestedSubID + "&cli=claude&cli_parent=" + claudeSID + "&gen=0&rev=0"},
		{"cli_parent with cli=agy", "pane=w1:p1&agent=" + unknownUUID + "&cli=agy&cli_parent=" + agySID + "&gen=0&rev=0"},
		{"cli_chain with cli=codex", "pane=w1:p1&agent=" + unknownUUID + "&cli=codex&cli_chain=" + codexSID + "&gen=0&rev=0"},
		{"cli_parent without cli", "pane=w1:p1&agent=" + nestedSubID + "&cli_parent=" + claudeSID + "&gen=0&rev=0"},
		{"cli_chain without cli", "pane=w1:p1&agent=" + nestedSubID + "&cli_chain=hop1&gen=0&rev=0"},
		{"empty cli_parent with cli=agy", "pane=w1:p1&agent=" + agySID + "&cli=agy&cli_parent=&gen=0&rev=0"},
		{"empty cli_chain with cli=agy", "pane=w1:p1&agent=" + agySID + "&cli=agy&cli_chain=&gen=0&rev=0"},
		{"repeated cli_parent starting empty", "pane=w1:p1&agent=" + agySID + "&cli=agy&cli_parent=&cli_parent=" + agySID + "&gen=0&rev=0"},
		{"empty cli_parent without cli", "pane=w1:p1&agent=" + nestedSubID + "&cli_parent=&gen=0&rev=0"},
	} {
		res400 := admin.do("GET", "/api/sessions/"+sessID+"/conversation/subagent?"+tc.q, nil)
		mustStatus(t, res400, http.StatusBadRequest, tc.name)
	}
}

// TestScanDetachedReparentedAgySubagents builds real detached / reparented
// processes (setsid + double-fork reparented away from any Claude process, and
// stdout redirected away from tasks/*.output) and runs the real host scan script
// to verify inherited CLAUDE_CODE_SESSION_ID links them while independent or
// forged-env processes are ignored.
func TestScanDetachedReparentedAgySubagents(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux /proc required")
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("/proc/self/fd unavailable")
	}
	tmp := t.TempDir()
	const (
		parentSID = "a1111111-2222-4333-8444-555555555501"
		childA    = "b2222222-3333-4444-8555-666666666601"
		childB    = "b2222222-3333-4444-8555-666666666602"
		soloSID   = "c3333333-4444-4555-8666-777777777703"
		forgedSID = "d4444444-5555-4666-8777-888888888804"
	)

	// Fake `agy` binary: a tiny shell wrapper that holds open its target file on
	// fd 3 and sleeps until killed. (No hardcoded HOME/uid/username.)
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexec 3<\"$FAKE_OPEN\"\nprintf '%s\\n' \"$$\" >\"$FAKE_PIDFILE\"\nwhile sleep 30; do :; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	makeAgyFiles := func(sid string) (dbPath, logPath string) {
		base := filepath.Join(tmp, ".gemini", "antigravity-cli")
		convDir := filepath.Join(base, "conversations")
		logsDir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		for _, d := range []string{convDir, logsDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		dbPath = filepath.Join(convDir, sid+".db")
		logPath = filepath.Join(logsDir, "transcript_full.jsonl")
		if err := os.WriteFile(dbPath, []byte("sqlite"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dbPath, logPath
	}

	dbA, logA := makeAgyFiles(childA)
	_, logB := makeAgyFiles(childB) // Child B opens transcript_full.jsonl directly (no .db open)
	dbSolo, _ := makeAgyFiles(soloSID)
	dbForged, _ := makeAgyFiles(forgedSID)

	var pids []int
	t.Cleanup(func() {
		killAndWaitPIDs(pids, 2*time.Second)
	})

	spawnDetached := func(tag, openFile string, extraEnv []string, args ...string) int {
		pidFile := filepath.Join(tmp, tag+".pid")
		outFile := filepath.Join(tmp, tag+".out")
		// Double-fork + setsid via a short-lived shell that exits immediately,
		// so the fake `agy` is reparented to init/subreaper with redirected stdout.
		launcher := exec.Command("sh", "-c", `setsid "$@" >"$FAKE_OUT" 2>&1 </dev/null &`, "sh")
		launcher.Args = append(launcher.Args, fakeAgy)
		launcher.Args = append(launcher.Args, args...)
		launcher.Env = append([]string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + tmp,
			"FAKE_OPEN=" + openFile,
			"FAKE_PIDFILE=" + pidFile,
			"FAKE_OUT=" + outFile,
		}, extraEnv...)
		if err := launcher.Run(); err != nil {
			t.Fatalf("spawn %s: %v", tag, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			b, err := os.ReadFile(pidFile)
			if err == nil {
				if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && pid > 0 {
					pids = append(pids, pid)
					return pid
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s pidfile", tag)
		return 0
	}

	// 1. Detached setsid agy -p holding conversations/<id>.db, inheriting CLAUDE_CODE_SESSION_ID.
	spawnDetached("a", dbA, []string{
		"CLAUDE_CODE_SESSION_ID=" + parentSID,
		"HERDR_PANE_ID=w2:p1",
		"HERDR_SOCKET_PATH=/tmp/test-herdr.sock",
	}, "-p", "WP-p14l-a")

	// 2. Detached agy -p holding transcript_full.jsonl directly (no .db / no presence lock).
	spawnDetached("b", logB, []string{
		"CLAUDE_CODE_SESSION_ID=" + parentSID,
		"HERDR_PANE_ID=w2:p1",
		"HERDR_SOCKET_PATH=/tmp/test-herdr.sock",
	}, "-p", "WP-p14l-b")

	// 3. Independent agy -p without any parent session env: must NOT attach.
	spawnDetached("solo", dbSolo, nil, "-p", "independent")

	// 4. Forged newline env smuggling CLAUDE_CODE_SESSION_ID inside another var: must NOT attach.
	spawnDetached("forged", dbForged, []string{
		"OTHER=x\nCLAUDE_CODE_SESSION_ID=" + parentSID,
	}, "-p", "forged")

	// Wait briefly until both detached agy processes have fd 3 open in /proc.
	time.Sleep(80 * time.Millisecond)

	// Isolate /proc enumeration to only the detached test PIDs and stub pgrep
	// so parallel tests' fake claude/agy processes cannot pollute the scan.
	fakeProc := t.TempDir()
	for _, pid := range pids {
		if err := os.Symlink(fmt.Sprintf("/proc/%d", pid), filepath.Join(fakeProc, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	stubBin := filepath.Join(tmp, "stubbin")
	writeStubPgrep(t, stubBin)

	cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand(), fakeProc))
	cmd.Env = []string{"PATH=" + stubBin + ":" + os.Getenv("PATH"), "HOME=" + tmp}
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v", err)
	}
	parsed, whole := parseCmdScan(string(raw))
	if !whole {
		t.Fatalf("expected whole=true, output:\n%s", raw)
	}
	list := parsed[parentSID]
	_, cliAgents := splitBgCmds(list)
	gotSIDs := map[string]bgAgent{}
	for _, a := range cliAgents {
		gotSIDs[a.ID] = a
	}
	if _, ok := gotSIDs[childA]; !ok {
		t.Fatalf("detached setsid agy childA not linked to parent; got=%+v raw:\n%s", cliAgents, raw)
	}
	if gotSIDs[childA].log != logA {
		t.Errorf("childA log = %q, want %q", gotSIDs[childA].log, logA)
	}
	if _, ok := gotSIDs[childB]; !ok {
		t.Fatalf("detached transcript-fd agy childB not linked to parent; got=%+v", cliAgents)
	}
	if gotSIDs[childB].log != logB {
		t.Errorf("childB log = %q, want %q", gotSIDs[childB].log, logB)
	}
	if _, ok := gotSIDs[soloSID]; ok {
		t.Fatalf("independent agy without parent env was wrongly linked: %+v", cliAgents)
	}
	if _, ok := gotSIDs[forgedSID]; ok {
		t.Fatalf("forged newline env agy was wrongly linked: %+v", cliAgents)
	}

	// Verify detached env CLIs appear while the parent Claude Code pane is working
	// (quiet: true), not only after the parent becomes done/idle.
	p := newCmdSubProber(nil)
	p.at = time.Now()
	p.cmds = parsed
	p.consider("w2:p1", "claude", "working", parentSID)
	p.at = time.Now()
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: "w2:p1", Agent: "claude", Status: "working", Session: parentSID}},
		}},
	}
	p.decorate(&sum)
	if len(sum.Workspaces[0].Agents[0].BgAgentList) != 2 {
		t.Fatalf("expected 2 detached CLI subagents while parent is working, got %+v", sum.Workspaces[0].Agents[0].BgAgentList)
	}
}

func TestParseCmdScanEnvCLIAndLivePaneDedup(t *testing.T) {
	const (
		parentSID = "11111111-2222-4333-8444-555555555599"
		agySID1   = "22222222-3333-4444-8555-666666666691"
		agySID2   = "22222222-3333-4444-8555-666666666692"
		agySID3   = "22222222-3333-4444-8555-666666666693"
		sock      = "/run/herdr/test.sock"
		otherSock = "/run/herdr/other.sock"
	)
	agyLog1 := "/home/u/.gemini/antigravity-cli/brain/" + agySID1 + "/.system_generated/logs/transcript_full.jsonl"
	agyLog2 := "/home/u/.gemini/antigravity-cli/brain/" + agySID2 + "/.system_generated/logs/transcript_full.jsonl"
	agyLog3 := "/home/u/.gemini/antigravity-cli/brain/" + agySID3 + "/.system_generated/logs/transcript_full.jsonl"
	argv := func(parts ...string) string { return strings.Join(parts, "\x01") + "\x01" }

	out := strings.Join([]string{
		"clock\t1700000000\t100",
		// Detached CLI running in parent's own pane (headless bg) -> shown in BgAgentList.
		"envcli\t401\t5000\tclaude:" + parentSID + "\tagy\t/home/u/.local/bin/agy\t" + agySID1 + "\t" + agyLog1 + "\tw1:p1\t" + sock + "\t" + argv("agy", "-p", "p14l-a"),
		// CLI running in its OWN live herdr pane w1:p9 on the SAME socket -> NOT duplicated in BgAgentList, exposed via envPaneLinks.
		"envcli\t402\t5100\tclaude:" + parentSID + "\tagy\t/home/u/.local/bin/agy\t" + agySID2 + "\t" + agyLog2 + "\tw1:p9\t" + sock + "\t" + argv("agy", "-p", "p14l-b"),
		// CLI running in pane w1:p9 on a DIFFERENT herdr socket -> must NOT be hidden by live pane w1:p9 on sock!
		"envcli\t404\t5150\tclaude:" + parentSID + "\tagy\t/home/u/.local/bin/agy\t" + agySID3 + "\t" + agyLog3 + "\tw1:p9\t" + otherSock + "\t" + argv("agy", "-p", "p14l-c"),
		// Self-reference (child sid == parent sid) -> ignored.
		"envcli\t403\t5200\tclaude:" + parentSID + "\tclaude\t/home/u/.local/bin/claude\t" + parentSID + "\t/home/u/.claude/projects/-x/" + parentSID + ".jsonl\tw1:p1\t" + sock + "\t" + argv("claude"),
	}, "\n") + "\n"

	parsed, whole := parseCmdScan(out)
	if !whole {
		t.Fatal("expected whole=true")
	}
	p := newCmdSubProber(nil)
	p.setSocket(sock)
	p.cmds = parsed
	p.consider("w1:p1", "claude", "working", parentSID)
	p.at = time.Now()

	// Verify envPaneLinks surfaces w1:p9 -> parentSID for lineageTracker on sock.
	links := p.envPaneLinks(sock)
	foundLink := false
	for _, l := range links {
		if l.ChildPane == "w1:p9" && l.ParentSession == parentSID {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("expected envPaneLink for w1:p9 -> %s, got %+v", parentSID, links)
	}

	// Decorate when w1:p9 IS a live herdr pane on sock:
	// - agySID1 (in parent's own pane w1:p1) appears in BgAgentList
	// - agySID2 (in live pane w1:p9 on SAME sock) is deduplicated from BgAgentList
	// - agySID3 (in pane w1:p9 on OTHER sock) MUST remain visible in BgAgentList!
	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "claude", Status: "working", Session: parentSID},
				{PaneID: "w1:p9", Agent: "agy", Status: "working", Session: agySID2},
			},
		}},
	}
	p.decorate(&sum)
	parent := sum.Workspaces[0].Agents[0]
	if parent.BgCmds != 0 {
		t.Fatalf("live-pane envcli must not demote to BgCmds: %+v", parent)
	}
	gotIDs := map[string]bool{}
	for _, a := range parent.BgAgentList {
		gotIDs[a.ID] = true
	}
	if len(parent.BgAgentList) != 2 || !gotIDs[agySID1] || !gotIDs[agySID3] || gotIDs[agySID2] {
		t.Fatalf("expected agySID1 and cross-socket agySID3 (and not same-socket agySID2) in BgAgentList, got %+v", parent.BgAgentList)
	}
}

func TestHerdrBgCmdAgentHintAndMCPPruning(t *testing.T) {
	// 1. Display-only agent_hint detection: strictly detects agy invocations
	// without relaxing CLI session verification or catching grep/help/mcp.
	cases := []struct {
		cmd  string
		want string
	}{
		{"agy -p 'WP1' --model gemini-4-neon-high' < /dev/null", "agy"},
		{"env FOO=1 timeout 300 sh -c 'agy -p WP2'", "agy"},
		{"cd /repo && /home/u/.local/bin/agy -p 'check'", "agy"},
		{"grep -rn agy README.md", ""},
		{"cat agy.md", ""},
		{"agy --help", ""},
		{"agy models", ""},
		{"agy mcp list", ""},
		{"agy acp", ""},
		{"go test ./...", ""},
	}
	for _, tc := range cases {
		if got := detectBgCmdAgentHint(tc.cmd); got != tc.want {
			t.Errorf("detectBgCmdAgentHint(%q) = %q, want %q", tc.cmd, got, tc.want)
		}
	}

	// 2. Plain agy command without presence/log keeps AgentHint="agy" while
	// NEVER being promoted to cliAgents (preserving strict session safety).
	const sessID = "11111111-2222-4333-8444-555555555566"
	out := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t201\t4000\tagy:" + sessID + "\tagy -p 'headless worker'",
		"atask\t201\t/home/u/.gemini/antigravity-cli/brain/" + sessID + "/.system_generated/tasks/task-7.log",
		"cmd\t202\t4100\tagy:" + sessID + "\tgo test ./internal/web",
	}, "\n") + "\n"
	parsed, whole := parseCmdScan(out)
	if !whole {
		t.Fatal("expected whole=true")
	}
	plain, cliAgents := splitBgCmds(parsed[sessID])
	if len(cliAgents) != 0 {
		t.Fatalf("unverified agy cmd must not promote to cliAgents: %+v", cliAgents)
	}
	if len(plain) != 2 {
		t.Fatalf("expected 2 plain cmds, got %+v", plain)
	}
	if plain[0].AgentHint != "agy" || plain[0].Out != "/home/u/.gemini/antigravity-cli/brain/"+sessID+"/.system_generated/tasks/task-7.log" {
		t.Fatalf("plain[0] = %+v, want AgentHint=agy and Out=task-7.log", plain[0])
	}
	if plain[1].AgentHint != "" {
		t.Fatalf("plain[1] non-agy cmd should have empty AgentHint, got %+v", plain[1])
	}

	// 3. Real Linux /proc test: agy MCP stdio child (fd/0,1 -> pipe: without task
	// log handle) is pruned from BgCmdList, while real task-log child is kept,
	// AND an oversized first sibling tree (>64 PIDs) does NOT starve scanning of
	// a later sibling tree containing a verified agy CLI subagent!
	if runtime.GOOS != "linux" {
		return
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	stubBin := filepath.Join(home, "stubbin")
	taskDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessID, ".system_generated", "tasks")
	const childAgySID = "99999999-aaaa-4bbb-8ccc-dddddddddd01"
	childConvDir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	childLogsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", childAgySID, ".system_generated", "logs")
	for _, d := range []string{binDir, stubBin, taskDir, childConvDir, childLogsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	taskLog := filepath.Join(taskDir, "task-3.log")
	if err := os.WriteFile(taskLog, []byte("running\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	childDB := filepath.Join(childConvDir, childAgySID+".db")
	childTranscript := filepath.Join(childLogsDir, "transcript_full.jsonl")
	if err := os.WriteFile(childDB, []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childTranscript, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeAgyBin := filepath.Join(binDir, "agy")
	if err := os.Symlink(sh, fakeAgyBin); err != nil {
		t.Fatal(err)
	}
	// Spawn parent "agy" process with:
	//  (a) MCP stdio child: fd/0 and fd/1 are pipes (via `cat | sh | cat`), no task log -> MUST be pruned!
	//  (b) Real bg task #1: holds task-3.log AND spawns 66 sleeps (>64 PIDs).
	//  (c) Real bg task #2: holds task-4.log AND runs a fake agy child holding childDB.
	taskLog4 := filepath.Join(taskDir, "task-4.log")
	if err := os.WriteFile(taskLog4, []byte("running\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	childAgyWrapper := filepath.Join(home, "run-child-agy")
	if err := os.MkdirAll(filepath.Join(home, "subbin"), 0o755); err != nil {
		t.Fatal(err)
	}
	subAgy := filepath.Join(home, "subbin", "agy")
	if err := os.WriteFile(subAgy, []byte("#!/bin/sh\nexec 3<\""+childDB+"\"\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = childAgyWrapper
	pidsFile := filepath.Join(home, "pids.txt")
	parentScript := `
export ANTIGRAVITY_AGENT=1
export ANTIGRAVITY_CONVERSATION_ID=` + sessID + `
# (a) MCP stdio child with pipe on fd/0 and fd/1 (no task log)
(sleep 30 | sh -c 'echo $$ >> "$1"; sleep 30' mcp-server-playwright "$2" | sleep 30) &
# (b) Large task #1 holding task-3.log with 66 sleep children (>64 PIDs)
sh -c 'echo $$ >> "$1"; i=0; while [ "$i" -lt 66 ]; do sleep 30 & echo $! >> "$1"; i=$((i + 1)); done; wait' bg1 "$2" >"$3" 2>&1 </dev/null &
# (c) Task #2 holding task-4.log launching subAgy
sh -c 'echo $$ >> "$1"; "$2" -p "sibling-work" & echo $! >> "$1"; wait' bg2 "$2" "$5" >"$4" 2>&1 </dev/null &
wait
`
	proc := exec.Command(fakeAgyBin, "-c", parentScript, "agy", pidsFile, pidsFile, taskLog, taskLog4, subAgy)
	proc.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidsFile); err == nil {
			for _, f := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		_ = proc.Process.Kill()
		_ = proc.Wait()
	})
	for i := 0; i < 60; i++ {
		if b, err := os.ReadFile(pidsFile); err == nil && len(strings.Fields(string(b))) >= 69 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	writeStubPgrep(t, stubBin)
	fakeProc := t.TempDir()
	cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+sessID), fakeProc))
	cmd.Env = isolatedCmdScanEnv(home, stubBin, proc.Process.Pid)
	rawOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v", err)
	}
	scanStr := string(rawOut)
	gotMap, wholeScan, cutScan, treeCutScan := parseCmdScanFull(scanStr)
	if !wholeScan || cutScan || !treeCutScan {
		t.Fatalf("expected oversized tree to report whole=true budgetCut=false treeBudgetCut=true (never global errScanBudget); whole=%v budgetCut=%v treeBudgetCut=%v\n%s", wholeScan, cutScan, treeCutScan, scanStr)
	}
	foundTreeCutCmd := false
	for _, c := range gotMap[sessID] {
		if strings.Contains(c.Title, "mcp-server-playwright") {
			t.Fatalf("MCP stdio pipe process leaked into BgCmdList: %+v", c)
		}
		if c.TreeCut {
			foundTreeCutCmd = true
		}
	}
	if !foundTreeCutCmd {
		t.Fatalf("expected oversized tree bgCmd to be marked TreeCut=true; got=%+v\nraw:\n%s", gotMap[sessID], scanStr)
	}
	// Production call chain (herdr.go / convo_tmux_cmds.go): parseCmdScanOutput
	// must NOT return errScanBudget on per-tree 64-PID truncation, cmdProber must
	// keep sibling bgCmds & sub-agy CLI intact, and agyRunGoneWithBudget must
	// conservatively skip reaping while treeBudgetCut is true.
	prodCmds, prodSubs, prodIDs, prodWhole, prodErr := parseCmdScanOutput(scanStr)
	if prodErr != nil || !prodWhole {
		t.Fatalf("parseCmdScanOutput failed on localized tree_budget: whole=%v err=%v", prodWhole, prodErr)
	}
	p := newCmdSubProber(nil)
	p.consider("w1:p1", "agy", "idle", sessID)
	p.readAt(sessID, true, "cmd:task-3 cmd:task-4 cmd:task-99")
	p.applyScanResult(time.Now().Add(time.Second), prodCmds, prodSubs, prodIDs, prodWhole, prodErr, false, true)
	plainKept, cliKept := splitBgCmds(p.of("w1:p1", sessID))
	if len(plainKept) == 0 {
		t.Fatalf("production cmdProber dropped sibling plain bgCmds on tree_budget: plain=%+v", plainKept)
	}
	foundSiblingAgy := false
	for _, a := range cliKept {
		if a.Agent == "agy" && a.ID == childAgySID {
			foundSiblingAgy = true
		}
	}
	if !foundSiblingAgy {
		t.Fatalf("per-tree PID budget failed in production cmdProber chain: sibling sub-agy (%s) missing; cliKept=%+v\nraw:\n%s", childAgySID, cliKept, scanStr)
	}
	liveSeen, okSeen, treeCutSeen := p.readSeenDetail(sessID)
	if !okSeen || !treeCutSeen {
		t.Fatalf("readSeenDetail = (len=%d, ok=%v, treeCut=%v), want ok=true treeCut=true", len(liveSeen), okSeen, treeCutSeen)
	}
	allTasks := []convo.Running{
		{ID: sessID + "/task-3", Kind: "cmd", Cmd: "bg1", Out: taskLog},
		{ID: sessID + "/task-4", Kind: "cmd", Cmd: "bg2", Out: taskLog4},
		{ID: sessID + "/task-99", Kind: "cmd", Cmd: "hidden-task", Out: filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessID, ".system_generated", "tasks", "task-99.log")},
	}
	if agyRunGoneWithBudget(allTasks[2], liveSeen, len(allTasks), allTasks, treeCutSeen) {
		t.Fatalf("agyRunGoneWithBudget must skip reaping when treeBudgetCut is true")
	}
}

// TestHerdrBgAgyReadonlyTaskLogAndPTYMCP covers:
//   - P1-2: a process opening another task's .system_generated/tasks/task-1.log
//     strictly read-only on fd/3 (e.g. `tail -f task-1.log`) must NOT be bound
//     as atask for task-1, so agyRunGone reaps dead task-1 and keeps live task-2.
//   - P2-1: a background command with a real PTY (/dev/pts/*) whose cmdline
//     contains `mcp-server` (e.g. `go test ./internal/mcp-server/...`) must NOT
//     be pruned by MCP keyword filtering, whereas a non-PTY mcp-server IS pruned.
func TestHerdrBgAgyReadonlyTaskLogAndPTYMCP(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc required")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for PTY allocation")
	}
	home := t.TempDir()
	stubBin := filepath.Join(home, "bin")
	if err := os.MkdirAll(stubBin, 0o755); err != nil {
		t.Fatal(err)
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	fakeAgyBin := filepath.Join(stubBin, "agy")
	if err := os.Symlink(shPath, fakeAgyBin); err != nil {
		t.Fatal(err)
	}
	sessID := "44444444-5555-4666-8777-888888888802"
	tasksDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessID, ".system_generated", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	task1Log := filepath.Join(tasksDir, "task-1.log")
	task3Log := filepath.Join(tasksDir, "task-3.log")
	if err := os.WriteFile(task1Log, []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(task3Log, []byte("running\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "pids.txt")
	// Spawn three direct children of fake `agy`:
	// 1) task-2: PTY child holding task-1.log READ-ONLY on fd/3 (like `tail -f task-1.log`)
	// 2) pty-mcp: PTY child whose argv contains `./internal/mcp-server/...` (MUST BE KEPT)
	// 3) nonpty-mcp: non-PTY (/dev/null) child whose argv contains `mcp-server` (MUST BE PRUNED)
	// 4) writer: non-PTY child holding task-3.log on fd/1 (stdout redirection -> MUST BIND atask)
	pyHelper := filepath.Join(home, "spawn_children.py")
	pyCode := `import os, pty, subprocess, sys, time
pids_file, task1_log, task3_log = sys.argv[1], sys.argv[2], sys.argv[3]
procs = []
masters = []

# 1. PTY child holding task-1.log O_RDONLY on fd 3
m1, s1 = pty.openpty()
masters.append(m1)
ro_fd = os.open(task1_log, os.O_RDONLY)
p1 = subprocess.Popen(
    ['sh', '-c', 'sleep 30 # tail -f ' + task1_log, 'tail-task-1'],
    stdin=s1, stdout=s1, stderr=s1, pass_fds=(ro_fd,), close_fds=True
)
os.close(s1)
os.close(ro_fd)
procs.append(p1)

# 2. PTY child with mcp-server in command line (must NOT be pruned)
m2, s2 = pty.openpty()
masters.append(m2)
p2 = subprocess.Popen(
    ['sh', '-c', 'sleep 30 # go test ./internal/mcp-server/...', 'pty-mcp-test'],
    stdin=s2, stdout=s2, stderr=s2, close_fds=True
)
os.close(s2)
procs.append(p2)

# 3. Non-PTY (/dev/null) child with mcp-server in command line (must be pruned)
devnull = os.open(os.devnull, os.O_RDWR)
p3 = subprocess.Popen(
    ['sh', '-c', 'sleep 30 # mcp-server-sidecar', 'nonpty-mcp'],
    stdin=devnull, stdout=devnull, stderr=devnull, close_fds=True
)
os.close(devnull)
procs.append(p3)

# 4. Writer child with fd/1 redirected to task-3.log (must bind atask)
wr_fd = os.open(task3_log, os.O_WRONLY | os.O_APPEND)
devnull2 = os.open(os.devnull, os.O_RDONLY)
p4 = subprocess.Popen(
    ['sh', '-c', 'sleep 30 # writer-task-3', 'writer-task-3'],
    stdin=devnull2, stdout=wr_fd, stderr=wr_fd, close_fds=True
)
os.close(wr_fd)
os.close(devnull2)
procs.append(p4)

with open(pids_file, 'w') as f:
    for p in procs:
        f.write(f'{p.pid}\n')
time.sleep(30)
`
	if err := os.WriteFile(pyHelper, []byte(pyCode), 0o755); err != nil {
		t.Fatal(err)
	}
	// Exec python3 directly as the fake `agy` binary so children are direct children of `agy`.
	pyPath, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	fakeAgyPy := filepath.Join(stubBin, "agy-py")
	_ = os.Remove(fakeAgyBin)
	if err := os.Symlink(pyPath, fakeAgyBin); err != nil {
		t.Fatal(err)
	}
	_ = fakeAgyPy
	proc := exec.Command(fakeAgyBin, pyHelper, pidsFile, task1Log, task3Log)
	proc.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"ANTIGRAVITY_AGENT=1",
		"ANTIGRAVITY_CONVERSATION_ID=" + sessID,
	}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidsFile); err == nil {
			for _, f := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		_ = proc.Process.Kill()
		_ = proc.Wait()
	})
	for i := 0; i < 60; i++ {
		if b, err := os.ReadFile(pidsFile); err == nil && len(strings.Fields(string(b))) >= 4 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	writeStubPgrep(t, stubBin)
	fakeProc := t.TempDir()
	cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+sessID), fakeProc))
	cmd.Env = isolatedCmdScanEnv(home, stubBin, proc.Process.Pid)
	rawOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v", err)
	}
	scanStr := string(rawOut)
	gotMap, whole, budgetCut, treeCut := parseCmdScanFull(scanStr)
	if !whole || budgetCut || treeCut {
		t.Fatalf("unexpected scan flags: whole=%v budgetCut=%v treeCut=%v\n%s", whole, budgetCut, treeCut, scanStr)
	}
	cmds := gotMap[sessID]
	var sawTailTask1, sawPtyMCP, sawNonPtyMCP, sawWriterTask3 bool
	for _, c := range cmds {
		if c.Out == task1Log {
			t.Fatalf("P1-2 failed: read-only fd/3 to task-1.log was misbound as atask Out: %+v\nraw:\n%s", c, scanStr)
		}
		if strings.Contains(c.matchCmd, "tail-task-1") || strings.Contains(c.Title, "sleep 30") && strings.Contains(c.matchCmd, task1Log) {
			sawTailTask1 = true
		}
		if strings.Contains(c.matchCmd, "./internal/mcp-server/...") {
			sawPtyMCP = true
		}
		if strings.Contains(c.matchCmd, "mcp-server-sidecar") {
			sawNonPtyMCP = true
		}
		if c.Out == task3Log {
			sawWriterTask3 = true
		}
	}
	if !sawTailTask1 {
		t.Fatalf("expected PTY tail-task-1 command to still be discovered (without misbinding task-1.log); got=%+v\nraw:\n%s", cmds, scanStr)
	}
	if !sawPtyMCP {
		t.Fatalf("P2-1 failed: PTY command with ./internal/mcp-server/... was wrongly pruned; got=%+v\nraw:\n%s", cmds, scanStr)
	}
	if sawNonPtyMCP {
		t.Fatalf("non-PTY mcp-server sidecar leaked into BgCmdList; got=%+v\nraw:\n%s", cmds, scanStr)
	}
	if !sawWriterTask3 {
		t.Fatalf("expected fd/1 writer to task-3.log to still bind atask Out; got=%+v\nraw:\n%s", cmds, scanStr)
	}

	// Verify agyRunGone reaps dead task-1 and keeps live task-2 (running tail-task-1).
	all := []convo.Running{
		{ID: sessID + "/task-1", Kind: "cmd", Cmd: "echo dead-task-1", Out: task1Log},
		{ID: sessID + "/task-2", Kind: "cmd", Cmd: "sleep 30 # tail -f " + task1Log + " tail-task-1", Out: filepath.Join(tasksDir, "task-2.log")},
	}
	var tailLive []bgCmd
	for _, c := range cmds {
		if strings.Contains(c.matchCmd, "tail-task-1") {
			tailLive = append(tailLive, c)
		}
	}
	if len(tailLive) != 1 {
		t.Fatalf("expected 1 tailLive cmd, got %+v", tailLive)
	}
	if !agyRunGone(all[0], tailLive, len(all), all) {
		t.Fatalf("P1-2 failed: dead task-1 should be reaped when live process only holds task-1.log read-only")
	}
	if agyRunGone(all[1], tailLive, len(all), all) {
		t.Fatalf("P1-2 failed: live task-2 running tail -f task-1.log must NOT be reaped")
	}
}
