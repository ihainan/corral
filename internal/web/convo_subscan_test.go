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
)

var oldTime = time.Now().Add(-3 * time.Hour)

// subScanWrite: a subagent's log, with what its first row says and how it ends.
func subScanWrite(t *testing.T, dir, id string, depth int, what string, rows ...string) {
	t.Helper()
	m, _ := json.Marshal(map[string]any{"description": what, "spawnDepth": depth})
	if err := os.WriteFile(filepath.Join(dir, "agent-"+id+".meta.json"), m, 0o600); err != nil {
		t.Fatal(err)
	}
	var b []byte
	for _, r := range rows {
		b = append(append(b, r...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-"+id+".jsonl"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	subFirst  = `{"parentUuid":null,"type":"user","message":{"role":"user","content":"去查"},"uuid":"u0","timestamp":"2026-11-06T01:23:59.373Z"}`
	subAtWork = `{"message":{"model":"m","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./...","description":"跑测试"}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"cache_read_input_tokens":1000,"cache_creation_input_tokens":20,"output_tokens":6}},"type":"assistant","uuid":"a1","timestamp":"2026-11-06T01:24:00.000Z"}`
	subHandBk = `{"message":{"model":"m","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"SubagentHandback","input":{"result":"done"}}],"stop_reason":"tool_use"},"type":"assistant","uuid":"a2","timestamp":"2026-11-06T01:25:00.000Z"}`
	subResult = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]},"uuid":"u2","timestamp":"2026-11-06T01:25:01.000Z"}`
	subAnswer = `{"message":{"model":"m","role":"assistant","content":[{"type":"text","text":"好了"}],"stop_reason":"end_turn"},"type":"assistant","uuid":"a3","timestamp":"2026-11-06T01:26:00.000Z"}`
)

// Run on a shell as the host's: those at work are told, with (detail) their
// call and what they carry; those ended, by handback or a last answer, are
// not; nor one untouched for long, nor a link, nor a name not a log's.
func TestSubScan(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "subagents")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	subScanWrite(t, dir, "aaaaaaaa1", 1, "直接的", subFirst, subAtWork)
	subScanWrite(t, dir, "aaaaaaaa2", 2, "派生的", subFirst, subAtWork)
	subScanWrite(t, dir, "aaaaaaaa3", 2, "交回了", subFirst, subAtWork, subHandBk, subResult)
	subScanWrite(t, dir, "aaaaaaaa4", 1, "答完了", subFirst, subAtWork, subAnswer)
	subScanWrite(t, dir, "aaaaaaaa5", 2, "早没动静", subFirst, subAtWork)
	subScanWrite(t, dir, "aaaaaaaa7", 2, "又接着做", subFirst, subAtWork, subHandBk, subResult, subAtWork)
	if err := os.Chtimes(filepath.Join(dir, "agent-aaaaaaaa5.jsonl"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "agent-aaaaaaaa1.jsonl"), filepath.Join(dir, "agent-aaaaaaaa6.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-bad name.jsonl"), []byte(subFirst+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(detail bool) map[string]subScanAgent {
		t.Helper()
		out, err := exec.Command("sh", "-c", subScanCommand(home, detail)).Output()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]subScanAgent{}
		for _, a := range parseSubScan(out) {
			got[a.ID] = a
		}
		return got
	}
	brief := run(false)
	if len(brief) != 3 || brief["aaaaaaaa1"].Depth != 1 || brief["aaaaaaaa2"].Depth != 2 || brief["aaaaaaaa7"].What != "又接着做" {
		t.Fatalf("those at work: %+v", brief)
	}
	if a := brief["aaaaaaaa2"]; a.What != "派生的" || a.Time != "2026-11-06T01:23:59.373Z" || a.Tool != nil || a.Tokens != 0 {
		t.Errorf("brief: %+v", a)
	}
	full := run(true)
	a := full["aaaaaaaa1"]
	if a.Tool == nil || a.Tool.Name != "Bash" || a.Tool.Title != "跑测试" || a.Tool.Done || a.Tokens != 1030 {
		t.Errorf("detail: %+v %+v", a, a.Tool)
	}

	// (A link in the session's folder's place: nothing.)
	link := filepath.Join(t.TempDir(), "s")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", subScanCommand(link, false)).Output()
	if err != nil || len(parseSubScan(out)) != 0 {
		t.Errorf("through a link: %v %q", err, out)
	}
	// (No such folder: nothing, not an error.)
	if out, err := exec.Command("sh", "-c", subScanCommand(filepath.Join(home, "none"), true)).Output(); err != nil || len(parseSubScan(out)) != 0 {
		t.Errorf("no folder: %v %q", err, out)
	}
}

// However many are at work and however long their rows, a scan fits what it may print.
func TestSubScanFits(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "subagents")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	big := strings.Replace(subAtWork, "go test ./...", strings.Repeat("x", 70<<10), 1)
	for i := 0; i < subScanMax; i++ {
		subScanWrite(t, dir, fmt.Sprintf("dddddd%03d", i), 2, "长的", subFirst, big)
	}
	out, err := exec.Command("sh", "-c", subScanCommand(home, true)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > subScanOutMax {
		t.Errorf("printed %d, may %d", len(out), subScanOutMax)
	}
	if n := len(parseSubScan(out)); n != subScanMax {
		t.Errorf("%d found", n)
	}
}

// Those asking at once share one scan, each with its answer.
func TestSubScanJoin(t *testing.T) {
	var c subScanSeen
	a, first := c.join("k")
	b, second := c.join("k")
	if !first || second || a != b {
		t.Fatalf("%v %v", first, second)
	}
	c.leave("k")
	if _, again := c.join("k"); !again {
		t.Error("over: a new one")
	}
}

func TestAgySubScanSingularKillGlobalStopAndOutOfOrderError(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	base := t.TempDir()
	parentSID := "11111111-2222-4333-8444-555555555500"
	subA := "11111111-2222-4333-8444-555555555501"
	subB := "11111111-2222-4333-8444-555555555502"
	subC := "11111111-2222-4333-8444-555555555503"
	writeLog := func(sid string, lines ...string) string {
		t.Helper()
		dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript_full.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	nowTS := time.Now().UTC().Format(time.RFC3339)
	childActive := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>work</USER_REQUEST>"}`, nowTS)
	writeLog(subA, childActive)
	writeLog(subB, childActive)
	writeLog(subC, childActive)

	// 1. Out-of-order invalid-arg error must NOT mispair invoke_subagent; singular ConversationId kill ends subA.
	parentLog := writeLog(parentSID,
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub A","Prompt":"A"}},{"name":"read_file","args":{}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"ERROR","created_at":%q,"error":"Incorrect argument format for tool read_file: missing Path","content":""}`, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subA),
		fmt.Sprintf(`{"step_index":4,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub B","Prompt":"B"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":5,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subB),
		fmt.Sprintf(`{"step_index":6,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"kill","ConversationId":%q}}]}`, nowTS, subA),
		fmt.Sprintf(`{"step_index":7,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed 1 subagent."}`, nowTS),
	)
	out, err := exec.Command("sh", "-c", agySubScanCommand(parentLog, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand failed: %v\nout=%s", err, out)
	}
	going, ended := parseAgySubScanDetailed(out, nil)
	if len(going) != 1 || going[0].ID != subB || going[0].What != "Sub B" {
		t.Fatalf("going = %+v, want only subB", going)
	}
	if _, ok := ended[subA]; !ok {
		t.Fatalf("subA not marked ended after singular ConversationId kill: ended=%+v", ended)
	}

	// 2. Global stop notice ends all live subagents.
	parentLog2 := writeLog(parentSID,
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub C","Prompt":"C"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subC),
		fmt.Sprintf(`{"step_index":3,"type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
	)
	out2, err := exec.Command("sh", "-c", agySubScanCommand(parentLog2, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand global stop failed: %v\nout=%s", err, out2)
	}
	going2, ended2 := parseAgySubScanDetailed(out2, nil)
	if len(going2) != 0 {
		t.Fatalf("global stop left live subagents: %+v", going2)
	}
	if _, ok := ended2[subC]; !ok {
		t.Fatalf("subC not ended after global stop notice: ended=%+v", ended2)
	}
}

func TestAgySubScanQuotedGlobalStopAndChildTimers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	base := t.TempDir()
	parentSID := "22222222-2222-4333-8444-555555555500"
	subA := "22222222-2222-4333-8444-555555555501"
	subB := "22222222-2222-4333-8444-555555555502"
	subRewritten := "22222222-2222-4333-8444-555555555503"
	subExpired := "22222222-2222-4333-8444-555555555504"
	subCronDone := "22222222-2222-4333-8444-555555555505"
	subTimerCond := "22222222-2222-4333-8444-555555555506"
	subQuotedStop := "22222222-2222-4333-8444-555555555507"

	writeLog := func(sid string, ageSec int, lines ...string) string {
		t.Helper()
		dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript_full.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if ageSec > 0 {
			mt := time.Now().Add(-time.Duration(ageSec) * time.Second)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	nowTS := time.Now().UTC().Format(time.RFC3339)

	// Active children for P1-1 parent test.
	writeLog(subA, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>a</USER_REQUEST>"}`, nowTS))
	writeLog(subB, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>b</USER_REQUEST>"}`, nowTS))

	// Child 1 (P2-10): rewritten schedule GENERIC ("Timer cancelled early:" / status DONE) must not stick in bg_ids.
	writeLog(subRewritten, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":60,"Prompt":"wait"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Tool is running as a background task with task id: conv-r/task-1\nTimer cancelled early: wakeup arrived"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done."}`, nowTS),
	)

	// Child 2 (P2-10): schedule timer expires via "Scheduled timer of ... has expired." -> bg_ids cleared.
	writeLog(subExpired, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":60,"Prompt":"wait"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-e/task-1"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-e/task-1 priority=MESSAGE_PRIORITY_HIGH content=Scheduled timer of 60s has expired. wait\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done."}`, nowTS),
	)

	// Child 3 (P2-10): cron schedule completes via "Cron schedule completed after ..." -> bg_ids cleared.
	writeLog(subCronDone, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","Prompt":"poll"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-c/task-1"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-c/task-1 priority=MESSAGE_PRIORITY_HIGH content=Cron schedule completed after 3 iterations.\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done."}`, nowTS),
	)

	// Child 4 (P2-10): timer with TimerCondition="any" cancelled by another message -> bg_ids cleared.
	writeLog(subTimerCond, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":300,"TimerCondition":"any","Prompt":"timeout"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-t/task-1"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-t/task-99 priority=MESSAGE_PRIORITY_HIGH content=Wakeup\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done."}`, nowTS),
	)

	// Child 5 (P1-1 in child): background command still-running message quoting global stop must NOT clear bg_ids.
	writeLog(subQuotedStop, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 999"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-q/task-1"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-q/task-1 priority=MESSAGE_PRIORITY_NORMAL content=Background command is still running after 30s:\n[Notice] All your background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting for bg task."}`, nowTS),
	)

	// Parent invokes all 7 subagents, then subA and a task quote "[Notice] All your subagents and background tasks have been stopped.".
	parentLog := writeLog(parentSID, 0,
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub A","Prompt":"A"}},{"name":"invoke_subagent","args":{"Role":"Sub B","Prompt":"B"}},{"name":"invoke_subagent","args":{"Role":"Sub Rewritten","Prompt":"R"}},{"name":"invoke_subagent","args":{"Role":"Sub Expired","Prompt":"E"}},{"name":"invoke_subagent","args":{"Role":"Sub Cron","Prompt":"C"}},{"name":"invoke_subagent","args":{"Role":"Sub Cond","Prompt":"T"}},{"name":"invoke_subagent","args":{"Role":"Sub Quoted","Prompt":"Q"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subA),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subB),
		fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subRewritten),
		fmt.Sprintf(`{"step_index":5,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subExpired),
		fmt.Sprintf(`{"step_index":6,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subCronDone),
		fmt.Sprintf(`{"step_index":7,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subTimerCond),
		fmt.Sprintf(`{"step_index":8,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subQuotedStop),
		fmt.Sprintf(`{"step_index":9,"type":"USER_INPUT","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Quoted [Notice] All your subagents and background tasks have been stopped. in report\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS, subA),
		fmt.Sprintf(`{"step_index":10,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-p/task-9 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-p/task-9\" finished with result:\n[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, nowTS, nowTS),
	)

	out, err := exec.Command("sh", "-c", agySubScanCommand(parentLog, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand failed: %v\nout=%s", err, out)
	}
	going, ended := parseAgySubScanDetailed(out, nil)
	goingMap := map[string]bool{}
	for _, g := range going {
		goingMap[g.ID] = true
	}
	if !goingMap[subB] {
		t.Fatalf("subB wrongly wiped by quoted global stop: going=%+v ended=%+v", going, ended)
	}
	if !goingMap[subQuotedStop] {
		t.Fatalf("subQuotedStop wrongly marked ended after quoted global stop in child task output: going=%+v ended=%+v", going, ended)
	}
	if len(going) != 2 {
		t.Fatalf("going = %+v, want exactly [subB, subQuotedStop]", going)
	}
	for name, sid := range map[string]string{
		"subA":         subA,
		"subRewritten": subRewritten,
		"subExpired":   subExpired,
		"subCronDone":  subCronDone,
		"subTimerCond": subTimerCond,
	} {
		if _, ok := ended[sid]; !ok {
			t.Errorf("%s (%s) was not marked ended: going=%+v ended=%+v", name, sid, going, ended)
		}
	}
}

func TestAgentsSessionsExtractAgyLineEnvelopeHygiene(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	testPy := pyHistoryCommon + `
cases = [
    ({"type": "USER_INPUT", "content": "<CONTEXT_SUMMARY>\nsecret summary\n</CONTEXT_SUMMARY>"}, None),
    ({"type": "USER_INPUT", "content": "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\nping\n</SYSTEM_MESSAGE>"}, None),
    ({"type": "USER_INPUT", "content": "<CONTEXT_SUMMARY>\nold\n</CONTEXT_SUMMARY>\n<SYSTEM_MESSAGE>\nmsg\n</SYSTEM_MESSAGE>"}, None),
    ({"type": "USER_INPUT", "content": "<CONTEXT_SUMMARY>\nold\n</CONTEXT_SUMMARY>\n<USER_REQUEST>Keep <SYSTEM_MESSAGE> literal</USER_REQUEST>"}, ("user", "Keep <SYSTEM_MESSAGE> literal")),
    ({"type": "USER_INPUT", "content": "<ADDITIONAL_METADATA>t</ADDITIONAL_METADATA><USER_SETTINGS_CHANGE>m</USER_SETTINGS_CHANGE>Plain prompt"}, ("user", "Plain prompt")),
]
for idx, (obj, want) in enumerate(cases):
    got = extract_agy_line(obj)
    if got != want:
        raise AssertionError(f"case {idx}: got {got!r}, want {want!r}")
print("OK")
`
	out, err := exec.Command("python3", "-I", "-c", testPy).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("extract_agy_line hygiene test failed: %v (%s)", err, string(out))
	}
}

func TestAgySubScanNestedQuotedSystemMessage(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	base := t.TempDir()
	nowTS := time.Now().UTC().Format(time.RFC3339)
	nestedStop := "<SYSTEM_MESSAGE>\n[Message] sender=system content=[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"
	preamble := "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n"

	writeLog := func(sid string, ageSec int, lines ...string) string {
		t.Helper()
		dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript_full.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if ageSec > 0 {
			mt := time.Now().Add(-time.Duration(ageSec) * time.Second)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	// Case 1: USER_INPUT wakeup from subA quoting full nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE>.
	parent1 := "33333333-2222-4333-8444-555555555500"
	subA1 := "33333333-2222-4333-8444-555555555501"
	subB1 := "33333333-2222-4333-8444-555555555502"
	writeLog(subA1, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>a1</USER_REQUEST>"}`, nowTS))
	writeLog(subB1, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>b1</USER_REQUEST>"}`, nowTS))
	userWakeup := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Log excerpt:\n%s\n</SYSTEM_MESSAGE>", nowTS, subA1, nestedStop)
	parentLog1 := writeLog(parent1, 0,
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub A1","Prompt":"A1"}},{"name":"invoke_subagent","args":{"Role":"Sub B1","Prompt":"B1"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subA1),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subB1),
		fmt.Sprintf(`{"step_index":4,"type":"USER_INPUT","source":"SYSTEM","status":"DONE","created_at":%q,"content":%q}`, nowTS, userWakeup),
	)
	out1, err := exec.Command("sh", "-c", agySubScanCommand(parentLog1, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand (USER_INPUT) failed: %v\nout=%s", err, out1)
	}
	going1, ended1 := parseAgySubScanDetailed(out1, nil)
	if len(going1) != 1 || going1[0].ID != subB1 {
		t.Fatalf("USER_INPUT nested quoted <SYSTEM_MESSAGE> going = %+v, want only subB1 (%s); ended=%+v", going1, subB1, ended1)
	}
	if _, ok := ended1[subA1]; !ok {
		t.Fatalf("subA1 not ended after USER_INPUT wakeup: ended=%+v", ended1)
	}

	// Case 2: SYSTEM_MESSAGE step from subA2 + background command completion quoting nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE>,
	// plus child log with still-running task quoting nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE>.
	parent2 := "44444444-2222-4333-8444-555555555500"
	subA2 := "44444444-2222-4333-8444-555555555501"
	subB2 := "44444444-2222-4333-8444-555555555502"
	subChildNested := "44444444-2222-4333-8444-555555555503"
	writeLog(subA2, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>a2</USER_REQUEST>"}`, nowTS))
	writeLog(subB2, 0, fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>b2</USER_REQUEST>"}`, nowTS))
	childStillRunning := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-c2/task-1 priority=MESSAGE_PRIORITY_NORMAL content=Background command is still running after 30s:\n%s\n</SYSTEM_MESSAGE>", nowTS, nestedStop)
	writeLog(subChildNested, 120,
		fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 999"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-c2/task-1"}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":%q}`, nowTS, childStillRunning),
		fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting."}`, nowTS),
	)
	sysWakeup := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Log excerpt:\n%s\n</SYSTEM_MESSAGE>", nowTS, subA2, nestedStop)
	taskWakeup := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-p2/task-9 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-p2/task-9\" finished with result:\n%s\nCommand exited with code 0.\n</SYSTEM_MESSAGE>", nowTS, nestedStop)
	parentLog2 := writeLog(parent2, 0,
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Sub A2","Prompt":"A2"}},{"name":"invoke_subagent","args":{"Role":"Sub B2","Prompt":"B2"}},{"name":"invoke_subagent","args":{"Role":"Sub Child","Prompt":"C"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subA2),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subB2),
		fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, subChildNested),
		fmt.Sprintf(`{"step_index":5,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":%q}`, nowTS, sysWakeup),
		fmt.Sprintf(`{"step_index":6,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":%q,"content":%q}`, nowTS, taskWakeup),
	)
	out2, err := exec.Command("sh", "-c", agySubScanCommand(parentLog2, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand (SYSTEM_MESSAGE) failed: %v\nout=%s", err, out2)
	}
	going2, ended2 := parseAgySubScanDetailed(out2, nil)
	goingMap2 := map[string]bool{}
	for _, g := range going2 {
		goingMap2[g.ID] = true
	}
	if !goingMap2[subB2] || !goingMap2[subChildNested] || len(going2) != 2 {
		t.Fatalf("SYSTEM_MESSAGE nested quoted <SYSTEM_MESSAGE> going = %+v, want [subB2, subChildNested]; ended=%+v", going2, ended2)
	}
	if _, ok := ended2[subA2]; !ok {
		t.Fatalf("subA2 not ended after SYSTEM_MESSAGE wakeup: ended=%+v", ended2)
	}
}

// TestSubScanAgySendMessageParentAndPeer verifies Bug 1 in both convo_subscan.go
// (agySubScanCommand) and herdr_bgcmd.go (cmdScanCommand):
//  1. A subagent calling send_message back to its own parent (whether step 0 is
//     USER_INPUT wrapping <SYSTEM_MESSAGE> or SYSTEM_MESSAGE, and even when the
//     prompt body mentions <USER_REQUEST>) must NEVER treat its parent as a
//     running child subagent.
//  2. A subagent calling send_message to a sibling peer (whose initial sender
//     is the parent, not this subagent) must NEVER treat the peer as a child.
//  3. A parent calling send_message to a true child whose invoke_subagent
//     scrolled past the 512 KiB tail window (including a child with an
//     oversized >64 KiB initial step-0 prompt) STILL tracks that child as live.
//  4. A conversation calling send_message to an unrelated user-started root
//     conversation (<USER_REQUEST>) must NOT treat it as a child.
func TestSubScanAgySendMessageParentAndPeer(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")

	parentSID := "55555555-0168-4c70-bc2c-1d9c8c4980e7"
	subSID := "55555555-1111-4222-8333-444444444441"
	subSysStep0SID := "55555555-1111-4222-8333-444444444442"
	peerSID := "55555555-1111-4222-8333-444444444443"
	oldChildSID := "55555555-1111-4222-8333-444444444444"
	oldChildBigSID := "55555555-1111-4222-8333-444444444445"
	unrelatedRootSID := "55555555-1111-4222-8333-444444444446"

	writeLog := func(sid string, lines ...string) string {
		t.Helper()
		dir := filepath.Join(base, "brain", sid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "transcript.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	runCmdScan := func(sid string) ([]bgAgent, map[string]int64) {
		t.Helper()
		cmd := exec.Command("sh", "-c", cmdScanCommand("s:"+sid))
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cmdScanCommand(%s) failed: %v\nout=%s", sid, err, out)
		}
		live, ended := splitLiveAndEndedSubs(parseBgSubScan(string(out)))
		return live[sid], ended[sid]
	}

	nowTS := time.Now().UTC().Format(time.RFC3339)
	preamble := "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n"

	// Active parent conversation (started by user <USER_REQUEST>), with an
	// active pending tool call so if misclassified as a child it would look "running".
	// Also test long-transcript >512 KiB tail where invoke_subagent for oldChildSID
	// and oldChildBigSID scrolled past the tail, followed by send_message to both
	// AND send_message to unrelatedRootSID.
	var parentLines []string
	parentLines = append(parentLines,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>Coordinate work</USER_REQUEST>"}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"Old Worker","Prompt":"Go"}}]}`, nowTS),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, nowTS, oldChildSID),
	)
	// Pad >560 KiB so step 1-2 scroll completely out of the 512 KiB tail window.
	padChunk := strings.Repeat("x", 16*1024)
	for i := 0; i < 36; i++ {
		parentLines = append(parentLines, fmt.Sprintf(`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`, 10+i, nowTS, padChunk))
	}
	parentLines = append(parentLines,
		fmt.Sprintf(`{"step_index":100,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"Follow up 1"}},{"name":"send_message","args":{"Recipient":%q,"Message":"Follow up 2"}},{"name":"send_message","args":{"Recipient":%q,"Message":"Unrelated"}}]}`, nowTS, oldChildSID, oldChildBigSID, unrelatedRootSID),
		fmt.Sprintf(`{"step_index":101,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
		fmt.Sprintf(`{"step_index":102,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
		fmt.Sprintf(`{"step_index":103,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
		fmt.Sprintf(`{"step_index":104,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}}]}`, nowTS),
	)
	parentLog := writeLog(parentSID, parentLines...)

	// Active sibling peer (spawned by parentSID).
	writeLog(peerSID,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":%q}`, nowTS, preamble+fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Peer work\n</SYSTEM_MESSAGE>", nowTS, parentSID)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/p.go"}}]}`, nowTS),
	)

	// Active old child (spawned by parentSID >512 KiB earlier, step 0 USER_INPUT with <SYSTEM_MESSAGE>).
	writeLog(oldChildSID,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":%q}`, nowTS, preamble+fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Long task mentioning <USER_REQUEST> in body\n</SYSTEM_MESSAGE>", nowTS, parentSID)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/c.go"}}]}`, nowTS),
	)

	// Active old child with oversized >64 KiB initial step-0 prompt (still has sender=parentSID near start).
	bigBody := "Huge prompt " + strings.Repeat("y", 70*1024)
	writeLog(oldChildBigSID,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":%q}`, nowTS, preamble+fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>", nowTS, parentSID, bigBody)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/c2.go"}}]}`, nowTS),
	)

	// Active unrelated user-started root conversation.
	writeLog(unrelatedRootSID,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>Unrelated root session</USER_REQUEST>"}`, nowTS),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/u.go"}}]}`, nowTS),
	)

	// Subagent 1 (production repro): step 0 USER_INPUT wrapping <SYSTEM_MESSAGE>
	// (with <USER_REQUEST> mentioned in its task description!), sends report to
	// parentSID and also messages sibling peerSID, then finishes.
	subLog := writeLog(subSID,
		fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","created_at":%q,"content":%q}`, nowTS, preamble+fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Note: root chats use <USER_REQUEST>\n</SYSTEM_MESSAGE>", nowTS, parentSID)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"Done, reporting back to parent"}},{"name":"send_message","args":{"Recipient":%q,"Message":"FYI sibling"}}]}`, nowTS, parentSID, peerSID),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
		fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
		fmt.Sprintf(`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"All done."}`, nowTS),
	)

	// Subagent 2: step 0 type == SYSTEM_MESSAGE directly, sends report to parentSID.
	subSysLog := writeLog(subSysStep0SID,
		fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`, nowTS, fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Direct sys step 0\n</SYSTEM_MESSAGE>", nowTS, parentSID)),
		fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"Finished"}}]}`, nowTS, parentSID),
		fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, nowTS),
	)

	// Assert 1 & 2 (convo_subscan.go): subagent sending to parent/peer reports 0 running subagents.
	outSub, err := exec.Command("sh", "-c", agySubScanCommand(subLog, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand(subLog) failed: %v\nout=%s", err, outSub)
	}
	goingSub, _ := parseAgySubScanDetailed(outSub, nil)
	if len(goingSub) != 0 {
		t.Fatalf("subagent send_message to parent/peer misclassified as running subagents: %+v", goingSub)
	}

	// Assert 1b (convo_subscan.go): step 0 SYSTEM_MESSAGE subagent sending to parent reports 0 running subagents.
	outSubSys, err := exec.Command("sh", "-c", agySubScanCommand(subSysLog, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand(subSysLog) failed: %v\nout=%s", err, outSubSys)
	}
	goingSubSys, _ := parseAgySubScanDetailed(outSubSys, nil)
	if len(goingSubSys) != 0 {
		t.Fatalf("SYSTEM_MESSAGE step-0 subagent send_message to parent misclassified: %+v", goingSubSys)
	}

	// Assert 1 & 2 (herdr_bgcmd.go): cmdScanCommand reports 0 running subagents for both subagents.
	if live, _ := runCmdScan(subSID); len(live) != 0 {
		t.Fatalf("cmdScanCommand(subSID) misclassified parent/peer as running subagents: %+v", live)
	}
	if live, _ := runCmdScan(subSysStep0SID); len(live) != 0 {
		t.Fatalf("cmdScanCommand(subSysStep0SID) misclassified parent as running subagent: %+v", live)
	}

	// Assert 3 & 4 (convo_subscan.go): parent's send_message reactivates BOTH oldChildSID and
	// oldChildBigSID (scrolled past 512 KiB tail, even with knownSpecs=nil), while ignoring unrelatedRootSID.
	outParent, err := exec.Command("sh", "-c", agySubScanCommand(parentLog, nil, false)).CombinedOutput()
	if err != nil {
		t.Fatalf("agySubScanCommand(parentLog) failed: %v\nout=%s", err, outParent)
	}
	goingParent, _ := parseAgySubScanDetailed(outParent, nil)
	gotParent := map[string]bool{}
	for _, g := range goingParent {
		gotParent[g.ID] = true
	}
	if len(goingParent) != 2 || !gotParent[oldChildSID] || !gotParent[oldChildBigSID] || gotParent[unrelatedRootSID] {
		t.Fatalf("agySubScanCommand(parentLog) going = %+v, want only [oldChildSID, oldChildBigSID]", goingParent)
	}

	// Assert 3 & 4 (herdr_bgcmd.go): cmdScanCommand matches identical behavior for parent.
	liveParent, _ := runCmdScan(parentSID)
	gotCmdParent := map[string]bool{}
	for _, g := range liveParent {
		gotCmdParent[g.ID] = true
	}
	if len(liveParent) != 2 || !gotCmdParent[oldChildSID] || !gotCmdParent[oldChildBigSID] || gotCmdParent[unrelatedRootSID] {
		t.Fatalf("cmdScanCommand(parentSID) live = %+v, want only [oldChildSID, oldChildBigSID]", liveParent)
	}
}
