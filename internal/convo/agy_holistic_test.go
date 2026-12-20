package convo

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAgyScheduleTimerCronAndDaemonLifecycle(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	subID := "11111111-2222-4333-8444-555555555555"

	ag := NewAgy()

	// 1. run_command with IsDaemon=true (bool and string) must NOT be registered in Running().
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm run dev","IsDaemon":true,"toolSummary":"Dev server"}},{"name":"run_command","args":{"CommandLine":"cloudflared tunnel","IsDaemon":"\"true\"","toolSummary":"Tunnel"}}]}`, ts(-300)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-2\nTask Description: Dev server"}`, ts(-299)),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-3\nTask Description: Tunnel"}`, ts(-298)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("IsDaemon run_command wrongly registered in Running(): %+v", runs)
	}

	// 2. schedule one-shot timer with TimerCondition="any" ends on human USER_INPUT and does not appear in EndedCmds().
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":"60","TimerCondition":"any","Prompt":"Check build"}}]}`, ts(-250)),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-5\nTask Description: Check build"}`, ts(-249)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != "conv-1/task-5" {
		t.Fatalf("active timer not in Running(): %+v", runs)
	}
	// EndedOnHost must NOT reap active in-process schedule timers.
	ag.EndedOnHost(func(r Running) bool { return true })
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != "conv-1/task-5" {
		t.Fatalf("EndedOnHost wrongly reaped schedule timer: %+v", runs)
	}
	// Human USER_INPUT automatically ends TimerCondition="any".
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>Actually do this now</USER_REQUEST>"}`, ts(-240)) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("TimerCondition=any not cancelled by human USER_INPUT: %+v", runs)
	}
	if ended := EndedCmds(ag); len(ended) != 0 {
		t.Fatalf("timer wrongly recorded in EndedCmds: %+v", ended)
	}

	// 3. schedule timer with TimerCondition="<sender>" ends only when that sender sends a SYSTEM_MESSAGE.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":120,"TimerCondition":%q,"Prompt":"Watch subagent"}}]}`, ts(-200), subID),
		fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-8\nTask Description: Watch subagent"}`, ts(-199)),
		fmt.Sprintf(`{"step_index":9,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=other-sender priority=MESSAGE_PRIORITY_NORMAL content=Unrelated notice\n</SYSTEM_MESSAGE>"}`, ts(-190), ts(-190)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != "conv-1/task-8" {
		t.Fatalf("timer wrongly ended by unrelated sender: %+v", runs)
	}
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Subagent done\n</SYSTEM_MESSAGE>"}`, ts(-180), ts(-180), subID) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("timer not ended by matching sender %s: %+v", subID, runs)
	}

	// 4. One-shot timer expiry emits EventScheduled (stripped header) and ends timer.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":30,"TimerCondition":"never","Prompt":"Poll deploy"}}]}`, ts(-150)),
		fmt.Sprintf(`{"step_index":12,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-12\nTask Description: Poll deploy"}`, ts(-149)),
		fmt.Sprintf(`{"step_index":13,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting on timer."}`, ts(-148)),
	}, "\n") + "\n"))
	if ag.Status() != "idle" {
		t.Fatalf("status before timer expiry = %q, want idle", ag.Status())
	}
	rev := ag.Rev()
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":14,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-12 priority=MESSAGE_PRIORITY_HIGH content=Scheduled timer of 30s has expired.\nPoll deploy\n</SYSTEM_MESSAGE>"}`, ts(-118), ts(-118)) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("expired timer still running: %+v", runs)
	}
	if ag.Status() != "busy" {
		t.Fatalf("status after timer expiry wakeup = %q, want busy", ag.Status())
	}
	got := ag.Since(rev)
	if len(got) != 1 || got[0].Parts[0].Event == nil || got[0].Parts[0].Event.Kind != EventScheduled || got[0].Parts[0].Event.Loop {
		t.Fatalf("timer expiry event = %+v", got)
	}
	if strings.Contains(got[0].Parts[0].Event.Text, "[Message]") || !strings.Contains(got[0].Parts[0].Event.Text, "Scheduled timer of 30s has expired.") {
		t.Fatalf("timer expiry text leaked header or lost body: %q", got[0].Parts[0].Event.Text)
	}

	// 5. Cron trigger keeps cron alive until MaxIterations, then ends; explicit completion also ends.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":15,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2,"Prompt":"Check CI"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":16,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-16\nTask Description: Check CI"}`, ts(-99)),
	}, "\n") + "\n"))
	rev = ag.Rev()
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":17,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-16 priority=MESSAGE_PRIORITY_HIGH content=Cron schedule triggered (iteration 1).\nCheck CI\n</SYSTEM_MESSAGE>"}`, ts(-90), ts(-90)) + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != "conv-1/task-16" {
		t.Fatalf("cron should remain alive on iteration 1/2: %+v", runs)
	}
	got = ag.Since(rev)
	if len(got) != 1 || got[0].Parts[0].Event == nil || got[0].Parts[0].Event.Kind != EventScheduled || !got[0].Parts[0].Event.Loop {
		t.Fatalf("cron iteration 1 event = %+v", got)
	}
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":18,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-16 priority=MESSAGE_PRIORITY_HIGH content=Cron schedule triggered (iteration 2).\nCheck CI\n</SYSTEM_MESSAGE>"}`, ts(-80), ts(-80)) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("cron should end upon reaching MaxIterations=2: %+v", runs)
	}

	// 6. Cron without MaxIterations ended by "Cron schedule completed after ...".
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":19,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/10 * * * *","Prompt":"Heartbeat"}}]}`, ts(-70)),
		fmt.Sprintf(`{"step_index":20,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-20\nTask Description: Heartbeat"}`, ts(-69)),
		fmt.Sprintf(`{"step_index":21,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-20 priority=MESSAGE_PRIORITY_NORMAL content=Cron schedule cancelled after 1 iteration.\n</SYSTEM_MESSAGE>"}`, ts(-60), ts(-60)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("cron not ended by Cron schedule cancelled: %+v", runs)
	}

	// 7. In-place rewritten GENERIC row for schedule must NOT be added to Running().
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":22,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":30,"Prompt":"Rewritten 1"}},{"name":"schedule","args":{"DurationSeconds":30,"Prompt":"Rewritten 2"}}]}`, ts(-50)),
		fmt.Sprintf(`{"step_index":23,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-23\nTimer cancelled early: message arrived"}`, ts(-49)),
		fmt.Sprintf(`{"step_index":24,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-24\nScheduled timer of 30s has expired."}`, ts(-48)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("in-place rewritten schedule rows wrongly added to Running(): %+v", runs)
	}
	if ended := EndedCmds(ag); len(ended) != 0 {
		t.Fatalf("no timers/daemons should appear in EndedCmds(): %+v", ended)
	}
}

func TestAgyTaskCompletionManageTaskGlobalStopAndEndedCmds(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	subID := "22222222-3333-4444-8555-666666666666"

	ag := NewAgy()

	// Start 4 background commands + 1 subagent.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"make test","Cwd":"/srv/app","toolSummary":"Make test"}},{"name":"run_command","args":{"CommandLine":"make lint","Cwd":"/srv/app","toolSummary":"Make lint"}},{"name":"run_command","args":{"CommandLine":"make build","Cwd":"/srv/app","toolSummary":"Make build"}},{"name":"run_command","args":{"CommandLine":"make e2e","Cwd":"/srv/app","toolSummary":"Make e2e"}},{"name":"invoke_subagent","args":{"Role":"Worker","Prompt":"Help"}}]}`, ts(-200)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-2\nTask Description: Make test\nTask logs are available at: file:///tmp/task%%202.log"}`, ts(-199)),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-3\nTask Description: Make lint"}`, ts(-198)),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-4\nTask Description: Make build"}`, ts(-197)),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-5\nTask Description: Make e2e"}`, ts(-196)),
		fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(-195), subID),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 5 || runs[0].Cwd != "/srv/app" || runs[0].Out != "/tmp/task 2.log" {
		t.Fatalf("running after launch = %+v", runs)
	}

	// "Background command is still running after 30s:" must keep task-2 alive and strip [Message] header.
	rev := ag.Rev()
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-9/task-2 priority=MESSAGE_PRIORITY_NORMAL content=Background command is still running after 30s:\nstill running...\n</SYSTEM_MESSAGE>"}`, ts(-160), ts(-160)) + "\n"))
	if runs := ag.Running(); len(runs) != 5 {
		t.Fatalf("still-running notification wrongly ended task-2: %+v", runs)
	}
	got := ag.Since(rev)
	if len(got) != 1 || got[0].Parts[0].Event == nil || got[0].Parts[0].Event.Kind != EventNotice ||
		strings.Contains(got[0].Parts[0].Event.Text, "[Message]") ||
		!strings.HasPrefix(got[0].Parts[0].Event.Text, "Background command is still running after 30s:") {
		t.Fatalf("still-running notice = %+v", got)
	}

	// Broadened completion ("timed out") ends task-2 and records EndedCmd.
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-9/task-2 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-9/task-2\" timed out after 120s.\n</SYSTEM_MESSAGE>"}`, ts(-140), ts(-140)) + "\n"))

	// Short-ID manage_task(kill, "task-3") ends conv-9/task-3 (even when output says is not running).
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"action":"kill","task_id":"task-3"}}]}`, ts(-130)),
		fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":%q,"content":"Task \"task-3\" is not running."}`, ts(-129)),
	}, "\n") + "\n"))

	// manage_task(status, "task-4") returning Status: DONE ends conv-9/task-4.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"status","TaskId":"task-4"}}]}`, ts(-120)),
		fmt.Sprintf(`{"step_index":12,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Task: conv-9/task-4\nStatus: DONE\nCommand exited with code 0."}`, ts(-119)),
	}, "\n") + "\n"))

	// manage_task(list) returning "No background tasks are currently running." ends remaining cmd (task-5) without ending subagent.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":13,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"list"}}]}`, ts(-110)),
		fmt.Sprintf(`{"step_index":14,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"No background tasks are currently running."}`, ts(-109)),
	}, "\n") + "\n"))

	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != subID {
		t.Fatalf("after task completions/reconciliation, only subagent should remain: %+v", runs)
	}
	ended := EndedCmds(ag)
	if len(ended) != 4 {
		t.Fatalf("EndedCmds len = %d (%+v), want 4", len(ended), ended)
	}
	if ended[0].ID != "conv-9/task-2" || ended[0].Status != "failed" || ended[0].Cwd != "/srv/app" || ended[0].Out != "/tmp/task 2.log" {
		t.Fatalf("ended[0] = %+v", ended[0])
	}
	if ended[1].ID != "conv-9/task-3" || ended[1].Status != "stopped" || ended[1].Cmd != "make lint" {
		t.Fatalf("ended[1] = %+v", ended[1])
	}
	if ended[2].ID != "conv-9/task-4" || ended[2].Status != "done" || ended[2].Code == nil || *ended[2].Code != 0 {
		t.Fatalf("ended[2] = %+v", ended[2])
	}
	if ended[3].ID != "conv-9/task-5" || ended[3].Status != "done" || ended[3].Cmd != "make e2e" {
		t.Fatalf("ended[3] = %+v", ended[3])
	}

	// Global stop notice with "subagents and background tasks" clears subagent + new cmd.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":15,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 99","toolSummary":"Sleep"}}]}`, ts(-90)),
		fmt.Sprintf(`{"step_index":16,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-16\nTask Description: Sleep"}`, ts(-89)),
		fmt.Sprintf(`{"step_index":17,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-80), ts(-80)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("global stop notice did not clear all runs: %+v", runs)
	}
	ended = EndedCmds(ag)
	if len(ended) != 5 || ended[4].ID != "conv-9/task-16" || ended[4].Status != "stopped" {
		t.Fatalf("ended after global stop = %+v", ended)
	}

	// EndedOnHost records reaped cmd in EndedCmds.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":18,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"echo host-reap","toolSummary":"Host reap"}}]}`, ts(-70)),
		fmt.Sprintf(`{"step_index":19,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-9/task-19\nTask Description: Host reap"}`, ts(-69)),
	}, "\n") + "\n"))
	ag.EndedOnHost(func(r Running) bool { return r.ID == "conv-9/task-19" })
	ended = EndedCmds(ag)
	if len(ended) != 6 || ended[5].ID != "conv-9/task-19" || ended[5].Cmd != "echo host-reap" {
		t.Fatalf("ended after EndedOnHost = %+v", ended)
	}

	// QueueSince filters EndedCmds by start time.
	ag.QueueSince(now.Add(-85 * time.Second).UnixMilli())
	filtered := EndedCmds(ag)
	if len(filtered) != 1 || filtered[0].ID != "conv-9/task-19" {
		t.Fatalf("QueueSince filtered EndedCmds = %+v, want only task-19", filtered)
	}

	// Prepend enriches short-ID kill in newer chunk with full metadata from older chunk.
	older := NewAgy()
	older.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./...","Cwd":"/repo","toolSummary":"Go tests"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-x/task-2\nTask Description: Go tests\nTask logs are available at: file:///tmp/t2.log"}`, ts(-99)),
	}, "\n") + "\n"))
	newer := NewAgy()
	newer.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"task-2"}}]}`, ts(-50)),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Task \"task-2\" cancelled."}`, ts(-49)),
	}, "\n") + "\n"))
	newer.Prepend(older)
	if len(newer.Running()) != 0 {
		t.Fatalf("Prepend short-ID kill did not end conv-x/task-2: %+v", newer.Running())
	}
	pEnded := EndedCmds(newer)
	if len(pEnded) != 1 || pEnded[0].ID != "conv-x/task-2" || pEnded[0].What != "Go tests" || pEnded[0].Cmd != "go test ./..." || pEnded[0].Cwd != "/repo" || pEnded[0].Out != "/tmp/t2.log" || pEnded[0].Status != "stopped" {
		t.Fatalf("Prepend enriched EndedCmds = %+v", pEnded)
	}
}

func TestAgyWakeupWorkingSwarmWaitAndOrphanGeneric(t *testing.T) {
	// 1. UI-only SYSTEM_SDK with empty content does not flip idle -> busy.
	ag := NewAgy()
	ag.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:00:00Z","content":"Done."}` + "\n"))
	if ag.Status() != "idle" {
		t.Fatalf("status = %q, want idle", ag.Status())
	}
	ag.Feed([]byte(`{"step_index":2,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-20T09:00:01Z","content":""}` + "\n"))
	if ag.Status() != "idle" {
		t.Fatalf("empty SYSTEM_SDK flipped status to %q", ag.Status())
	}

	// 2. Real wakeup <SYSTEM_MESSAGE> flips idle -> busy.
	ag.Feed([]byte(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-20T09:00:05Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T09:00:05Z sender=11111111-2222-4333-8444-555555555555 priority=MESSAGE_PRIORITY_NORMAL content=finished\n</SYSTEM_MESSAGE>"}` + "\n"))
	if ag.Status() != "busy" {
		t.Fatalf("status after real wakeup SYSTEM_MESSAGE = %q, want busy", ag.Status())
	}

	// 3. swarm_wait completing DONE with no pending tools flips busy -> idle.
	ag.Feed([]byte(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T09:01:00Z","tool_calls":[{"name":"swarm_wait","args":{}}]}` + "\n"))
	if ag.Status() != "busy" {
		t.Fatalf("status with pending swarm_wait = %q, want busy", ag.Status())
	}
	ag.Feed([]byte(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:01:02Z","content":"Waiting on swarm board."}` + "\n"))
	if ag.Status() != "idle" {
		t.Fatalf("status after swarm_wait DONE = %q, want idle", ag.Status())
	}

	// 4. Tail-sliced orphan GENERIC chunk sets status known & busy (not "").
	tailOnly := NewAgy()
	tailOnly.Feed([]byte(`{"step_index":99,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T09:02:00Z","content":"giant tool result"}` + "\n"))
	if tailOnly.Status() != "busy" {
		t.Fatalf("orphan GENERIC status = %q, want busy", tailOnly.Status())
	}
}

func TestAgyContextSummaryAndSystemMessageEnvelopeHygiene(t *testing.T) {
	// 1. User quoting <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> inside <USER_REQUEST> stays intact.
	ag := NewAgy()
	ag.Feed([]byte(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:00:00Z","content":"<CONTEXT_SUMMARY>\nPrior work summary\n</CONTEXT_SUMMARY>\n<USER_REQUEST>\nWhy did <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> appear?\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nlocal time\n</ADDITIONAL_METADATA>"}` + "\n"))
	es := ag.Since(0)
	if len(es) != 3 {
		t.Fatalf("got %d entries, want 3 (compact event + summary + user): %+v", len(es), es)
	}
	if es[0].Role != RoleNote || es[0].Parts[0].Event == nil || es[0].Parts[0].Event.Kind != EventCompact {
		t.Fatalf("es[0] = %+v", es[0])
	}
	if es[1].Role != RoleSummary || es[1].Parts[0].Text != "Prior work summary" {
		t.Fatalf("es[1] = %+v", es[1])
	}
	if es[2].Role != RoleUser || es[2].Parts[0].Text != "Why did <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> appear?" {
		t.Fatalf("es[2] = %+v", es[2])
	}
	if ag.Title() != "Why did <SYSTEM_MESSAGE> and <CONTEXT_SUMMARY> appear?" {
		t.Fatalf("title = %q", ag.Title())
	}

	// 2. Standalone <CONTEXT_SUMMARY> + <SYSTEM_MESSAGE> without <USER_REQUEST> must NEVER emit RoleUser or set title, and must NOT wipe pending tools.
	ag2 := NewAgy()
	ag2.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:01:00Z","tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}}]}`,
		`{"step_index":2,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:01:01Z","content":"<CONTEXT_SUMMARY>\nCompacted history\n</CONTEXT_SUMMARY>\n<ADDITIONAL_METADATA>\nmeta\n</ADDITIONAL_METADATA>\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T10:01:01Z sender=system priority=MESSAGE_PRIORITY_NORMAL content=Resumed after compaction\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:01:02Z","content":"package main"}`,
	}, "\n") + "\n"))
	if ag2.Title() != "" {
		t.Fatalf("title wrongly set from <CONTEXT_SUMMARY>: %q", ag2.Title())
	}
	es2 := ag2.Since(0)
	for _, e := range es2 {
		if e.Role == RoleUser {
			t.Fatalf("unexpected RoleUser entry from <CONTEXT_SUMMARY>+<SYSTEM_MESSAGE>: %+v", e)
		}
	}
	if !es2[0].Parts[0].Tool.Done || es2[0].Parts[0].Tool.Result != "package main" {
		t.Fatalf("pending tool wiped by <CONTEXT_SUMMARY>+<SYSTEM_MESSAGE>: %+v", es2[0].Parts[0].Tool)
	}
	lastEv := es2[len(es2)-1].Parts[0].Event
	if lastEv == nil || lastEv.Kind != EventNotice || lastEv.Text != "Resumed after compaction" {
		t.Fatalf("fallback notice did not strip [Message] header: %+v", lastEv)
	}
}

func TestAgyUpdateStepsArtifactsAskQuestionToolsAndTokens(t *testing.T) {
	subID := "33333333-4444-4555-8666-777777777777"
	ag := NewAgy()

	// 1. update_steps (stringified JSON array) + rollback on ERROR + ArtifactMetadata (stringified JSON) + ask_question + tool mappings.
	stepsJSON := `"[{\"title\":\"Step A\",\"status\":\"done\"},{\"title\":\"Step B\",\"status\":\"in_progress\"},{\"title\":\"Step C\",\"status\":\"pending\"},{\"title\":\"Step D\",\"status\":\"skipped\"},{\"title\":\"Step E\",\"status\":\"failed\"}]"`
	artJSON := `"{\"Summary\":\"Design spec\",\"UserFacing\":true,\"RequestFeedback\":true}"`
	asksJSON := `"[{\"question\":\"Which deploy target?\\nSecond line\",\"is_multi_select\":false,\"options\":[{\"text\":\"Staging\"},{\"id\":\"prod\",\"description\":\"Production\"}]},{\"question\":\"Notes?\"}]"`
	editsJSON := `"[{\"Target\":\"old1\",\"Replacement\":\"new1\",\"StartLine\":10}]"`

	ag.Feed([]byte(fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:00:00Z","model":"claude-sonnet-4-6[1m]","input_tokens":10000,"cache_read_tokens":20000,"tool_calls":[{"name":"update_steps","args":{"steps":%s}},{"name":"write_to_file","args":{"Path":"/brain/spec.md","Content":"# Spec\nline2","ArtifactMetadata":%s}},{"name":"write_file","args":{"Path":"/repo/log.txt","Content":"more","Append":"true"}},{"name":"edit_file","args":{"Path":"/brain/spec.md","Edits":%s,"ArtifactMetadata":{"Summary":"Updated spec","UserFacing":true,"RequestFeedback":false}}},{"name":"ask_question","args":{"Questions":%s}},{"name":"view_file","args":{"Path":"/repo/a.go"}},{"name":"list_directory","args":{"DirectoryPath":"/repo"}},{"name":"code_search","args":{"Query":"foo","SearchPath":"/repo"}},{"name":"list_resources","args":{"ServerName":"notion"}},{"name":"read_resource","args":{"ServerName":"notion","Uri":"notion://page/1"}},{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_click","Arguments":{"ref":"btn-1"}}},{"name":"search_web","args":{"query":"golang regexp","domain":"pkg.go.dev"}},{"name":"run_workflow","args":{"Script":"echo hello\necho world"}},{"name":"invoke_subagent","args":{"Role":"Reviewer","Prompt":"Audit"}}]}`, stepsJSON, artJSON, editsJSON, asksJSON) + "\n"))

	// Check 1M Claude window.
	if m := ag.Meta(); m.Window != 1_000_000 || m.WindowBy != "model" || m.Context != 30000 {
		t.Fatalf("meta = %+v, want 1M window & 30000 context", m)
	}
	// Check Tasks().
	tasks := ag.Tasks()
	if len(tasks) != 5 || tasks[0].Status != "completed" || tasks[1].Status != "in_progress" || tasks[2].Status != "pending" || tasks[3].Status != "completed" || tasks[4].Status != "pending" {
		t.Fatalf("tasks = %+v", tasks)
	}

	parts := ag.Since(0)[0].Parts
	if len(parts) != 14 {
		t.Fatalf("parts = %d, want 14", len(parts))
	}
	if tl := parts[0].Tool; tl.Name != "TodoWrite" || !strings.Contains(tl.Title, "2/5 done") || !strings.Contains(tl.Detail, "[x] Step A") || !strings.Contains(tl.Detail, "[~] Step B") || !strings.Contains(tl.Detail, "[-] Step D") || !strings.Contains(tl.Detail, "[!] Step E") {
		t.Fatalf("update_steps tool = %+v", tl)
	}
	if tl := parts[1].Tool; tl.Name != "Write" || tl.ArtifactSummary != "Design spec" || !tl.ArtifactUser || !tl.ArtifactFeedback || tl.Title != "Design spec" {
		t.Fatalf("write_to_file artifact tool = %+v", tl)
	}
	if tl := parts[2].Tool; tl.Name != "Write" || tl.Title != "append" {
		t.Fatalf("write_file append tool = %+v", tl)
	}
	if tl := parts[3].Tool; tl.Name != "Edit" || tl.ArtifactSummary != "Updated spec" || !tl.ArtifactUser || tl.ArtifactFeedback || tl.Add != 1 || tl.Del != 1 {
		t.Fatalf("edit_file artifact/stringified Edits tool = %+v", tl)
	}
	if tl := parts[4].Tool; tl.Name != "AskUserQuestion" || tl.Title != "Which deploy target?" || tl.Detail != "" || len(tl.Asks) != 2 || len(tl.Asks[0].Options) != 2 || tl.Asks[0].Options[0].Label != "Staging" || tl.Asks[0].Options[1].Label != "prod" {
		t.Fatalf("ask_question tool = %+v", tl)
	}
	if parts[5].Tool.Name != "Read" || parts[6].Tool.Name != "LS" || parts[7].Tool.Name != "Grep" || parts[8].Tool.Name != "ListMcpResources" || parts[9].Tool.Name != "ReadMcpResource" {
		t.Fatalf("mapped tool names = %q %q %q %q %q", parts[5].Tool.Name, parts[6].Tool.Name, parts[7].Tool.Name, parts[8].Tool.Name, parts[9].Tool.Name)
	}
	if tl := parts[10].Tool; tl.Name != "mcp__playwright__browser_click" || !strings.Contains(tl.Detail, `"ref":"btn-1"`) {
		t.Fatalf("call_mcp_tool = %+v", tl)
	}
	if tl := parts[11].Tool; tl.Name != "WebSearch" || tl.Detail != "golang regexp site:pkg.go.dev" {
		t.Fatalf("search_web = %+v", tl)
	}
	if tl := parts[12].Tool; tl.Name != "run_workflow" || tl.Detail != "echo hello" {
		t.Fatalf("run_workflow = %+v", tl)
	}

	// Answer ask_question with multiline write-in answer (after completing earlier 4 tools).
	for i := 0; i < 4; i++ {
		ag.Feed([]byte(fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:00:01Z","content":"ok"}`, 2+i) + "\n"))
	}
	ag.Feed([]byte(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:00:02Z","content":"Created At: 2026-11-20T11:00:00Z\nA1: Staging\nA2: First line\nSecond line\nThird line"}` + "\n"))
	askUpdated := ag.Since(0)[0].Parts[4].Tool
	if ans := askUpdated.Answers; len(ans) != 2 || ans[0] != "Staging" || ans[1] != "First line\nSecond line\nThird line" {
		t.Fatalf("multiline ask_question answers = %q", ans)
	}
	for i := 0; i < 8; i++ {
		ag.Feed([]byte(fmt.Sprintf(`{"step_index":%d,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:00:03Z","content":"ok"}`, 7+i) + "\n"))
	}
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":15,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:00:04Z","content":"conversationId: %s"}`, subID) + "\n"))

	// 2. send_message and manage_subagents resolve role name ("Reviewer") & singular ConversationId.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":16,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:01:00Z","tool_calls":[{"name":"send_message","args":{"Recipient":%q,"Message":"Check line 5"}},{"name":"manage_subagents","args":{"Action":"kill","ConversationId":%q}},{"name":"manage_task","args":{"Action":"send_input","TaskId":"task-9","Input":"y\n"}}]}`, subID, subID),
		`{"step_index":17,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:01:01Z","content":"delivered"}`,
		`{"step_index":18,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:01:02Z","content":"killed"}`,
		`{"step_index":19,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:01:03Z","content":"sent"}`,
	}, "\n") + "\n"))
	es := ag.Since(0)
	lastParts := es[len(es)-1].Parts
	if lastParts[0].Tool.Title != "Reviewer" {
		t.Fatalf("send_message did not resolve role title: %+v", lastParts[0].Tool)
	}
	if lastParts[1].Tool.Name != "TaskStop" || lastParts[1].Tool.Title != "Reviewer" || !strings.Contains(lastParts[1].Tool.Detail, "Reviewer") {
		t.Fatalf("manage_subagents singular kill = %+v", lastParts[1].Tool)
	}
	if lastParts[2].Tool.Name != "SendMessage" || lastParts[2].Tool.Title != "task-9" || lastParts[2].Tool.Detail != "y\n" {
		t.Fatalf("manage_task send_input = %+v", lastParts[2].Tool)
	}
	if len(ag.Running()) != 0 {
		t.Fatalf("singular ConversationId kill did not end subagent: %+v", ag.Running())
	}

	// 3. Out-of-order invalid-arg GENERIC error pairs with the named second tool without mispairing tool 0.
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":20,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:02:00Z","tool_calls":[{"name":"read_file","args":{"Path":"/repo/x.go"}},{"name":"update_steps","args":{"steps":[{"title":"Bad","status":"pending"}]}}]}`,
		`{"step_index":21,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T11:02:01Z","error":"Incorrect argument format for tool update_steps: invalid schema","content":""}`,
		`{"step_index":22,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T11:02:02Z","content":"package x"}`,
	}, "\n") + "\n"))
	es = ag.Since(0)
	pairParts := es[len(es)-1].Parts
	if pairParts[0].Tool.Error || pairParts[0].Tool.Result != "package x" {
		t.Fatalf("tool 0 (read_file) mispaired with out-of-order error: %+v", pairParts[0].Tool)
	}
	if !pairParts[1].Tool.Error {
		t.Fatalf("tool 1 (update_steps) did not receive its error: %+v", pairParts[1].Tool)
	}
	// Failed update_steps rolled back Tasks() to the previous 5 steps.
	if len(ag.Tasks()) != 5 {
		t.Fatalf("failed update_steps did not roll back tasks: %+v", ag.Tasks())
	}

	// 4. Context window & token jump stability:
	//    - ERROR/CANCELED PLANNER_RESPONSE must not overwrite meta.Context.
	//    - CHECKPOINT must not overwrite meta.Context with pre-compaction tokens.
	//    - Unknown model resets Window & WindowBy.
	ag.Feed([]byte(`{"step_index":23,"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","created_at":"2026-11-20T11:03:00Z","input_tokens":999999,"error":"rate limit"}` + "\n"))
	if ag.Meta().Context != 30000 {
		t.Fatalf("ERROR planner overwrote Context: %d", ag.Meta().Context)
	}
	ag.Feed([]byte(`{"step_index":24,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","created_at":"2026-11-20T11:03:05Z","input_tokens":500000,"cache_read_tokens":400000,"content":"Summary"}` + "\n"))
	if ag.Meta().Context != 0 {
		t.Fatalf("CHECKPOINT overwrote Context with pre-compaction tokens: %d", ag.Meta().Context)
	}
	ag.Feed([]byte(`{"step_index":25,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:03:10Z","model":"custom-orchestrator-v1","input_tokens":8000,"cache_read_tokens":4000,"content":"Post compact"}` + "\n"))
	if m := ag.Meta(); m.Context != 12000 || m.Window != 0 || m.WindowBy != "" {
		t.Fatalf("post-compact unknown model meta = %+v, want Context=12000 Window=0 WindowBy=''", m)
	}

	// 5. Prepend respects explicit empty update_steps (steps: []) vs unset.
	olderT := NewAgy()
	olderT.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:00:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[{"title":"Old","status":"pending"}]}}]}` + "\n"))
	newerEmpty := NewAgy()
	newerEmpty.Feed([]byte(`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T11:05:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[]}}]}` + "\n"))
	newerEmpty.Prepend(olderT)
	if len(newerEmpty.Tasks()) != 0 {
		t.Fatalf("Prepend overwrote explicit empty steps: %+v", newerEmpty.Tasks())
	}
}

func TestAgyMediaURLUnescapeAndInlineBase64(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\ninline1")
	jpg := []byte("\xff\xd8\xff\xe0inline2")
	b64 := func(d []byte) string { return base64.StdEncoding.EncodeToString(d) }

	row := fmt.Sprintf(`{"step_index":7,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T12:00:00Z","content":"<USER_REQUEST>Inspect images</USER_REQUEST>","media":[{"mime_type":"image/png","uri":"file:///home/u/my%%20pics/%%E6%%88%%AA%%E5%%9B%%BE.png"},{"mime_type":"image/png","uri":"","data":%q},{"mime_type":"image/jpeg","uri":"","inline_data":%q}]}`, b64(png), b64(jpg))
	ag := NewAgy()
	ag.Feed([]byte(row + "\n"))
	es := ag.Since(0)
	if len(es) != 1 || len(es[0].Parts) != 4 {
		t.Fatalf("entries = %+v", es)
	}
	if es[0].Parts[1].Path != "/home/u/my pics/截图.png" || es[0].Parts[1].From != "" {
		t.Fatalf("unescaped file:// part = %+v", es[0].Parts[1])
	}
	if es[0].Parts[2].From != "step-7.0" || es[0].Parts[3].From != "step-7.1" {
		t.Fatalf("inline image parts = %+v %+v", es[0].Parts[2], es[0].Parts[3])
	}

	// Round-trip through ImageAt + ImageOf.
	for i, want := range []struct {
		from  string
		media string
		data  []byte
	}{
		{"step-7.0", "image/png", png},
		{"step-7.1", "image/jpeg", jpg},
	} {
		id, idx, ok := ImageAt(want.from)
		if !ok || id != "step-7" || idx != i {
			t.Fatalf("ImageAt(%q) = %q %d %v", want.from, id, idx, ok)
		}
		media, data, err := ImageOf([]byte(row), id, idx)
		if err != nil || media != want.media || !bytes.Equal(data, want.data) {
			t.Fatalf("ImageOf(%q) = %q %x %v", want.from, media, data, err)
		}
	}

	// Malformed percent escape falls back gracefully.
	if got := agyMediaPath("file:///tmp/bad%ZZ.png"); got != "/tmp/bad%ZZ.png" {
		t.Fatalf("agyMediaPath fallback = %q", got)
	}
}

func TestAgyExtractPendingApprovalEnhanced(t *testing.T) {
	// 1. Double-JSON-encoded args + ask_question + call_mcp_tool.
	doubleEncoded := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\"","Cwd":"\"/srv/corral\""}}]}` + "\n"
	got := ExtractAgyPendingApproval([]byte(doubleEncoded))
	if !got.Complete || got.ToolName != "Bash" || got.Command != "go test ./..." || got.CWD != "/srv/corral" {
		t.Fatalf("double-encoded approval = %+v", got)
	}

	askRaw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Proceed with migration?","options":["Yes","No"]}]}}]}` + "\n"
	gotAsk := ExtractAgyPendingApproval([]byte(askRaw))
	if !gotAsk.Complete || gotAsk.ToolName != "AskUserQuestion" || gotAsk.Command != "Proceed with migration?" {
		t.Fatalf("ask_question approval = %+v", gotAsk)
	}

	mcpRaw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"search","Arguments":{"query":"plan"}}}]}` + "\n"
	gotMCP := ExtractAgyPendingApproval([]byte(mcpRaw))
	if !gotMCP.Complete || gotMCP.ToolName != "mcp__notion__search" || !strings.Contains(gotMCP.Command, `"query":"plan"`) {
		t.Fatalf("mcp approval = %+v", gotMCP)
	}

	// 2. Multiple pending calls: Complete MUST be false AND Candidates populated in call order (capped at 8).
	var calls []string
	for i := 1; i <= 10; i++ {
		calls = append(calls, fmt.Sprintf(`{"name":"run_command","args":{"CommandLine":"echo %d","Cwd":"/w"}}`, i))
	}
	multiRaw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[` + strings.Join(calls, ",") + `]}` + "\n"
	gotMulti := ExtractAgyPendingApproval([]byte(multiRaw))
	if gotMulti.Complete {
		t.Fatalf("multiple pending must have Complete=false: %+v", gotMulti)
	}
	if len(gotMulti.Candidates) != 8 || gotMulti.Candidates[0].Command != "echo 1" || gotMulti.Candidates[7].Command != "echo 8" {
		t.Fatalf("Candidates = %+v, want 8 candidates echo 1..8", gotMulti.Candidates)
	}

	// 3. Interleaved <SYSTEM_MESSAGE> USER_INPUT does not clear pending call.
	interleaved := strings.Join([]string{
		`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_to_file","args":{"Path":"/repo/out.txt","Content":"hi"}}]}`,
		`{"step_index":3,"type":"USER_INPUT","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T00:00:00Z sender=system priority=MESSAGE_PRIORITY_NORMAL content=ping\n</SYSTEM_MESSAGE>"}`,
	}, "\n") + "\n"
	gotInter := ExtractAgyPendingApproval([]byte(interleaved))
	if !gotInter.Complete || gotInter.ToolName != "Write" || gotInter.Command != "/repo/out.txt" {
		t.Fatalf("interleaved wakeup cleared approval: %+v", gotInter)
	}
}

func TestAgyRound2QuotedGlobalStopDoesNotWipeLiveTasks(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	subA := "aaaaaaaa-1111-4222-8333-444444444401"
	subB := "aaaaaaaa-1111-4222-8333-444444444402"

	ag := NewAgy()
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"SubA","Prompt":"A"}},{"name":"invoke_subagent","args":{"Role":"SubB","Prompt":"B"}},{"name":"run_command","args":{"CommandLine":"sleep 60","toolSummary":"Sleep"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"Check"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(-99), subA),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(-98), subB),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-4\nTask Description: Sleep"}`, ts(-97)),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-1/task-5\nTask Description: Check"}`, ts(-96)),
	}, "\n") + "\n"))
	if len(ag.Running()) != 4 {
		t.Fatalf("initial running = %+v, want 4", ag.Running())
	}

	// 1. Subagent reply quoting global stop notice must end ONLY subA.
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=SubA saw [Notice] All your subagents and background tasks have been stopped. in logs.\n</SYSTEM_MESSAGE>"}`, ts(-80), ts(-80), subA) + "\n"))
	if runs := ag.Running(); len(runs) != 3 {
		t.Fatalf("subagent quoting global stop wiped other live tasks: %+v", runs)
	}

	// 2. Background task still-running notice quoting global stop must keep all 3 alive.
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-4 priority=MESSAGE_PRIORITY_NORMAL content=Background command is still running after 30s:\n[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-70), ts(-70)) + "\n"))
	if runs := ag.Running(); len(runs) != 3 {
		t.Fatalf("task still-running quoting global stop wiped tasks: %+v", runs)
	}

	// 3. Background task completion quoting global stop must end ONLY task-4.
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-1/task-4 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-1/task-4\" finished with result:\n[Notice] All your subagents and background tasks have been stopped.\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-60), ts(-60)) + "\n"))
	if runs := ag.Running(); len(runs) != 2 {
		t.Fatalf("task done quoting global stop wiped subB/timer: %+v", runs)
	}

	// 4. Non-system sender or non-SYSTEM source or quoted line-2 in sender=system must NOT wipe live tasks.
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":9,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-55)),
		fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_NORMAL content=Quoted notice below:\n[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-50), ts(-50)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 2 {
		t.Fatalf("non-authoritative/quoted notice wiped live tasks: %+v", runs)
	}

	// 5. Real non-enveloped source=SYSTEM notice starting at line start clears all.
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":11,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-40)) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("authoritative SYSTEM global stop did not clear live tasks: %+v", runs)
	}
}

func TestAgyRound2ExtractPendingApprovalCompleteness(t *testing.T) {
	// 1. run_workflow with Description + Script must include actual Script, never only Description.
	wfScript := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_workflow","args":{"Description":"检查构建结果","Script":"make clean && make build"}}]}` + "\n"
	gotWF := ExtractAgyPendingApproval([]byte(wfScript))
	if !gotWF.Complete || gotWF.ToolName != "run_workflow" || !strings.Contains(gotWF.Command, "make clean && make build") {
		t.Fatalf("run_workflow Script approval = %+v, want Complete with Script", gotWF)
	}

	// 2. run_workflow with ScriptPath only.
	wfPath := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_workflow","args":{"Description":"Run script","ScriptPath":"/srv/work/run.py"}}]}` + "\n"
	gotWFP := ExtractAgyPendingApproval([]byte(wfPath))
	if !gotWFP.Complete || gotWFP.ToolName != "run_workflow" || gotWFP.Command != "/srv/work/run.py" {
		t.Fatalf("run_workflow ScriptPath approval = %+v", gotWFP)
	}

	// 3. run_workflow with Description only (no Script/ScriptPath) must NOT be Complete.
	wfDescOnly := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_workflow","args":{"Description":"检查构建结果"}}]}` + "\n"
	if got := ExtractAgyPendingApproval([]byte(wfDescOnly)); got.Complete {
		t.Fatalf("run_workflow Description-only must not be Complete: %+v", got)
	}

	// 4. run_workflow with oversized Script (> 65536 bytes): single -> Complete=false; multi -> clipped candidate preview.
	huge := strings.Repeat("a", 70000)
	wfHugeSingle := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_workflow","args":{"Script":%q}}]}`, huge) + "\n"
	if got := ExtractAgyPendingApproval([]byte(wfHugeSingle)); got.Complete {
		t.Fatalf("oversized run_workflow must not be Complete: %+v", got)
	}
	wfHugeMulti := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_workflow","args":{"Script":%q}},{"name":"run_command","args":{"CommandLine":"echo ok"}}]}`, huge) + "\n"
	gotMulti := ExtractAgyPendingApproval([]byte(wfHugeMulti))
	if gotMulti.Complete || len(gotMulti.Candidates) != 2 || len(gotMulti.Candidates[0].Command) > maxAgyPendingCmd {
		t.Fatalf("oversized multi candidates = %+v (len0=%d)", gotMulti, len(gotMulti.Candidates[0].Command))
	}

	// 5. invoke_subagent (Agent): must include Prompt; Role-only must NOT be Complete.
	agentFull := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Reviewer","Prompt":"Audit auth.go"}}]}` + "\n"
	gotAgent := ExtractAgyPendingApproval([]byte(agentFull))
	if !gotAgent.Complete || gotAgent.ToolName != "Agent" || gotAgent.Command != "Reviewer: Audit auth.go" {
		t.Fatalf("Agent approval = %+v", gotAgent)
	}
	agentRoleOnly := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Reviewer"}}]}` + "\n"
	if got := ExtractAgyPendingApproval([]byte(agentRoleOnly)); got.Complete {
		t.Fatalf("Agent Role-only must not be Complete: %+v", got)
	}

	// 6. ask_question: multi-question formats all questions; truncated question (> maxAskText) or dropped questions -> Complete=false.
	askMulti := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Deploy now?"},{"question":"Which region?"}]}}]}` + "\n"
	gotAskMulti := ExtractAgyPendingApproval([]byte(askMulti))
	if !gotAskMulti.Complete || !strings.Contains(gotAskMulti.Command, "Deploy now?") || !strings.Contains(gotAskMulti.Command, "Which region?") {
		t.Fatalf("multi ask_question approval = %+v", gotAskMulti)
	}
	longQ := strings.Repeat("Q", maxAskText+500)
	askLong := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":%q}]}}]}`, longQ) + "\n"
	if got := ExtractAgyPendingApproval([]byte(askLong)); got.Complete {
		t.Fatalf("truncated ask_question must not be Complete: %+v", got)
	}
	var manyQs []string
	for i := 0; i < maxAsks+2; i++ {
		manyQs = append(manyQs, fmt.Sprintf(`{"question":"Q%d?"}`, i))
	}
	askTooMany := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[%s]}}]}`, strings.Join(manyQs, ",")) + "\n"
	if got := ExtractAgyPendingApproval([]byte(askTooMany)); got.Complete {
		t.Fatalf("ask_question with dropped questions must not be Complete: %+v", got)
	}
}

func TestAgyRound2PrependDoesNotResurrectAfterGlobalStopOrEmptyList(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }

	// Case A: global stop in newer chunk prevents older cmd + timer resurrection.
	older := NewAgy()
	older.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"make test","toolSummary":"Make test"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"Check"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-a/task-2\nTask Description: Make test"}`, ts(-99)),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-a/task-3\nTask Description: Check"}`, ts(-98)),
	}, "\n") + "\n"))
	newer := NewAgy()
	newer.Feed([]byte(fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=[Notice] All your background tasks have been stopped.\n</SYSTEM_MESSAGE>"}`, ts(-50), ts(-50)) + "\n"))
	newer.Prepend(older)
	if runs := newer.Running(); len(runs) != 0 {
		t.Fatalf("Prepend resurrected cmd/timer after global stop: %+v", runs)
	}
	ended := EndedCmds(newer)
	if len(ended) != 1 || ended[0].ID != "conv-a/task-2" || ended[0].Status != "stopped" {
		t.Fatalf("EndedCmds after cross-chunk global stop = %+v", ended)
	}

	// Case B: manage_task(list) empty in newer chunk prevents older cmd + timer resurrection.
	olderB := NewAgy()
	olderB.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"make lint","toolSummary":"Lint"}},{"name":"schedule","args":{"DurationSeconds":300,"Prompt":"Watch"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-b/task-2\nTask Description: Lint"}`, ts(-99)),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-b/task-3\nTask Description: Watch"}`, ts(-98)),
	}, "\n") + "\n"))
	newerB := NewAgy()
	newerB.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"list"}}]}`, ts(-50)),
		fmt.Sprintf(`{"step_index":11,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"No background tasks are currently running."}`, ts(-49)),
	}, "\n") + "\n"))
	newerB.Prepend(olderB)
	if runs := newerB.Running(); len(runs) != 0 {
		t.Fatalf("Prepend resurrected cmd/timer after manage_task(list) empty: %+v", runs)
	}
	endedB := EndedCmds(newerB)
	if len(endedB) != 1 || endedB[0].ID != "conv-b/task-2" || endedB[0].Status != "done" {
		t.Fatalf("EndedCmds after cross-chunk manage_task(list) empty = %+v", endedB)
	}
}

func TestAgyRound2CrossChunkCronMaxIterations(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }

	makeOlder := func() *Agy {
		o := NewAgy()
		o.Feed([]byte(strings.Join([]string{
			fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2,"Prompt":"Poll"}}]}`, ts(-100)),
			fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-c/task-2\nTask Description: Poll"}`, ts(-99)),
		}, "\n") + "\n"))
		return o
	}

	// Iteration 2 (>= MaxIterations=2) seen in newer before Prepend -> cron must end.
	newerDone := NewAgy()
	newerDone.Feed([]byte(fmt.Sprintf(`{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-c/task-2 priority=MESSAGE_PRIORITY_HIGH content=Cron schedule triggered (iteration 2). Poll\n</SYSTEM_MESSAGE>"}`, ts(-20), ts(-20)) + "\n"))
	newerDone.Prepend(makeOlder())
	if runs := newerDone.Running(); len(runs) != 0 {
		t.Fatalf("cron reaching MaxIterations across Prepend stayed running: %+v", runs)
	}
	if ended := EndedCmds(newerDone); len(ended) != 0 {
		t.Fatalf("cron must not appear in EndedCmds: %+v", ended)
	}

	// Iteration 1 (< MaxIterations=2) -> cron stays running.
	newerLive := NewAgy()
	newerLive.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-c/task-2 priority=MESSAGE_PRIORITY_HIGH content=Cron schedule triggered (iteration 1). Poll\n</SYSTEM_MESSAGE>"}`, ts(-40), ts(-40)) + "\n"))
	newerLive.Prepend(makeOlder())
	if runs := newerLive.Running(); len(runs) != 1 || runs[0].ID != "conv-c/task-2" {
		t.Fatalf("cron below MaxIterations should remain running: %+v", runs)
	}
}

func TestAgyRound2PrependInterleavedWakeupAndSwarmWaitIdle(t *testing.T) {
	// P2-5: Interleaved <SYSTEM_MESSAGE> wakeup in newer must not drop unmatched o.pending tool calls.
	older := NewAgy()
	older.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:00Z","tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}},{"name":"read_file","args":{"Path":"/repo/b.go"}}]}` + "\n"))
	newer := NewAgy()
	newer.Feed([]byte(strings.Join([]string{
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:01Z","content":"package a"}`,
		`{"step_index":3,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T10:00:02Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T10:00:02Z sender=system priority=MESSAGE_PRIORITY_NORMAL content=Background ping\n</SYSTEM_MESSAGE>"}`,
	}, "\n") + "\n"))
	newer.Prepend(older)
	// Subsequent GENERIC for b.go must pair with the carried-forward pending tool call.
	newer.Feed([]byte(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:03Z","content":"package b"}` + "\n"))
	es := newer.Since(0)
	if len(es) < 1 || len(es[0].Parts) != 2 {
		t.Fatalf("entries after Prepend = %+v", es)
	}
	if !es[0].Parts[0].Tool.Done || es[0].Parts[0].Tool.Result != "package a" {
		t.Fatalf("tool 0 = %+v, want package a", es[0].Parts[0].Tool)
	}
	if !es[0].Parts[1].Tool.Done || es[0].Parts[1].Tool.Result != "package b" {
		t.Fatalf("tool 1 not paired across interleaved wakeup: %+v", es[0].Parts[1].Tool)
	}

	// P2-6: Cross-chunk swarm_wait orphan GENERIC(DONE) sets idle after Prepend.
	olderSW := NewAgy()
	olderSW.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:00Z","tool_calls":[{"name":"swarm_wait","args":{}}]}` + "\n"))
	newerSW := NewAgy()
	newerSW.Feed([]byte(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:05Z","content":"waiting"}` + "\n"))
	if newerSW.Status() != "busy" {
		t.Fatalf("orphan GENERIC before Prepend status = %q, want busy", newerSW.Status())
	}
	newerSW.Prepend(olderSW)
	if newerSW.Status() != "idle" {
		t.Fatalf("cross-chunk swarm_wait DONE status = %q, want idle", newerSW.Status())
	}

	// If newer also saw a waking <SYSTEM_MESSAGE> after swarm_wait DONE, status stays busy.
	olderSW2 := NewAgy()
	olderSW2.Feed([]byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T10:00:00Z","tool_calls":[{"name":"swarm_wait","args":{}}]}` + "\n"))
	newerSW2 := NewAgy()
	newerSW2.Feed([]byte(strings.Join([]string{
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T10:00:05Z","content":"waiting"}`,
		`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-20T10:00:06Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-20T10:00:06Z sender=system priority=MESSAGE_PRIORITY_NORMAL content=Board update\n</SYSTEM_MESSAGE>"}`,
	}, "\n") + "\n"))
	newerSW2.Prepend(olderSW2)
	if newerSW2.Status() != "busy" {
		t.Fatalf("swarm_wait DONE followed by wakeup status = %q, want busy", newerSW2.Status())
	}
}

func TestAgyRound2EndedOnHostOverwriteAndDaemonUnknownExclusion(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }

	// P2-7a: Single-chunk EndedOnHost speculative "done" overwritten by authoritative non-zero exit code.
	ag := NewAgy()
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"make test","Cwd":"/srv/app","toolSummary":"Make test"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-7/task-2\nTask Description: Make test"}`, ts(-99)),
	}, "\n") + "\n"))
	ag.EndedOnHost(func(r Running) bool { return r.ID == "conv-7/task-2" })
	ended := EndedCmds(ag)
	if len(ended) != 1 || ended[0].Status != "done" || ended[0].Code != nil {
		t.Fatalf("after EndedOnHost = %+v", ended)
	}
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-7/task-2 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-7/task-2\" finished with result:\nCommand exited with code 2.\n</SYSTEM_MESSAGE>"}`, ts(-80), ts(-80)) + "\n"))
	ended = EndedCmds(ag)
	if len(ended) != 1 || ended[0].Status != "failed" || ended[0].Code == nil || *ended[0].Code != 2 || ended[0].Cmd != "make test" || ended[0].Cwd != "/srv/app" {
		t.Fatalf("authoritative completion did not overwrite host-reaped status: %+v", ended)
	}

	// P2-7b: Cross-chunk Prepend: EndedOnHost in older overwritten by authoritative completion in newer.
	older := NewAgy()
	older.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"make build","toolSummary":"Build"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-7/task-3\nTask Description: Build"}`, ts(-99)),
	}, "\n") + "\n"))
	older.EndedOnHost(func(r Running) bool { return true })
	newer := NewAgy()
	newer.Feed([]byte(fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-7/task-3 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-7/task-3\" finished with result:\nCommand exited with code 137.\n</SYSTEM_MESSAGE>"}`, ts(-70), ts(-70)) + "\n"))
	// Before Prepend, unseen task ID must NOT fabricate an empty EndedCmd.
	if got := EndedCmds(newer); len(got) != 0 {
		t.Fatalf("unseen task ID fabricated EndedCmd before Prepend: %+v", got)
	}
	newer.Prepend(older)
	ended = EndedCmds(newer)
	if len(ended) != 1 || ended[0].ID != "conv-7/task-3" || ended[0].Status != "failed" || ended[0].Code == nil || *ended[0].Code != 137 || ended[0].Cmd != "make build" {
		t.Fatalf("Prepend did not upgrade host-reaped status: %+v", ended)
	}

	// P2-8: IsDaemon run_command and unknown task IDs must NEVER appear in EndedCmds (single-chunk and Prepend).
	agD := NewAgy()
	agD.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm run dev","IsDaemon":true,"toolSummary":"Dev server"}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-8/task-1\nTask Description: Dev server"}`, ts(-99)),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-8/task-1 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-8/task-1\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-80), ts(-80)),
		fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-8/task-999 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-8/task-999\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-75), ts(-75)),
	}, "\n") + "\n"))
	if got := EndedCmds(agD); len(got) != 0 {
		t.Fatalf("daemon or unknown task appeared in EndedCmds: %+v", got)
	}

	olderD := NewAgy()
	olderD.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"vite","IsDaemon":true}}]}`, ts(-100)),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-8/task-2"}`, ts(-99)),
	}, "\n") + "\n"))
	newerD := NewAgy()
	newerD.Feed([]byte(fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-8/task-2 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-8/task-2\" finished with result:\nCommand exited with code 0.\n</SYSTEM_MESSAGE>"}`, ts(-60), ts(-60)) + "\n"))
	newerD.Prepend(olderD)
	if got := EndedCmds(newerD); len(got) != 0 {
		t.Fatalf("cross-chunk daemon appeared in EndedCmds: %+v", got)
	}
}

func TestAgyRound2SequentialFailedUpdateStepsRollback(t *testing.T) {
	ag := NewAgy()
	// Establish confirmed checklist X = [X1, X2].
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T12:00:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[{"title":"X1","status":"done"},{"title":"X2","status":"in_progress"}]}}]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T12:00:01Z","content":"OK"}`,
	}, "\n") + "\n"))

	// Case 1: Batch issues update_steps(A) then update_steps(B) and BOTH fail -> must roll back to X, NOT A.
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T12:01:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[{"title":"A1","status":"pending"}]}},{"name":"update_steps","args":{"steps":[{"title":"B1","status":"pending"}]}}]}`,
		`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T12:01:01Z","error":"bad A"}`,
		`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T12:01:02Z","error":"bad B"}`,
	}, "\n") + "\n"))
	tasks := ag.Tasks()
	if len(tasks) != 2 || tasks[0].Subject != "X1" || tasks[1].Subject != "X2" {
		t.Fatalf("both-failed batch corrupted tasks to %+v, want [X1, X2]", tasks)
	}

	// Case 2: Batch issues update_steps(A) (DONE) then update_steps(B) (ERROR) -> must end at A.
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T12:02:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[{"title":"A1","status":"done"}]}},{"name":"update_steps","args":{"steps":[{"title":"B1","status":"pending"}]}}]}`,
		`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T12:02:01Z","content":"OK"}`,
		`{"step_index":8,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T12:02:02Z","error":"bad B"}`,
	}, "\n") + "\n"))
	tasks = ag.Tasks()
	if len(tasks) != 1 || tasks[0].Subject != "A1" {
		t.Fatalf("A-ok B-err tasks = %+v, want [A1]", tasks)
	}

	// Case 3: Batch issues update_steps(C) (ERROR) then update_steps(D) (DONE) -> must end at D.
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T12:03:00Z","tool_calls":[{"name":"update_steps","args":{"steps":[{"title":"C1","status":"pending"}]}},{"name":"update_steps","args":{"steps":[{"title":"D1","status":"in_progress"}]}}]}`,
		`{"step_index":10,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T12:03:01Z","error":"bad C"}`,
		`{"step_index":11,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T12:03:02Z","content":"OK"}`,
	}, "\n") + "\n"))
	tasks = ag.Tasks()
	if len(tasks) != 1 || tasks[0].Subject != "D1" {
		t.Fatalf("C-err D-ok tasks = %+v, want [D1]", tasks)
	}
}

func TestAgyRound3NestedQuotedSystemMessageEnvelope(t *testing.T) {
	now := time.Now().UTC()
	ts := func(off int) string { return now.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	subA := "bbbbbbbb-1111-4222-8333-444444444401"
	subB := "bbbbbbbb-1111-4222-8333-444444444402"
	nestedStop := "<SYSTEM_MESSAGE>\n[Message] sender=system content=[Notice] All your subagents and background tasks have been stopped.\n</SYSTEM_MESSAGE>"
	preamble := "The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n"

	seedTwoSubs := func() *Agy {
		ag := NewAgy()
		ag.Feed([]byte(strings.Join([]string{
			fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent","args":{"Role":"SubA","Prompt":"A"}},{"name":"invoke_subagent","args":{"Role":"SubB","Prompt":"B"}}]}`, ts(-100)),
			fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(-99), subA),
			fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent conversationId: %s"}`, ts(-98), subB),
		}, "\n") + "\n"))
		if runs := ag.Running(); len(runs) != 2 {
			t.Fatalf("initial running = %+v, want 2", runs)
		}
		return ag
	}

	// 1. USER_INPUT wakeup from subA quoting full nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE> global stop.
	agUser := seedTwoSubs()
	userPayload := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Log excerpt:\n%s\n</SYSTEM_MESSAGE>", ts(-80), subA, nestedStop)
	agUser.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"USER_INPUT","status":"DONE","created_at":%q,"content":%q}`, ts(-80), userPayload) + "\n"))
	if runs := agUser.Running(); len(runs) != 1 || runs[0].ID != subB {
		t.Fatalf("USER_INPUT nested quoted <SYSTEM_MESSAGE> running = %+v, want only subB (%s)", runs, subB)
	}

	// 2. SYSTEM_MESSAGE step from subA quoting full nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE> global stop.
	agSys := seedTwoSubs()
	sysPayload := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Log excerpt:\n%s\n</SYSTEM_MESSAGE>", ts(-80), subA, nestedStop)
	agSys.Feed([]byte(fmt.Sprintf(`{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":%q}`, ts(-80), sysPayload) + "\n"))
	if runs := agSys.Running(); len(runs) != 1 || runs[0].ID != subB {
		t.Fatalf("SYSTEM_MESSAGE nested quoted <SYSTEM_MESSAGE> running = %+v, want only subB (%s)", runs, subB)
	}

	// 3. Background command completion quoting nested <SYSTEM_MESSAGE>...</SYSTEM_MESSAGE> ends only that task, keeping subB alive.
	agTask := seedTwoSubs()
	agTask.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"cat log","toolSummary":"Cat log"}}]}`, ts(-90)),
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: conv-r3/task-5\nTask Description: Cat log"}`, ts(-89)),
	}, "\n") + "\n"))
	taskPayload := preamble + fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=conv-r3/task-5 priority=MESSAGE_PRIORITY_HIGH content=Task id \"conv-r3/task-5\" finished with result:\n%s\nCommand exited with code 0.\n</SYSTEM_MESSAGE>", ts(-70), nestedStop)
	agTask.Feed([]byte(fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":%q}`, ts(-70), taskPayload) + "\n"))
	if runs := agTask.Running(); len(runs) != 2 {
		t.Fatalf("task completion quoting nested <SYSTEM_MESSAGE> wiped subagents: %+v", runs)
	}

	// 4. Authoritative outer sender=system global stop with preamble still stops remaining subagents.
	realStop := preamble + nestedStop
	agUser.Feed([]byte(fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":%q}`, ts(-60), realStop) + "\n"))
	if runs := agUser.Running(); len(runs) != 0 {
		t.Fatalf("authoritative outer sender=system stop left running: %+v", runs)
	}
}

func TestExtractAgyPendingApprovalPopulatesStructuredAsks(t *testing.T) {
	raw := []byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Deploy target?","header":"Target","options":[{"label":"Staging","description":"Pre-prod cluster"},{"label":"Production","description":"Live cluster"}]}]}}]}` + "\n")
	got := ExtractAgyPendingApproval(raw)
	if !got.Complete || got.ToolName != "AskUserQuestion" {
		t.Fatalf("ExtractAgyPendingApproval = %+v, want Complete=true ToolName=AskUserQuestion", got)
	}
	if len(got.Asks) != 1 || got.Asks[0].Question != "Deploy target?" || len(got.Asks[0].Options) != 2 {
		t.Fatalf("ExtractAgyPendingApproval.Asks = %+v, want 1 structured question with 2 options", got.Asks)
	}
	if got.Asks[0].Options[0].Label != "Staging" || got.Asks[0].Options[1].Label != "Production" {
		t.Fatalf("unexpected options: %+v", got.Asks[0].Options)
	}
}

func TestAgyEffortOfModelExtraAndNone(t *testing.T) {
	cases := []struct {
		model string
		want  string
	}{
		{model: "gemini-4-neon-extra", want: "xhigh"},
		{model: "gemini-4-neon-none", want: "none"},
		{model: "gemini-4-neon-xhigh", want: "xhigh"},
		{model: "gemini-4-neon-high", want: "high"},
		{model: "gemini-4-neon-medium", want: "medium"},
		{model: "gemini-4-neon-low", want: "low"},
		{model: "gemini-4-neon-max", want: "max"},
		{model: "gemini-4-neon", want: ""},
	}
	for _, tc := range cases {
		ag := NewAgy()
		ag.Feed([]byte(fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T12:00:00Z","model":%q,"content":"ok"}`+"\n", tc.model)))
		if got := ag.Meta().Effort; got != tc.want {
			t.Fatalf("model %q: meta.Effort = %q, want %q", tc.model, got, tc.want)
		}
	}
}

func TestAgyScheduleRawPromptTriggerPrependOverdueAndCron(t *testing.T) {
	base := time.Date(2026, 12, 19, 14, 35, 54, 0, time.UTC)
	ts := func(off int) string { return base.Add(time.Duration(off) * time.Second).Format(time.RFC3339) }
	convID := "95fae6e9-21c6-44dc-8ca8-ff0595a0c761"
	taskID := convID + "/task-2598"
	prompt := "Check buildq status and log tail for gate 20261219-143132.993-mh-gate-6eb1473d, then run live modelhub-test dual-track E2E acceptance."

	// 1. Real agy 1.6.1 one-shot timer: DurationSeconds:"150" + GENERIC "Task Description: Timer: 2m 30s, Prompt: ..."
	//    followed 152s later by raw prompt SYSTEM_MESSAGE without any "Scheduled timer ... has expired" prefix.
	ag := NewAgy()
	ag.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":2597,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":"150","Prompt":%q}}]}`, ts(0), fmt.Sprintf("%q", prompt)),
		fmt.Sprintf(`{"step_index":2598,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s\nTask Description: Timer: 2m 30s, Prompt: %s"}`, ts(1), taskID, prompt),
		fmt.Sprintf(`{"step_index":2599,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"Waiting 150s."}`, ts(2)),
	}, "\n") + "\n"))
	if runs := ag.Running(); len(runs) != 1 || runs[0].ID != taskID {
		t.Fatalf("before raw trigger: Running() = %+v, want [%s]", runs, taskID)
	}
	rev := ag.Rev()
	ag.Feed([]byte(fmt.Sprintf(`{"step_index":2600,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>"}`, ts(152), ts(152), taskID, prompt) + "\n"))
	if runs := ag.Running(); len(runs) != 0 {
		t.Fatalf("after raw prompt trigger: timer stuck in Running(): %+v", runs)
	}
	if ended := EndedCmds(ag); len(ended) != 0 {
		t.Fatalf("one-shot timer wrongly added to EndedCmds(): %+v", ended)
	}
	if ag.Status() != "busy" {
		t.Fatalf("Status() after raw timer trigger = %q, want busy", ag.Status())
	}
	got := ag.Since(rev)
	if len(got) != 1 || len(got[0].Parts) != 1 || got[0].Parts[0].Event == nil {
		t.Fatalf("expected single EventScheduled entry, got %+v", got)
	}
	ev := got[0].Parts[0].Event
	if ev.Kind != EventScheduled || ev.Loop || !strings.Contains(ev.Text, "Check buildq status") {
		t.Fatalf("unexpected scheduled event: %+v", ev)
	}

	// 2. Cross-chunk Prepend: older chunk starts task-2598, newer chunk sees raw prompt trigger from sender=task-2598.
	older := NewAgy()
	older.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":2597,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":"150","Prompt":%q}}]}`, ts(0), prompt),
		fmt.Sprintf(`{"step_index":2598,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s\nTask Description: Timer: 2m 30s, Prompt: %s"}`, ts(1), taskID, prompt),
	}, "\n") + "\n"))
	newer := NewAgy()
	newer.Feed([]byte(fmt.Sprintf(`{"step_index":2600,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>"}`, ts(152), ts(152), taskID, prompt) + "\n"))
	newer.Prepend(older)
	if runs := newer.Running(); len(runs) != 0 {
		t.Fatalf("Prepend resurrected fired one-shot timer: %+v", runs)
	}
	if ended := EndedCmds(newer); len(ended) != 0 {
		t.Fatalf("Prepend put fired one-shot timer into EndedCmds(): %+v", ended)
	}

	// 3. Orphan GENERIC Timer: 2m 30s + overdue fallback:
	//    (a) Log timestamp advances past duration (150s) + 90s -> expires automatically.
	orphanLog := NewAgy()
	orphanLog.Feed([]byte(fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-10\nTask Description: Timer: 2m 30s, Prompt: Check build"}`, ts(0), convID) + "\n"))
	if runs := orphanLog.Running(); len(runs) != 1 || runs[0].ID != convID+"/task-10" {
		t.Fatalf("orphan timer should be active initially: %+v", runs)
	}
	// Still alive at +200s (< 150 + 90 = 240s).
	orphanLog.Feed([]byte(fmt.Sprintf(`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"still waiting"}`, ts(200)) + "\n"))
	if runs := orphanLog.Running(); len(runs) != 1 {
		t.Fatalf("orphan timer expired prematurely at +200s: %+v", runs)
	}
	// Expires at +245s (>= 150 + 90 = 240s).
	orphanLog.Feed([]byte(fmt.Sprintf(`{"step_index":12,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"much later"}`, ts(245)) + "\n"))
	if runs := orphanLog.Running(); len(runs) != 0 {
		t.Fatalf("overdue orphan timer not dropped after log time +245s: %+v", runs)
	}

	//    (b) Live QueueSince session wall-clock fallback past duration (150s) + 120s without newer log rows.
	liveClock := NewAgy()
	liveClock.QueueSince(base.Add(-10 * time.Second).UnixMilli())
	liveClock.nowFn = func() time.Time { return base.Add(200 * time.Second) }
	liveClock.Feed([]byte(fmt.Sprintf(`{"step_index":10,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-11\nTask Description: Timer: 2m 30s, Prompt: Watch"}`, ts(0), convID) + "\n"))
	if runs := liveClock.Running(); len(runs) != 1 || runs[0].ID != convID+"/task-11" {
		t.Fatalf("live timer should stay active at wall +200s (< 270s): %+v", runs)
	}
	liveClock.nowFn = func() time.Time { return base.Add(275 * time.Second) }
	if runs := liveClock.Running(); len(runs) != 0 {
		t.Fatalf("live timer should expire at wall +275s (>= 270s): %+v", runs)
	}

	//    (c) Orphan GENERIC paired via Prepend with older PLANNER_RESPONSE updates idempotently without duplicating runOrder.
	preOld := NewAgy()
	preOld.Feed([]byte(fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":"150","TimerCondition":"never","Prompt":"Wait"}}]}`, ts(0)) + "\n"))
	preNew := NewAgy()
	preNew.Feed([]byte(fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s/task-2\nTask Description: Timer: 2m 30s, Prompt: Wait"}`, ts(1), convID) + "\n"))
	preNew.Prepend(preOld)
	if runs := preNew.Running(); len(runs) != 1 || runs[0].ID != convID+"/task-2" {
		t.Fatalf("orphan + Prepend duplicated or dropped timer: %+v", runs)
	}

	// 4. Cron raw prompt trigger (no "Cron schedule triggered" prefix) ends after reaching MaxIterations=2.
	cronAg := NewAgy()
	cronID := convID + "/task-300"
	cronAg.Feed([]byte(strings.Join([]string{
		fmt.Sprintf(`{"step_index":299,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2,"Prompt":"Check CI"}}]}`, ts(0)),
		fmt.Sprintf(`{"step_index":300,"source":"SYSTEM","type":"GENERIC","status":"RUNNING","created_at":%q,"content":"Tool is running as a background task with task id: %s\nTask Description: Cron: */5 * * * *, Prompt: Check CI"}`, ts(1), cronID),
	}, "\n") + "\n"))
	rev = cronAg.Rev()
	cronAg.Feed([]byte(fmt.Sprintf(`{"step_index":301,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Check CI\n</SYSTEM_MESSAGE>"}`, ts(300), ts(300), cronID) + "\n"))
	if runs := cronAg.Running(); len(runs) != 1 || runs[0].ID != cronID {
		t.Fatalf("cron should stay alive after raw prompt iter 1/2: %+v", runs)
	}
	if entries := cronAg.Since(rev); len(entries) != 1 || entries[0].Parts[0].Event == nil || entries[0].Parts[0].Event.Kind != EventScheduled || !entries[0].Parts[0].Event.Loop {
		t.Fatalf("cron raw trigger iter 1 event = %+v", entries)
	}
	cronAg.Feed([]byte(fmt.Sprintf(`{"step_index":302,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":%q,"content":"<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Check CI\n</SYSTEM_MESSAGE>"}`, ts(600), ts(600), cronID) + "\n"))
	if runs := cronAg.Running(); len(runs) != 0 {
		t.Fatalf("cron should end after raw prompt iter 2/2: %+v", runs)
	}
	if ended := EndedCmds(cronAg); len(ended) != 0 {
		t.Fatalf("cron wrongly added to EndedCmds(): %+v", ended)
	}

	// 5. Duration parsing edge cases (hours, minutes, seconds, cron).
	for _, tc := range []struct {
		desc       string
		wantSched  bool
		wantCron   bool
		wantDurSec int
	}{
		{"Timer: 2m 30s, Prompt: check in 5m", true, false, 150},
		{"timer: 1h 5m 10s", true, false, 3910},
		{"Timer: 45s", true, false, 45},
		{"Cron: */5 * * * *, Prompt: poll", true, true, 0},
		{"Build project", false, false, 0},
	} {
		isS, isC, dur := agyParseScheduleDesc(tc.desc)
		if isS != tc.wantSched || isC != tc.wantCron || dur != tc.wantDurSec {
			t.Fatalf("agyParseScheduleDesc(%q) = (%v,%v,%d), want (%v,%v,%d)", tc.desc, isS, isC, dur, tc.wantSched, tc.wantCron, tc.wantDurSec)
		}
	}
}

func TestAgySwarmToolParsing(t *testing.T) {
	ag := NewAgy()
	jsonStatus := `{"title":"Release Audit","members":[{"name":"coordinator","model":"gemini-4-neon-high","state":"working"},{"name":"reviewer-1","model":"gemini-4-neon","state":"waiting"},{"name":"reviewer-2","model":"gemini-4-neon","state":"stopped"}]}`
	textStatus := "Title: Text Swarm\nThe coordinator is waiting for user approval.\n- reviewer-1 (gemini-4-neon-high): working\nreviewer-2 | gemini-4-neon | waiting\nname=worker-3 model=pro state=killed\n"
	ag.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T01:00:00Z","tool_calls":[` +
			`{"name":"swarm","args":{"action":"add","name":"reviewer","n":3,"tasks":["auth","billing","search"],"workspace":"share","model":"gemini-4-neon-high","fork":"coordinator","brief":"Audit each module for regressions."}},` +
			`{"name":"swarm","args":{"action":"title","title":"Release Audit"}},` +
			`{"name":"swarm","args":{"action":"model","name":"reviewer-1","model":"pro"}},` +
			`{"name":"swarm","args":{"action":"kill","name":"reviewer-2"}},` +
			`{"name":"swarm","args":{"action":"status"}},` +
			`{"name":"swarm","args":{"action":"status"}}` +
			`]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:01Z","content":"Added reviewer-1, reviewer-2, reviewer-3"}`,
		`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:02Z","content":"Title updated"}`,
		`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:03Z","content":"Model switched"}`,
		`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:04Z","content":"Killed reviewer-2"}`,
		fmt.Sprintf(`{"step_index":6,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:05Z","content":%q}`, jsonStatus),
		fmt.Sprintf(`{"step_index":7,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-20T01:00:06Z","content":%q}`, textStatus),
	}, "\n") + "\n"))

	entries := ag.Since(0)
	if len(entries) != 1 || len(entries[0].Parts) != 6 {
		t.Fatalf("expected 1 entry with 6 swarm tool parts, got %+v", entries)
	}
	parts := entries[0].Parts

	// 1. add
	tAdd := parts[0].Tool
	if tAdd == nil || tAdd.Swarm == nil {
		t.Fatalf("add tool missing Swarm: %+v", tAdd)
	}
	if tAdd.Detail != "add reviewer ×3" || tAdd.Swarm.Action != "add" || tAdd.Swarm.Name != "reviewer" || tAdd.Swarm.Count != 3 ||
		tAdd.Swarm.Workspace != "share" || tAdd.Swarm.Model != "gemini-4-neon-high" || tAdd.Swarm.Fork != "coordinator" ||
		len(tAdd.Swarm.Tasks) != 3 || tAdd.Swarm.Brief != "Audit each module for regressions." {
		t.Fatalf("unexpected add swarm tool: detail=%q swarm=%+v", tAdd.Detail, tAdd.Swarm)
	}

	// 2. title
	tTitle := parts[1].Tool
	if tTitle.Detail != "title: Release Audit" || tTitle.Swarm == nil || tTitle.Swarm.Title != "Release Audit" {
		t.Fatalf("unexpected title swarm tool: detail=%q swarm=%+v", tTitle.Detail, tTitle.Swarm)
	}

	// 3. model
	tModel := parts[2].Tool
	if tModel.Detail != "model reviewer-1 → pro" || tModel.Swarm == nil || tModel.Swarm.Model != "pro" {
		t.Fatalf("unexpected model swarm tool: detail=%q swarm=%+v", tModel.Detail, tModel.Swarm)
	}

	// 4. kill
	tKill := parts[3].Tool
	if tKill.Detail != "kill reviewer-2" || tKill.Swarm == nil || tKill.Swarm.Action != "kill" || tKill.Swarm.Name != "reviewer-2" {
		t.Fatalf("unexpected kill swarm tool: detail=%q swarm=%+v", tKill.Detail, tKill.Swarm)
	}

	// 5. status (JSON)
	tJSON := parts[4].Tool
	if tJSON.Swarm == nil || tJSON.Swarm.Title != "Release Audit" || len(tJSON.Swarm.Members) != 3 {
		t.Fatalf("unexpected JSON status swarm: %+v", tJSON.Swarm)
	}
	if tJSON.Swarm.Members[0].Name != "coordinator" || tJSON.Swarm.Members[0].State != "working" ||
		tJSON.Swarm.Members[1].Name != "reviewer-1" || tJSON.Swarm.Members[1].State != "waiting" ||
		tJSON.Swarm.Members[2].Name != "reviewer-2" || tJSON.Swarm.Members[2].State != "stopped" {
		t.Fatalf("unexpected JSON status members: %+v", tJSON.Swarm.Members)
	}

	// 6. status (text / markdown table / key-value, ignoring English prose)
	tText := parts[5].Tool
	if tText.Swarm == nil || tText.Swarm.Title != "Text Swarm" || len(tText.Swarm.Members) != 3 {
		t.Fatalf("unexpected text status swarm: %+v", tText.Swarm)
	}
	if tText.Swarm.Members[0] != (SwarmMember{Name: "reviewer-1", Model: "gemini-4-neon-high", State: "working"}) ||
		tText.Swarm.Members[1] != (SwarmMember{Name: "reviewer-2", Model: "gemini-4-neon", State: "waiting"}) ||
		tText.Swarm.Members[2] != (SwarmMember{Name: "worker-3", Model: "pro", State: "killed"}) {
		t.Fatalf("unexpected text status members: %+v", tText.Swarm.Members)
	}
}
