package convo

import "testing"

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
