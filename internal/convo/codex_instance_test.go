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

	t.Run("turn_aborted_clears_pending_call", func(t *testing.T) {
		raw := []byte(taskStart + "\n" + call1 + "\n" + abort + "\n")
		if m := FindPendingCodexCall(raw); m.Status != InstanceNotFound {
			t.Fatalf("FindPendingCodexCall after turn_aborted = %+v, want not_found", m)
		}
		if v := VerifyCodexCallPending(raw, "call_1"); v.Status != InstanceNotFound {
			t.Fatalf("VerifyCodexCallPending after turn_aborted = %+v, want not_found", v)
		}
		rawNext := []byte(taskStart + "\n" + call1 + "\n" + abort + "\n" + taskStart + "\n" + call2 + "\n")
		if v := VerifyCodexCallPending(rawNext, "call_1"); v.Status != InstanceSuperseded || v.CallID != "call_2" {
			t.Fatalf("VerifyCodexCallPending(call_1) after abort+call_2 = %+v, want superseded(call_2)", v)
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

	// Multi-command script: completing an earlier non-escalated CommandExecution
	// must NOT prematurely clear the pending single escalated exec call.
	t.Run("non_escalated_command_execution_does_not_clear_escalated_call", func(t *testing.T) {
		multiCall := `{"timestamp":"2026-12-13T09:45:00Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_multi","name":"exec","input":"await tools.exec_command({cmd:\"pwd\"}); text(await tools.exec_command({cmd:\"touch /srv/outside/outside-cxw-narrow.txt\",sandbox_permissions:\"require_escalated\",justification:\"目标文件在工作区外，是否允许执行这条 touch 命令？\"}))"}}`
		pwdDone := `{"timestamp":"2026-12-13T09:45:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-pwd","command":["/usr/bin/zsh","-lc","pwd"],"status":"completed"}}}`
		escDone := `{"timestamp":"2026-12-13T09:45:05Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-touch","command":["/usr/bin/zsh","-lc","touch /srv/outside/outside-cxw-narrow.txt"],"status":"completed"}}}`

		afterPwd := []byte(sampleLines[0] + "\n" + multiCall + "\n" + pwdDone + "\n")
		m := FindPendingCodexCall(afterPwd)
		if m.Status != InstanceOK || m.CallID != "call_multi" || m.Cmd != "touch /srv/outside/outside-cxw-narrow.txt" {
			t.Fatalf("after non-escalated pwd done = %+v, want still pending call_multi", m)
		}
		if !CodexPendingCallMatchesScreen(m, narrow42) {
			t.Fatalf("expected multi-command single-escalated call to match narrow42")
		}

		afterEsc := []byte(sampleLines[0] + "\n" + multiCall + "\n" + pwdDone + "\n" + escDone + "\n")
		if v := VerifyCodexCallPending(afterEsc, "call_multi"); v.Status != InstanceAnswered {
			t.Fatalf("after escalated CommandExecution done = %+v, want answered", v)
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
