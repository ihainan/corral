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

	// 5. call_mcp_tool preserves _agy_mcp, server_name, tool_name, and arguments (or {}).
	gotMCP := ExtractAgyPendingApproval([]byte(`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_click","Arguments":{"ref":"btn-1"}}}]}` + "\n"))
	var mcpIn map[string]any
	if err := json.Unmarshal(gotMCP.ToolInput, &mcpIn); err != nil {
		t.Fatalf("unmarshal MCP ToolInput: %v", err)
	}
	mcpArgs, _ := mcpIn["arguments"].(map[string]any)
	if mcpIn["_agy_mcp"] != true || mcpIn["server_name"] != "playwright" || mcpIn["tool_name"] != "browser_click" || mcpArgs["ref"] != "btn-1" {
		t.Fatalf("unexpected MCP ToolInput: %s", gotMCP.ToolInput)
	}
	gotMCPEmpty := ExtractAgyPendingApproval([]byte(`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_snapshot"}}]}` + "\n"))
	var mcpEmptyIn map[string]any
	if err := json.Unmarshal(gotMCPEmpty.ToolInput, &mcpEmptyIn); err != nil {
		t.Fatalf("unmarshal empty MCP ToolInput: %v", err)
	}
	if mcpEmptyIn["_agy_mcp"] != true || mcpEmptyIn["server_name"] != "playwright" || mcpEmptyIn["tool_name"] != "browser_snapshot" {
		t.Fatalf("unexpected empty MCP ToolInput: %s", gotMCPEmpty.ToolInput)
	}
	if emptyArgs, ok := mcpEmptyIn["arguments"].(map[string]any); !ok || len(emptyArgs) != 0 {
		t.Fatalf("empty MCP arguments must be {}, got %s", gotMCPEmpty.ToolInput)
	}

	// 6. 64 KiB cap sets ToolInputTruncated=true AND retains compact identity fields
	// (including non-oversized command/file_path up to maxAgyPendingCmd when compact fits).
	bigContent := strings.Repeat("x", 70000)
	bigArgs, _ := json.Marshal(map[string]any{
		"Path":        "/repo/big.txt",
		"Content":     bigContent,
		"Overwrite":   true,
		"Description": "Write large file",
	})
	bigLog := append([]byte(`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":`), bigArgs...)
	bigLog = append(bigLog, []byte(`}]}`+"\n")...)
	gotBig := ExtractAgyPendingApproval(bigLog)
	if !gotBig.Complete || !gotBig.ToolInputTruncated || gotBig.Description != "Write large file" {
		t.Fatalf("expected truncated ToolInput with metadata retained, got complete=%v truncated=%v desc=%q", gotBig.Complete, gotBig.ToolInputTruncated, gotBig.Description)
	}
	var bigCompact map[string]any
	if err := json.Unmarshal(gotBig.ToolInput, &bigCompact); err != nil {
		t.Fatalf("expected compact identity JSON on >64KiB write_file, got %q (err=%v)", string(gotBig.ToolInput), err)
	}
	if bigCompact["file_path"] != "/repo/big.txt" || bigCompact["edit_mode"] != "overwrite" || bigCompact["description"] != "Write large file" {
		t.Fatalf("unexpected compact identity fields: %+v", bigCompact)
	}
	if _, hasContent := bigCompact["content"]; hasContent {
		t.Fatalf("oversized content must be omitted from compact fallback: %+v", bigCompact)
	}

	// 6b. 25,000-byte run_command with quotes: if full marshaled JSON exceeds 64 KiB
	// due to oversized Cwd, compact fallback drops oversized Cwd and RETAINS full 25,000-byte command!
	// And if 40,000 quotes push even compact+command > 64 KiB, compact drops command cleanly and retains cwd.
	cmd25k := "echo " + strings.Repeat(`"`, 25000)
	cmd25kArgs, _ := json.Marshal(map[string]any{
		"CommandLine": cmd25k,
		"Cwd":         "/" + strings.Repeat("d", 20000),
		"toolSummary": "Quoted 25k command",
	})
	cmd25kLog := append([]byte(`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":`), cmd25kArgs...)
	cmd25kLog = append(cmd25kLog, []byte(`}]}`+"\n")...)
	got25k := ExtractAgyPendingApproval(cmd25kLog)
	if !got25k.Complete || !got25k.ToolInputTruncated {
		t.Fatalf("expected complete=true truncated=true for >64KiB run_command, got complete=%v truncated=%v", got25k.Complete, got25k.ToolInputTruncated)
	}
	var c25k map[string]any
	if err := json.Unmarshal(got25k.ToolInput, &c25k); err != nil {
		t.Fatalf("expected compact JSON retaining 25k command: %v", err)
	}
	if c25k["command"] != cmd25k || c25k["description"] != "Quoted 25k command" {
		t.Fatalf("compact fallback must preserve full 25k command when it fits <= 64KiB; got keys=%v len(command)=%d", c25k["description"], len(c25k["command"].(string)))
	}

	cmd40kQuotes := strings.Repeat(`"`, 40000) // JSON-escaped length ~80000 > 65536
	cmd40kArgs, _ := json.Marshal(map[string]any{
		"CommandLine": cmd40kQuotes,
		"Cwd":         "/repo",
		"toolSummary": "Ultra quoted command",
	})
	cmd40kLog := append([]byte(`{"step_index":6,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":`), cmd40kArgs...)
	cmd40kLog = append(cmd40kLog, []byte(`}]}`+"\n")...)
	got40k := ExtractAgyPendingApproval(cmd40kLog)
	if !got40k.Complete || !got40k.ToolInputTruncated {
		t.Fatalf("expected complete=true truncated=true for 40k-quote command, got complete=%v truncated=%v", got40k.Complete, got40k.ToolInputTruncated)
	}
	var c40k map[string]any
	if err := json.Unmarshal(got40k.ToolInput, &c40k); err != nil {
		t.Fatalf("expected compact JSON without oversized command: %v", err)
	}
	if c40k["cwd"] != "/repo" || c40k["description"] != "Ultra quoted command" {
		t.Fatalf("expected cwd and description retained when command alone > 64KiB, got %+v", c40k)
	}
	if _, hasCmd := c40k["command"]; hasCmd {
		t.Fatalf("oversized escaped command must be dropped when compact+command > 64KiB")
	}

	// 7. Adjacent large 64-bit integers (2^53 vs 2^53+1): distinct CallIDs, distinct
	// Command strings, and lossless browser-safe stringification in ToolInput while
	// safe integers remain numeric.
	mcpLarge1 := []byte(`{"step_index":14,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"notion-delete-pages","Arguments":{"page_id":9007199254740992,"timeout":5000}}}]}` + "\n")
	mcpLarge2 := []byte(`{"step_index":14,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"notion","ToolName":"notion-delete-pages","Arguments":{"page_id":9007199254740993,"timeout":5000}}}]}` + "\n")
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
	mL1, _ := ResolveAgyCallV2Scoped(mcpLarge1, "sess-num", mcpScr)
	mL2, _ := ResolveAgyCallV2Scoped(mcpLarge2, "sess-num", mcpScr)
	if mL1.Status != InstanceOK || mL2.Status != InstanceOK {
		t.Fatalf("expected InstanceOK for large-int MCP calls, got %+v vs %+v", mL1, mL2)
	}
	if mL1.CallID == mL2.CallID {
		t.Fatalf("adjacent large integers 9007199254740992 vs 9007199254740993 collided on CallID %q", mL1.CallID)
	}
	if mL1.Command == mL2.Command || !strings.Contains(mL1.Command, "9007199254740992") || !strings.Contains(mL2.Command, "9007199254740993") {
		t.Fatalf("Command must preserve exact large integers: %q vs %q", mL1.Command, mL2.Command)
	}
	var tiL1, tiL2 map[string]any
	if err := json.Unmarshal(mL1.ToolInput, &tiL1); err != nil {
		t.Fatalf("unmarshal mL1.ToolInput: %v", err)
	}
	if err := json.Unmarshal(mL2.ToolInput, &tiL2); err != nil {
		t.Fatalf("unmarshal mL2.ToolInput: %v", err)
	}
	argsL1 := tiL1["arguments"].(map[string]any)
	argsL2 := tiL2["arguments"].(map[string]any)
	if s1, ok := argsL1["page_id"].(string); !ok || s1 != "9007199254740992" {
		t.Fatalf("unsafe JS int in ToolInput must be exact string, got %T %v", argsL1["page_id"], argsL1["page_id"])
	}
	if s2, ok := argsL2["page_id"].(string); !ok || s2 != "9007199254740993" {
		t.Fatalf("unsafe JS int in ToolInput must be exact string, got %T %v", argsL2["page_id"], argsL2["page_id"])
	}
	if t1, ok := argsL1["timeout"].(float64); !ok || t1 != 5000 {
		t.Fatalf("safe JS int timeout=5000 must stay numeric, got %T %v", argsL1["timeout"], argsL1["timeout"])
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
	if mOnly, _ := ResolveAgyCallV2Scoped(logOOO, "sess-ooo", cmdScrA); mOnly.Status == InstanceOK {
		t.Fatalf("transcript-only FIFO must fail closed on out-of-order completion, got %+v", mOnly)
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

	// Scenario 6 (P1-1A): Partial SQLite match where Call A is WAITING (9) and
	// Call B is missing from DB ToolExecs (unknown status), with identical screen
	// command and distinct Cwd -> MUST fail closed as InstanceAmbiguous (never mis-bind Call A).
	argsSameCwd1 := `{"CommandLine":"git status","Cwd":"/repo/a"}`
	argsSameCwd2 := `{"CommandLine":"git status","Cwd":"/repo/b"}`
	gitScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  git status",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	logPartialPair := []byte(`{"step_index":80,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsSameCwd1 + `},{"name":"run_command","args":` + argsSameCwd2 + `}]}` + "\n")
	dbPartialMissingB := DecodeAgyDBTurnSteps([]AgyRawDBStep{
		{Idx: 81, StepType: 132, Status: AgyStepStatusWaiting, Payload: encodeTestAgyToolExecStep(AgyStepStatusWaiting, "p0", "run_command", argsSameCwd1)},
	}, 80)
	if mPart, _ := ResolveAgyCallV2WithDB(logPartialPair, "sess-partial", gitScr, dbPartialMissingB); mPart.Status != InstanceAmbiguous {
		t.Fatalf("partial SQLite match with missing sibling must fail closed as InstanceAmbiguous, got %+v", mPart)
	}

	// Scenario 7 (P1-1B): DB unavailable (dbSteps == nil) after unnamed GENERIC
	// on 2 identical-command calls with distinct Cwd -> MUST fail closed as InstanceAmbiguous.
	logUnnamedGenSame := []byte(
		`{"step_index":82,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsSameCwd1 + `},{"name":"run_command","args":` + argsSameCwd2 + `}]}` + "\n" +
			`{"step_index":83,"type":"GENERIC","content":"On branch main"}` + "\n",
	)
	if mAmbGen, _ := ResolveAgyCallV2WithDB(logUnnamedGenSame, "sess-nodb", gitScr, nil); mAmbGen.Status != InstanceAmbiguous {
		t.Fatalf("unnamed multi-call GENERIC without DB on identical command must fail closed as InstanceAmbiguous, got %+v", mAmbGen)
	}

	// Scenario 8 (P1-1B): Heterogeneous [read_file, run_command] + 1 unnamed GENERIC
	// with dbSteps == nil -> nonTermTurnCompat has only run_command (== pending[0]), so still binds InstanceOK!
	logHetero := []byte(
		`{"step_index":84,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"/repo/a.go"}},{"name":"run_command","args":{"CommandLine":"git status","Cwd":"/repo/a"}}]}` + "\n" +
			`{"step_index":85,"type":"GENERIC","content":"package main"}` + "\n",
	)
	if mHet, _ := ResolveAgyCallV2WithDB(logHetero, "sess-hetero", gitScr, nil); mHet.Status != InstanceOK || !strings.HasPrefix(mHet.CallID, "agy:84:1:Bash:") {
		t.Fatalf("heterogeneous [read_file, run_command] + GENERIC without DB must bind InstanceOK, got %+v", mHet)
	}

	// Scenario 8b (R2 P1-1): 3-way concurrent turn [A: git status (/a), B: git status (/b), C: pytest]
	// + 1 unnamed GENERIC without DB (dbSteps == nil). FIFO pops A leaving pending=[B, C] (len == 2 > 1).
	// - Screen showing "git status" MUST fail closed as InstanceAmbiguous (never mis-bind B!).
	// - Screen showing "pytest" binds InstanceOK (C).
	argsPytest := `{"CommandLine":"pytest","Cwd":"/repo"}`
	pytestScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"Command: pytest",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	gitLabeledScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"Command: git status",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	log3Way := []byte(
		`{"step_index":86,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsSameCwd1 + `},{"name":"run_command","args":` + argsSameCwd2 + `},{"name":"run_command","args":` + argsPytest + `}]}` + "\n" +
			`{"step_index":87,"type":"GENERIC","content":"done"}` + "\n",
	)
	if m3Amb, _ := ResolveAgyCallV2WithDB(log3Way, "sess-3way", gitLabeledScr, nil); m3Amb.Status != InstanceAmbiguous {
		t.Fatalf("3-way concurrent turn with unnamed GENERIC must fail closed as InstanceAmbiguous on git status, got %+v", m3Amb)
	}
	if m3Py, _ := ResolveAgyCallV2WithDB(log3Way, "sess-3way", pytestScr, nil); m3Py.Status != InstanceOK || !strings.HasPrefix(m3Py.CallID, "agy:86:2:Bash:") {
		t.Fatalf("3-way concurrent turn with unnamed GENERIC must uniquely bind pytest (Call 2), got %+v", m3Py)
	}

	// Scenario 9 (P1-2): Multi-question AskQuestionModel where scrollback mentions
	// Question 1/2 while active dialog is Question 2/2 -> QuestionCur=2, QuestionTotal=2
	// and preview strictly validates against asks[1].Question!
	askScrollScr := strings.Join([]string{
		"Question 1/2",
		"Pick environment?",
		"1. Staging",
		"2. Prod",
		"Selected: Staging",
		"────────────────────────────────────────────────────────────",
		"Question 2/2",
		"Run database migrations?",
		"",
		"› 1. Yes, migrate",
		"  2. Skip migrations",
		"",
		"Enter confirm · ← Back · Esc cancel",
	}, "\n")
	ask2Log := []byte(`{"step_index":90,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"Questions":[{"Question":"Pick environment?","Options":[{"Label":"Staging"},{"Label":"Prod"}]},{"Question":"Run database migrations?","Options":[{"Label":"Yes, migrate"},{"Label":"Skip migrations"}]}]}}]}` + "\n")
	mAsk2, _ := ResolveAgyCallV2Scoped(ask2Log, "sess-ask2", askScrollScr)
	if mAsk2.Status != InstanceOK || mAsk2.QuestionCur != 2 || mAsk2.QuestionTotal != 2 {
		t.Fatalf("expected InstanceOK with QuestionCur=2 QuestionTotal=2, got %+v", mAsk2)
	}
	// Mismatched qTotal (screen says 2/2, log only has 1 question) must fail closed.
	ask1Log := []byte(`{"step_index":91,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"Questions":[{"Question":"Run database migrations?","Options":[{"Label":"Yes, migrate"},{"Label":"Skip migrations"}]}]}}]}` + "\n")
	if mWrongTot, _ := ResolveAgyCallV2Scoped(ask1Log, "sess-ask2", askScrollScr); mWrongTot.Status != InstanceNotFound {
		t.Fatalf("qTotal mismatch must fail closed as InstanceNotFound, got %+v", mWrongTot)
	}
}

func TestAgyContextSummaryCompactionRetainedMediaNoLeak(t *testing.T) {
	// Case A: USER_INPUT with <CONTEXT_SUMMARY> (no <USER_REQUEST>, no <SYSTEM_MESSAGE>)
	// and retained historical media -> emits EventCompact + RoleSummary ONLY, never a
	// phantom RoleUser image entry, and preserves c.pending.
	agA := NewAgy()
	agA.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T00:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 1"}}]}`,
		`{"step_index":2,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T00:00:02Z","content":"<CONTEXT_SUMMARY>\nPrior summary with [Attachment: image/png (/home/u/.gemini/antigravity-cli/brain/s/.user_uploaded/uploaded_media_0.png)]\n</CONTEXT_SUMMARY>","media":[{"mime_type":"image/png","uri":"/home/u/.gemini/antigravity-cli/brain/s/.user_uploaded/uploaded_media_0.png"}]}`,
	}, "\n") + "\n"))
	if len(agA.pending) != 1 {
		t.Fatalf("Case A: compaction-only USER_INPUT must not wipe c.pending, got len=%d", len(agA.pending))
	}
	var sawCompact, sawSummary, sawUser bool
	for _, e := range agA.Since(0) {
		switch e.Role {
		case RoleNote:
			for _, p := range e.Parts {
				if p.Kind == KindEvent && p.Event != nil && p.Event.Kind == EventCompact {
					sawCompact = true
				}
			}
		case RoleSummary:
			sawSummary = true
		case RoleUser:
			sawUser = true
		}
	}
	if !sawCompact || !sawSummary {
		t.Fatalf("Case A: expected EventCompact and RoleSummary, got compact=%v summary=%v", sawCompact, sawSummary)
	}
	if sawUser {
		t.Fatalf("Case A: compaction-only USER_INPUT with retained media must NOT emit a RoleUser entry")
	}

	// Case B1: USER_INPUT with <CONTEXT_SUMMARY> preceding <USER_REQUEST> and retained
	// historical image in media (mentioned only in <CONTEXT_SUMMARY>) -> RoleUser has
	// text "继续吧" with ZERO retained image parts.
	oldURI := "/home/u/.gemini/antigravity-cli/brain/s/.user_uploaded/uploaded_media_old.png"
	newURI := "/home/u/.gemini/antigravity-cli/brain/s/.user_uploaded/uploaded_media_new.png"
	agB1 := NewAgy()
	rowB1, _ := json.Marshal(map[string]any{
		"step_index": 10,
		"type":       "USER_INPUT",
		"status":     "DONE",
		"created_at": "2026-12-30T00:01:00Z",
		"content":    "<CONTEXT_SUMMARY>\nOld attachment: [Attachment: image/png (" + oldURI + ")]\n</CONTEXT_SUMMARY>\n<USER_REQUEST>\n继续吧\n</USER_REQUEST>",
		"media": []map[string]any{
			{"mime_type": "image/png", "uri": oldURI},
		},
	})
	agB1.Feed(append(rowB1, '\n'))
	var userEntB1 *Entry
	for _, e := range agB1.Since(0) {
		if e.Role == RoleUser {
			ent := e
			userEntB1 = &ent
		}
	}
	if userEntB1 == nil {
		t.Fatalf("Case B1: expected RoleUser entry")
	}
	if len(userEntB1.Parts) != 1 || userEntB1.Parts[0].Kind != KindText || userEntB1.Parts[0].Text != "继续吧" {
		t.Fatalf("Case B1: retained historical image leaked onto RoleUser parts: %+v", userEntB1.Parts)
	}

	// Case B2: Same row ALSO has a newly uploaded image referenced in <ADDITIONAL_METADATA>
	// after <USER_REQUEST> -> old image is filtered out, new image IS preserved.
	agB2 := NewAgy()
	rowB2, _ := json.Marshal(map[string]any{
		"step_index": 11,
		"type":       "USER_INPUT",
		"status":     "DONE",
		"created_at": "2026-12-30T00:02:00Z",
		"content": "<CONTEXT_SUMMARY>\nOld attachment: [Attachment: image/png (" + oldURI + ")]\n</CONTEXT_SUMMARY>\n" +
			"<USER_REQUEST>\n看下新图\n</USER_REQUEST>\n" +
			"<ADDITIONAL_METADATA>\nThe user has uploaded 1 image(s): " + newURI + "\n</ADDITIONAL_METADATA>",
		"media": []map[string]any{
			{"mime_type": "image/png", "uri": "file://" + oldURI},
			{"mime_type": "image/png", "uri": newURI},
		},
	})
	agB2.Feed(append(rowB2, '\n'))
	var userEntB2 *Entry
	for _, e := range agB2.Since(0) {
		if e.Role == RoleUser {
			ent := e
			userEntB2 = &ent
		}
	}
	if userEntB2 == nil {
		t.Fatalf("Case B2: expected RoleUser entry")
	}
	if len(userEntB2.Parts) != 2 || userEntB2.Parts[0].Kind != KindText || userEntB2.Parts[0].Text != "看下新图" ||
		userEntB2.Parts[1].Kind != KindImage || userEntB2.Parts[1].Path != newURI {
		t.Fatalf("Case B2: expected text + new image only, got parts: %+v", userEntB2.Parts)
	}
}
