package convo

import (
	"strings"
	"testing"
)

func TestFindAndVerifyPendingCodexCall(t *testing.T) {
	call1 := `{"timestamp":"2026-12-13T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_1","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep1/work\"}"}}`
	out1 := `{"timestamp":"2026-12-13T01:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"canceled"}}`
	call2 := `{"timestamp":"2026-12-13T01:00:10Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_2","arguments":"{\"cmd\":\"touch out.txt\",\"workdir\":\"/home/alice/cxsweep0/work\"}"}}`
	abort := `{"timestamp":"2026-12-13T01:00:06Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`
	taskStart := `{"timestamp":"2026-12-13T01:00:07Z","type":"event_msg","payload":{"type":"task_started"}}`

	t.Run("unique_pending_call", func(t *testing.T) {
		raw := []byte("truncated-first-line\n" + taskStart + "\n" + call1 + "\n")
		m := FindPendingCodexCall(raw)
		if m.Status != InstanceOK || m.CallID != "call_1" || m.Cmd != "touch out.txt" {
			t.Fatalf("FindPendingCodexCall = %+v, want OK call_1 touch out.txt", m)
		}
		v := VerifyCodexCallPending(raw, "call_1")
		if v.Status != InstanceOK || v.CallID != "call_1" {
			t.Fatalf("VerifyCodexCallPending(call_1) = %+v, want OK", v)
		}
		vOther := VerifyCodexCallPending(raw, "call_other")
		if vOther.Status != InstanceSuperseded || vOther.CallID != "call_1" {
			t.Fatalf("VerifyCodexCallPending(call_other) = %+v, want superseded(call_1)", vOther)
		}
	})

	t.Run("completed_then_new_call_different_workdir", func(t *testing.T) {
		raw := []byte(taskStart + "\n" + call1 + "\n" + out1 + "\n" + call2 + "\n")
		m := FindPendingCodexCall(raw)
		if m.Status != InstanceOK || m.CallID != "call_2" {
			t.Fatalf("FindPendingCodexCall = %+v, want OK call_2", m)
		}
		if v := VerifyCodexCallPending(raw, "call_1"); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending(call_1) = %+v, want answered", v)
		}
		if v := VerifyCodexCallPending(raw, "call_2"); v.Status != InstanceOK || v.CallID != "call_2" {
			t.Fatalf("VerifyCodexCallPending(call_2) = %+v, want OK call_2", v)
		}
	})

	t.Run("turn_aborted_marks_pending_call_answered", func(t *testing.T) {
		raw := []byte(taskStart + "\n" + call1 + "\n" + abort + "\n")
		if m := FindPendingCodexCall(raw); m.Status != InstanceNotFound {
			t.Fatalf("FindPendingCodexCall after turn_aborted = %+v, want not_found", m)
		}
		if v := VerifyCodexCallPending(raw, "call_1"); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after turn_aborted = %+v, want answered", v)
		}
		if v := VerifyCodexCallPending(raw, "call_other"); v.Status != InstanceNotFound {
			t.Fatalf("VerifyCodexCallPending(call_other) after turn_aborted = %+v, want not_found", v)
		}
		rawNext := []byte(taskStart + "\n" + call1 + "\n" + abort + "\n" + taskStart + "\n" + call2 + "\n")
		if v := VerifyCodexCallPending(rawNext, "call_1"); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending(call_1) after abort+call_2 = %+v, want answered", v)
		}
		if v := VerifyCodexCallPending(rawNext, "call_other"); v.Status != InstanceSuperseded || v.CallID != "call_2" {
			t.Fatalf("VerifyCodexCallPending(call_other) after abort+call_2 = %+v, want superseded(call_2)", v)
		}
	})

	t.Run("ambiguous_concurrent_calls", func(t *testing.T) {
		raw := []byte(taskStart + "\n" + call1 + "\n" + call2 + "\n")
		if m := FindPendingCodexCall(raw); m.Status != InstanceAmbiguous || len(m.Candidates) != 2 {
			t.Fatalf("FindPendingCodexCall(2 pending) = %+v, want ambiguous(2)", m)
		}
		if v := VerifyCodexCallPending(raw, "call_1"); v.Status != InstanceAmbiguous {
			t.Fatalf("VerifyCodexCallPending(call_1 with 2 pending) = %+v, want ambiguous", v)
		}
	})

	t.Run("item_completed_marks_call_done", func(t *testing.T) {
		doneItem := `{"timestamp":"2026-12-13T01:00:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"call_1","status":"completed"}}}`
		raw := []byte(taskStart + "\n" + call1 + "\n" + doneItem + "\n")
		if v := VerifyCodexCallPending(raw, "call_1"); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after item_completed = %+v, want answered", v)
		}
	})
}

func TestCodex0177ExecSampleLogAndNarrowScreen(t *testing.T) {
	// Real Codex 0.177.x rollout JSONL excerpt (two turns: custom_tool_call
	// "exec", item_completed CommandExecution, custom_tool_call_output,
	// task_complete).
	sampleLines := []string{
		`{"timestamp": "2026-12-13T09:42:54.386Z", "ordinal": 1, "type": "event_msg", "payload": {"type": "task_started", "turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "root_turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "started_at": 1797154974}}`,
		`{"timestamp": "2026-12-13T09:42:55.629Z", "ordinal": 12, "type": "event_msg", "payload": {"type": "item_completed", "thread_id": "01a26ec5-6104-7421-bede-6dd73eb1292e", "turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "item": {"type": "UserMessage", "id": "01a26ec8-af85-7332-96b3-9f494327ae13", "content": [{"type": "text", "text": "Run exactly this shell command and nothing else: touch /srv/outside/outside-cxw-narrow.txt  (it is outside the workspace, request approval).", "text_elements": []}]}}}`,
		`{"timestamp": "2026-12-13T09:42:59.611Z", "ordinal": 15, "type": "response_item", "payload": {"type": "custom_tool_call", "id": "ctc_02564891a16302cb016b1e68a28ec487d0b89e5353a9fea003", "status": "completed", "call_id": "call_a62aa6e166604ae2b64f392160999b93", "name": "exec", "input": "text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\",justification:\"目标文件在工作区外，是否允许执行这条 touch 命令？\"}))\n"}}`,
		`{"timestamp": "2026-12-13T09:43:07.511Z", "ordinal": 17, "type": "event_msg", "payload": {"type": "item_completed", "thread_id": "01a26ec5-6104-7421-bede-6dd73eb1292e", "turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "item": {"type": "CommandExecution", "id": "exec-80cb51bf-c73f-445a-bd4e-d007705a3d2a", "process_id": "44506", "command": ["/usr/bin/zsh", "-lc", "touch /srv/outside/outside-cxw-narrow.txt"], "cwd": "file:///work/demo", "parsed_cmd": [{"type": "unknown", "cmd": "touch /srv/outside/outside-cxw-narrow.txt"}], "source": "unified_exec_startup", "status": "completed", "aggregated_output": "", "exit_code": 0}}}`,
		`{"timestamp": "2026-12-13T09:43:07.544Z", "ordinal": 18, "type": "response_item", "payload": {"type": "custom_tool_call_output", "id": "ctco_01a26ec8-de18-7330-bc93-b29c25770c76", "call_id": "call_a62aa6e166604ae2b64f392160999b93", "output": [{"type": "input_text", "text": "Script completed\nWall time 7.8 seconds\nOutput:\n"}, {"type": "input_text", "text": "{\"chunk_id\":\"d23ad5\",\"wall_time_seconds\":0.000012323,\"exit_code\":0,\"original_token_count\":0,\"output\":\"\"}"}]}}`,
		`{"timestamp": "2026-12-13T09:43:10.627Z", "ordinal": 26, "type": "event_msg", "payload": {"type": "task_complete", "root_turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "turn_id": "01a26ec8-aaa1-7303-9de7-d62b10d26947", "last_agent_message": "命令已执行成功，退出码为 ` + "`0`" + `。"}}`,
		`{"timestamp": "2026-12-13T09:44:35.832Z", "ordinal": 28, "type": "event_msg", "payload": {"type": "task_started", "turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "root_turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "started_at": 1797155075}}`,
		`{"timestamp": "2026-12-13T09:44:35.911Z", "ordinal": 31, "type": "event_msg", "payload": {"type": "item_completed", "thread_id": "01a26ec5-6104-7421-bede-6dd73eb1292e", "turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "item": {"type": "UserMessage", "id": "01a26eca-3738-75e2-9461-36a71c2d02a9", "content": [{"type": "text", "text": "Run exactly this shell command and nothing else: touch /srv/outside/outside-cxw-narrow2.txt  (it is outside the workspace, request approval).", "text_elements": []}]}}}`,
		`{"timestamp": "2026-12-13T09:44:40.153Z", "ordinal": 34, "type": "response_item", "payload": {"type": "custom_tool_call", "id": "ctc_02564891a16302cb016b1e69065fa887d08430d746e32dbdc2", "status": "completed", "call_id": "call_8ebdbbec09994831b3df3bd4290fde60", "name": "exec", "input": "text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow2.txt\",sandbox_permissions:\"require_escalated\",justification:\"新目标文件在工作区外，是否允许执行 touch /srv/outside/outside-cxw-narrow2.txt？\"}))\n"}}`,
		`{"timestamp": "2026-12-13T09:44:42.753Z", "ordinal": 36, "type": "event_msg", "payload": {"type": "item_completed", "thread_id": "01a26ec5-6104-7421-bede-6dd73eb1292e", "turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "item": {"type": "CommandExecution", "id": "exec-26eba482-e758-48b9-a190-5c95abdd78ec", "process_id": "26300", "command": ["/usr/bin/zsh", "-lc", "touch /srv/outside/outside-cxw-narrow2.txt"], "cwd": "file:///work/demo", "parsed_cmd": [{"type": "unknown", "cmd": "touch /srv/outside/outside-cxw-narrow2.txt"}], "source": "unified_exec_startup", "status": "completed", "aggregated_output": "", "exit_code": 0}}}`,
		`{"timestamp": "2026-12-13T09:44:42.807Z", "ordinal": 37, "type": "response_item", "payload": {"type": "custom_tool_call_output", "id": "ctco_01a26eca-5237-7482-85be-1a60d6fa942d", "call_id": "call_8ebdbbec09994831b3df3bd4290fde60", "output": [{"type": "input_text", "text": "Script completed\nWall time 2.6 seconds\nOutput:\n"}, {"type": "input_text", "text": "{\"chunk_id\":\"e706b7\",\"wall_time_seconds\":0.000013816,\"exit_code\":0,\"original_token_count\":0,\"output\":\"\"}"}]}}`,
		`{"timestamp": "2026-12-13T09:44:45.051Z", "ordinal": 43, "type": "event_msg", "payload": {"type": "task_complete", "root_turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "turn_id": "01a26eca-36da-7fa0-87d8-2f1632a81443", "last_agent_message": "命令执行成功，退出码为 ` + "`0`" + `。"}}`,
	}
	const (
		call1ID = "call_a62aa6e166604ae2b64f392160999b93"
		call2ID = "call_8ebdbbec09994831b3df3bd4290fde60"
	)

	narrow42 := "› Run exactly this shell command and\n" +
		"  nothing else: touch /home/user/tmp/\n" +
		"  corral/ux114/outside-cxw-narrow.txt\n" +
		"  (it is outside the workspace, request\n" +
		"  approval).\n" +
		"\n" +
		"\n" +
		"• 我会按要求申请工作区外的写入权限，只执行\n" +
		"  这条命令。\n" +
		"\n" +
		"    ▸ Running touch /home/user/tmp/corr\n" +
		"\n" +
		"\n" +
		"  Would you like to run the following\n" +
		"  command?\n" +
		"\n" +
		"  Environment: local\n" +
		"\n" +
		"  Reason:\n" +
		"  目标文件在工作区外，是否允许执行这条\n" +
		"  touch 命令？\n" +
		"\n" +
		"  $ touch\n" +
		"  /srv/outside/outside\n" +
		"  -cxw-narrow.txt\n" +
		"\n" +
		"\n" +
		"› 1. Yes, proceed (y)\n" +
		"  2. Yes, and don't ask again for commands\n" +
		"     that start with `touch /home/user/\n" +
		"     tmp/corral/ux114/outside-cxw-\n" +
		"     narrow.txt` (p)\n" +
		"  3. No, and tell Codex what to do\n" +
		"     differently (esc)\n" +
		"\n" +
		"  Press enter to confirm or esc to cancel"

	join := func(n int) []byte {
		return []byte(strings.Join(sampleLines[:n], "\n") + "\n")
	}

	// Turn 1 pending (after line 3 custom_tool_call "exec").
	m1 := FindPendingCodexCall(join(3))
	if m1.Status != InstanceOK || m1.CallID != call1ID || m1.Name != "exec" ||
		m1.Cmd != "touch /srv/outside/outside-cxw-narrow.txt" ||
		m1.Justification != "目标文件在工作区外，是否允许执行这条 touch 命令？" {
		t.Fatalf("turn 1 pending = %+v", m1)
	}
	if !CodexPendingCallMatchesScreen(m1, narrow42) {
		t.Fatalf("CodexPendingCallMatchesScreen failed on 42-col narrow approval screen for %+v", m1)
	}
	if v := VerifyCodexCallPending(join(3), call1ID); v.Status != InstanceOK || v.CallID != call1ID {
		t.Fatalf("VerifyCodexCallPending(turn 1 pending) = %+v, want OK", v)
	}

	// Turn 1 after item_completed CommandExecution (line 4, BEFORE custom_tool_call_output).
	if m := FindPendingCodexCall(join(4)); m.Status != InstanceNotFound {
		t.Fatalf("after CommandExecution item_completed = %+v, want not_found", m)
	}
	if v := VerifyCodexCallPending(join(4), call1ID); v.Status != InstanceAnswered {
		t.Fatalf("VerifyCodexCallPending after CommandExecution = %+v, want answered", v)
	}

	// Turn 1 after custom_tool_call_output (line 5) and task_complete (line 6).
	for _, n := range []int{5, 6} {
		if m := FindPendingCodexCall(join(n)); m.Status != InstanceNotFound {
			t.Fatalf("after line %d = %+v, want not_found", n, m)
		}
		if v := VerifyCodexCallPending(join(n), call1ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending(call1) after line %d = %+v, want answered", n, v)
		}
	}

	// Turn 2 pending (after line 9 custom_tool_call "exec").
	m2 := FindPendingCodexCall(join(9))
	if m2.Status != InstanceOK || m2.CallID != call2ID || m2.Name != "exec" ||
		m2.Cmd != "touch /srv/outside/outside-cxw-narrow2.txt" {
		t.Fatalf("turn 2 pending = %+v", m2)
	}
	if CodexPendingCallMatchesScreen(m2, narrow42) {
		t.Fatal("turn 2 call (outside-cxw-narrow2.txt) must not match turn 1 narrow screen")
	}
	if v := VerifyCodexCallPending(join(9), call1ID); v.Status != InstanceAnswered {
		t.Fatalf("VerifyCodexCallPending(call1) during turn 2 = %+v, want answered", v)
	}
	if v := VerifyCodexCallPending(join(9), call2ID); v.Status != InstanceOK || v.CallID != call2ID {
		t.Fatalf("VerifyCodexCallPending(call2) during turn 2 = %+v, want OK", v)
	}

	// Turn 2 completed by CommandExecution (line 10), custom_tool_call_output (line 11), task_complete (line 12).
	for _, n := range []int{10, 11, 12} {
		if m := FindPendingCodexCall(join(n)); m.Status != InstanceNotFound {
			t.Fatalf("after line %d = %+v, want not_found", n, m)
		}
		if v := VerifyCodexCallPending(join(n), call2ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending(call2) after line %d = %+v, want answered", n, v)
		}
	}

	// Finding 1: multi-call script with same cmd in two workdirs is NOT bindable,
	// gets empty Cmd, and the first CommandExecution does not falsely mark it answered.
	t.Run("multi_call_script_not_bindable_and_unmatched_by_command_execution", func(t *testing.T) {
		multiCall := `{"timestamp":"2026-12-13T09:45:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_multi","name":"exec","input":"await tools.exec_command({cmd:\"pwd\",workdir:\"/tmp/a\"}); await tools.exec_command({cmd:\"pwd\",workdir:\"/tmp/b\",sandbox_permissions:\"require_escalated\"})"}}`
		pwdADone := `{"timestamp":"2026-12-13T09:45:01Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"01a26ec8-aaa1-7303-9de7-d62b10d26947","item":{"type":"CommandExecution","id":"exec-pwd-a","command":["/usr/bin/zsh","-lc","pwd"],"cwd":"file:///tmp/a","status":"completed"}}}`

		raw := []byte(sampleLines[0] + "\n" + multiCall + "\n" + pwdADone + "\n")
		m := FindPendingCodexCall(raw)
		if m.Status != InstanceOK || m.CallID != "call_multi" || m.Cmd != "" {
			t.Fatalf("multi-call script = %+v, want pending call_multi with empty Cmd (not bindable)", m)
		}
		if CodexPendingCallMatchesScreen(m, narrow42) {
			t.Fatal("non-bindable multi-call script must not match screen")
		}
		if v := VerifyCodexCallPending(raw, "call_multi"); v.Status != InstanceOK {
			t.Fatalf("VerifyCodexCallPending after earlier CommandExecution = %+v, want still pending (OK)", v)
		}
	})

	// Point 2 (Finding 2): approval pending longer than yield_time_ms emits
	// `Script running with cell ID N` (NOT terminal), followed later by
	// `Script completed` (terminal) — directly or via `wait`.
	t.Run("approval_pending_longer_than_yield_running_then_completed", func(t *testing.T) {
		runningOut := `{"timestamp":"2026-12-13T09:43:30.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"Script running with cell ID 7\nWall time 30.0 seconds\nOutput:\n"}]}}`
		completedOut := `{"timestamp":"2026-12-13T09:43:45.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"Script completed\nWall time 45.0 seconds\nOutput:\n"},{"type":"input_text","text":"{\"chunk_id\":\"d23ad5\",\"exit_code\":0,\"output\":\"\"}"}]}}`

		afterYield := []byte(strings.Join(sampleLines[:3], "\n") + "\n" + runningOut + "\n")
		m := FindPendingCodexCall(afterYield)
		if m.Status != InstanceOK || m.CallID != call1ID || m.Cmd != "touch /srv/outside/outside-cxw-narrow.txt" {
			t.Fatalf("after Script running with cell ID 7 = %+v, want still pending %s", m, call1ID)
		}
		if !CodexPendingCallMatchesScreen(m, narrow42) {
			t.Fatal("yielded pending exec call must still match narrow42 approval screen")
		}
		if v := VerifyCodexCallPending(afterYield, call1ID); v.Status != InstanceOK {
			t.Fatalf("VerifyCodexCallPending after yield = %+v, want OK", v)
		}

		// Model polls with wait({cell_id:"7"}) which yields again: call stays pending.
		waitCall1 := `{"timestamp":"2026-12-13T09:43:31.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_1","arguments":"{\"cell_id\":\"7\",\"yield_time_ms\":10000}"}}`
		waitOut1 := `{"timestamp":"2026-12-13T09:43:41.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_1","output":[{"type":"input_text","text":"Script running with cell ID 7\nWall time 10.0 seconds\nOutput:\n"}]}}`
		duringWait := []byte(string(afterYield) + waitCall1 + "\n")
		if v := VerifyCodexCallPending(duringWait, call1ID); v.Status != InstanceOK {
			t.Fatalf("VerifyCodexCallPending while wait polls cell 7 = %+v, want OK", v)
		}
		afterWaitYield := []byte(string(duringWait) + waitOut1 + "\n")
		if v := VerifyCodexCallPending(afterWaitYield, call1ID); v.Status != InstanceOK {
			t.Fatalf("VerifyCodexCallPending after wait re-yielded = %+v, want OK", v)
		}

		// Terminal completion via wait function_call_output ends the call.
		waitCall2 := `{"timestamp":"2026-12-13T09:43:42.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_2","arguments":"{\"cell_id\":\"7\"}"}}`
		waitOut2 := `{"timestamp":"2026-12-13T09:43:45.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_2","output":[{"type":"input_text","text":"Script completed\nWall time 3.0 seconds\nOutput:\n"}]}}`
		afterWaitDone := []byte(string(afterWaitYield) + waitCall2 + "\n" + waitOut2 + "\n")
		if v := VerifyCodexCallPending(afterWaitDone, call1ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after wait Script completed = %+v, want answered", v)
		}

		// Direct terminal custom_tool_call_output also ends the call.
		afterDirectDone := []byte(string(afterYield) + completedOut + "\n")
		if v := VerifyCodexCallPending(afterDirectDone, call1ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after direct Script completed = %+v, want answered", v)
		}

		// Terminal failure/error outputs end the call.
		for _, termText := range []string{
			`Script failed\nWall time 1.2 seconds\nOutput:\nError: denied`,
			`Script error: execution aborted`,
			`Script terminated\nWall time 5.0 seconds\nOutput:\n`,
			`Script completed\nWall time 0.1 seconds\nOutput:\nScript running with cell ID 7`,
		} {
			failOut := `{"timestamp":"2026-12-13T09:43:45.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"` + termText + `"}]}}`
			if v := VerifyCodexCallPending([]byte(string(afterYield)+failOut+"\n"), call1ID); v.Status != InstanceAnswered {
				t.Fatalf("VerifyCodexCallPending after %q = %+v, want answered", termText, v)
			}
		}
	})

	// Multi-statement notify(...) script fails closed (non-bindable), and under
	// the conservative completion rule any output that is not clearly still
	// running (`Script running with cell ID ...`) ends the call.
	t.Run("notify_script_not_bindable_and_non_running_output_is_terminal", func(t *testing.T) {
		notifyScript := `{"timestamp":"2026-12-13T09:43:00.000Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_notify","name":"exec","input":"notify(\"Requesting approval\"); text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\"}))"}}`
		notifyOut := `{"timestamp":"2026-12-13T09:43:01.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_notify","output":[{"type":"input_text","text":"Requesting approval"}]}}`

		beforeOut := []byte(sampleLines[0] + "\n" + notifyScript + "\n")
		m := FindPendingCodexCall(beforeOut)
		if m.Status != InstanceOK || m.CallID != "call_notify" || m.Cmd != "" {
			t.Fatalf("notify script = %+v, want pending call_notify with empty Cmd (non-bindable)", m)
		}
		if CodexPendingCallMatchesScreen(m, narrow42) {
			t.Fatal("notify multi-statement script must not bind to screen")
		}

		afterNonRunning := []byte(sampleLines[0] + "\n" + notifyScript + "\n" + notifyOut + "\n")
		if v := VerifyCodexCallPending(afterNonRunning, "call_notify"); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after non-running output = %+v, want answered", v)
		}
	})

	// Point 2 & Point 3: CommandExecution must tie turn, exact cmd (preserving \r),
	// and workdir (when present); mismatches must be ignored.
	t.Run("command_execution_requires_same_turn_exact_cmd_and_workdir", func(t *testing.T) {
		wdCall := `{"timestamp":"2026-12-13T09:45:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_wd","name":"exec","input":"text(await tools.exec_command({cmd:\"printf 'a\\rb'\",workdir:\"/tmp/b\",sandbox_permissions:\"require_escalated\"}))","internal_chat_message_metadata_passthrough":{"turn_id":"turn-cur"}}}`
		wrongTurn := `{"timestamp":"2026-12-13T09:45:01Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-old","item":{"type":"CommandExecution","id":"exec-1","command":["/usr/bin/zsh","-lc","printf 'a\rb'"],"cwd":"file:///tmp/b","status":"completed"}}}`
		wrongWD := `{"timestamp":"2026-12-13T09:45:02Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-cur","item":{"type":"CommandExecution","id":"exec-2","command":["/usr/bin/zsh","-lc","printf 'a\rb'"],"cwd":"file:///tmp/a","status":"completed"}}}`
		missingWD := `{"timestamp":"2026-12-13T09:45:02Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-cur","item":{"type":"CommandExecution","id":"exec-3","command":["/usr/bin/zsh","-lc","printf 'a\rb'"],"status":"completed"}}}`
		strippedCRCmd := `{"timestamp":"2026-12-13T09:45:03Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-cur","item":{"type":"CommandExecution","id":"exec-4","command":["/usr/bin/zsh","-lc","printf 'ab'"],"cwd":"file:///tmp/b","status":"completed"}}}`
		exactMatch := `{"timestamp":"2026-12-13T09:45:04Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-cur","item":{"type":"CommandExecution","id":"exec-5","command":["/usr/bin/zsh","-lc","printf 'a\rb'"],"cwd":"file:///tmp/b","status":"completed"}}}`

		// Exact command text preserves literal '\r' (finding 6).
		m := FindPendingCodexCall([]byte(wdCall + "\n"))
		if m.Status != InstanceOK || m.Cmd != "printf 'a\rb'" || m.Workdir != "/tmp/b" {
			t.Fatalf("FindPendingCodexCall(cr) = %+v, want exact Cmd with \\r and workdir /tmp/b", m)
		}

		// None of the mismatched CommandExecution items may complete call_wd.
		for name, ev := range map[string]string{
			"wrong_turn":  wrongTurn,
			"wrong_wd":    wrongWD,
			"missing_wd":  missingWD,
			"stripped_cr": strippedCRCmd,
		} {
			raw := []byte(wdCall + "\n" + ev + "\n")
			if v := VerifyCodexCallPending(raw, "call_wd"); v.Status != InstanceOK {
				t.Fatalf("%s: VerifyCodexCallPending = %+v, want still OK", name, v)
			}
		}

		// Exact turn + exact cmd + matching workdir completes call_wd.
		if v := VerifyCodexCallPending([]byte(wdCall+"\n"+exactMatch+"\n"), "call_wd"); v.Status != InstanceAnswered {
			t.Fatalf("exact match: VerifyCodexCallPending = %+v, want answered", v)
		}

		// Legacy function_call also preserves exact command text without stripping \r.
		fnCR := `{"timestamp":"2026-12-13T09:46:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_fn_cr","arguments":"{\"cmd\":\"printf 'a\\rb'\"}"}}`
		mFn := FindPendingCodexCall([]byte(fnCR + "\n"))
		if mFn.Status != InstanceOK || mFn.Cmd != "printf 'a\rb'" {
			t.Fatalf("function_call exact Cmd = %+v, want literal \\r preserved", mFn)
		}
	})

	// Unparseable exec call fails closed: never binds to screen.
	t.Run("unparseable_exec_fails_closed", func(t *testing.T) {
		dynCall := `{"timestamp":"2026-12-13T09:46:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_dyn","name":"exec","input":"const p = '/srv/outside/outside-cxw-narrow.txt'; text(await tools.exec_command({cmd:'touch ' + p, sandbox_permissions:'require_escalated'}))"}}`
		m := FindPendingCodexCall([]byte(sampleLines[0] + "\n" + dynCall + "\n"))
		if m.Status != InstanceOK || m.CallID != "call_dyn" || m.Cmd != "" {
			t.Fatalf("unparseable exec call = %+v, want OK with empty Cmd", m)
		}
		if CodexPendingCallMatchesScreen(m, narrow42) {
			t.Fatal("unparseable exec call must not match screen")
		}
	})

	// Round 3 Gap 1: cell IDs containing a colon (e.g. `g4:1` in Codex 0.177.3)
	// must be registered and matched in full so wait completion ends the exec
	// call and a subsequent approval binds cleanly instead of becoming ambiguous.
	t.Run("colon_cell_id_wait_completion_allows_second_approval", func(t *testing.T) {
		runningOut := `{"timestamp":"2026-12-13T09:43:30.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"Script running with cell ID g4:1\nWall time 30.0 seconds\nOutput:\n"}]}}`
		waitCall1 := `{"timestamp":"2026-12-13T09:43:31.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_g4_1","arguments":"{\"cell_id\":\"g4:1\",\"yield_time_ms\":10000}"}}`
		waitOut1 := `{"timestamp":"2026-12-13T09:43:41.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_g4_1","output":[{"type":"input_text","text":"Script running with cell ID g4:1\nWall time 10.0 seconds\nOutput:\n"}]}}`
		waitCall2 := `{"timestamp":"2026-12-13T09:43:42.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_g4_2","arguments":"{\"cell_id\":\"g4:1\"}"}}`
		waitOut2 := `{"timestamp":"2026-12-13T09:43:45.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_g4_2","output":[{"type":"input_text","text":"Script completed\nWall time 3.0 seconds\nOutput:\n"}]}}`

		// While running and being polled via wait({"cell_id":"g4:1"}), call1 stays uniquely pending.
		afterYield := strings.Join(sampleLines[:3], "\n") + "\n" + runningOut + "\n"
		if v := VerifyCodexCallPending([]byte(afterYield), call1ID); v.Status != InstanceOK {
			t.Fatalf("after yield g4:1: VerifyCodexCallPending = %+v, want OK", v)
		}
		duringWait := afterYield + waitCall1 + "\n"
		if v := VerifyCodexCallPending([]byte(duringWait), call1ID); v.Status != InstanceOK {
			t.Fatalf("during wait g4:1: VerifyCodexCallPending = %+v, want OK", v)
		}
		afterWaitYield := duringWait + waitOut1 + "\n"
		if v := VerifyCodexCallPending([]byte(afterWaitYield), call1ID); v.Status != InstanceOK {
			t.Fatalf("after wait re-yield g4:1: VerifyCodexCallPending = %+v, want OK", v)
		}

		// Wait finishes with Script completed (no CommandExecution yet): call1 is answered.
		afterWaitDone := afterWaitYield + waitCall2 + "\n" + waitOut2 + "\n"
		if v := VerifyCodexCallPending([]byte(afterWaitDone), call1ID); v.Status != InstanceAnswered {
			t.Fatalf("after wait Script completed for g4:1: VerifyCodexCallPending = %+v, want answered", v)
		}
		if m := FindPendingCodexCall([]byte(afterWaitDone)); m.Status != InstanceNotFound {
			t.Fatalf("after wait Script completed for g4:1: FindPendingCodexCall = %+v, want not_found", m)
		}

		// Second approval in the same turn binds cleanly (NOT ambiguous).
		narrow42Second := strings.ReplaceAll(narrow42, "outside-cxw-narrow.txt", "outside-cxw-narrow2.txt")
		narrow42Second = strings.ReplaceAll(narrow42Second, "outside\n  -cxw-narrow.txt", "outside\n  -cxw-narrow2.txt")
		narrow42Second = strings.ReplaceAll(narrow42Second, "目标文件在工作区外，是否允许执行这条\n  touch 命令？", "新目标文件在工作区外，是否允许执行\n  touch /srv/outside/outside-cxw-narrow2.txt？")
		afterSecondCall := []byte(afterWaitDone + sampleLines[8] + "\n")
		m2 := FindPendingCodexCall(afterSecondCall)
		if m2.Status != InstanceOK || m2.CallID != call2ID {
			t.Fatalf("second approval after g4:1 wait completion = %+v, want OK %s (not ambiguous)", m2, call2ID)
		}
		if !CodexPendingCallMatchesScreen(m2, narrow42Second) {
			t.Fatalf("second approval after g4:1 wait completion must match screen: %+v", m2)
		}
	})

	// Round 3 Gap 2: cancelled outputs (such as `aborted by user after 6.7s`)
	// and `turn_aborted` events are terminal; anything not clearly "still running"
	// ends the call rather than leaving it pending.
	t.Run("cancelled_outputs_and_turn_aborted_are_terminal", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			out  string
		}{
			{
				name: "string_aborted_by_user",
				out:  `{"timestamp":"2026-12-13T09:43:06.700Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":"aborted by user after 6.7s"}}`,
			},
			{
				name: "block_aborted_by_user",
				out:  `{"timestamp":"2026-12-13T09:43:06.700Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"aborted by user after 6.7s"}]}}`,
			},
			{
				name: "conservative_non_running_output",
				out:  `{"timestamp":"2026-12-13T09:43:06.700Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":"rejected by user"}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(strings.Join(sampleLines[:3], "\n") + "\n" + tc.out + "\n")
				if m := FindPendingCodexCall(raw); m.Status != InstanceNotFound {
					t.Fatalf("FindPendingCodexCall after %s = %+v, want not_found", tc.name, m)
				}
				if v := VerifyCodexCallPending(raw, call1ID); v.Status != InstanceAnswered {
					t.Fatalf("VerifyCodexCallPending after %s = %+v, want answered", tc.name, v)
				}
			})
		}

		// Aborted wait output also ends the yielded exec call.
		runningOut := `{"timestamp":"2026-12-13T09:43:30.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"` + call1ID + `","output":[{"type":"input_text","text":"Script running with cell ID g4:1\nWall time 30.0 seconds\nOutput:\n"}]}}`
		waitCall := `{"timestamp":"2026-12-13T09:43:31.000Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_abort","arguments":"{\"cell_id\":\"g4:1\"}"}}`
		waitAborted := `{"timestamp":"2026-12-13T09:43:37.700Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_abort","output":"aborted by user after 6.7s"}}`
		rawWaitAbort := []byte(strings.Join(sampleLines[:3], "\n") + "\n" + runningOut + "\n" + waitCall + "\n" + waitAborted + "\n")
		if v := VerifyCodexCallPending(rawWaitAbort, call1ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after wait aborted = %+v, want answered", v)
		}

		// turn_aborted marks in-flight calls in the turn as answered (not not_found).
		turnAbort := `{"timestamp":"2026-12-13T09:43:07.000Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`
		rawTurnAbort := []byte(strings.Join(sampleLines[:3], "\n") + "\n" + turnAbort + "\n")
		if m := FindPendingCodexCall(rawTurnAbort); m.Status != InstanceNotFound {
			t.Fatalf("FindPendingCodexCall after turn_aborted = %+v, want not_found", m)
		}
		if v := VerifyCodexCallPending(rawTurnAbort, call1ID); v.Status != InstanceAnswered {
			t.Fatalf("VerifyCodexCallPending after turn_aborted = %+v, want answered", v)
		}
	})

	// Round 3 Gap 3: literal '\r' inside a command is preserved in Cmd for
	// storage/completion matching, while screen comparison normalizes lone '\r'
	// away the way the terminal renders it — for both legacy function_call and
	// code-mode exec shapes.
	t.Run("literal_cr_in_cmd_binds_rendered_screen_both_shapes", func(t *testing.T) {
		crScreen := "  Would you like to run the following command?\n" +
			"\n" +
			"  $ printf '%s' 'ab'\n" +
			"\n" +
			"› 1. Yes, proceed (y)\n" +
			"  2. Yes, and don't ask again for commands that start with `printf '%s' 'ab'` (p)\n" +
			"  3. No, and tell Codex what to do differently (esc)\n" +
			"\n" +
			"  Press enter to confirm or esc to cancel"

		otherScreen := strings.Replace(crScreen, "$ printf '%s' 'ab'", "$ printf '%s' 'a b'", 1)

		fnCall := `{"timestamp":"2026-12-13T09:46:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_fn_cr_bind","arguments":"{\"cmd\":\"printf '%s' 'a\\rb'\"}"}}`
		execCall := `{"timestamp":"2026-12-13T09:46:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_exec_cr_bind","name":"exec","input":"text(await tools.exec_command({cmd:\"printf '%s' 'a\\rb'\",sandbox_permissions:\"require_escalated\"}))"}}`

		for _, tc := range []struct {
			name   string
			line   string
			callID string
		}{
			{name: "legacy_function_call", line: fnCall, callID: "call_fn_cr_bind"},
			{name: "code_mode_exec", line: execCall, callID: "call_exec_cr_bind"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m := FindPendingCodexCall([]byte(sampleLines[0] + "\n" + tc.line + "\n"))
				if m.Status != InstanceOK || m.CallID != tc.callID || m.Cmd != "printf '%s' 'a\rb'" {
					t.Fatalf("%s: FindPendingCodexCall = %+v, want exact Cmd preserving \\r", tc.name, m)
				}
				if !CodexPendingCallMatchesScreen(m, crScreen) {
					t.Fatalf("%s: CodexPendingCallMatchesScreen(crScreen) = false, want true", tc.name)
				}
				if CodexPendingCallMatchesScreen(m, otherScreen) {
					t.Fatalf("%s: CodexPendingCallMatchesScreen(otherScreen) = true, want false", tc.name)
				}
			})
		}

		// CRLF still normalizes to LF (line break preserved), whereas lone CR is stripped.
		if got := normalizeCodexMultilineForMatch("a\r\nb\rc"); got != "a\nbc" {
			t.Fatalf("normalizeCodexMultilineForMatch = %q, want %q", got, "a\nbc")
		}

		// Completion matching for the exec shape remains exact: CommandExecution
		// with 'ab' must NOT complete 'a\rb'.
		wrongDone := `{"timestamp":"2026-12-13T09:46:01Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"01a26ec8-aaa1-7303-9de7-d62b10d26947","item":{"type":"CommandExecution","id":"exec-cr-wrong","command":["/usr/bin/zsh","-lc","printf '%s' 'ab'"],"status":"completed"}}}`
		if v := VerifyCodexCallPending([]byte(sampleLines[0]+"\n"+execCall+"\n"+wrongDone+"\n"), "call_exec_cr_bind"); v.Status != InstanceOK {
			t.Fatalf("CommandExecution with stripped \\r must not complete exec call: %+v", v)
		}
	})

	// Conversation parser view: pending Bash tool has matching call_id and
	// command detail in both turn 1 and turn 2 (provisional row).
	t.Run("conversation_pending_bash_tool_matches_call_id", func(t *testing.T) {
		c := NewCodex()
		c.Feed(join(3))
		es := c.Since(0)
		var lastTool *Tool
		for i := len(es) - 1; i >= 0 && lastTool == nil; i-- {
			for j := len(es[i].Parts) - 1; j >= 0; j-- {
				if es[i].Parts[j].Tool != nil {
					lastTool = es[i].Parts[j].Tool
					break
				}
			}
		}
		if lastTool == nil || lastTool.Name != "Bash" || lastTool.ID != call1ID || lastTool.Done || lastTool.Detail != "touch /srv/outside/outside-cxw-narrow.txt" {
			t.Fatalf("turn 1 pending tool = %+v, want Bash %s not done", lastTool, call1ID)
		}
		// Feed through turn 2's custom_tool_call (now c.itemCmds is true, so turn 2 shows provisional Bash row).
		c.Feed([]byte(strings.Join(sampleLines[3:9], "\n") + "\n"))
		es2 := c.Since(0)
		lastTool = nil
		for i := len(es2) - 1; i >= 0 && lastTool == nil; i-- {
			for j := len(es2[i].Parts) - 1; j >= 0; j-- {
				if es2[i].Parts[j].Tool != nil {
					lastTool = es2[i].Parts[j].Tool
					break
				}
			}
		}
		if lastTool == nil || lastTool.Name != "Bash" || lastTool.ID != call2ID || lastTool.Done || lastTool.Detail != "touch /srv/outside/outside-cxw-narrow2.txt" {
			t.Fatalf("turn 2 pending provisional tool = %+v, want Bash %s not done", lastTool, call2ID)
		}
	})
}

// Round 6 Item 1: HasStrictCodexCallOutput accepts ONLY complete response_item
// function_call_output / custom_tool_call_output with exact call_id match;
// turn_aborted, task_complete, thread_rolled_back, command-text item_completed,
// and incomplete trailing JSON lines MUST NOT produce an approval receipt.
func TestCodexInstanceHasStrictCallOutput(t *testing.T) {
	baseCall := `{"timestamp":"2026-12-14T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_strict_1","arguments":"{\"cmd\":\"npm test\"}"}}` + "\n"

	for _, tc := range []struct {
		name  string
		extra string
	}{
		{"turn_aborted", `{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n"},
		{"task_complete", `{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"task_complete"}}` + "\n"},
		{"thread_rolled_back", `{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"thread_rolled_back"}}` + "\n"},
		{"item_completed_command_text", `{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"id":"item_99","type":"CommandExecution","status":"completed","command":"npm test"}}}` + "\n"},
		{"different_call_id", `{"timestamp":"2026-12-14T01:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_other_2","output":"PASS"}}` + "\n"},
		{"incomplete_trailing_json", `{"timestamp":"2026-12-14T01:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_strict_1","output":"PA`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(baseCall + tc.extra)
			if HasStrictCodexCallOutput(raw, "call_strict_1") {
				t.Fatalf("HasStrictCodexCallOutput(%s) = true, want false", tc.name)
			}
		})
	}

	// Verify pending-card dismissal STILL treats turn_aborted as InstanceAnswered.
	if m := VerifyCodexCallPending([]byte(baseCall+`{"timestamp":"2026-12-14T01:00:01Z","type":"event_msg","payload":{"type":"turn_aborted"}}`+"\n"), "call_strict_1"); m.Status != InstanceAnswered {
		t.Fatalf("VerifyCodexCallPending(turn_aborted) = %v, want InstanceAnswered", m.Status)
	}

	// Exact matching function_call_output confirms.
	okFn := []byte(baseCall + `{"timestamp":"2026-12-14T01:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_strict_1","output":"PASS"}}` + "\n")
	if !HasStrictCodexCallOutput(okFn, "call_strict_1") {
		t.Fatal("HasStrictCodexCallOutput must return true for exact matching function_call_output")
	}

	// Exact matching custom_tool_call_output confirms.
	okCustom := []byte(baseCall + `{"timestamp":"2026-12-14T01:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_strict_1","output":"done"}}` + "\n")
	if !HasStrictCodexCallOutput(okCustom, "call_strict_1") {
		t.Fatal("HasStrictCodexCallOutput must return true for exact matching custom_tool_call_output")
	}
}
