package convo

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAgyBasicTurnAndTools(t *testing.T) {
	p := New("agy")
	ag, ok := p.(*Agy)
	if !ok {
		t.Fatalf("New(\"agy\") returned %T, want *Agy", p)
	}
	if ag.Status() != "" {
		t.Fatalf("initial status = %q, want empty", ag.Status())
	}

	lines := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T08:31:12Z","content":"<USER_REQUEST>\nFix the bug\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-11-20T16:31:12+08:00.\n</ADDITIONAL_METADATA>","media":[{"mime_type":"image/jpeg","uri":"/home/u/.gemini/antigravity-cli/brain/abc/.user_uploaded/img0.jpg"}]}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:31:15Z","model":"gemini-4-neon-high","input_tokens":1200,"cache_read_tokens":48800,"output_tokens":320,"thinking":"Let me inspect the file and run tests.","content":"I will check the code first.","tool_calls":[{"name":"read_file","args":{"Path":"/repo/main.go","StartLine":1,"EndLine":50}},{"name":"run_command","args":{"CommandLine":"go test ./...","toolSummary":"Run Go tests","WaitMsBeforeAsync":5000}}]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T08:31:16Z","content":"Created At: 2026-11-20T16:31:15+08:00\nCompleted At: 2026-11-20T16:31:16+08:00\npackage main\nfunc main() {}"}`,
		`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T08:31:17Z","content":"Created At: 2026-11-20T16:31:16+08:00\nCompleted At: 2026-11-20T16:31:17+08:00\nCommand exited with code 1.\nFAIL"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:31:20Z","model":"gemini-4-neon-high","input_tokens":1500,"cache_read_tokens":50000,"output_tokens":180,"content":"All done."}`,
	}, "\n") + "\n"

	ag.Feed([]byte(lines))

	if ag.Status() != "idle" {
		t.Fatalf("status = %q, want idle", ag.Status())
	}
	if ag.Title() != "Fix the bug" {
		t.Fatalf("title = %q, want Fix the bug", ag.Title())
	}
	meta := ag.Meta()
	if meta.Model != "gemini-4-neon-high" || meta.Effort != "high" {
		t.Fatalf("meta model/effort = %q/%q", meta.Model, meta.Effort)
	}
	if meta.Window != 1_000_000 || meta.WindowBy != "model" {
		t.Fatalf("meta window = %d (%q), want 1000000 (model)", meta.Window, meta.WindowBy)
	}
	if meta.Context != 51500 {
		t.Fatalf("meta context = %d, want 51500", meta.Context)
	}
	if meta.Answer == nil || meta.Answer.Out != 180 {
		t.Fatalf("meta answer = %+v, want Out=180", meta.Answer)
	}

	entries := ag.Since(0)
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}
	// Entry 0: User input + image
	if entries[0].Role != RoleUser || len(entries[0].Parts) != 2 {
		t.Fatalf("entry 0 = %+v", entries[0])
	}
	if entries[0].Parts[0].Text != "Fix the bug" {
		t.Fatalf("user text = %q", entries[0].Parts[0].Text)
	}
	if entries[0].Parts[1].Kind != KindImage || !strings.HasSuffix(entries[0].Parts[1].Path, "/img0.jpg") {
		t.Fatalf("user image = %+v", entries[0].Parts[1])
	}
	// Entry 1: Thinking + Text + Read + Bash
	if entries[1].Role != RoleAssistant || len(entries[1].Parts) != 4 {
		t.Fatalf("entry 1 parts = %d (%+v)", len(entries[1].Parts), entries[1])
	}
	readTool := entries[1].Parts[2].Tool
	bashTool := entries[1].Parts[3].Tool
	if readTool.Name != "Read" || readTool.Detail != "/repo/main.go" || !readTool.Done || readTool.Error {
		t.Fatalf("read tool = %+v", readTool)
	}
	if !strings.HasPrefix(readTool.Result, "package main") {
		t.Fatalf("read result did not strip timestamps: %q", readTool.Result)
	}
	if bashTool.Name != "Bash" || bashTool.Title != "Run Go tests" || bashTool.Detail != "go test ./..." || !bashTool.Done || !bashTool.Error {
		t.Fatalf("bash tool = %+v", bashTool)
	}
	// Entry 2: Final assistant text
	if entries[2].Role != RoleAssistant || len(entries[2].Parts) != 1 || entries[2].Parts[0].Text != "All done." {
		t.Fatalf("entry 2 = %+v", entries[2])
	}
}

func TestAgyAskQuestionBackgroundAndCheckpoint(t *testing.T) {
	ag := NewAgy()

	// 1. Ask question pending
	ag.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:00:00Z","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick one?","is_multi_select":false,"options":["Alpha","Beta"]}]}}]}` + "\n"))
	if ag.Status() != "busy" {
		t.Fatalf("status with pending ask_question = %q, want busy", ag.Status())
	}
	e := ag.Since(0)[0]
	askTool := e.Parts[0].Tool
	if askTool.Name != "AskUserQuestion" || askTool.Done || len(askTool.Asks) != 1 || len(askTool.Asks[0].Options) != 2 {
		t.Fatalf("pending ask tool = %+v", askTool)
	}

	// 2. Ask question answered
	revBefore := ag.Rev()
	ag.Feed([]byte(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:00:05Z","content":"Created At: 2026-11-20T17:00:00+08:00\nCompleted At: 2026-11-20T17:00:05+08:00\nA1: Beta"}` + "\n"))
	changed := ag.Since(revBefore)
	if len(changed) != 1 || !changed[0].Parts[0].Tool.Done || len(changed[0].Parts[0].Tool.Answers) != 1 || changed[0].Parts[0].Tool.Answers[0] != "Beta" {
		t.Fatalf("answered ask = %+v", changed)
	}

	// 3. Background task start + completion
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:01:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"pnpm run build","toolSummary":"Build web"}}]}`,
		`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":"2026-11-20T09:01:01Z","content":"Created At: 2026-11-20T17:01:00+08:00\nTool is running as a background task with task id: conv-1/task-4\nTask Description: pnpm run build\nTask logs are available at: file:///home/u/logs/task-4.log"}`,
	}, "\n") + "\n"))
	runs := ag.Running()
	if len(runs) != 1 || runs[0].ID != "conv-1/task-4" || runs[0].Out != "/home/u/logs/task-4.log" {
		t.Fatalf("running = %+v", runs)
	}

	ag.Feed([]byte(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-20T09:01:30Z","content":"The following is a <SYSTEM_MESSAGE>\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T09:01:30Z sender=conv-1/task-4 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-1/task-4\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}` + "\n"))
	if len(ag.Running()) != 0 {
		t.Fatalf("running after completion = %+v, want empty", ag.Running())
	}
	all := ag.Since(0)
	lastEv := all[len(all)-1]
	if lastEv.Role != RoleNote || lastEv.Parts[0].Event == nil || lastEv.Parts[0].Event.Kind != EventTask || lastEv.Parts[0].Event.Status != "done" {
		t.Fatalf("task done event = %+v", lastEv)
	}

	// 3b. Background task cancelled via manage_task must be cleared from Running().
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:02:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"gh run watch 123","toolSummary":"Watch CI"}}]}`,
		`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":"2026-11-20T09:02:01Z","content":"Created At: 2026-11-20T17:02:00+08:00\nTool is running as a background task with task id: conv-1/task-7\nTask Description: gh run watch 123"}`,
		`{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:02:10Z","tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"conv-1/task-7"}}]}`,
		`{"step_index":9,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:02:11Z","content":"Created At: 2026-11-20T17:02:10+08:00\nTask \"conv-1/task-7\" cancelled."}`,
	}, "\n") + "\n"))
	if len(ag.Running()) != 0 {
		t.Fatalf("running after cancel = %+v, want empty", ag.Running())
	}

	// 4. Checkpoint compaction
	ag.Feed([]byte(`{"step_index":6,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-11-20T09:05:00Z","input_tokens":5000,"cache_read_tokens":500000,"content":"# Resuming from a compaction\nSummary body"}` + "\n"))
	all = ag.Since(0)
	if len(all) < 2 || all[len(all)-2].Parts[0].Event.Kind != EventCompact || all[len(all)-1].Role != RoleSummary {
		t.Fatalf("checkpoint entries = %+v", all[len(all)-2:])
	}
}

func TestAgyPrependPairsOrphans(t *testing.T) {
	older := NewAgy()
	older.Feed([]byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T08:00:00Z","content":"<USER_REQUEST>\nEarlier prompt\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:00:02Z","model":"gemini-4-neon-medium","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/a.go","Target":"old","Replacement":"new1\nnew2"}}]}`,
	}, "\n") + "\n"))

	newer := NewAgy()
	newer.Feed([]byte(strings.Join([]string{
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T08:00:03Z","content":"Created At: 2026-11-20T16:00:02+08:00\nCompleted At: 2026-11-20T16:00:03+08:00\nEdited /repo/a.go"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:00:05Z","content":"Finished edit."}`,
	}, "\n") + "\n"))

	newer.Prepend(older)

	entries := newer.Since(0)
	if len(entries) != 3 {
		t.Fatalf("got %d entries after Prepend, want 3", len(entries))
	}
	if !(entries[0].Seq < entries[1].Seq && entries[1].Seq < entries[2].Seq) {
		t.Fatalf("seqs not strictly increasing: %d, %d, %d", entries[0].Seq, entries[1].Seq, entries[2].Seq)
	}
	editTool := entries[1].Parts[0].Tool
	if editTool.Name != "Edit" || !editTool.Done || editTool.Add != 2 || editTool.Del != 1 || editTool.Result != "Edited /repo/a.go" {
		t.Fatalf("prepended edit tool = %+v", editTool)
	}
	if newer.Title() != "Earlier prompt" {
		t.Fatalf("title after Prepend = %q, want Earlier prompt", newer.Title())
	}
	if newer.Meta().Model != "gemini-4-neon-medium" || newer.Meta().Effort != "medium" {
		t.Fatalf("meta after Prepend = %+v", newer.Meta())
	}
}

func TestAgySubagentIDAndSetTitle(t *testing.T) {
	ag := NewAgy()
	ag.SetTitle("Long session title")
	if ag.Title() != "Long session title" {
		t.Fatalf("SetTitle = %q", ag.Title())
	}
	subUUID := "11111111-2222-3333-4444-555555555555"
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:00:00Z","tool_calls":[{"name":"invoke_subagent","args":{"TypeName":"research","Role":"Code Researcher","Prompt":"Survey repo"}}]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:00:01Z","content":"Created At: 2026-11-20T17:00:00+08:00\nSubagent launched with conversationId: ` + subUUID + `"}`,
	}, "\n") + "\n"))
	entries := ag.Since(0)
	if len(entries) != 1 || entries[0].Parts[0].Tool.Name != "Agent" || entries[0].Parts[0].Tool.AgentID != subUUID {
		t.Fatalf("subagent tool = %+v", entries[0].Parts[0].Tool)
	}
}

func TestAgySystemMessagePreambleAndReminder(t *testing.T) {
	ag := NewAgy()
	// Internal harness Reminder wrapped with the standard preamble must not leak as a chat notice.
	ag.Feed([]byte(`{"step_index":1,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-22T04:00:00Z","content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n<SYSTEM_MESSAGE>\nReminder: work efficiently.\n</SYSTEM_MESSAGE>"}` + "\n"))
	if got := ag.Since(0); len(got) != 0 {
		t.Fatalf("reminder SYSTEM_MESSAGE leaked %d entries: %+v", len(got), got)
	}

	// Real system wakeup message with the same preamble must extract the inner message, not the preamble.
	ag.Feed([]byte(`{"step_index":2,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-22T04:01:00Z","content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n<SYSTEM_MESSAGE>\nTimer fired: check deploy status\n</SYSTEM_MESSAGE>"}` + "\n"))
	got := ag.Since(0)
	if len(got) != 1 || got[0].Parts[0].Event == nil || got[0].Parts[0].Event.Text != "Timer fired: check deploy status" {
		t.Fatalf("wakeup SYSTEM_MESSAGE = %+v, want inner text", got)
	}
}

// pbEncode helpers for synthetic Antigravity step_type=17 payloads in tests.
func testPBVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
		} else {
			out = append(out, b)
			return out
		}
	}
}

func testPBFieldVarint(field uint64, v uint64) []byte {
	return append(testPBVarint(field<<3), testPBVarint(v)...)
}

func testPBFieldBytes(field uint64, b []byte) []byte {
	out := append(testPBVarint(field<<3|2), testPBVarint(uint64(len(b)))...)
	return append(out, b...)
}

func TestAgyDecodeAndMergeDBErrors(t *testing.T) {
	// Build a synthetic protobuf payload matching real step_type=17 idx=1597:
	// f1=17, f4=3, f5.f1.f1=1795232837, f24.f3.{f1,f2,f6,f7,f10,f10}.
	ts := testPBFieldBytes(1, testPBFieldVarint(1, 1795232837))
	meta := testPBFieldBytes(5, ts)
	errInner := append([]byte(nil), testPBFieldBytes(1, []byte("Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h37m22s."))...)
	errInner = append(errInner, testPBFieldBytes(2, []byte("RESOURCE_EXHAUSTED (code 429): Individual quota reached."))...)
	errInner = append(errInner, testPBFieldBytes(6, []byte("bdd1dc2a-995b-4663-9447-acc165022e79-1601"))...)
	errInner = append(errInner, testPBFieldVarint(7, 429)...)
	errInner = append(errInner, testPBFieldBytes(10, []byte(`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED"}`))...)
	errInner = append(errInner, testPBFieldBytes(10, []byte(`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"5842.65s"}`))...)
	payload := append(testPBFieldVarint(1, 17), testPBFieldVarint(4, 3)...)
	payload = append(payload, meta...)
	payload = append(payload, testPBFieldBytes(24, testPBFieldBytes(3, errInner))...)

	step, ok := DecodeAgyErrorStep(1601, payload)
	if !ok {
		t.Fatalf("DecodeAgyErrorStep failed")
	}
	if step.CreatedAt != 1795232837 || step.HTTPStatus != 429 || step.Reason != "QUOTA_EXHAUSTED" || step.ErrorID != "bdd1dc2a-995b-4663-9447-acc165022e79-1601" {
		t.Fatalf("unexpected decoded step: %+v", step)
	}
	if step.RetryDelaySec < 5842 || step.RetryDelaySec > 5843 {
		t.Fatalf("RetryDelaySec = %v", step.RetryDelaySec)
	}

	// Compact variant (like idx=575): no f7 and no f10, status in f2 text and Resets in f1.
	compactInner := append([]byte(nil), testPBFieldBytes(1, []byte("Individual quota reached. Resets in 1h16m52s."))...)
	compactInner = append(compactInner, testPBFieldBytes(2, []byte("RESOURCE_EXHAUSTED (code 429): Individual quota reached."))...)
	compactPayload := append(testPBFieldBytes(5, testPBFieldBytes(1, testPBFieldVarint(1, 1795176862))), testPBFieldBytes(24, testPBFieldBytes(3, compactInner))...)
	cStep, ok := DecodeAgyErrorStep(575, compactPayload)
	if !ok {
		t.Fatalf("DecodeAgyErrorStep compact failed")
	}
	trCompact := agyClassifyTrouble(cStep.Message, cStep.Detail, cStep.Reason, cStep.ErrorID, cStep.HTTPStatus, cStep.CreatedAt, cStep.RetryDelaySec)
	if trCompact == nil || trCompact.Kind != TroubleLimit || trCompact.Status != 429 || trCompact.ResetsAt != 1795176862+4612 {
		t.Fatalf("compact trouble = %+v", trCompact)
	}

	// Safety refusal & generic 503 API errors.
	if tr := agyClassifyTrouble("Blocked by safety filter", "", "SAFETY", "", 400, 0, 0); tr == nil || tr.Kind != TroubleRefused {
		t.Fatalf("safety trouble = %+v", tr)
	}
	if tr := agyClassifyTrouble("Service temporarily unavailable", "", "UNAVAILABLE", "err-503", 503, 0, 0); tr == nil || tr.Kind != TroubleAPI || tr.Status != 503 || !strings.Contains(tr.Text, "Error ID: err-503") {
		t.Fatalf("api 503 trouble = %+v", tr)
	}

	// MergeDBErrors: chronological splice + tail append + status flip busy->idle + dedup + window guard.
	ag := NewAgy()
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":1596,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:00:00Z","content":"<USER_REQUEST>first</USER_REQUEST>"}`,
		`{"step_index":1598,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:05:00Z","content":"<USER_REQUEST>second</USER_REQUEST>"}`,
		`{"step_index":1600,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-11-21T03:20:00Z","content":"<USER_REQUEST>continue</USER_REQUEST>"}`,
	}, "\n") + "\n"))
	if ag.Status() != "busy" {
		t.Fatalf("expected busy after unanswered USER_INPUT, got %q", ag.Status())
	}

	step1597 := AgyErrorStep{Idx: 1597, CreatedAt: 1795231392, Message: "Individual quota reached. Resets in 2h1m28s.", HTTPStatus: 429, Reason: "QUOTA_EXHAUSTED", RetryDelaySec: 7288}
	added, spliced := ag.MergeDBErrors([]AgyErrorStep{cStep, step1597, step})
	if !added || !spliced {
		t.Fatalf("expected added=true spliced=true, got %v %v", added, spliced)
	}
	if ag.Status() != "idle" {
		t.Fatalf("expected idle after tail error step-1601, got %q", ag.Status())
	}
	es := ag.Since(0)
	// cStep (idx 575) must be skipped because it's older than MinStepIndex (1596).
	wantIDs := []string{"step-1596", "step-1597", "step-1598", "step-1600", "step-1601"}
	if len(es) != len(wantIDs) {
		t.Fatalf("len(es)=%d want %d: %+v", len(es), len(wantIDs), es)
	}
	for i, id := range wantIDs {
		if es[i].ID != id || es[i].Seq != i+1 {
			t.Fatalf("es[%d] = ID:%q Seq:%d, want ID:%q Seq:%d", i, es[i].ID, es[i].Seq, id, i+1)
		}
	}
	if tr := es[4].Parts[0].Trouble; tr == nil || tr.Kind != TroubleLimit || tr.ResetsAt != 1795232837+5843 {
		t.Fatalf("tail trouble = %+v", tr)
	}

	// Second call with same errors is a no-op.
	if added2, spliced2 := ag.MergeDBErrors([]AgyErrorStep{step1597, step}); added2 || spliced2 {
		t.Fatalf("expected dedup no-op, got %v %v", added2, spliced2)
	}
}

func TestAgyNativeSubagentLifecycle(t *testing.T) {
	now := time.Now().UTC()
	ts := func(offsetSec int) string {
		return now.Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339)
	}
	sub1 := "5357029e-1fae-4207-8283-91c35bcf3e50"
	sub2 := "a1b2c3d4-e5f6-4789-8abc-def012345678"
	parent := "99999999-8888-4777-8666-555555555555"

	ag := NewAgy()

	// 1. Launch sub1 with JSON-encoded string args (real Antigravity format) + a bg command.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Model":"\"Gemini Neon (High)\"","Prompt":"\"Implement fix\"","Role":"\"Neon 实现子智能体\"","TypeName":"\"self\"","Workspace":"\"inherit\""}},{"name":"run_command","args":{"CommandLine":"go test ./...","toolSummary":"Run tests"}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created At: %s\nCompleted At: %s\nCreated the following subagent:\n{\n  \"agentName\": \"self\",\n  \"conversationId\": \"%s\",\n  \"description\": \"self\"\n}"}`, ts(-299), ts(-300), ts(-299), sub1),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Created At: %s\nTool is running as a background task with task id: %s/task-3\nTask Description: go test ./..."}`, ts(-298), ts(-298), parent),
	}, "\n") + "\n"))

	entries := ag.Since(0)
	if len(entries) != 1 || entries[0].Parts[0].Tool.Title != "Neon 实现子智能体" || entries[0].Parts[0].Tool.Detail != "Implement fix" || entries[0].Parts[0].Tool.AgentID != sub1 {
		t.Fatalf("invoke_subagent tool = %+v", entries[0].Parts[0].Tool)
	}
	runs := ag.Running()
	if len(runs) != 2 || runs[0].ID != sub1 || runs[0].Kind != "agent" || runs[0].What != "Neon 实现子智能体" || runs[1].Kind != "cmd" {
		t.Fatalf("running after launch = %+v", runs)
	}
	subs := ag.Subagents()
	if len(subs) != 1 || subs[0].ID != sub1 || subs[0].Title != "Neon 实现子智能体" || !subs[0].Alive {
		t.Fatalf("Subagents() = %+v", subs)
	}

	// 2. EndedOnHost must only clear Kind=="cmd", never native in-process Kind=="agent".
	ag.EndedOnHost(func(r Running) bool { return true })
	runs = ag.Running()
	if len(runs) != 1 || runs[0].ID != sub1 || runs[0].Kind != "agent" {
		t.Fatalf("EndedOnHost wrongly cleared native subagent: %+v", runs)
	}

	// 3. Task-scoped or system SYSTEM_MESSAGE must NOT end sub1.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-3 priority=MESSAGE_PRIORITY_HIGH content=Task id \"%s/task-3\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-250), ts(-250), parent, parent),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_NORMAL content=Notice\n</SYSTEM_MESSAGE>"}`, ts(-240), ts(-240)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != sub1 {
		t.Fatalf("non-subagent SYSTEM_MESSAGE wrongly ended sub1: %+v", runs)
	}

	// 4. Subagent wakeup (<SYSTEM_MESSAGE> sender=<uuid>) ends sub1 and emits concise EventTask.
	revBefore := ag.Rev()
	bigBody := strings.Repeat("giant payload line ", 40)
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=%s\n</SYSTEM_MESSAGE>"}`, ts(-200), ts(-200), strings.ToUpper(sub1), bigBody) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("running after sub1 wakeup = %+v, want empty", runs)
	}
	changed := ag.Since(revBefore)
	if len(changed) != 1 || changed[0].Role != RoleNote || changed[0].Parts[0].Event == nil {
		t.Fatalf("wakeup entry = %+v", changed)
	}
	ev := changed[0].Parts[0].Event
	if ev.Kind != EventTask || ev.Task != "agent" || ev.Status != "completed" || ev.Text != "Neon 实现子智能体" {
		t.Fatalf("wakeup event = %+v, want completed agent Neon 实现子智能体", ev)
	}

	// 5. send_message reactivates sub1 back into Running(); failed send_message does not.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"Please also add tests\""}}]}`, ts(-150), `"`+sub1+`"`),
		fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":%q,"error":"temporarily unavailable","content":""}`, ts(-149)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("failed send_message reactivated sub1: %+v", runs)
	}
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"Please also add tests\""}}]}`, ts(-140), `"`+sub1+`"`),
		fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created At: %s\nMessage delivered."}`, ts(-139), ts(-139)),
	}, "\n") + "\n"))
	runs = ag.Running()
	if len(runs) != 1 || runs[0].ID != sub1 || runs[0].What != "Neon 实现子智能体" || runs[0].Cmd != "Please also add tests" {
		t.Fatalf("running after send_message reactivation = %+v", runs)
	}

	// 6. Launch sub2 + bg cmd, then manage_subagents kill (stringified JSON array) and kill_all.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"TypeName":"research","Prompt":"Check docs"}},{"name":"run_command","args":{"CommandLine":"sleep 60","toolSummary":"Wait"}}]}`, ts(-120)),
		fmt.Sprintf(`{"step_index":12,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-119), sub2),
		fmt.Sprintf(`{"step_index":13,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-13\nTask Description: sleep 60"}`, ts(-118), parent),
		fmt.Sprintf(`{"step_index":14,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":%q}}]}`, ts(-100), fmt.Sprintf("[%q]", sub1)),
		fmt.Sprintf(`{"step_index":15,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed 1 subagent."}`, ts(-99)),
	}, "\n") + "\n"))
	runs = ag.Running()
	if len(runs) != 2 || runs[0].ID != sub2 || runs[0].What != "research" || runs[1].ID != parent+"/task-13" {
		t.Fatalf("running after manage_subagents kill(sub1) = %+v", runs)
	}

	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":16,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill_all\""}}]}`, ts(-80)),
		fmt.Sprintf(`{"step_index":17,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed all subagents."}`, ts(-79)),
	}, "\n") + "\n"))
	runs = ag.Running()
	if len(runs) != 1 || runs[0].Kind != "cmd" || runs[0].ID != parent+"/task-13" {
		t.Fatalf("running after kill_all = %+v, want only bg cmd remaining", runs)
	}
}

func TestAgyNativeSubagentPrependReconciliation(t *testing.T) {
	now := time.Now().UTC()
	ts := func(offsetSec int) string {
		return now.Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339)
	}
	sub1 := "5357029e-1fae-4207-8283-91c35bcf3e50"
	sub2 := "b2c3d4e5-f6a7-4890-9bcd-ef0123456789"
	sub3 := "c3d4e5f6-a7b8-4901-abcd-ef0123456789"

	// Case A: invoke_subagent in older chunk, wakeup in newer chunk -> stays ended and backfills EventTask title.
	olderA := NewAgy()
	olderA.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Neon 实现子智能体\"","TypeName":"\"self\"","Prompt":"\"Do work\""}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299), sub1),
	}, "\n") + "\n"))
	newerA := NewAgy()
	newerA.Feed([]byte(fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=done\n</SYSTEM_MESSAGE>"}`, ts(-200), ts(-200), sub1) + "\n"))
	newerA.Prepend(olderA)
	if len(newerA.Running()) != 0 {
		t.Fatalf("Case A resurrected completed subagent: %+v", newerA.Running())
	}
	allA := newerA.Since(0)
	lastA := allA[len(allA)-1]
	if lastA.Parts[0].Event == nil || lastA.Parts[0].Event.Text != "Neon 实现子智能体" {
		t.Fatalf("Case A did not backfill EventTask role title: %+v", lastA)
	}

	// Case B: invoke_subagent + wakeup in older chunk, send_message reactivation at higher step_index in newer chunk -> active!
	olderB := NewAgy()
	olderB.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Neon 实现子智能体\"","TypeName":"\"self\"","Prompt":"\"Round 1\""}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299), sub1),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=round 1 done\n</SYSTEM_MESSAGE>"}`, ts(-250), ts(-250), sub1),
	}, "\n") + "\n"))
	newerB := NewAgy()
	newerB.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"Round 2\""}}]}`, ts(-100), `"`+sub1+`"`),
		fmt.Sprintf(`{"step_index":9,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, ts(-99)),
	}, "\n") + "\n"))
	newerB.Prepend(olderB)
	runsB := newerB.Running()
	if len(runsB) != 1 || runsB[0].ID != sub1 || runsB[0].What != "Neon 实现子智能体" || runsB[0].Cmd != "Round 2" {
		t.Fatalf("Case B dropped reactivated subagent: %+v", runsB)
	}

	// Case C: invoke_subagent in older chunk, still active (sub2) + another killed via kill_all in newer chunk (sub3).
	olderC := NewAgy()
	olderC.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Older Killed\"","Prompt":"\"Work\""}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-299), sub3),
	}, "\n") + "\n"))
	newerC := NewAgy()
	newerC.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill_all\""}}]}`, ts(-200)),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Killed all."}`, ts(-199)),
		fmt.Sprintf(`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Newer Live\"","Prompt":"\"Work 2\""}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-99), sub2),
	}, "\n") + "\n"))
	newerC.Prepend(olderC)
	runsC := newerC.Running()
	if len(runsC) != 1 || runsC[0].ID != sub2 || runsC[0].What != "Newer Live" {
		t.Fatalf("Case C running = %+v, want only sub2", runsC)
	}
}

func TestAgyRound2SubagentEdgeCases(t *testing.T) {
	now := time.Now().UTC()
	ts := func(offsetSec int) string {
		return now.Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339)
	}
	sub1 := "5357029e-1fae-4207-8283-91c35bcf3e50"
	sub2 := "d4e5f6a7-b8c9-4012-8def-0123456789ab"
	parent := "99999999-8888-4777-8666-555555555555"

	// 1. P1-1: ReconcileSubagentEnded respects 5s launch grace, clears confirmed dead/stale
	//    subagents, and still allows later send_message reactivation.
	ag := NewAgy()
	launchAt := now.Add(-120 * time.Second)
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Neon 实现子智能体\"","Prompt":"\"Work\""}}]}`, launchAt.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, launchAt.Format(time.RFC3339), sub1),
	}, "\n") + "\n"))
	if ag.ReconcileSubagentEnded(sub1, launchAt.Unix()+2) {
		t.Fatalf("ReconcileSubagentEnded reaped sub1 inside 5s launch grace window")
	}
	if len(ag.Running()) != 1 {
		t.Fatalf("sub1 should still be running within launch grace: %+v", ag.Running())
	}
	reapedAt := now.Add(-60 * time.Second).Unix()
	if !ag.ReconcileSubagentEnded(sub1, reapedAt) {
		t.Fatalf("ReconcileSubagentEnded failed to reap stale sub1")
	}
	if len(ag.Running()) != 0 {
		t.Fatalf("sub1 should be cleared after ReconcileSubagentEnded: %+v", ag.Running())
	}
	// Later send_message reactivates sub1, and stale reapedAt must not reap it again.
	reactAt := now.Add(-10 * time.Second)
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"\"Retry after error\""}}]}`, reactAt.Format(time.RFC3339), `"`+sub1+`"`),
		fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Message delivered."}`, reactAt.Format(time.RFC3339)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != sub1 || runs[0].What != "Neon 实现子智能体" {
		t.Fatalf("sub1 did not reactivate after ReconcileSubagentEnded: %+v", runs)
	}
	if ag.ReconcileSubagentEnded(sub1, reapedAt) {
		t.Fatalf("stale endedUnix reaped reactivated sub1")
	}

	// 2. P2-1: Interleaved USER_INPUT <SYSTEM_MESSAGE> between two parallel GENERIC results
	//    must NOT wipe c.pending.
	ag2 := NewAgy()
	ag2.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Worker A\"","Prompt":"\"A\""}},{"name":"invoke_subagent","args":{"Role":"\"Worker B\"","Prompt":"\"B\""}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-99), sub1),
		fmt.Sprintf(`{"step_index":3,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Worker A finished quickly\n</SYSTEM_MESSAGE>"}`, ts(-98), ts(-98), sub1),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-97), sub2),
	}, "\n") + "\n"))
	runs2 := ag2.Running()
	if len(runs2) != 1 || runs2[0].ID != sub2 || runs2[0].What != "Worker B" {
		t.Fatalf("interleaved USER_INPUT <SYSTEM_MESSAGE> dropped second pending tool: running=%+v", runs2)
	}
	es2 := ag2.Since(0)
	if len(es2) < 1 || len(es2[0].Parts) != 2 || !es2[0].Parts[1].Tool.Done || es2[0].Parts[1].Tool.AgentID != sub2 {
		t.Fatalf("tool B not paired cleanly after interleaved wakeup: %+v", es2[0].Parts)
	}

	// 3. P2-2: Prepend preserves unmatched trailing o.pending when c has not started a new turn,
	//    so incremental GENERIC(B) arriving later still pairs with B.
	olderP := NewAgy()
	olderP.Feed([]byte(fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}},{"name":"invoke_subagent","args":{"Role":"\"Delayed B\"","Prompt":"\"B\""}}]}`, ts(-80)) + "\n"))
	newerP := NewAgy()
	newerP.Feed([]byte(fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"package main"}`, ts(-79)) + "\n"))
	newerP.Prepend(olderP)
	newerP.Feed([]byte(fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-78), sub2) + "\n"))
	runsP := newerP.Running()
	if len(runsP) != 1 || runsP[0].ID != sub2 || runsP[0].What != "Delayed B" {
		t.Fatalf("incremental GENERIC(B) after Prepend failed to pair with carried o.pending: running=%+v", runsP)
	}

	// 4. P3: Subagent <SYSTEM_MESSAGE> whose content quotes a background command completion
	//    must still be classified as subagent completion, not a shell task.
	ag3 := NewAgy()
	ag3.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Quoted Cmd Sub\"","Prompt":"\"Run\""}}]}`, ts(-50)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, ts(-49), sub1),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Report: Task id \"%s/task-9\" finished with result:\\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-10), ts(-10), sub1, parent),
	}, "\n") + "\n"))
	if runs := ag3.Running(); len(runs) != 0 {
		t.Fatalf("subagent message quoting command exit did not end sub1: %+v", runs)
	}
	all3 := ag3.Since(0)
	ev3 := all3[len(all3)-1].Parts[0].Event
	if ev3 == nil || ev3.Kind != EventTask || ev3.Task != "agent" || ev3.Status != "completed" || ev3.Text != "Quoted Cmd Sub" {
		t.Fatalf("subagent message quoting command exit misclassified as %+v", ev3)
	}

	// 5. Round 3: AgySubagent exposes StartedUnix and failed/rejected manage_task does not clear bg cmd.
	ag4 := NewAgy()
	tLaunch := now.Add(-45 * time.Second).Truncate(time.Second)
	ag4.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"\"Timed Sub\"","Prompt":"\"Go\""}},{"name":"run_command","args":{"CommandLine":"sleep 60","toolSummary":"Wait"}}]}`, tLaunch.Format(time.RFC3339)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, tLaunch.Format(time.RFC3339), sub1),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-3"}`, tLaunch.Format(time.RFC3339), parent),
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"%s/task-3"}}]}`, ts(-30), parent),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DENIED","created_at":%q,"content":"Task \"%s/task-3\" cancelled? denied by user."}`, ts(-29), parent),
	}, "\n") + "\n"))
	subs4 := ag4.Subagents()
	if len(subs4) != 1 || subs4[0].StartedUnix != tLaunch.Unix() || !subs4[0].Alive {
		t.Fatalf("Subagents() StartedUnix = %+v, want %d", subs4, tLaunch.Unix())
	}
	runs4 := ag4.Running()
	if len(runs4) != 2 || runs4[1].ID != parent+"/task-3" {
		t.Fatalf("DENIED manage_task wrongly cleared bg cmd: %+v", runs4)
	}

	// 6. Round 4: Orphan GENERIC row for manage_task(kill) across chunk boundary (Prepend).
	//    DENIED / ERROR orphan must NOT mark ranOut and must keep t1 running after Prepend,
	//    whereas DONE orphan must end t1 cleanly.
	t1 := parent + "/task-9"
	makeOlder := func() *Agy {
		o := NewAgy()
		o.Feed([]byte(strings.Join([]string{
			fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60","toolSummary":"Wait"}}]}`, ts(-60)),
			fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s"}`, ts(-59), t1),
			fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":%q}}]}`, ts(-40), t1),
		}, "\n") + "\n"))
		return o
	}

	newerDenied := NewAgy()
	newerDenied.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DENIED","created_at":%q,"error":"Permission denied","content":"Task \"%s\" cancelled denied."}`, ts(-39), t1) + "\n"))
	if len(newerDenied.orphans) != 1 {
		t.Fatalf("Round 4 DENIED orphan row failed to parse: orphans=%d", len(newerDenied.orphans))
	}
	newerDenied.Prepend(makeOlder())
	if runs := newerDenied.Running(); len(runs) != 1 || runs[0].ID != t1 {
		t.Fatalf("Round 4 DENIED orphan GENERIC dropped bg task after Prepend: %+v", runs)
	}

	newerErr := NewAgy()
	newerErr.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":%q,"error":"rpc failed","content":"Task \"%s\" killed failed."}`, ts(-39), t1) + "\n"))
	if len(newerErr.orphans) != 1 {
		t.Fatalf("Round 4 ERROR orphan row failed to parse: orphans=%d", len(newerErr.orphans))
	}
	newerErr.Prepend(makeOlder())
	if runs := newerErr.Running(); len(runs) != 1 || runs[0].ID != t1 {
		t.Fatalf("Round 4 ERROR orphan GENERIC dropped bg task after Prepend: %+v", runs)
	}

	newerDone := NewAgy()
	newerDone.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Task \"%s\" cancelled."}`, ts(-39), t1) + "\n"))
	if len(newerDone.orphans) != 1 {
		t.Fatalf("Round 4 DONE orphan row failed to parse: orphans=%d", len(newerDone.orphans))
	}
	newerDone.Prepend(makeOlder())
	if runs := newerDone.Running(); len(runs) != 0 {
		t.Fatalf("Round 4 DONE orphan GENERIC did not end bg task after Prepend: %+v", runs)
	}
}

func TestAgyWave3ReviewClosure(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	parent := "77777777-1111-4222-8333-444444444444"

	// P1-2a: Cross-chunk Prepend reconciles Cron MaxIterations across o + c
	// without counting "Background command is still running after " heartbeats
	// and without double-counting across 3 chunks.
	o2 := NewAgy()
	o2.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"  */5 * * * *  ","MaxIterations":3,"Prompt":"Poll CI"}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-c1\nTask Description: Cron: */5 * * * *, Prompt: Poll CI"}`, ts(-299), parent),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-c1 priority=MESSAGE_PRIORITY_HIGH content=Poll CI\n</SYSTEM_MESSAGE>"}`, ts(-200), ts(-200), parent),
	}, "\n") + "\n"))
	if len(o2.Running()) != 1 {
		t.Fatalf("o2 cron should still be running after 1/3 triggers: %+v", o2.Running())
	}

	o1 := NewAgy()
	o1.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-c1 priority=MESSAGE_PRIORITY_HIGH content=Background command is still running after 30s:\n</SYSTEM_MESSAGE>"}`, ts(-150), ts(-150), parent),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-c1 priority=MESSAGE_PRIORITY_HIGH content=Poll CI\n</SYSTEM_MESSAGE>"}`, ts(-120), ts(-120), parent),
	}, "\n") + "\n"))

	c := NewAgy()
	c.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-c1 priority=MESSAGE_PRIORITY_HIGH content=Poll CI\n</SYSTEM_MESSAGE>"}`+"\n", ts(-60), ts(-60), parent)))
	c.Prepend(o1)
	c.Prepend(o2)
	if runs := c.Running(); len(runs) != 0 {
		t.Fatalf("P1-2 cross-chunk cron reached 3/3 (1 in o2 + 1 in o1 + 1 in c), want 0 running, got %+v", runs)
	}

	// P1-2b: Prepend MUST preserve live IsDaemon cron in c.scheduled (not in Running),
	// so future raw-prompt wakeups still emit EventScheduled (Loop: true).
	od := NewAgy()
	od.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/10 * * * *","IsDaemon":true,"Prompt":"Heartbeat check"}}]}`, ts(-200)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-d1\nTask Description: Cron: */10 * * * *, Prompt: Heartbeat check"}`, ts(-199), parent),
	}, "\n") + "\n"))
	cd := NewAgy()
	cd.Feed([]byte(fmt.Sprintf(`{"step_index":3,"source":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\nstatus?\n</USER_REQUEST>"}`+"\n", ts(-100))))
	cd.Prepend(od)
	if len(cd.Running()) != 0 {
		t.Fatalf("daemon cron must not appear in Running(): %+v", cd.Running())
	}
	if _, _, ok := cd.resolveScheduledID(parent + "/task-d1"); !ok {
		t.Fatalf("P1-2: Prepend dropped live IsDaemon cron from c.scheduled")
	}
	cd.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-d1 priority=MESSAGE_PRIORITY_HIGH content=Heartbeat check\n</SYSTEM_MESSAGE>"}`+"\n", ts(-10), ts(-10), parent)))
	entriesD := cd.Since(0)
	lastEv := entriesD[len(entriesD)-1].Parts[0].Event
	if lastEv == nil || lastEv.Kind != EventScheduled || !lastEv.Loop {
		t.Fatalf("P1-2: daemon cron wakeup after Prepend = %+v, want EventScheduled(Loop=true)", lastEv)
	}

	// P1-3: Paired run_command containing "Task Description: Timer: 10s" MUST NOT be hijacked as schedule;
	// Task Description must not cross newline; invalid Timer desc (total==0) must not match;
	// "Background command is still running after " must not expire a one-shot timer.
	ag3 := NewAgy()
	ag3.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60","toolSummary":"Fake timer cmd"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"Real timer"}}]}`, ts(-200)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-cmd\nTask Description: Timer: 10s, Prompt: spoofed"}`, ts(-199), parent),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-tmr\nTask Description: Timer: 5m, Prompt: Real timer"}`, ts(-198), parent),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-tmr priority=MESSAGE_PRIORITY_HIGH content=Background command is still running after 30s:\n</SYSTEM_MESSAGE>"}`, ts(-100), ts(-100), parent),
	}, "\n") + "\n"))
	if ag3.isScheduledID(parent + "/task-cmd") {
		t.Fatalf("P1-3: paired run_command was hijacked as schedule by Task Description: Timer:")
	}
	if runs := ag3.Running(); len(runs) != 2 {
		t.Fatalf("P1-3: both run_command and heartbeat-touched timer must remain running, got %+v", runs)
	}
	if _, desc, _ := agyParseBgStart("Tool is running as a background task with task id: t1\nTask Description:   \nTimer: 30s"); desc != "" {
		t.Fatalf("P1-3: Task Description crossed newline and captured %q", desc)
	}
	if isS, _, _ := agyParseScheduleDesc("Timer: no duration here"); isS {
		t.Fatalf("P1-3: agyParseScheduleDesc accepted zero-duration Timer")
	}

	// P1-4: swarm parser rejects prose "note: waiting for coordinator", filters
	// stateless JSON model entries, and caps scan at 64 KiB.
	if ms, _ := agyParseSwarmResult("note: waiting for coordinator\n- reviewer-1 (pro): working\n"); len(ms) != 1 || ms[0].Name != "reviewer-1" {
		t.Fatalf("P1-4 swarm prose line leaked into members: %+v", ms)
	}
	modelsJSON := `[{"name":"gemini-4-neon","display":"Gemini 4 Neon"},{"name":"claude-opus","tier":"pro"}]`
	if ms, _ := agyParseSwarmResult(modelsJSON); len(ms) != 0 {
		t.Fatalf("P1-4 stateless models JSON misparsed as swarm members: %+v", ms)
	}
	hugeBody := strings.Repeat("x\n", 40000) + "\n- tail-worker (pro): waiting\n"
	if ms, _ := agyParseSwarmResult(hugeBody); len(ms) != 0 {
		t.Fatalf("P1-4 expected >64KiB body truncation to stop before tail-worker, got %+v", ms)
	}
}
