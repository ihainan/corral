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
