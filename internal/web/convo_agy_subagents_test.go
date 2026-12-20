package web

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
)

func writeAgyTestTranscript(t *testing.T, base, sid string, lines []string, mtime time.Time) string {
	t.Helper()
	dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	p := filepath.Join(dir, "transcript_full.jsonl")
	body := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}
	return p
}

func TestSubScanAgyRealScriptAndSymlinkRejection(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	parentSID := "11111111-2222-4333-8444-555555555500"
	subActive := "5357029e-1fae-4207-8283-91c35bcf3e50"
	subDone := "11111111-2222-4333-8444-555555555502"
	subSymlinkDir := "11111111-2222-4333-8444-555555555503"
	subSymlinkFile := "11111111-2222-4333-8444-555555555504"
	subStaleAns := "11111111-2222-4333-8444-555555555505"
	subStaleErr := "11111111-2222-4333-8444-555555555506"
	subKnownOld := "11111111-2222-4333-8444-555555555507"

	parentLog := writeAgyTestTranscript(t, base, parentSID, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Neon 实现子智能体\"","TypeName":"\"self\"","Prompt":"\"Implement\""}},{"name":"invoke_subagent","args":{"Role":"\"Done Agent\"","Prompt":"\"Done\""}},{"name":"invoke_subagent","args":{"Role":"\"Symlink Dir\"","Prompt":"\"Bad\""}},{"name":"invoke_subagent","args":{"Role":"\"Symlink File\"","Prompt":"\"Bad2\""}},{"name":"invoke_subagent","args":{"Role":"\"Stale Answer\"","Prompt":"\"Old\""}},{"name":"invoke_subagent","args":{"Role":"\"Stale Error\"","Prompt":"\"Err\""}}]}`, ts(-3*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-179*time.Second), subActive),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-178*time.Second), subDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-177*time.Second), subSymlinkDir),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-176*time.Second), subSymlinkFile),
		fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-175*time.Second), subStaleAns),
		fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-174*time.Second), subStaleErr),
		fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=finished\n</SYSTEM_MESSAGE>"}`, ts(-60*time.Second), ts(-60*time.Second), subDone),
	}, now)

	// Active child with live tool call, model, and tokens.
	writeAgyTestTranscript(t, base, subActive, []string{
		fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>Implement</USER_REQUEST>"}`, ts(-175*time.Second)),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4-neon-high","input_tokens":1200,"cache_read_tokens":8800,"output_tokens":450,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./...","toolSummary":"Run Go tests"}}]}`, ts(-5*time.Second)),
	}, now)

	// Completed child (already returned to parent via SYSTEM_MESSAGE).
	writeAgyTestTranscript(t, base, subDone, []string{
		fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done"}`, ts(-65*time.Second)),
	}, now)

	// Symlink directory attack: brain/<subSymlinkDir> -> external directory.
	extDir := filepath.Join(t.TempDir(), "escape")
	if err := os.MkdirAll(filepath.Join(extDir, ".system_generated", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, ".system_generated", "logs", "transcript_full.jsonl"), []byte(fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"secret"}`+"\n", ts(-5*time.Second))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, filepath.Join(base, "brain", subSymlinkDir)); err != nil {
		t.Fatal(err)
	}

	// Symlink file attack: transcript_full.jsonl -> external file.
	symLogDir := filepath.Join(base, "brain", subSymlinkFile, ".system_generated", "logs")
	if err := os.MkdirAll(symLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	extSecret := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(extSecret, []byte(fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"secret"}`+"\n", ts(-5*time.Second))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extSecret, filepath.Join(symLogDir, "transcript_full.jsonl")); err != nil {
		t.Fatal(err)
	}

	// Stale child that already produced a final answer >90s ago with no tool calls.
	writeAgyTestTranscript(t, base, subStaleAns, []string{
		fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Finished without wakeup"}`, ts(-5*time.Minute)),
	}, now.Add(-5*time.Minute))

	// Crashed child whose last row is ERROR_MESSAGE >30s ago.
	writeAgyTestTranscript(t, base, subStaleErr, []string{
		fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"ERROR","created_at":%q,"error":"quota reached"}`, ts(-2*time.Minute)),
	}, now.Add(-2*time.Minute))

	// Earlier child not in parent tail, supplied via knownIDs from parser.
	writeAgyTestTranscript(t, base, subKnownOld, []string{
		fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>Earlier task</USER_REQUEST>"}`, ts(-10*time.Minute)),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4-carbon-high","input_tokens":500,"cache_read_tokens":2000,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}}]}`, ts(-10*time.Second)),
	}, now)

	cmd := exec.Command(sh, "-c", agySubScanCommand(parentLog, []string{subKnownOld, "not-a-uuid", parentSID}, true))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand failed: %v\nout=%s", err, out)
	}
	got := parseAgySubScan(out, map[string]string{subKnownOld: "Earlier Role"})
	if len(got) != 2 {
		t.Fatalf("parseAgySubScan returned %d agents, want 2 (subActive + subKnownOld): %+v\nraw=%q", len(got), got, string(out))
	}
	byID := map[string]subScanAgent{}
	for _, a := range got {
		byID[a.ID] = a
	}
	active, ok := byID[subActive]
	if !ok {
		t.Fatalf("missing subActive %s in %+v", subActive, got)
	}
	if active.What != "Neon 实现子智能体" || active.Model != "gemini-4-neon-high" || active.Tokens != 10450 {
		t.Fatalf("subActive metadata = %+v", active)
	}
	if active.Tool == nil || active.Tool.Name != "Bash" || active.Tool.Title != "Run Go tests" || active.Tool.Done {
		t.Fatalf("subActive tool = %+v", active.Tool)
	}
	knownOld, ok := byID[subKnownOld]
	if !ok || knownOld.What != "Earlier Role" || knownOld.Model != "gemini-4-carbon-high" || knownOld.Tool == nil || knownOld.Tool.Name != "Read" {
		t.Fatalf("subKnownOld = %+v", knownOld)
	}
}

func TestHerdrBgAgyNativeSubagentSidebarAndStaleness(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	parentSID := "22222222-3333-4444-8555-666666666600"
	subActive := "5357029e-1fae-4207-8283-91c35bcf3e50"
	subKilled := "22222222-3333-4444-8555-666666666601"
	subStale := "22222222-3333-4444-8555-666666666602"
	subSymlink := "22222222-3333-4444-8555-666666666603"

	writeAgyTestTranscript(t, base, parentSID, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Neon 实现子智能体\"","Prompt":"\"Code\""}},{"name":"invoke_subagent","args":{"Role":"\"Killed Agent\"","Prompt":"\"Stop\""}},{"name":"invoke_subagent","args":{"Role":"\"Stale Agent\"","Prompt":"\"Old\""}},{"name":"invoke_subagent","args":{"Role":"\"Symlink Agent\"","Prompt":"\"Link\""}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-239*time.Second), subActive),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-238*time.Second), subKilled),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-237*time.Second), subStale),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-236*time.Second), subSymlink),
		fmt.Sprintf(`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":%q}}]}`, ts(-120*time.Second), fmt.Sprintf("[%q]", subKilled)),
		fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed 1 subagent."}`, ts(-119*time.Second)),
	}, now)

	writeAgyTestTranscript(t, base, subActive, []string{
		fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>Code</USER_REQUEST>"}`, ts(-235*time.Second)),
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/x.go"}}]}`, ts(-5*time.Second)),
	}, now)
	writeAgyTestTranscript(t, base, subKilled, []string{
		fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>Stop</USER_REQUEST>"}`, ts(-235*time.Second)),
	}, now)
	writeAgyTestTranscript(t, base, subStale, []string{
		fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Done long ago"}`, ts(-4*time.Minute)),
	}, now.Add(-4*time.Minute))

	extDir := filepath.Join(t.TempDir(), "symtarget")
	if err := os.MkdirAll(filepath.Join(extDir, ".system_generated", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, ".system_generated", "logs", "transcript_full.jsonl"), []byte(`{"step_index":0,"type":"USER_INPUT","content":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, filepath.Join(base, "brain", subSymlink)); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(sh, "-c", cmdScanCommand("s:"+parentSID))
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v\nout=%s", err, out)
	}
	subs := parseBgSubScan(string(out))
	liveSubs, endedSubs := splitLiveAndEndedSubs(subs)
	gotSubs := liveSubs[parentSID]
	if len(gotSubs) != 1 || gotSubs[0].ID != subActive || gotSubs[0].What != "Neon 实现子智能体" || gotSubs[0].Agent != "" {
		t.Fatalf("parseBgSubScan live agy = %+v, want only subActive (out=%q)", gotSubs, string(out))
	}
	if endedSubs[parentSID][subStale] == 0 || endedSubs[parentSID][subSymlink] != 0 || endedSubs[parentSID][subActive] != 0 {
		t.Fatalf("parseBgSubScan ended agy = %+v, want only subStale (no symlink/active)", endedSubs[parentSID])
	}

	// Verify herdr sidebar decoration: idle agy parent stays bg="running" with child row!
	p := newCmdSubProber(nil)
	p.consider("w1:p1", "agy", herdr.StatusIdle, parentSID)
	p.applyScanResult(now, map[string][]bgCmd{}, subs, nil, true, nil, false, true)

	sum := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Agent:   "agy",
				Status:  herdr.StatusIdle,
				Session: parentSID,
			}},
		}},
	}
	p.decorate(&sum)
	ag := sum.Workspaces[0].Agents[0]
	if ag.Bg != bgRunning || ag.BgN != 1 || ag.BgSince <= 0 {
		t.Fatalf("herdr idle agy bg state = Bg:%q BgN:%d BgSince:%d, want running/1/>0", ag.Bg, ag.BgN, ag.BgSince)
	}
	if len(ag.BgAgentList) != 1 || ag.BgAgentList[0].ID != subActive || ag.BgAgentList[0].What != "Neon 实现子智能体" {
		t.Fatalf("herdr idle agy BgAgentList = %+v", ag.BgAgentList)
	}

	// Verify working agy parent is also watched and surfaces child rows without clobbering Bg.
	p.consider("w1:p1", "agy", herdr.StatusWorking, parentSID)
	sumWork := herdrSummary{
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID:  "w1:p1",
				Agent:   "agy",
				Status:  herdr.StatusWorking,
				Session: parentSID,
			}},
		}},
	}
	p.decorate(&sumWork)
	agW := sumWork.Workspaces[0].Agents[0]
	if agW.Bg != "" || len(agW.BgAgentList) != 1 || agW.BgAgentList[0].ID != subActive {
		t.Fatalf("herdr working agy = Bg:%q BgAgentList:%+v", agW.Bg, agW.BgAgentList)
	}

	// Verify tmuxSessionTracker decoration mirrors herdr for tmux sidebar rows.
	p.consider("%1", "agy", herdr.StatusIdle, parentSID)
	tr := newTmuxSessionTracker()
	tr.decorateBg = p.decorateWorkspaces
	tmuxSum := tmuxSummary{
		T:       "tmux",
		Session: "main",
		Workspaces: []herdrWorkspace{{
			ID: "@1",
			Agents: []herdrAgent{{
				PaneID:  "%1",
				Agent:   "agy",
				Status:  herdr.StatusIdle,
				Session: parentSID,
			}},
		}},
	}
	b, changed, _ := tr.diffAndStoreSummaryLocked(tmuxSum)
	if !changed {
		t.Fatalf("expected initial tmux summary changed")
	}
	var decoded tmuxSummary
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("unmarshal tmuxSummary: %v", err)
	}
	tag := decoded.Workspaces[0].Agents[0]
	if tag.Bg != bgRunning || tag.BgN != 1 || len(tag.BgAgentList) != 1 || tag.BgAgentList[0].ID != subActive {
		t.Fatalf("tmux decorated agy = %+v", tag)
	}

	// Verify agyRunGone never clears Kind=="agent" entries.
	if agyRunGone(convo.Running{ID: subActive, Kind: "agent", What: "Neon"}, nil, 1, nil) {
		t.Fatalf("agyRunGone must return false for Kind==agent")
	}
}

func TestAgyRound2HostReconcileKillAllBgTaskAndTmuxBusy(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	parentSID := "33333333-4444-4555-8666-777777777700"
	subErr := "33333333-4444-4555-8666-777777777701"
	subBgDone := "33333333-4444-4555-8666-777777777702"
	subBgLive := "33333333-4444-4555-8666-777777777703"
	subFallbackLog := "33333333-4444-4555-8666-777777777704"

	parentLines := []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Errored Child\"","Prompt":"\"Fail\""}},{"name":"invoke_subagent","args":{"Role":"\"BgDone Child\"","Prompt":"\"Build\""}},{"name":"invoke_subagent","args":{"Role":"\"BgLive Child\"","Prompt":"\"Watch\""}},{"name":"invoke_subagent","args":{"Role":"\"Fallback Transcript\"","Prompt":"\"Read\""}}]}`, ts(-5*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299*time.Second), subErr),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-298*time.Second), subBgDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-297*time.Second), subBgLive),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-296*time.Second), subFallbackLog),
	}
	parentLog := writeAgyTestTranscript(t, base, parentSID, parentLines, now)

	// 1. P1-1: Child ended with terminal ERROR_MESSAGE > 30s ago.
	writeAgyTestTranscript(t, base, subErr, []string{
		fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"ERROR","created_at":%q,"error":"429 quota"}`, ts(-2*time.Minute)),
	}, now.Add(-2*time.Minute))

	// 2. P2-4: Child launched a bg task, it FINISHED, then child wrote final response > 90s ago -> MUST be ended!
	writeAgyTestTranscript(t, base, subBgDone, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-239*time.Second), subBgDone),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] sender=%s/task-2 content=Task id \"%s/task-2\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-200*time.Second), subBgDone, subBgDone),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All tests passed."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 3. P2-4 control: Child launched a bg task that has NOT finished yet -> MUST stay active even > 90s!
	writeAgyTestTranscript(t, base, subBgLive, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"long build"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-239*time.Second), subBgLive),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for build to complete."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 4. P3: Child with ONLY transcript.jsonl (no transcript_full.jsonl) must still be discovered.
	fbDir := filepath.Join(base, "brain", subFallbackLog, ".system_generated", "logs")
	if err := os.MkdirAll(fbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fbPath := filepath.Join(fbDir, "transcript.jsonl")
	fbBody := fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-4-neon-high","tool_calls":[{"name":"read_file","args":{"Path":"/repo/x.go"}}]}`+"\n", ts(-5*time.Second))
	if err := os.WriteFile(fbPath, []byte(fbBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Run real cmdScanCommand and verify asub vs asub_end + convo.Agy reconciliation!
	cmd := exec.Command(sh, "-c", cmdScanCommand("s:"+parentSID))
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v\nout=%s", err, out)
	}
	parsedSubs := parseBgSubScan(string(out))
	p := newCmdSubProber(nil)
	p.consider("w1:p1", "agy", herdr.StatusIdle, parentSID)
	p.applyScanResult(now, map[string][]bgCmd{}, parsedSubs, nil, true, nil, false, true)

	// Only subBgLive and subFallbackLog should appear in live BgAgentList.
	sum := herdrSummary{Workspaces: []herdrWorkspace{{ID: "w1", Agents: []herdrAgent{{PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusIdle, Session: parentSID}}}}}
	p.decorate(&sum)
	liveIDs := map[string]bool{}
	for _, a := range sum.Workspaces[0].Agents[0].BgAgentList {
		liveIDs[a.ID] = true
	}
	if len(liveIDs) != 2 || !liveIDs[subBgLive] || !liveIDs[subFallbackLog] {
		t.Fatalf("live BgAgentList = %+v, want only subBgLive + subFallbackLog (out=%s)", sum.Workspaces[0].Agents[0].BgAgentList, string(out))
	}

	// Host-confirmed ended map must include subErr and subBgDone, and ReconcileSubagentEnded clears them from convo.Agy.
	endedSubs := p.endedSubagents(parentSID)
	if endedSubs[subErr] == 0 || endedSubs[subBgDone] == 0 {
		t.Fatalf("endedSubagents = %+v, want subErr and subBgDone confirmed ended", endedSubs)
	}
	ag := convo.NewAgy()
	ag.Feed([]byte(strings.Join(parentLines, "\n") + "\n"))
	if len(ag.Running()) != 4 {
		t.Fatalf("initial ag.Running() = %d, want 4", len(ag.Running()))
	}
	for id, at := range endedSubs {
		ag.ReconcileSubagentEnded(id, at)
	}
	remIDs := map[string]bool{}
	for _, r := range ag.Running() {
		remIDs[r.ID] = true
	}
	if len(remIDs) != 2 || !remIDs[subBgLive] || !remIDs[subFallbackLog] {
		t.Fatalf("reconciled ag.Running() = %+v, want only subBgLive + subFallbackLog", ag.Running())
	}

	// Verify agySubScanCommand also reports subBgLive + subFallbackLog live and subErr + subBgDone ended!
	subCmd := exec.Command(sh, "-c", agySubScanCommand(parentLog, nil, true))
	subOut, err := subCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand failed: %v\nout=%s", err, subOut)
	}
	subLive, subEnded := parseAgySubScanDetailed(subOut, nil)
	subLiveIDs := map[string]bool{}
	for _, a := range subLive {
		subLiveIDs[a.ID] = true
	}
	if len(subLiveIDs) != 2 || !subLiveIDs[subBgLive] || !subLiveIDs[subFallbackLog] {
		t.Fatalf("agySubScanCommand live = %+v, want subBgLive + subFallbackLog", subLive)
	}
	if subEnded[subErr] == 0 || subEnded[subBgDone] == 0 {
		t.Fatalf("agySubScanCommand ended = %+v, want subErr + subBgDone", subEnded)
	}

	// 5. P2-3: Launch scrolled past 512 KiB tail, followed by kill_all in the tail -> knownIDs must NOT resurrect it!
	parentLong := "44444444-5555-4666-8777-888888888800"
	subScrolled := "44444444-5555-4666-8777-888888888801"
	var longLines []string
	longLines = append(longLines,
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Old Scrolled\"","Prompt":"\"Old\""}}]}`, ts(-20*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-19*time.Minute), subScrolled),
	)
	pad := strings.Repeat("x", 4000)
	for i := 3; i < 150; i++ {
		longLines = append(longLines, fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`, i, ts(-10*time.Minute), pad))
	}
	longLines = append(longLines,
		fmt.Sprintf(`{"step_index":151,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill_all\""}}]}`, ts(-30*time.Second)),
		fmt.Sprintf(`{"step_index":152,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed all."}`, ts(-29*time.Second)),
	)
	longParentLog := writeAgyTestTranscript(t, base, parentLong, longLines, now)
	writeAgyTestTranscript(t, base, subScrolled, []string{
		fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}}]}`, ts(-10*time.Second)),
	}, now)
	killCmd := exec.Command(sh, "-c", agySubScanCommand(longParentLog, []string{subScrolled}, true))
	killOut, err := killCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand kill_all failed: %v\nout=%s", err, killOut)
	}
	killLive, killEnded := parseAgySubScanDetailed(killOut, nil)
	if len(killLive) != 0 || killEnded[subScrolled] == 0 {
		t.Fatalf("P2-3 kill_all resurrected scrolled subagent: live=%+v ended=%+v", killLive, killEnded)
	}

	// 6. P2-5: "busy" status keeps tmux pane in cmdProber.working, and prunePanes cleans vanished panes.
	tp := newCmdSubProber(nil)
	tp.considerProc("%1", "agy", "busy", parentSID, nil, 100, 200)
	due, working, standing := tp.prepareScanLocked(now)
	if !due || len(working) != 1 || working[0] != parentSID || len(standing) != 0 {
		t.Fatalf("P2-5 busy status evicted pane: due=%v working=%v standing=%v", due, working, standing)
	}
	tp.prunePanes(map[string]bool{})
	due2, working2, standing2 := tp.prepareScanLocked(now)
	if due2 || len(working2) != 0 || len(standing2) != 0 {
		t.Fatalf("P2-5 prunePanes left stale pane: due=%v working=%v standing=%v", due2, working2, standing2)
	}
}

func TestAgyRound3MissingScrolledManageTaskTruncatedAndCap32(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	// (a) Long parent log (> 512 KiB padding after invoke_subagent) + missing child transcript > 30s
	//     -> agySubScanCommand emits \001D and ReconcileSubagentEnded clears Agy.Running().
	parentA := "55555555-6666-4777-8888-999999999900"
	subMissing := "55555555-6666-4777-8888-999999999901"
	subFreshMissing := "55555555-6666-4777-8888-999999999902"
	launchOld := now.Add(-20 * time.Minute).Truncate(time.Second)
	launchFresh := now.Add(-5 * time.Second).Truncate(time.Second)

	var linesA []string
	linesA = append(linesA,
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Scrolled Missing\"","Prompt":"\"Work\""}}]}`, launchOld.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, launchOld.Format(time.RFC3339), subMissing),
	)
	pad := strings.Repeat("p", 4000)
	for i := 3; i < 150; i++ {
		linesA = append(linesA, fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`, i, ts(-10*time.Minute), pad))
	}
	parentLogA := writeAgyTestTranscript(t, base, parentA, linesA, now)

	agA := convo.NewAgy()
	agA.Feed([]byte(strings.Join(linesA, "\n") + "\n"))
	subsA := agA.Subagents()
	if len(subsA) != 1 || subsA[0].ID != subMissing || subsA[0].StartedUnix != launchOld.Unix() || !subsA[0].Alive {
		t.Fatalf("(a) unexpected parser Subagents: %+v", subsA)
	}
	specOld := fmt.Sprintf("%s:%d", subMissing, subsA[0].StartedUnix)
	specFresh := fmt.Sprintf("%s:%d", subFreshMissing, launchFresh.Unix())
	specsA := []string{specOld, specFresh}
	subNoPerm := "55555555-6666-4777-8888-999999999903"
	if os.Geteuid() != 0 {
		noPermDir := filepath.Join(base, "brain", subNoPerm, ".system_generated")
		if err := os.MkdirAll(filepath.Join(noPermDir, "logs"), 0o755); err != nil {
			t.Fatalf("mkdir noPerm: %v", err)
		}
		if err := os.Chmod(noPermDir, 0o000); err != nil {
			t.Fatalf("chmod noPerm: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(noPermDir, 0o755) })
		specsA = append(specsA, fmt.Sprintf("%s:%d", subNoPerm, launchOld.Unix()))
	}
	cmdA := exec.Command(sh, "-c", agySubScanCommand(parentLogA, specsA, true))
	outA, err := cmdA.CombinedOutput()
	if err != nil {
		t.Fatalf("(a) agySubScanCommand failed: %v\nout=%s", err, outA)
	}
	liveA, endedA := parseAgySubScanDetailed(outA, nil)
	if len(liveA) != 0 {
		t.Fatalf("(a) expected 0 live agents, got %+v", liveA)
	}
	if endedA[subMissing] == 0 {
		t.Fatalf("(a) expected scrolled-out missing subagent to emit endedUnix, got ended=%+v out=%q", endedA, string(outA))
	}
	if endedA[subFreshMissing] != 0 {
		t.Fatalf("(a) fresh missing subagent within 30s grace must NOT emit endedUnix, got %+v", endedA)
	}
	if os.Geteuid() != 0 && endedA[subNoPerm] != 0 {
		t.Fatalf("(a) EACCES child directory must NOT emit endedUnix, got %+v", endedA)
	}
	for id, at := range endedA {
		agA.ReconcileSubagentEnded(id, at)
	}
	if len(agA.Running()) != 0 {
		t.Fatalf("(a) agA.Running() not cleared after ReconcileSubagentEnded: %+v", agA.Running())
	}

	// (b) & (c): manage_task(kill) ERROR/DENIED vs DONE, plus > 256 KiB truncated child transcript.
	parentB := "66666666-7777-4888-8999-aaaaaaaaaa00"
	subKillDenied := "66666666-7777-4888-8999-aaaaaaaaaa01"
	subKillDone := "66666666-7777-4888-8999-aaaaaaaaaa02"
	subTrunc := "66666666-7777-4888-8999-aaaaaaaaaa03"

	parentLogB := writeAgyTestTranscript(t, base, parentB, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Kill Denied\"","Prompt":"\"Work\""}},{"name":"invoke_subagent","args":{"Role":"\"Kill Done\"","Prompt":"\"Work\""}},{"name":"invoke_subagent","args":{"Role":"\"Truncated Child\"","Prompt":"\"Work\""}}]}`, ts(-5*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299*time.Second), subKillDenied),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-298*time.Second), subKillDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-297*time.Second), subTrunc),
	}, now)

	// (b1) manage_task(kill) returns DENIED -> bg task still running -> child MUST stay active even > 90s!
	writeAgyTestTranscript(t, base, subKillDenied, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 300"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-239*time.Second), subKillDenied),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"%s/task-2"}}]}`, ts(-220*time.Second), subKillDenied),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DENIED","created_at":%q,"error":"Permission denied","content":"Task \"%s/task-2\" cancelled denied."}`, ts(-219*time.Second), subKillDenied),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for task to finish."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// (b2) manage_task(kill) returns DONE -> bg task cleared -> child ends after > 90s!
	writeAgyTestTranscript(t, base, subKillDone, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 300"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-239*time.Second), subKillDone),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"%s/task-2"}}]}`, ts(-220*time.Second), subKillDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed."}`, ts(-219*time.Second)),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Task stopped, all done."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// (c) Child transcript > 256 KiB (truncated) with final planner text 120s ago -> MUST NOT be falsely ended!
	var truncLines []string
	truncLines = append(truncLines,
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"long job"}}]}`, ts(-10*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-599*time.Second), subTrunc),
	)
	bigPad := strings.Repeat("z", 4000)
	for i := 3; i < 80; i++ {
		truncLines = append(truncLines, fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`, i, ts(-5*time.Minute), bigPad))
	}
	truncLines = append(truncLines, fmt.Sprintf(`{"step_index":81,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Still waiting on earlier background job."}`, ts(-2*time.Minute)))
	writeAgyTestTranscript(t, base, subTrunc, truncLines, now.Add(-2*time.Minute))

	// Check BOTH cmdScanCommand and agySubScanCommand on (b) & (c).
	cmdScanB := exec.Command(sh, "-c", cmdScanCommand("s:"+parentB))
	cmdScanB.Env = append(os.Environ(), "HOME="+home)
	outScanB, err := cmdScanB.CombinedOutput()
	if err != nil {
		t.Fatalf("(b/c) cmdScanCommand failed: %v\nout=%s", err, outScanB)
	}
	liveScanB, endedScanB := splitLiveAndEndedSubs(parseBgSubScan(string(outScanB)))
	liveScanBIDs := map[string]bool{}
	for _, a := range liveScanB[parentB] {
		liveScanBIDs[a.ID] = true
	}
	if !liveScanBIDs[subKillDenied] || !liveScanBIDs[subTrunc] || liveScanBIDs[subKillDone] {
		t.Fatalf("(b/c) cmdScan live = %+v, want subKillDenied+subTrunc live and subKillDone ended", liveScanB[parentB])
	}
	if endedScanB[parentB][subKillDone] == 0 || endedScanB[parentB][subKillDenied] != 0 || endedScanB[parentB][subTrunc] != 0 {
		t.Fatalf("(b/c) cmdScan ended = %+v, want only subKillDone ended", endedScanB[parentB])
	}

	subScanB := exec.Command(sh, "-c", agySubScanCommand(parentLogB, nil, true))
	outSubB, err := subScanB.CombinedOutput()
	if err != nil {
		t.Fatalf("(b/c) agySubScanCommand failed: %v\nout=%s", err, outSubB)
	}
	liveSubB, endedSubB := parseAgySubScanDetailed(outSubB, nil)
	liveSubBIDs := map[string]bool{}
	for _, a := range liveSubB {
		liveSubBIDs[a.ID] = true
	}
	if !liveSubBIDs[subKillDenied] || !liveSubBIDs[subTrunc] || liveSubBIDs[subKillDone] {
		t.Fatalf("(b/c) agySubScan live = %+v, want subKillDenied+subTrunc live and subKillDone ended", liveSubB)
	}
	if endedSubB[subKillDone] == 0 || endedSubB[subKillDenied] != 0 || endedSubB[subTrunc] != 0 {
		t.Fatalf("(b/c) agySubScan ended = %+v, want only subKillDone ended", endedSubB)
	}

	// (d) 40 distinct invoke_subagent/send_message candidates where candidate #0 is
	//     re-activated via send_message LAST -> at most 32 newest candidates inspected,
	//     candidate #0 is retained, and old un-reactivated #1..#8 are skipped before lstat.
	parentD := "77777777-8888-4999-8aaa-bbbbbbbbbb00"
	var linesD []string
	subIDAt := func(i int) string {
		return fmt.Sprintf("77777777-8888-4999-8aaa-bbbbbbbb%04d", i+1)
	}
	stepIdx := 1
	for i := 0; i < 40; i++ {
		sid := subIDAt(i)
		linesD = append(linesD,
			fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Worker %02d\"","Prompt":"\"Go\""}}]}`, stepIdx, ts(-time.Duration(100-i)*time.Second), i),
			fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, stepIdx+1, ts(-time.Duration(100-i)*time.Second), sid),
		)
		stepIdx += 2
		writeAgyTestTranscript(t, base, sid, []string{
			fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}}]}`, ts(-5*time.Second)),
		}, now)
	}
	// Re-activate candidate #0 via send_message LAST so it moves to the most-recent position!
	linesD = append(linesD,
		fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"Continue\""}}]}`, stepIdx, ts(-2*time.Second), `"`+subIDAt(0)+`"`),
		fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, stepIdx+1, ts(-1*time.Second)),
	)
	parentLogD := writeAgyTestTranscript(t, base, parentD, linesD, now)

	subScanD := exec.Command(sh, "-c", agySubScanCommand(parentLogD, nil, false))
	outSubD, err := subScanD.CombinedOutput()
	if err != nil {
		t.Fatalf("(d) agySubScanCommand failed: %v\nout=%s", err, outSubD)
	}
	liveSubD, _ := parseAgySubScanDetailed(outSubD, nil)
	if len(liveSubD) != 32 {
		t.Fatalf("(d) expected cap of 32 subagents, got %d", len(liveSubD))
	}
	if liveSubD[0].ID != subIDAt(0) {
		t.Fatalf("(d) expected send_message-reactivated #0 (%s) first, got %s", subIDAt(0), liveSubD[0].ID)
	}
	gotD := map[string]bool{}
	for _, a := range liveSubD {
		gotD[a.ID] = true
	}
	for i := 1; i <= 8; i++ {
		if gotD[subIDAt(i)] {
			t.Fatalf("(d) old un-reactivated candidate #%d (%s) should have been excluded by 32-cap", i, subIDAt(i))
		}
	}

	// Verify cmdScanCommand also retains reactivated #0 at top of its 16-item live output.
	cmdScanD := exec.Command(sh, "-c", cmdScanCommand("s:"+parentD))
	cmdScanD.Env = append(os.Environ(), "HOME="+home)
	outScanD, err := cmdScanD.CombinedOutput()
	if err != nil {
		t.Fatalf("(d) cmdScanCommand failed: %v\nout=%s", err, outScanD)
	}
	liveScanD, _ := splitLiveAndEndedSubs(parseBgSubScan(string(outScanD)))
	if len(liveScanD[parentD]) != subsScanned || liveScanD[parentD][0].ID != subIDAt(0) {
		t.Fatalf("(d) cmdScanCommand live len=%d first=%v, want %d with #0 (%s) first", len(liveScanD[parentD]), liveScanD[parentD], subsScanned, subIDAt(0))
	}
}

func TestAgySubagentsLifecycleUndeliveredAndSafeRunGone(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	parentSID := "88888888-1111-4222-8333-444444444400"
	subDaemon := "88888888-1111-4222-8333-444444444401"
	subTimerCond := "88888888-1111-4222-8333-444444444402"
	subUndelivParent := "88888888-1111-4222-8333-444444444403"
	subUndelivChild := "88888888-1111-4222-8333-444444444404"

	writeAgyTestTranscript(t, base, parentSID, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Daemon Child\""}},{"name":"invoke_subagent","args":{"Role":"\"Timer Child\""}},{"name":"invoke_subagent","args":{"Role":"\"Undelivered Parent\""}},{"name":"invoke_subagent","args":{"Role":"\"Undelivered Child Task\""}}]}`, ts(-5*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299*time.Second), subDaemon),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-298*time.Second), subTimerCond),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-297*time.Second), subUndelivParent),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-296*time.Second), subUndelivChild),
	}, now)

	// 1. IsDaemon=true command does NOT hold child alive past 90s final reply.
	writeAgyTestTranscript(t, base, subDaemon, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm run dev","IsDaemon":true}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2"}`, ts(-239*time.Second), subDaemon),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Dev server started."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 2. schedule with TimerCondition="any" cancelled when another message arrives,
	//    and outer standalone <SYSTEM_MESSAGE> pairs with last </SYSTEM_MESSAGE>.
	writeAgyTestTranscript(t, base, subTimerCond, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"TimerCondition":"any","Prompt":"wake"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-9"}`, ts(-239*time.Second), subTimerCond),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] sender=peer-1 content=Quoted </SYSTEM_MESSAGE> inside body\n</SYSTEM_MESSAGE>"}`, ts(-210*time.Second)),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Done after wakeup."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 3. Child still active in transcript, BUT parent has undelivered/<msg>.json from subUndelivParent!
	writeAgyTestTranscript(t, base, subUndelivParent, []string{
		fmt.Sprintf(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/x.go"}}]}`, ts(-5*time.Second)),
	}, now)
	parentUndelivDir := filepath.Join(base, "brain", parentSID, ".system_generated", "messages", "undelivered")
	if err := os.MkdirAll(parentUndelivDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parentUndelivDir, "msg-001.json"), []byte(fmt.Sprintf(`{"sender":%q,"content":"Subagent finished cleanly."}`, subUndelivParent)), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Child launched task-5 and finished >90s ago; task-5 completion is still in child's undelivered/*.json!
	writeAgyTestTranscript(t, base, subUndelivChild, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test"}}]}`, ts(-4*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-5"}`, ts(-239*time.Second), subUndelivChild),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for task-5."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))
	childUndelivDir := filepath.Join(base, "brain", subUndelivChild, ".system_generated", "messages", "undelivered")
	if err := os.MkdirAll(childUndelivDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childUndelivDir, "msg-001.json"), []byte(fmt.Sprintf(`{"sender":"%s/task-5","content":"Task id \"task-5\" finished with result:\nCommand exited with code 0."}`, subUndelivChild)), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(sh, "-c", cmdScanCommand("s:"+parentSID))
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v\nout=%s", err, out)
	}
	liveMap, endedMap := splitLiveAndEndedSubs(parseBgSubScan(string(out)))
	if len(liveMap[parentSID]) != 0 {
		t.Fatalf("expected all 4 subagents ended via lifecycle+undelivered rules, got live=%+v\nout=%s", liveMap[parentSID], out)
	}
	for _, sid := range []string{subDaemon, subTimerCond, subUndelivParent, subUndelivChild} {
		if endedMap[parentSID][sid] == 0 {
			t.Fatalf("expected subagent %s confirmed ended in endedMap=%+v\nout=%s", sid, endedMap[parentSID], out)
		}
	}

	// 5. P1-10 safe agyRunGone & cmdProber.readSeen under budget truncation:
	//    - truncated 80-char host command without task-N handle MUST NOT reap!
	//    - exact task-N handle reaps dead sibling while keeping live task!
	//    - budgetTruncated scan makes readSeen return (nil, false).
	longPrefix := strings.Repeat("a", 85)
	allLong := []convo.Running{
		{ID: parentSID + "/task-1", Kind: "cmd", Cmd: longPrefix + " --one", Out: "/b/" + parentSID + "/.system_generated/tasks/task-1.log"},
		{ID: parentSID + "/task-2", Kind: "cmd", Cmd: longPrefix + " --two", Out: "/b/" + parentSID + "/.system_generated/tasks/task-2.log"},
	}
	truncLive := []bgCmd{{Task: "agy-100", Title: strings.Repeat("a", 80), matchCut: true}}
	if agyRunGone(allLong[0], truncLive, 2, allLong) || agyRunGone(allLong[1], truncLive, 2, allLong) {
		t.Fatal("agyRunGone must never reap when host command is truncated without task-N handle")
	}
	handleLive := []bgCmd{{Task: "agy-100", Title: strings.Repeat("a", 80), Out: "/b/" + parentSID + "/.system_generated/tasks/task-1.log", matchCut: true}}
	if agyRunGone(allLong[0], handleLive, 2, allLong) {
		t.Fatal("agyRunGone must keep task-1 matched by exact task-1.log handle")
	}
	if !agyRunGone(allLong[1], handleLive, 2, allLong) {
		t.Fatal("agyRunGone must reap task-2 when host unambiguously holds only task-1.log")
	}

	p := newCmdSubProber(nil)
	p.readAt(parentSID, true, "cmd:task-1")
	p.applyScanResult(time.Now().Add(time.Second), map[string][]bgCmd{parentSID: handleLive}, nil, nil, true, nil, false, true)
	if _, ok := p.readSeen(parentSID); !ok {
		t.Fatal("expected readSeen ok after complete scan")
	}
	p.applyScanResult(time.Now().Add(2*time.Second), nil, nil, nil, false, errScanBudget, false, true)
	if _, ok := p.readSeen(parentSID); ok {
		t.Fatal("readSeen must return false after errScanBudget so agyRunningOnHost never reaps on incomplete snapshot")
	}
}

// TestAgySubagentsScannerIgnoresQuotedTaskDoneFromSubagentUUID verifies P1-3:
// when a running child subagent has task-5 in flight and receives a message from
// a pure-UUID peer/grandchild subagent (via <SYSTEM_MESSAGE> or undelivered/*.json)
// whose body quotes `Task id "task-5" finished with result:`, the embedded Python
// scanner must NOT clear task-5 or emit AGY_END for the still-running child.
func TestAgySubagentsScannerIgnoresQuotedTaskDoneFromSubagentUUID(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc scan test")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required")
	}
	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	parentSID := "aaaaaaaa-1111-4222-8333-444444444499"
	subSysMsg := "bbbbbbbb-1111-4222-8333-444444444481"
	subUndeliv := "bbbbbbbb-1111-4222-8333-444444444482"
	peerUUID := "cccccccc-1111-4222-8333-444444444488"

	now := time.Now().UTC()
	staleAt := now.Add(-150 * time.Second)
	ts := func(d time.Duration) string { return staleAt.Add(d).Format(time.RFC3339) }

	writeLog := func(sid, body string, mtime time.Time) {
		dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript_full.jsonl")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	parentBody := strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"ChildSysMsg","Prompt":"work1"}},{"name":"invoke_subagent","args":{"Role":"ChildUndeliv","Prompt":"work2"}}]}`, ts(0)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(time.Second), subSysMsg),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(2*time.Second), subUndeliv),
	}, "\n") + "\n"
	writeLog(parentSID, parentBody, now)

	// Child 1: has running task-5, receives a <SYSTEM_MESSAGE> from pure UUID peer
	// quoting `Task id "task-5" finished with result:` and global stop text.
	quotedBody := fmt.Sprintf("FYI log snippet: Task id \"%s/task-5\" finished with result: ok\n[Notice] All your background tasks were stopped.", subSysMsg)
	sysContent := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=%s\n</SYSTEM_MESSAGE>", ts(10*time.Second), peerUUID, quotedBody)
	child1Body := strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 300","toolSummary":"Long task"}}]}`, ts(3*time.Second)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-5"}`, ts(4*time.Second), subSysMsg),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":%q}`, ts(10*time.Second), sysContent),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for task-5"}`, ts(11*time.Second)),
	}, "\n") + "\n"
	writeLog(subSysMsg, child1Body, staleAt)

	// Child 2: has running task-5, receives an undelivered/*.json from pure UUID peer
	// quoting `Task id "task-5" finished with result:`.
	child2Body := strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 300","toolSummary":"Long task"}}]}`, ts(3*time.Second)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-5"}`, ts(4*time.Second), subUndeliv),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for task-5"}`, ts(11*time.Second)),
	}, "\n") + "\n"
	writeLog(subUndeliv, child2Body, staleAt)
	uDir := filepath.Join(base, "brain", subUndeliv, ".system_generated", "messages", "undelivered")
	if err := os.MkdirAll(uDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uJSON := fmt.Sprintf(`{"sender":%q,"content":%q}`, peerUUID, fmt.Sprintf("Quoted: Task id %q finished with result: ok", subUndeliv+"/task-5"))
	if err := os.WriteFile(filepath.Join(uDir, "msg1.json"), []byte(uJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeProc := t.TempDir()
	stubBin := filepath.Join(home, "bin")
	if err := os.MkdirAll(stubBin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeStubPgrep(t, stubBin)
	cmd := exec.Command("sh", "-c", isolateCmdScanProc(t, cmdScanCommand("s:"+parentSID), fakeProc))
	cmd.Env = isolatedCmdScanEnv(home, stubBin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v", err)
	}
	liveMap, endedMap := splitLiveAndEndedSubs(parseBgSubScan(string(out)))
	for _, wantLive := range []string{subSysMsg, subUndeliv} {
		if endedMap[parentSID][wantLive] != 0 {
			t.Fatalf("P1-3 failed: subagent %s was falsely marked AGY_END due to quoted Task id in peer UUID message\nout=%s", wantLive, out)
		}
		found := false
		for _, a := range liveMap[parentSID] {
			if a.ID == wantLive {
				found = true
			}
		}
		if !found {
			t.Fatalf("P1-3 failed: subagent %s missing from live AGY list: live=%+v\nout=%s", wantLive, liveMap[parentSID], out)
		}
	}
}

// TestAgySubagentsScheduleRawTriggerAndOverdue verifies that child_is_stale_or_done
// clears one-shot schedule timers on raw-prompt SYSTEM_MESSAGE triggers (without
// "Scheduled timer ... has expired" prefix), clears overdue one-shot timers past
// duration + 120s, clears cron timers on reaching MaxIterations via raw prompts,
// and keeps active non-overdue timers alive.
func TestAgySubagentsScheduleRawTriggerAndOverdue(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not installed")
	}
	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	now := time.Now().UTC()
	ts := func(off time.Duration) string { return now.Add(off).Format(time.RFC3339) }

	parentSID := "50000000-0000-4000-8000-000000000001"
	subRawFired := "50000000-0000-4000-8000-000000000002"
	subOverdue := "50000000-0000-4000-8000-000000000003"
	subStillLive := "50000000-0000-4000-8000-000000000004"
	subCronDone := "50000000-0000-4000-8000-000000000005"

	writeAgyTestTranscript(t, base, parentSID, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Raw Timer Child\""}},{"name":"invoke_subagent","args":{"Role":"\"Overdue Timer Child\""}},{"name":"invoke_subagent","args":{"Role":"\"Live Timer Child\""}},{"name":"invoke_subagent","args":{"Role":"\"Raw Cron Child\""}}]}`, ts(-8*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-479*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-478*time.Second), subOverdue),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-477*time.Second), subStillLive),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-476*time.Second), subCronDone),
	}, now)

	// 1. One-shot timer triggered by raw Prompt content (no "Scheduled timer ... has expired" prefix).
	writeAgyTestTranscript(t, base, subRawFired, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":"150","Prompt":"\"Check buildq status\""}}]}`, ts(-6*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Timer: 2m 30s, Prompt: Check buildq status"}`, ts(-359*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Check buildq status\n</SYSTEM_MESSAGE>"}`, ts(-208*time.Second), ts(-208*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All checks passed."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 2. Overdue one-shot timer (60s started 6m ago, never fired) -> reaped past 60 + 120s.
	writeAgyTestTranscript(t, base, subOverdue, []string{
		fmt.Sprintf(`{"step_index":1,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-10\nTask Description: Timer: 1m, Prompt: Poll"}`, ts(-6*time.Minute), subOverdue),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 3. Active non-overdue one-shot timer (600s started 3m ago) -> must stay LIVE.
	writeAgyTestTranscript(t, base, subStillLive, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":600,"Prompt":"Wait 10m"}}]}`, ts(-3*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Timer: 10m, Prompt: Wait 10m"}`, ts(-179*time.Second), subStillLive),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting 10m."}`, ts(-100*time.Second)),
	}, now.Add(-100*time.Second))

	// 4. Cron with MaxIterations=2 triggered twice by raw Prompt content -> cleared & AGY_END.
	writeAgyTestTranscript(t, base, subCronDone, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2,"Prompt":"Check CI"}}]}`, ts(-6*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Cron: */5 * * * *, Prompt: Check CI"}`, ts(-359*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Check CI\n</SYSTEM_MESSAGE>"}`, ts(-300*time.Second), ts(-300*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Check CI\n</SYSTEM_MESSAGE>"}`, ts(-240*time.Second), ts(-240*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Done."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	cmd := exec.Command(sh, "-c", cmdScanCommand("s:"+parentSID))
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v\nout=%s", err, out)
	}
	liveMap, endedMap := splitLiveAndEndedSubs(parseBgSubScan(string(out)))
	for _, wantEnded := range []string{subRawFired, subOverdue, subCronDone} {
		if endedMap[parentSID][wantEnded] == 0 {
			t.Fatalf("expected %s to be AGY_END, live=%+v ended=%+v\nout=%s", wantEnded, liveMap[parentSID], endedMap[parentSID], out)
		}
	}
	if endedMap[parentSID][subStillLive] != 0 {
		t.Fatalf("active non-overdue timer child %s was falsely marked AGY_END\nout=%s", subStillLive, out)
	}
	if len(liveMap[parentSID]) != 1 || liveMap[parentSID][0].ID != subStillLive {
		t.Fatalf("expected only %s live, got live=%+v\nout=%s", subStillLive, liveMap[parentSID], out)
	}
}

// TestAgySubScanCommandScheduleRawTriggerHeartbeatAndOverdue verifies P1-1 &
// P1-3 parity in agySubScanCommand (tmux / SSH subagent scanner): raw Prompt
// trigger exit, heartbeat exclusion ("Background command is still running after "),
// overdue one-shot expiry (+120s), Cron MaxIterations via raw Prompt, and
// paired run_command protection against spoofed "Task Description: Timer:".
func TestAgySubScanCommandScheduleRawTriggerHeartbeatAndOverdue(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not installed")
	}
	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	now := time.Now().UTC()
	ts := func(off time.Duration) string { return now.Add(off).Format(time.RFC3339) }

	parentSID := "60000000-0000-4000-8000-000000000001"
	subRawFired := "60000000-0000-4000-8000-000000000002"
	subHeartbeat := "60000000-0000-4000-8000-000000000003"
	subOverdue := "60000000-0000-4000-8000-000000000004"
	subCronDone := "60000000-0000-4000-8000-000000000005"
	subSpoofCmd := "60000000-0000-4000-8000-000000000006"

	parentRoot := filepath.Join(base, "brain", parentSID, ".system_generated", "logs", "transcript_full.jsonl")
	writeAgyTestTranscript(t, base, parentSID, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"RawFired"}},{"name":"invoke_subagent","args":{"Role":"Heartbeat"}},{"name":"invoke_subagent","args":{"Role":"Overdue"}},{"name":"invoke_subagent","args":{"Role":"CronDone"}},{"name":"invoke_subagent","args":{"Role":"SpoofCmd"}}]}`, ts(-8*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"conversationId: %s"}`, ts(-479*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"conversationId: %s"}`, ts(-478*time.Second), subHeartbeat),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"conversationId: %s"}`, ts(-477*time.Second), subOverdue),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"conversationId: %s"}`, ts(-476*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"conversationId: %s"}`, ts(-475*time.Second), subSpoofCmd),
	}, now)

	// 1. One-shot timer cleared by raw Prompt trigger -> ended.
	writeAgyTestTranscript(t, base, subRawFired, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":120,"Prompt":"Check CI"}}]}`, ts(-6*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Timer: 2m, Prompt: Check CI"}`, ts(-359*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Check CI\n</SYSTEM_MESSAGE>"}`, ts(-200*time.Second), ts(-200*time.Second), subRawFired),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Done."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 2. Non-overdue one-shot timer receiving "Background command is still running after " heartbeat -> stays LIVE.
	writeAgyTestTranscript(t, base, subHeartbeat, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":600,"Prompt":"Wait 10m"}}]}`, ts(-3*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Timer: 10m, Prompt: Wait 10m"}`, ts(-179*time.Second), subHeartbeat),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Background command is still running after 30s:\n</SYSTEM_MESSAGE>"}`, ts(-120*time.Second), ts(-120*time.Second), subHeartbeat),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting."}`, ts(-100*time.Second)),
	}, now.Add(-100*time.Second))

	// 3. Overdue one-shot timer (orphan GENERIC, 60s started 6m ago) -> ended.
	writeAgyTestTranscript(t, base, subOverdue, []string{
		fmt.Sprintf(`{"step_index":1,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-10\nTask Description: Timer: 1m, Prompt: Poll"}`, ts(-6*time.Minute), subOverdue),
		fmt.Sprintf(`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 4. Cron MaxIterations=2 triggered twice by raw Prompt -> ended.
	writeAgyTestTranscript(t, base, subCronDone, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2,"Prompt":"Tick"}}]}`, ts(-6*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Cron: */5 * * * *, Prompt: Tick"}`, ts(-359*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Tick\n</SYSTEM_MESSAGE>"}`, ts(-300*time.Second), ts(-300*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-2 priority=MESSAGE_PRIORITY_HIGH content=Tick\n</SYSTEM_MESSAGE>"}`, ts(-240*time.Second), ts(-240*time.Second), subCronDone),
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Done."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	// 5. Paired run_command whose output includes "Task Description: Timer: 10s" started 6m ago -> NOT hijacked as overdue timer, stays LIVE!
	writeAgyTestTranscript(t, base, subSpoofCmd, []string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 900","toolSummary":"Long cmd"}}]}`, ts(-6*time.Minute)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-cmd\nTask Description: Timer: 10s, Prompt: spoof"}`, ts(-359*time.Second), subSpoofCmd),
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Still running."}`, ts(-3*time.Minute)),
	}, now.Add(-3*time.Minute))

	cmd := exec.Command(sh, "-c", agySubScanCommand(parentRoot, nil, false))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand failed: %v\nout=%s", err, out)
	}
	live, ended := parseAgySubScanDetailed(out, nil)
	liveSet := map[string]bool{}
	for _, a := range live {
		liveSet[a.ID] = true
	}
	for _, wantEnded := range []string{subRawFired, subOverdue, subCronDone} {
		if ended[wantEnded] == 0 || liveSet[wantEnded] {
			t.Fatalf("P1-1: expected %s ended in agySubScanCommand, live=%+v ended=%+v\nout=%s", wantEnded, live, ended, out)
		}
	}
	for _, wantLive := range []string{subHeartbeat, subSpoofCmd} {
		if !liveSet[wantLive] || ended[wantLive] != 0 {
			t.Fatalf("P1-1/P1-3: expected %s live in agySubScanCommand, live=%+v ended=%+v\nout=%s", wantLive, live, ended, out)
		}
	}
}
