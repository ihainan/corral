package web

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
