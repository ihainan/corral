package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestPaneClaudeSessionFollowsBranchClearAndResetsOnProcessChange(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111111"
		sidB = "bbbbbbbb-2222-4222-8222-222222222222"
		sidC = "cccccccc-3333-4333-8333-333333333333"
		sidD = "dddddddd-4444-4444-8444-444444444444"
	)
	sock := "/tmp/herdr-sidfollow/default.sock"
	sess := &term.Session{ID: "s-sidfollow", OwnerID: 1, HostID: 10, HostName: "workbox", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)

	t0 := time.Now().Add(-30 * time.Second)
	t1 := t0.Add(5 * time.Second)
	t2 := t1.Add(5 * time.Second)
	t3 := t2.Add(5 * time.Second)

	logA := "/home/alice/.claude/projects/-work/" + sidA + ".jsonl"
	logB := "/home/alice/.claude/projects/-work/" + sidB + ".jsonl"
	logC := "/home/alice/.claude/projects/-work/" + sidC + ".jsonl"
	logD := "/home/alice/.claude/projects/-work/" + sidD + ".jsonl"

	// 1. Start at A, /branch -> B, /clear -> C on the SAME process (pid=100, start=200).
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidA, logA, "term-1", t0)
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidB, logB, "term-1", t1)
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidC, logC, "term-1", t2)

	// Moment 1: herdr still lags at A.
	hpLag := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "claude",
		TerminalID:   "term-1",
		AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA},
	}
	infoLag := srv.paneClaudeSession(sess, hpLag)
	if !infoLag.HasLocated || infoLag.Current != sidC || infoLag.Log != logC {
		t.Fatalf("herdr lagging: got %+v, want Current=%s Log=%s", infoLag, sidC, logC)
	}
	for _, want := range []string{sidA, sidB, sidC} {
		if !infoLag.has(want) {
			t.Fatalf("herdr lagging: aliases %v missing %s", infoLag.Aliases, want)
		}
	}
	if !srv.paneSameClaudeProcess(sess, "w1:p1", sidA, sidC) {
		t.Fatal("expected sidA and sidC on same pid+start to be same process")
	}

	// Moment 2: herdr caught up to C.
	hpCaughtUp := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "claude",
		TerminalID:   "term-1",
		AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidC},
	}
	infoCaught := srv.paneClaudeSession(sess, hpCaughtUp)
	if infoCaught.Current != sidC || !infoCaught.has(sidA) || !infoCaught.has(sidB) {
		t.Fatalf("herdr caught up: got %+v, want Current=%s with aliases A,B,C", infoCaught, sidC)
	}

	// Task dir SID A stays preserved even after >maxPaneSIDHistory /clear calls.
	srv.herdrSocks.noteProcAliasByProc(sess.ID, 100, 200, sidA, true)
	for i := 0; i < maxPaneSIDHistory+8; i++ {
		nextSID := fmt.Sprintf("10000000-0000-4000-8000-%012d", i+1)
		srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", nextSID, "/home/alice/.claude/projects/-work/"+nextSID+".jsonl", "term-1", t2.Add(time.Duration(i+1)*time.Millisecond))
	}
	locAfterCap, ok := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1")
	if !ok {
		t.Fatal("expected located record after cap loop")
	}
	if len(locAfterCap.history) > maxPaneSIDHistory {
		t.Fatalf("history grew to %d, want <= %d", len(locAfterCap.history), maxPaneSIDHistory)
	}
	infoCap := srv.paneClaudeSession(sess, hpLag)
	if !infoCap.has(sidA) {
		t.Fatalf("startup taskSID %s was evicted after cap: %+v", sidA, infoCap)
	}

	// 2. Process really changes (pid 100 -> 200, start 200 -> 500): history MUST be cleared!
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 200, 500, "claude", sidD, logD, "term-1", t3)
	infoNewProc := srv.paneClaudeSession(sess, hpLag)
	if infoNewProc.Current != sidD || infoNewProc.has(sidA) || infoNewProc.has(sidB) || infoNewProc.has(sidC) {
		t.Fatalf("after process change: got %+v, want Current=%s with old aliases cleared", infoNewProc, sidD)
	}
	if srv.paneSameClaudeProcess(sess, "w1:p1", sidA, sidD) {
		t.Fatal("old process sidA and new process sidD must not be treated as same process")
	}

	// 3. Terminal mismatch (term-1 -> term-2) sets TermMismatch and refuses stale located info.
	hpNewTerm := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "claude",
		TerminalID:   "term-2",
		AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidD},
	}
	infoNewTerm := srv.paneClaudeSession(sess, hpNewTerm)
	if !infoNewTerm.TermMismatch || infoNewTerm.HasLocated {
		t.Fatalf("terminal change: got %+v, want TermMismatch=true HasLocated=false", infoNewTerm)
	}
}

// TestCmdScanAndProberAfterBranchAndClear exercises the real cmdScanCommand
// shell script against a fake Claude process whose sessions/<pid>.json is C,
// background task output files live under startup SID A (with one task logged
// in C and one in A), a Monitor child carries CLAUDE_CODE_SESSION_ID=B, and
// native background subagents exist in both A/subagents and C/subagents.
func TestCmdScanAndProberAfterBranchAndClear(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	const (
		sidA     = "aaaaaaaa-1111-4111-8111-111111111101"
		sidB     = "bbbbbbbb-2222-4222-8222-222222222202"
		sidC     = "cccccccc-3333-4333-8333-333333333303"
		otherSID = "eeeeeeee-5555-4555-8555-555555555505"
	)

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".claude")
	proj := filepath.Join(cfgDir, "projects", "-work")
	sessDir := filepath.Join(cfgDir, "sessions")
	tasksA := filepath.Join(home, "tmp", "claude-1000", "-work", sidA, "tasks")
	tasksOther := filepath.Join(home, "tmp", "claude-1000", "-work", otherSID, "tasks")
	subDirA := filepath.Join(proj, sidA, "subagents")
	subDirC := filepath.Join(proj, sidC, "subagents")
	binDir := filepath.Join(home, "bin")
	stubDir := filepath.Join(home, "stub")
	for _, d := range []string{proj, sessDir, tasksA, tasksOther, subDirA, subDirC, binDir, stubDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Logs: A has old task btA1; C has new task btC2 (whose .output file still lives in A/tasks!).
	logA := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_A1","name":"Bash","input":{"command":"sleep 60","description":"Old task before branch","run_in_background":true}}]}}`,
		`{"type":"user","message":{"content":[{"tool_use_id":"toolu_A1","type":"tool_result","content":"running"}]},"toolUseResult":{"backgroundTaskId":"btA1"}}`,
	}, "\n") + "\n"
	logC := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_C2","name":"Bash","input":{"command":"sleep 60","description":"New task after clear","run_in_background":true}}]}}`,
		`{"type":"user","message":{"content":[{"tool_use_id":"toolu_C2","type":"tool_result","content":"running"}]},"toolUseResult":{"backgroundTaskId":"btC2"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(proj, sidA+".jsonl"), []byte(logA), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, sidC+".jsonl"), []byte(logC), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, otherSID+".jsonl"), []byte(`{"type":"user","message":{"content":"other"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Subagents: one active in A/subagents (started before /branch), one active in C/subagents (started after /clear).
	writeSub := func(dir, id, desc string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "agent-"+id+".jsonl"), []byte(`{"version":"2.1.346","type":"assistant"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := fmt.Sprintf(`{"requestShape":"background","description":%q,"finished":false}`+"\n", desc)
		if err := os.WriteFile(filepath.Join(dir, "agent-"+id+".meta.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSub(subDirA, "suba1111", "Pre-branch subagent")
	writeSub(subDirC, "subc2222", "Post-clear subagent")

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	claudeBin := filepath.Join(binDir, "claude")
	if err := os.Symlink(sh, claudeBin); err != nil {
		t.Fatal(err)
	}

	outA1 := filepath.Join(tasksA, "btA1.output")
	outC2 := filepath.Join(tasksA, "btC2.output")
	outOther := filepath.Join(tasksOther, "btOther.output")

	// Primary Claude process spawns:
	//  - btA1 writing to A/tasks/btA1.output
	//  - btC2 writing to A/tasks/btC2.output
	//  - a Monitor child whose cmdline matches Claude Code's eval wrapper and CLAUDE_CODE_SESSION_ID=B
	primaryScript := `sleep 60 > "$1" & sleep 60 > "$2" & CLAUDE_CODE_SESSION_ID="$3" sh -c "true && eval 'sleep 60' < /dev/null && pwd -P >| /dev/null" & wait`
	primaryProc := exec.Command(claudeBin, "-c", primaryScript, "claude", outA1, outC2, sidB)
	primaryProc.Env = append(os.Environ(),
		"HOME="+home,
		"CLAUDE_CONFIG_DIR="+cfgDir,
		"HERDR_PANE_ID=w1:p1",
		"HERDR_SOCKET_PATH=/tmp/herdr-test.sock",
	)
	if err := primaryProc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = primaryProc.Process.Kill(); _ = primaryProc.Wait() }()

	// Second unrelated Claude process on the same host (must NOT leak onto w1:p1).
	otherProc := exec.Command(claudeBin, "-c", `sleep 60 > "$1" & wait`, "claude", outOther)
	otherProc.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR="+cfgDir)
	if err := otherProc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = otherProc.Process.Kill(); _ = otherProc.Wait() }()

	readStartTicks := func(pid int) int64 {
		t.Helper()
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		idx := strings.LastIndex(s, ") ")
		if idx < 0 {
			t.Fatalf("unexpected stat: %q", s)
		}
		fields := strings.Fields(s[idx+2:])
		v, err := strconv.ParseInt(fields[19], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	pPID := int64(primaryProc.Process.Pid)
	pStart := readStartTicks(primaryProc.Process.Pid)
	oPID := int64(otherProc.Process.Pid)
	oStart := readStartTicks(otherProc.Process.Pid)

	// Write sessions/<pid>.json pointing primary process at C (after /branch -> B and /clear -> C).
	writeSessFile := func(pid, start int64, sid string) {
		t.Helper()
		body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%d,"cwd":"/work"}`, pid, sid, start)
		if err := os.WriteFile(filepath.Join(sessDir, fmt.Sprintf("%d.json", pid)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSessFile(pPID, pStart, sidC)
	writeSessFile(oPID, oStart, otherSID)

	writeStubPgrep(t, stubDir)
	fakeProc := filepath.Join(home, "proc")
	if err := os.MkdirAll(fakeProc, 0o755); err != nil {
		t.Fatal(err)
	}

	var (
		scanOut string
		cmds    map[string][]bgCmd
		subs    map[string][]bgAgent
		bgIDs   map[string]map[string]bool
		whole   bool
		ready   bool
	)
	watchedArg := "w:" + sidC + "," + sidA + "," + sidB
	for i := 0; i < 40; i++ {
		cmd := exec.Command(sh, "-c", isolateCmdScanProc(t, cmdScanCommand(watchedArg), fakeProc))
		cmd.Env = append(os.Environ(),
			"HOME="+home,
			"CLAUDE_CONFIG_DIR="+cfgDir,
			"PATH="+stubDir+":"+os.Getenv("PATH"),
			fmt.Sprintf("CORRAL_TEST_CLAUDE_PIDS=%d %d", pPID, oPID),
		)
		outBytes, err := cmd.Output()
		if err != nil {
			t.Fatalf("cmdScanCommand failed: %v", err)
		}
		scanOut = string(outBytes)
		cmds, whole, _ = parseCmdScanDetail(scanOut)
		subs = parseBgSubScan(scanOut)
		bgIDs = parseBgIDs(scanOut)
		if whole && len(cmds[sidA]) >= 2 && len(cmds[sidB]) >= 1 && bgIDs[sidC]["btA1"] && bgIDs[sidC]["btC2"] {
			ready = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("expected btA1, btC2 (under A), monitor (under B), and bgIDs under C; got cmds=%+v bgIDs=%+v subs=%+v\nraw:\n%s", cmds, bgIDs, subs, scanOut)
	}

	// Verify descriptions resolved from BOTH A.jsonl (btA1) and C.jsonl (btC2).
	descByTask := map[string]string{}
	for _, c := range cmds[sidA] {
		descByTask[c.Task] = c.Desc
	}
	if descByTask["btA1"] != "Old task before branch" || descByTask["btC2"] != "New task after clear" {
		t.Fatalf("unexpected task descriptions: %+v", descByTask)
	}

	// Verify cmdProber decorates w1:p1 completely under BOTH moments:
	//  - herdr lagging at A
	//  - herdr caught up to C
	// and under BOTH working and done states.
	for _, tc := range []struct {
		name         string
		status       string
		summarySID   string
		expectedSubs int
	}{
		{"working_herdr_lags_A", herdr.StatusWorking, sidA, 2},
		{"working_herdr_caught_C", herdr.StatusWorking, sidC, 2},
		{"done_herdr_lags_A", herdr.StatusDone, sidA, 2},
		{"done_herdr_caught_C", herdr.StatusDone, sidC, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := newCmdSubProber(nil)
			cp.considerProc("w1:p1", "claude", tc.status, sidC, []string{sidC, sidA, sidB}, pPID, pStart)
			cp.applyScanResult(time.Now().Add(time.Second), cmds, subs, bgIDs, true, nil, false, true)

			sum := herdrSummary{
				Workspaces: []herdrWorkspace{{
					ID: "w1",
					Agents: []herdrAgent{{
						PaneID:  "w1:p1",
						Agent:   "claude",
						Status:  tc.status,
						Session: tc.summarySID,
						Bg:      bgRunning,
						BgN:     2,
					}},
				}},
			}
			cp.decorate(&sum)
			got := sum.Workspaces[0].Agents[0]
			if got.BgCmds != 3 {
				t.Fatalf("BgCmds = %d (list=%+v), want 3 (btA1, btC2, monitor)", got.BgCmds, got.BgCmdList)
			}
			hasA1, hasC2, hasMon, hasOther := false, false, false, false
			for _, c := range got.BgCmdList {
				switch {
				case c.Task == "btA1":
					hasA1 = true
				case c.Task == "btC2":
					hasC2 = true
				case strings.HasPrefix(c.Task, "monitor-"):
					hasMon = true
				case c.Task == "btOther":
					hasOther = true
				}
			}
			if !hasA1 || !hasC2 || !hasMon || hasOther {
				t.Fatalf("unexpected BgCmdList: %+v", got.BgCmdList)
			}
			if len(got.BgAgentList) != tc.expectedSubs {
				t.Fatalf("BgAgentList = %+v, want %d subagents (suba1111 + subc2222)", got.BgAgentList, tc.expectedSubs)
			}
			subIDs := map[string]bool{}
			for _, a := range got.BgAgentList {
				subIDs[a.ID] = true
			}
			if !subIDs["suba1111"] || !subIDs["subc2222"] {
				t.Fatalf("missing subagents from A or C: %+v", got.BgAgentList)
			}
		})
	}
}

// TestHerdrReplyChecksCurrentLogWhenHerdrLagsAndFailsClosedOnProcChange verifies
// Requirement 1:
//   - When same process moved A -> B -> C and herdr still lags at A, apiHerdrReply
//     verifies against C.jsonl (refusing 409 prompt_content_mismatch on spoofed
//     screen, and allowing when C.jsonl matches).
//   - When the process genuinely changed (pid/start changed or terminal changed),
//     apiHerdrReply refuses fail-closed (409 cannot_verify with EN + ZH message)
//     and sends 0 keys.
func TestHerdrReplyChecksCurrentLogWhenHerdrLagsAndFailsClosedOnProcChange(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111111"
		sidB = "bbbbbbbb-2222-4222-8222-222222222222"
		sidC = "cccccccc-3333-4333-8333-333333333333"
		sidD = "dddddddd-4444-4444-8444-444444444444"
	)
	logA := "/home/alice/.claude/projects/-work/" + sidA + ".jsonl"
	logB := "/home/alice/.claude/projects/-work/" + sidB + ".jsonl"
	logC := "/home/alice/.claude/projects/-work/" + sidC + ".jsonl"
	logD := "/home/alice/.claude/projects/-work/" + sidD + ".jsonl"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sidA},
	}}
	hd.panes = hd.agents
	hd.setScreen(makeClaudeBashPromptScreen("echo safe-cmd"))
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude" && agentSession(hp) == sidA
	})

	// Record A -> B -> C on the same process (pid=100, start=200).
	t0 := time.Now().Add(-10 * time.Second)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidA, logA, "term-1", t0)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidB, logB, "term-1", t0.Add(time.Second))
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidC, logC, "term-1", t0.Add(2*time.Second))

	var readPath string
	curLogBytes := []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_evil","name":"Bash","input":{"command":"rm -rf /work/important"}}]}}` + "\n")
	notifyTimingMu.Lock()
	prevHook := alertInstanceLogHook
	alertInstanceLogHook = func(_ *term.Session, lp string) ([]byte, bool) {
		readPath = lp
		return curLogBytes, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		alertInstanceLogHook = prevHook
		notifyTimingMu.Unlock()
	})

	// 1. Herdr still reports A, located is C: GET screen resolves toolu_evil from
	//    C.jsonl (not stale A.jsonl). Posting without instance_id fails closed
	//    with 409 approval_terminal_only, and posting with a mismatched instance_id
	//    fails closed with 409 instance_changed (0 keys sent).
	scr1 := admin.do("GET", base+"screen", nil).json()
	dig, _ := scr1["digest"].(string)
	if scr1["instance_id"] != "toolu_evil" {
		t.Fatalf("screen instance_id = %v, want toolu_evil (resolved from C.jsonl)", scr1["instance_id"])
	}
	if readPath != logC {
		t.Fatalf("checked log %q, want current log %q", readPath, logC)
	}
	rNoID := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"enter"}})
	mustStatus(t, rNoID, http.StatusConflict, "missing instance_id must fail closed")
	if rNoID.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("got code=%q body=%s, want %s", rNoID.code(), rNoID.Body, errCodeApprovalTerminalOnly)
	}
	rWrongID := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_stale_other", "keys": []string{"enter"}, "choice": "Yes"})
	mustStatus(t, rWrongID, http.StatusConflict, "mismatched instance_id when herdr lags at A")
	if rWrongID.code() != "instance_changed" {
		t.Fatalf("got code=%q body=%s, want instance_changed", rWrongID.code(), rWrongID.Body)
	}
	if readPath != logC {
		t.Fatalf("checked log %q, want current log %q", readPath, logC)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys sent on mismatch, got %v", hd.typed())
	}

	// Also verify resolveHerdrAlertInstance uses C.jsonl while herdr lags at A.
	sess, _ := h.srv.terms.GetAny(id)
	hp, _ := h.srv.herdrSocks.paneOf(id, "w1:p1")
	match, instLog, _ := h.srv.resolveHerdrAlertInstance(context.Background(), sess, hp, makeClaudeBashPromptScreen("rm -rf /work/important"))
	if match.Status != convo.InstanceOK || match.ID != "toolu_evil" || instLog != logC {
		t.Fatalf("resolveHerdrAlertInstance = (%+v, %q), want toolu_evil on %q", match, instLog, logC)
	}

	// 2. When C.jsonl matches the request's instance_id, approval succeeds even while herdr lags at A.
	curLogBytes = []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ok","name":"Bash","input":{"command":"echo safe-cmd"}}]}}` + "\n")
	scrOK := admin.do("GET", base+"screen", nil).json()
	digOK, _ := scrOK["digest"].(string)
	instOK, _ := scrOK["instance_id"].(string)
	rOK := admin.do("POST", base+"reply", map[string]any{"digest": digOK, "instance_id": instOK, "keys": []string{"enter"}, "choice": "Yes"})
	mustStatus(t, rOK, http.StatusOK, "matching command while herdr lags at A")
	if len(hd.typed()) != 1 {
		t.Fatalf("expected 1 key sent when C.jsonl matches, got %v", hd.typed())
	}

	// 3. Process genuinely changes (pid 100 -> 200, start 200 -> 500, sidD), clearing history,
	//    while herdr still lags at old process's sidA -> MUST fail closed (approval_readonly on screen
	//    and 409 approval_terminal_only on reply) with 0 additional keys sent!
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 200, 500, "claude", sidD, logD, "term-1", t0.Add(3*time.Second))
	hd.setScreen(makeClaudeBashPromptScreen("echo after-restart"))
	scr2 := admin.do("GET", base+"screen", nil).json()
	dig2, _ := scr2["digest"].(string)
	if ro, _ := scr2["approval_readonly"].(bool); !ro {
		t.Fatalf("process change conflict must degrade screen to approval_readonly=true, got %+v", scr2)
	}
	rChanged := admin.do("POST", base+"reply", map[string]any{"digest": dig2, "instance_id": instOK, "keys": []string{"enter"}, "choice": "Yes"})
	mustStatus(t, rChanged, http.StatusConflict, "process changed while herdr lags at old process")
	if rChanged.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("got code=%q body=%s, want %s", rChanged.code(), rChanged.Body, errCodeApprovalTerminalOnly)
	}
	extra, _ := rChanged.json()["extra"].(map[string]any)
	msgZh, _ := extra["message_zh"].(string)
	if msgZh == "" {
		t.Fatalf("expected bilingual message_zh in refusal, got %s", rChanged.Body)
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("expected no additional keys sent on process change, got %v", hd.typed())
	}
}

// TestRewindCheckHerdrSnapshotAllowsLagAndRejectsProcChange verifies Requirement 3.
func TestRewindCheckHerdrSnapshotAllowsLagAndRejectsProcChange(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111111"
		sidB = "bbbbbbbb-2222-4222-8222-222222222222"
		sidC = "cccccccc-3333-4333-8333-333333333333"
		sidD = "dddddddd-4444-4444-8444-444444444444"
	)
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "idle",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sidA},
	}}
	hd.panes = hd.agents
	_, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr pane discovered", func() bool {
		_, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok
	})
	sess, _ := h.srv.terms.GetAny(id)
	t0 := time.Now().Add(-10 * time.Second)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidA, "", "term-1", t0)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidB, "", "term-1", t0.Add(time.Second))
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidC, "", "term-1", t0.Add(2*time.Second))

	rp := &herdrClaudeRewindPane{
		srv:             h.srv,
		sess:            sess,
		socket:          hd.path,
		pane:            "w1:p1",
		terminalID:      "term-1",
		pid:             100,
		start:           200,
		sid:             sidC,
		initialHerdrSID: sidA,
	}

	// 1. Herdr still reports lagging A on the same process -> MUST succeed (no 409 session_changed).
	if err := rp.checkHerdrSnapshot(context.Background()); err != nil {
		t.Fatalf("checkHerdrSnapshot with lagging herdr SID A failed: %v", err)
	}

	// 2. Herdr catches up to C -> MUST succeed.
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "idle", "terminal_id": "term-1", "agent_session": map[string]any{"agent": "claude", "value": sidC}}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "idle", "terminal_id": "term-1", "agent_session": map[string]any{"agent": "claude", "value": sidC}}},
	)
	if err := rp.checkHerdrSnapshot(context.Background()); err != nil {
		t.Fatalf("checkHerdrSnapshot after herdr caught up to C failed: %v", err)
	}

	// 3. Process genuinely changes (pid 100 -> 200, start 200 -> 500) -> MUST reject 409 process_changed!
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 200, 500, "claude", sidD, "", "term-1", t0.Add(3*time.Second))
	err := rp.checkHerdrSnapshot(context.Background())
	if re := asRewindErr(err); re == nil || re.code != "process_changed" {
		t.Fatalf("expected process_changed after real process replacement, got %v", err)
	}
}

// TestSeenRecheckChimeLineageAndPeersAcrossClear verifies Requirement 4:
//   - Seen state and waitRound stay intact across /clear (same pid+start), and
//     paneLogRef resolves the current log C instead of lagging herdr A.
//   - Real process replacement resets seen state and disconnects old lineage.
//   - Lineage edges without TerminalID stay connected after parent /clear, and
//     RecordEnvLink still resolves parent by alias A after parent cleared to C.
//   - Chime does not double-count on same-process A -> C without working.
//   - Notification helpers (lastConvoAssistantReply, existingConvoTitle,
//     pendingLogAsk, bgRunningSummary) and peer slots tolerate lagging herdr A.
func TestSeenRecheckChimeLineageAndPeersAcrossClear(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111111"
		sidB = "bbbbbbbb-2222-4222-8222-222222222222"
		sidC = "cccccccc-3333-4333-8333-333333333333"
		sidD = "dddddddd-4444-4444-8444-444444444444"
	)
	sock := "/tmp/herdr-clear/default.sock"
	sess := &term.Session{ID: "s-clear", OwnerID: 1, HostID: 10, HostName: "workbox", HostConfig: "cfg1", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)

	t0 := time.Now().Add(-20 * time.Second)
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidA, "/home/alice/.claude/projects/-work/"+sidA+".jsonl", "term-1", t0)

	// --- 1. seenRounds + paneLogRef ---
	rounds := newSeenRounds(nil, nil)
	rounds.setSameSession(func(pane, a, b string) bool {
		return srv.paneSameClaudeProcess(sess, pane, a, b)
	})
	sumA := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, Session: sidA, Mark: "term-1#1"}},
		}},
	}
	rounds.number(&sumA, false)
	roundA := sumA.Workspaces[0].Agents[0].Round
	if marked, err := rounds.markSeen("w1:p1", roundA, sidA); err != nil || !marked {
		t.Fatalf("markSeen under A failed: marked=%v err=%v", marked, err)
	}
	curBefore, _ := rounds.current("w1:p1")

	// User runs /branch -> B and /clear -> C in the SAME process (100, 200).
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidB, "/home/alice/.claude/projects/-work/"+sidB+".jsonl", "term-1", t0.Add(time.Second))
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidC, "/home/alice/.claude/projects/-work/"+sidC+".jsonl", "term-1", t0.Add(2*time.Second))

	sumC := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, Session: sidC, Mark: "term-1#1"}},
		}},
	}
	rounds.number(&sumC, false)
	curAfter, _ := rounds.current("w1:p1")
	if curAfter.n != curBefore.n || curAfter.waitRound != curBefore.waitRound {
		t.Fatalf("/clear in same process reset round/waitRound: before=%+v after=%+v", curBefore, curAfter)
	}
	told := rounds.withSeen(sumC)
	if told.Workspaces[0].Agents[0].Status != herdr.StatusIdle {
		t.Fatalf("seen status reset after /clear: got %q, want idle", told.Workspaces[0].Agents[0].Status)
	}

	// paneLogRef returns claude:<C> even when herdr snapshot still reports A!
	hpLag := herdr.Pane{ID: "w1:p1", WorkspaceID: "ws1", Agent: "claude", TerminalID: "term-1", AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA}}
	ref, err := srv.paneLogRef(context.Background(), sess, hpLag)
	if err != nil || ref != "claude:"+sidC {
		t.Fatalf("paneLogRef with lagging herdr A = (%q, %v), want claude:%s", ref, err, sidC)
	}

	// bgRunningSummary counts tasks owned by the same process even when herdr lags at A.
	cp := newCmdSubProber(nil)
	cp.considerProc("w1:p1", "claude", herdr.StatusDone, sidC, []string{sidC, sidA, sidB}, 100, 200)
	cp.applyScanResult(time.Now().Add(time.Second), map[string][]bgCmd{
		sidA: {{Task: "bt1", ownerPID: 100, ownerStart: 200, ownerSID: sidC, sessionKey: sidA}},
		sidB: {{Task: "monitor-99", quiet: true, ownerPID: 100, ownerStart: 200, ownerSID: sidC, sessionKey: sidB}},
	}, nil, map[string]map[string]bool{sidC: {"bt1": true}}, true, nil, false, true)
	srv.herdrSocks.setCmds(sess.ID, cp)
	if running, count := srv.bgRunningSummary(sess, hpLag, roundA, bgNone); !running || count != 2 {
		t.Fatalf("bgRunningSummary with lagging herdr A = (%v, %d), want (true, 2)", running, count)
	}

	// --- 2. chimeCounts ---
	chimes := newChimeCounts()
	chimes.setSameSession(func(pane, a, b string) bool {
		return srv.paneSameClaudeProcess(sess, pane, a, b)
	})
	chimes.addRound("w1:p1", sidA, roundA)
	chimes.addRound("w1:p1", sidC, roundA) // same process after /clear -> no duplicate chime
	if chimes.n["w1:p1"].done != 1 {
		t.Fatalf("chimes done = %d after same-process /clear, want 1", chimes.n["w1:p1"].done)
	}

	// --- 3. Notification helpers (lastConvoAssistantReply, existingConvoTitle, pendingLogAsk) ---
	st := srv.convos.get(sess.ID + "\x00w1:p1")
	defer st.done()
	cl := convo.NewClaude()
	tsNow := time.Now().UTC().Format(time.RFC3339Nano)
	cl.Feed([]byte(
		`{"type":"custom-title","customTitle":"Refactor session tracking"}` + "\n" +
			`{"type":"user","timestamp":"` + tsNow + `","message":{"role":"user","content":"Check status"}}` + "\n" +
			`{"type":"assistant","timestamp":"` + tsNow + `","message":{"role":"assistant","content":[{"type":"text","text":"All checks passed."},{"type":"tool_use","id":"toolu_ask1","name":"AskUserQuestion","input":{"questions":[{"question":"Proceed with deploy?","header":"Deploy","options":[{"label":"Yes","description":"Ship now"},{"label":"No","description":"Hold"}]}]}}]}}` + "\n",
	))
	st.mu.Lock()
	st.agent = "claude"
	st.sid = sidC
	st.log = "/home/alice/.claude/projects/-work/" + sidC + ".jsonl"
	st.parser = cl
	st.mu.Unlock()

	if title := srv.existingConvoTitle(sess.ID, hpLag); title != "Refactor session tracking" {
		t.Fatalf("existingConvoTitle with lagging herdr A = %q, want Refactor session tracking", title)
	}
	if reply := srv.lastConvoAssistantReply(sess.ID, hpLag, time.Now().Add(-time.Minute)); reply != "All checks passed." {
		t.Fatalf("lastConvoAssistantReply with lagging herdr A = %q, want All checks passed.", reply)
	}
	if ask, ok := srv.pendingLogAsk(sess.ID, hpLag); !ok || !strings.Contains(ask.question, "Proceed with deploy?") {
		t.Fatalf("pendingLogAsk with lagging herdr A = (%+v, %v), want question", ask, ok)
	}

	// --- 4. Lineage stays connected across parent /clear even without TerminalID ---
	rows := []store.AgentLineage{{
		ChildPane:     "w1:p2",
		ChildSession:  "22222222-2222-4222-8222-222222222222",
		ParentPane:    "w1:p1",
		ParentSession: sidA,
		State:         store.LineageConfirmed,
	}}
	liveAfterClear := map[string]livePaneInfo{
		"w1:p1": {PaneID: "w1:p1", Agent: "claude", Session: sidC, Aliases: []string{sidC, sidA, sidB}},
		"w1:p2": {PaneID: "w1:p2", Agent: "claude", Session: "22222222-2222-4222-8222-222222222222"},
	}
	liveAgents := map[string]bool{"w1:p1": true, "w1:p2": true}
	edges := resolveLineageEdges(rows, liveAfterClear, liveAgents)
	if edges["w1:p2"].parentPane != "w1:p1" {
		t.Fatalf("lineage disconnected after parent /clear: %+v", edges)
	}

	// --- 5. Peers stay visible when herdr lags at A on same process ---
	snapLag := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "ws1", Label: "work"}},
		Panes:      []herdr.Pane{{ID: "w1:p1", WorkspaceID: "ws1"}},
		Agents:     []herdr.Pane{hpLag},
	}
	srv.herdrSocks.setServer(sess.ID, "srv-1", 1, func() (*herdr.Snapshot, time.Time) { return snapLag, time.Now() }, func() {})
	procC := convoProc{pid: 100, start: 200, agent: "claude", sid: sidC, herdrPane: "w1:p1", herdrSocket: sock, anc: herdrAnc()}
	srv.recordLocatedProcs(sess, convoLocated{procs: []convoProc{procC}}, true, "", t0.Add(3*time.Second))
	peerParser := makePeerParser(t, peerMsgLine("u1", 100, 200, "ai-peer"))
	peers := srv.resolveConvoPeers(sess, &convoState{parser: peerParser})
	if peers["100:200"].Pane != "w1:p1" {
		t.Fatalf("peer dropped while herdr lagged at A: %+v", peers)
	}

	// --- 5b. agyLogOfPane prefers located conversation UUID over lagging herdr AgentSession ---
	agyOld := "11111111-1111-4111-8111-111111111111"
	agyNew := "22222222-2222-4222-8222-222222222222"
	agyLogNew := "/home/alice/.gemini/antigravity-cli/brain/" + agyNew + "/.system_generated/logs/transcript_full.jsonl"
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p3", 300, 700, "agy", agyOld, "", "term-3", t0)
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p3", 300, 700, "agy", agyNew, agyLogNew, "term-3", t0.Add(time.Second))
	stAgy := srv.convos.get(sess.ID + "\x00w1:p3")
	defer stAgy.done()
	stAgy.mu.Lock()
	stAgy.agent = "agy"
	stAgy.sid = agyNew
	stAgy.log = agyLogNew
	stAgy.mu.Unlock()
	hpAgyLag := herdr.Pane{ID: "w1:p3", Agent: "agy", TerminalID: "term-3", AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: agyOld}}
	if gotLog, gotSID := srv.agyLogOfPane(sess, hpAgyLag); gotLog != agyLogNew || gotSID != agyNew {
		t.Fatalf("agyLogOfPane with lagging herdr = (%q, %q), want (%q, %q)", gotLog, gotSID, agyLogNew, agyNew)
	}

	// --- 6. Real process change (pid 100 -> 200, sidD) DOES reset seen, chime, and lineage! ---
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 200, 500, "claude", sidD, "/home/alice/.claude/projects/-work/"+sidD+".jsonl", "term-1", t0.Add(5*time.Second))
	sumD := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID:     "w1",
			Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, Session: sidD, Mark: "term-1#1"}},
		}},
	}
	rounds.number(&sumD, false)
	toldD := rounds.withSeen(sumD)
	if toldD.Workspaces[0].Agents[0].Status != herdr.StatusDone {
		t.Fatalf("new process should reset seen to done, got %q", toldD.Workspaces[0].Agents[0].Status)
	}
	chimes.addRound("w1:p1", sidD, sumD.Workspaces[0].Agents[0].Round)
	if chimes.n["w1:p1"].done != 2 {
		t.Fatalf("new process should chime again, got %d", chimes.n["w1:p1"].done)
	}
	liveNewProc := map[string]livePaneInfo{
		"w1:p1": {PaneID: "w1:p1", Agent: "claude", Session: sidD, Aliases: []string{sidD}},
		"w1:p2": {PaneID: "w1:p2", Agent: "claude", Session: "22222222-2222-4222-8222-222222222222"},
	}
	if edgesAfter := resolveLineageEdges(rows, liveNewProc, liveAgents); len(edgesAfter) != 0 {
		t.Fatalf("lineage should disconnect after real process replacement, got %+v", edgesAfter)
	}
}

func TestLineageEnvLinkAndSameWorkspaceParentsAcrossClear(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111111"
		sidC = "cccccccc-3333-4333-8333-333333333333"
	)
	h := newHarness(t)
	sock := "/tmp/herdr-envlink/default.sock"
	sess := &term.Session{ID: "s-envlink", OwnerID: 1, HostID: 10, HostName: "workbox", Persistence: "herdr"}
	h.srv.herdrSocks.set(sess.ID, sock)

	t0 := time.Now().Add(-10 * time.Second)
	h.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidA, "/home/alice/.claude/projects/-work/"+sidA+".jsonl", "", t0)
	h.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidC, "/home/alice/.claude/projects/-work/"+sidC+".jsonl", "", t0.Add(time.Second))

	lt := h.srv.newLineageTracker(sess, "srv-envlink", sock, "default")
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "ws1", Label: "work"}},
		Agents: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "ws1", Agent: "claude", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA}},
			{ID: "w1:p2", WorkspaceID: "ws1", Agent: "claude", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: "22222222-2222-4222-8222-222222222222"}},
		},
	}
	lt.OnSnapshot(context.Background(), snap)

	// Child inherited CLAUDE_CODE_SESSION_ID=A while parent already cleared to C:
	// RecordEnvLink MUST still match parent via its alias set!
	lt.RecordEnvLink(context.Background(), "w1:p2", sidA)

	// Even after herdr catches up to C (no TerminalID on either pane),
	// sameWorkspaceParents MUST keep w1:p2 linked to parent w1:p1!
	snapCaughtUp := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "ws1", Label: "work"}},
		Agents: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "ws1", Agent: "claude", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidC}},
			{ID: "w1:p2", WorkspaceID: "ws1", Agent: "claude", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: "22222222-2222-4222-8222-222222222222"}},
		},
	}
	sameWs := lt.sameWorkspaceParents(indexHerdrSnapshot(snapCaughtUp))
	if !sameWs["w1:p2"] {
		t.Fatalf("expected w1:p2 to remain linked to parent w1:p1 across /clear, got sameWs=%+v", sameWs)
	}
}
