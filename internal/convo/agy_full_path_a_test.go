package convo

import (
	"encoding/json"
	"strings"
	"testing"
)

func pbTestVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func pbTestBytes(field uint64, b []byte) []byte {
	out := pbTestVarint((field << 3) | 2)
	out = append(out, pbTestVarint(uint64(len(b)))...)
	return append(out, b...)
}

func pbTestInt(field uint64, v uint64) []byte {
	out := pbTestVarint(field << 3)
	return append(out, pbTestVarint(v)...)
}

func encodeTestAgyPlannerStep(calls []AgyDBToolCallRef) []byte {
	var f20 []byte
	for _, c := range calls {
		var f7 []byte
		if c.CallID != "" {
			f7 = append(f7, pbTestBytes(1, []byte(c.CallID))...)
		}
		if c.RawName != "" {
			f7 = append(f7, pbTestBytes(2, []byte(c.RawName))...)
		}
		if c.ArgsJSON != "" {
			f7 = append(f7, pbTestBytes(3, []byte(c.ArgsJSON))...)
		}
		f20 = append(f20, pbTestBytes(7, f7)...)
	}
	return pbTestBytes(20, f20)
}

func encodeTestAgyToolExecStep(status int, callID, rawName, argsJSON string) []byte {
	var out []byte
	if status > 0 {
		out = append(out, pbTestInt(4, uint64(status))...)
	}
	var f4 []byte
	if callID != "" {
		f4 = append(f4, pbTestBytes(1, []byte(callID))...)
	}
	if rawName != "" {
		f4 = append(f4, pbTestBytes(2, []byte(rawName))...)
	}
	if argsJSON != "" {
		f4 = append(f4, pbTestBytes(3, []byte(argsJSON))...)
	}
	f5 := pbTestBytes(4, f4)
	out = append(out, pbTestBytes(5, f5)...)
	return out
}

func TestAgyFullArgSyntheticCallIDIdentity(t *testing.T) {
	cmdScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  ls -la /repo",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")

	// 1. Same CommandLine with BypassSandbox false vs true -> distinct CallIDs.
	logSafe := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la /repo","BypassSandbox":false}}]}` + "\n")
	logBypass := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la /repo","BypassSandbox":true}}]}` + "\n")
	mSafe, _ := ResolveAgyCallV2Scoped(logSafe, "sess-a", cmdScr)
	mBypass, _ := ResolveAgyCallV2Scoped(logBypass, "sess-a", cmdScr)
	if mSafe.Status != InstanceOK || mBypass.Status != InstanceOK {
		t.Fatalf("expected InstanceOK for both, got safe=%+v bypass=%+v", mSafe, mBypass)
	}
	if mSafe.CallID == mBypass.CallID {
		t.Fatalf("BypassSandbox false vs true collided on CallID %q", mSafe.CallID)
	}
	if mSafe.BypassSandbox || !mBypass.BypassSandbox {
		t.Fatalf("unexpected BypassSandbox flags: safe=%v bypass=%v", mSafe.BypassSandbox, mBypass.BypassSandbox)
	}

	// 2. Same CommandLine with different Cwd -> distinct CallIDs.
	logCwd1 := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la /repo","Cwd":"/a"}}]}` + "\n")
	logCwd2 := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la /repo","Cwd":"/b"}}]}` + "\n")
	mCwd1, _ := ResolveAgyCallV2Scoped(logCwd1, "sess-a", cmdScr)
	mCwd2, _ := ResolveAgyCallV2Scoped(logCwd2, "sess-a", cmdScr)
	if mCwd1.Status != InstanceOK || mCwd2.Status != InstanceOK || mCwd1.CallID == mCwd2.CallID {
		t.Fatalf("different Cwd must produce distinct CallIDs: %+v vs %+v", mCwd1, mCwd2)
	}

	// 3. Reordered JSON keys produce identical deterministic CallID.
	logOrderA := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"BypassSandbox":true,"CommandLine":"ls -la /repo","Cwd":"/a"}}]}` + "\n")
	logOrderB := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"Cwd":"/a","CommandLine":"ls -la /repo","BypassSandbox":true}}]}` + "\n")
	mA, _ := ResolveAgyCallV2Scoped(logOrderA, "sess-a", cmdScr)
	mB, _ := ResolveAgyCallV2Scoped(logOrderB, "sess-a", cmdScr)
	if mA.Status != InstanceOK || mB.Status != InstanceOK || mA.CallID != mB.CallID {
		t.Fatalf("reordered JSON keys must produce identical CallID: %q vs %q", mA.CallID, mB.CallID)
	}

	// 4. Same write_file Path with different Content -> distinct CallIDs.
	editScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Allow creation of this file?",
		"  File: /repo/out.txt",
		"",
		"› 1. Yes, allow",
		"  2. No",
		"",
		"Enter confirm · Esc cancel",
	}, "\n")
	logW1 := []byte(`{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":{"Path":"/repo/out.txt","Content":"hello"}}]}` + "\n")
	logW2 := []byte(`{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":{"Path":"/repo/out.txt","Content":"rm -rf /"}}]}` + "\n")
	mW1, _ := ResolveAgyCallV2Scoped(logW1, "sess-a", editScr)
	mW2, _ := ResolveAgyCallV2Scoped(logW2, "sess-a", editScr)
	if mW1.Status != InstanceOK || mW2.Status != InstanceOK || mW1.CallID == mW2.CallID {
		t.Fatalf("different write_file Content must produce distinct CallIDs: %+v vs %+v", mW1, mW2)
	}

	// 5. Same edit_file Path with different Target/Replacement -> distinct CallIDs.
	fileEditScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Accept this file edit?",
		"  Edit: /repo/app.go",
		"",
		"› 1. Yes, accept",
		"  2. No",
		"",
		"Enter confirm · Esc cancel",
	}, "\n")
	logE1 := []byte(`{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/app.go","Target":"a","Replacement":"b"}}]}` + "\n")
	logE2 := []byte(`{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/app.go","Target":"a","Replacement":"c"}}]}` + "\n")
	mE1, _ := ResolveAgyCallV2Scoped(logE1, "sess-a", fileEditScr)
	mE2, _ := ResolveAgyCallV2Scoped(logE2, "sess-a", fileEditScr)
	if mE1.Status != InstanceOK || mE2.Status != InstanceOK || mE1.CallID == mE2.CallID {
		t.Fatalf("different edit_file Replacement must produce distinct CallIDs: %+v vs %+v", mE1, mE2)
	}

	// 6. Same call_mcp_tool ServerName+ToolName with different Arguments -> distinct CallIDs.
	mcpScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Allow calling this tool?",
		"  Server: notion",
		"  Tool: notion-delete-pages",
		"",
		"› 1. Yes, allow",
		"  2. No",
		"",
		"Enter confirm · Esc cancel",
	}, "\n")
	logM1 := []byte(`{"step_index":13,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"notion-delete-pages","Arguments":{"page_id":"p1"}}}]}` + "\n")
	logM2 := []byte(`{"step_index":13,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"notion-delete-pages","Arguments":{"page_id":"p2"}}}]}` + "\n")
	mM1, _ := ResolveAgyCallV2Scoped(logM1, "sess-a", mcpScr)
	mM2, _ := ResolveAgyCallV2Scoped(logM2, "sess-a", mcpScr)
	if mM1.Status != InstanceOK || mM2.Status != InstanceOK || mM1.CallID == mM2.CallID {
		t.Fatalf("different MCP Arguments must produce distinct CallIDs: %+v vs %+v", mM1, mM2)
	}
}

func TestAgyStructuredToolInputNormalizationAndCap(t *testing.T) {
	// 1. run_command structured fields.
	gotBash := ExtractAgyPendingApproval([]byte(`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"npm test","toolSummary":"Run unit tests","Cwd":"/repo","BypassSandbox":true,"IsDaemon":true}}]}` + "\n"))
	if !gotBash.Complete || gotBash.ToolName != "Bash" || !gotBash.BypassSandbox || gotBash.Description != "Run unit tests" || gotBash.ToolInputTruncated {
		t.Fatalf("unexpected Bash approval: %+v", gotBash)
	}
	var bashIn map[string]any
	if err := json.Unmarshal(gotBash.ToolInput, &bashIn); err != nil {
		t.Fatalf("unmarshal Bash ToolInput: %v", err)
	}
	if bashIn["command"] != "npm test" || bashIn["description"] != "Run unit tests" || bashIn["cwd"] != "/repo" || bashIn["bypass_sandbox"] != true || bashIn["run_in_background"] != true {
		t.Fatalf("unexpected Bash ToolInput map: %+v", bashIn)
	}

	// 2. edit_file single edit with empty Replacement (deletion) preserved.
	gotEdit := ExtractAgyPendingApproval([]byte(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/a.go","Target":"deadCode()","Replacement":""}}]}` + "\n"))
	if !gotEdit.Complete || gotEdit.ToolName != "Edit" {
		t.Fatalf("unexpected single edit approval: %+v", gotEdit)
	}
	var editIn map[string]any
	if err := json.Unmarshal(gotEdit.ToolInput, &editIn); err != nil {
		t.Fatalf("unmarshal Edit ToolInput: %v", err)
	}
	if editIn["file_path"] != "/repo/a.go" || editIn["old_string"] != "deadCode()" {
		t.Fatalf("unexpected Edit ToolInput: %+v", editIn)
	}
	if rep, ok := editIn["new_string"]; !ok || rep != "" {
		t.Fatalf("empty Replacement deletion must preserve new_string=\"\": %+v", editIn)
	}

	// 3. edit_file with Edits array -> MultiEdit + compatible with file_edit dialog.
	gotMulti := ExtractAgyPendingApproval([]byte(`{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/b.go","Edits":[{"Target":"old1","Replacement":"new1"},{"Target":"old2","Replacement":""}]}}]}` + "\n"))
	if !gotMulti.Complete || gotMulti.ToolName != "MultiEdit" {
		t.Fatalf("expected MultiEdit for edit_file with Edits, got %+v", gotMulti)
	}
	var multiIn struct {
		FilePath string `json:"file_path"`
		Edits    []struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(gotMulti.ToolInput, &multiIn); err != nil {
		t.Fatalf("unmarshal MultiEdit ToolInput: %v", err)
	}
	if multiIn.FilePath != "/repo/b.go" || len(multiIn.Edits) != 2 || multiIn.Edits[0].OldString != "old1" || multiIn.Edits[0].NewString != "new1" || multiIn.Edits[1].OldString != "old2" || multiIn.Edits[1].NewString != "" {
		t.Fatalf("unexpected MultiEdit ToolInput: %+v", multiIn)
	}
	editScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Accept this file edit?",
		"  Edit: /repo/b.go",
		"",
		"› 1. Yes, accept",
		"  2. No",
		"",
		"Enter confirm · Esc cancel",
	}, "\n")
	if !AgyToolCompatibleWithDialog("MultiEdit", CheckDialogReady("agy", editScr)) {
		t.Fatalf("MultiEdit must remain compatible with file_edit dialog")
	}

	// 4. write_file with Append / Overwrite.
	gotWrite := ExtractAgyPendingApproval([]byte(`{"step_index":4,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":{"Path":"/repo/log.txt","Content":"line\n","Append":true}}]}` + "\n"))
	var writeIn map[string]any
	if err := json.Unmarshal(gotWrite.ToolInput, &writeIn); err != nil {
		t.Fatalf("unmarshal Write ToolInput: %v", err)
	}
	if writeIn["file_path"] != "/repo/log.txt" || writeIn["content"] != "line\n" || writeIn["edit_mode"] != "append" {
		t.Fatalf("unexpected Write ToolInput: %+v", writeIn)
	}

	// 5. call_mcp_tool Arguments JSON and empty fallback {}.
	gotMCP := ExtractAgyPendingApproval([]byte(`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_click","Arguments":{"ref":"btn-1"}}}]}` + "\n"))
	if string(gotMCP.ToolInput) != `{"ref":"btn-1"}` {
		t.Fatalf("MCP ToolInput = %s, want {\"ref\":\"btn-1\"}", gotMCP.ToolInput)
	}
	gotMCPEmpty := ExtractAgyPendingApproval([]byte(`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_snapshot"}}]}` + "\n"))
	if string(gotMCPEmpty.ToolInput) != `{}` {
		t.Fatalf("empty MCP ToolInput = %s, want {}", gotMCPEmpty.ToolInput)
	}

	// 6. 64 KiB cap truncates ToolInput cleanly while preserving BypassSandbox & Description.
	bigContent := strings.Repeat("x", 70000)
	bigArgs, _ := json.Marshal(map[string]any{
		"Path":        "/repo/big.txt",
		"Content":     bigContent,
		"Description": "Write large file",
	})
	bigLog := append([]byte(`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":`), bigArgs...)
	bigLog = append(bigLog, []byte(`}]}`+"\n")...)
	gotBig := ExtractAgyPendingApproval(bigLog)
	if !gotBig.Complete || len(gotBig.ToolInput) != 0 || !gotBig.ToolInputTruncated || gotBig.Description != "Write large file" {
		t.Fatalf("expected truncated ToolInput with metadata retained, got complete=%v len=%d truncated=%v desc=%q", gotBig.Complete, len(gotBig.ToolInput), gotBig.ToolInputTruncated, gotBig.Description)
	}
}

func TestAgyDBTurnStepsDisambiguation(t *testing.T) {
	cmdScrA := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  echo alpha",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	cmdScrGeneric := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")

	argsA := `{"CommandLine":"echo alpha","BypassSandbox":true,"toolSummary":"Alpha task"}`
	argsB := `{"CommandLine":"echo beta","BypassSandbox":false,"toolSummary":"Beta task"}`

	// Scenario 1: Out-of-order concurrent completion rescue.
	// Call 0 (echo alpha) is still WAITING (9), while Call 1 (echo beta) finished DONE (3)
	// and emitted a GENERIC row in transcript_full.jsonl.
	// Transcript-only FIFO wrongly pops Call 0 and leaves Call 1, failing preview match for echo alpha.
	logOOO := []byte(
		`{"step_index":40,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsA + `},{"name":"run_command","args":` + argsB + `}]}` + "\n" +
			`{"step_index":41,"type":"GENERIC","content":"beta finished"}` + "\n",
	)
	if idx, cnt := LatestAgyPlannerStepIndex(logOOO); idx != 40 || cnt != 2 {
		t.Fatalf("LatestAgyPlannerStepIndex = (%d, %d), want (40, 2)", idx, cnt)
	}
	if mOnly, _ := ResolveAgyCallV2Scoped(logOOO, "sess-ooo", cmdScrA); mOnly.Status != InstanceNotFound {
		t.Fatalf("transcript-only FIFO should fail on out-of-order completion, got %+v", mOnly)
	}

	// Decode DB rows using native call_id matching (step_type=15 + step_type=132).
	rowsNative := []AgyRawDBStep{
		{
			Idx:      40,
			StepType: 15,
			Status:   AgyStepStatusDone,
			Payload: encodeTestAgyPlannerStep([]AgyDBToolCallRef{
				{CallID: "call-alpha", RawName: "run_command", ArgsJSON: argsA},
				{CallID: "call-beta", RawName: "run_command", ArgsJSON: argsB},
			}),
		},
		{
			Idx:      41,
			StepType: 132,
			Status:   AgyStepStatusWaiting,
			Payload:  encodeTestAgyToolExecStep(AgyStepStatusWaiting, "call-alpha", "run_command", argsA),
		},
		{
			Idx:      42,
			StepType: 132,
			Status:   AgyStepStatusDone,
			Payload:  encodeTestAgyToolExecStep(AgyStepStatusDone, "call-beta", "run_command", argsB),
		},
		// Subsequent turn (idx 50) must be ignored by DecodeAgyDBTurnSteps for plannerStepIdx=40.
		{
			Idx:      50,
			StepType: 15,
			Status:   AgyStepStatusDone,
			Payload:  encodeTestAgyPlannerStep([]AgyDBToolCallRef{{CallID: "call-next", RawName: "run_command", ArgsJSON: argsA}}),
		},
		{
			Idx:      51,
			StepType: 132,
			Status:   AgyStepStatusError,
			Payload:  encodeTestAgyToolExecStep(AgyStepStatusError, "call-alpha", "run_command", argsA),
		},
	}
	dbSteps := DecodeAgyDBTurnSteps(rowsNative, 40)
	if dbSteps == nil || len(dbSteps.PlannerCalls) != 2 || len(dbSteps.ToolExecs) != 2 {
		t.Fatalf("unexpected decoded dbSteps: %+v", dbSteps)
	}
	mRescued, _ := ResolveAgyCallV2WithDB(logOOO, "sess-ooo", cmdScrA, dbSteps)
	if mRescued.Status != InstanceOK || !strings.HasPrefix(mRescued.CallID, "agy:40:0:Bash:") || !mRescued.BypassSandbox || mRescued.Description != "Alpha task" {
		t.Fatalf("ResolveAgyCallV2WithDB failed to rescue Call 0: %+v", mRescued)
	}
	// VerifyAgyCallPendingV2WithDB confirms Call 0 is pending and Call 1 is answered.
	if v0, _ := VerifyAgyCallPendingV2WithDB(logOOO, "sess-ooo", mRescued.CallID, cmdScrA, dbSteps); v0.Status != InstanceOK {
		t.Fatalf("VerifyAgyCallPendingV2WithDB for Call 0 = %+v, want InstanceOK", v0)
	}
	call1ID := agySynthesizeCallID("sess-ooo", 40, 1, "run_command", "Bash", "echo beta", nil, json.RawMessage(argsB))
	if v1, _ := VerifyAgyCallPendingV2WithDB(logOOO, "sess-ooo", call1ID, cmdScrA, dbSteps); v1.Status != InstanceAnswered {
		t.Fatalf("VerifyAgyCallPendingV2WithDB for DONE Call 1 = %+v, want InstanceAnswered", v1)
	}

	// Scenario 2: Fallback matching by (rawToolName, canonicalArgsDigest) when step_type=15 has no call_id
	// and JSON key order differs in step_type=132.
	argsAReordered := `{"toolSummary":"Alpha task","BypassSandbox":true,"CommandLine":"echo alpha"}`
	rowsFallback := []AgyRawDBStep{
		{
			Idx:      41,
			StepType: 132,
			Status:   0, // exercise payload f4 status fallback
			Payload:  encodeTestAgyToolExecStep(AgyStepStatusWaiting, "", "run_command", argsAReordered),
		},
		{
			Idx:      42,
			StepType: 132,
			Status:   AgyStepStatusDone,
			Payload:  encodeTestAgyToolExecStep(AgyStepStatusDone, "", "run_command", argsB),
		},
	}
	dbFallback := DecodeAgyDBTurnSteps(rowsFallback, 40)
	mFallback, _ := ResolveAgyCallV2WithDB(logOOO, "sess-ooo", cmdScrA, dbFallback)
	if mFallback.Status != InstanceOK || mFallback.CallID != mRescued.CallID {
		t.Fatalf("fallback argsDigest match = %+v, want CallID %q", mFallback, mRescued.CallID)
	}

	// Scenario 3: WAITING (9) vs RUNNING (2) narrowing with generic preview.
	logBothPending := []byte(`{"step_index":60,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsA + `},{"name":"run_command","args":` + argsB + `}]}` + "\n")
	if mNoDB, _ := ResolveAgyCallV2Scoped(logBothPending, "sess-run", cmdScrGeneric); mNoDB.Status != InstanceAmbiguous {
		t.Fatalf("without DB generic preview on 2 calls must be InstanceAmbiguous, got %+v", mNoDB)
	}
	dbRunWait := DecodeAgyDBTurnSteps([]AgyRawDBStep{
		{Idx: 61, StepType: 132, Status: AgyStepStatusRunning, Payload: encodeTestAgyToolExecStep(AgyStepStatusRunning, "c0", "run_command", argsA)},
		{Idx: 62, StepType: 132, Status: AgyStepStatusWaiting, Payload: encodeTestAgyToolExecStep(AgyStepStatusWaiting, "c1", "run_command", argsB)},
	}, 60)
	mWaitOnly, _ := ResolveAgyCallV2WithDB(logBothPending, "sess-run", cmdScrGeneric, dbRunWait)
	if mWaitOnly.Status != InstanceOK || !strings.HasPrefix(mWaitOnly.CallID, "agy:60:1:Bash:") {
		t.Fatalf("WAITING narrowing must resolve Call 1, got %+v", mWaitOnly)
	}

	// Scenario 4: Fail-closed when BOTH calls have dbStatus == 9 (WAITING) and both match preview.
	argsSameSafe := `{"CommandLine":"echo alpha","BypassSandbox":false}`
	logSameCmd := []byte(`{"step_index":70,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsA + `},{"name":"run_command","args":` + argsSameSafe + `}]}` + "\n")
	dbBothWaiting := DecodeAgyDBTurnSteps([]AgyRawDBStep{
		{Idx: 71, StepType: 132, Status: AgyStepStatusWaiting, Payload: encodeTestAgyToolExecStep(AgyStepStatusWaiting, "w0", "run_command", argsA)},
		{Idx: 72, StepType: 132, Status: AgyStepStatusWaiting, Payload: encodeTestAgyToolExecStep(AgyStepStatusWaiting, "w1", "run_command", argsSameSafe)},
	}, 70)
	if mAmb, _ := ResolveAgyCallV2WithDB(logSameCmd, "sess-amb", cmdScrA, dbBothWaiting); mAmb.Status != InstanceAmbiguous {
		t.Fatalf("2 WAITING calls matching same screen preview must fail closed as InstanceAmbiguous, got %+v", mAmb)
	}

	// Scenario 5: Partial match marks terminal DB status (e.g. CANCELED=6, ARCHIVED_DONE=5, ERROR=7) as InstanceAnswered.
	for _, termStatus := range []int{AgyStepStatusDone, AgyStepStatusArchivedDone, AgyStepStatusCanceled, AgyStepStatusError} {
		dbPartial := DecodeAgyDBTurnSteps([]AgyRawDBStep{
			{Idx: 61, StepType: 132, Status: termStatus, Payload: encodeTestAgyToolExecStep(termStatus, "c0", "run_command", argsA)},
		}, 60)
		wantID0 := agySynthesizeCallID("sess-term", 60, 0, "run_command", "Bash", "echo alpha", nil, json.RawMessage(argsA))
		if vm, _ := VerifyAgyCallPendingV2WithDB(logBothPending, "sess-term", wantID0, cmdScrA, dbPartial); vm.Status != InstanceAnswered {
			t.Fatalf("terminal status %d must yield InstanceAnswered, got %+v", termStatus, vm)
		}
	}
}
