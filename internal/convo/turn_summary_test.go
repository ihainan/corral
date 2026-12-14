package convo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealFixturesTurnSummaryData parses existing real-format logs in testdata
// across Codex, Devin, and OpenCode and verifies timestamps, tool calls, and
// edit metadata are populated cleanly for turn-end summaries.
func TestRealFixturesTurnSummaryData(t *testing.T) {
	t.Run("codex_code_mode_real", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex-rollouts", "code-mode-a.jsonl"))
		if err != nil {
			t.Fatalf("read codex fixture: %v", err)
		}
		p := New("codex")
		p.Feed(raw)
		entries := p.Since(0)
		if len(entries) == 0 {
			t.Fatal("codex fixture produced 0 entries")
		}
		var hasUserTs, hasAssistantTs, hasTools bool
		for _, e := range entries {
			if e.Role == RoleUser && e.Time != "" {
				hasUserTs = true
			}
			if e.Role == RoleAssistant && e.Time != "" {
				hasAssistantTs = true
			}
			for _, pt := range e.Parts {
				if pt.Kind == KindTool && pt.Tool != nil {
					hasTools = true
				}
			}
		}
		if !hasUserTs || !hasAssistantTs || !hasTools {
			t.Fatalf("codex real fixture missing summary fields: userTs=%v assistantTs=%v tools=%v", hasUserTs, hasAssistantTs, hasTools)
		}
	})

	t.Run("claude_real_fixture", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("..", "web", "testdata", "idle-compact-fixture.jsonl"))
		if err != nil {
			t.Fatalf("read claude fixture: %v", err)
		}
		p := New("claude")
		p.Feed(raw)
		entries := p.Since(0)
		if len(entries) == 0 {
			t.Fatal("claude fixture produced 0 entries")
		}
		var hasUserTs, hasAssistantTs bool
		for _, e := range entries {
			if e.Role == RoleUser && e.Time != "" {
				hasUserTs = true
			}
			if e.Role == RoleAssistant && e.Time != "" {
				hasAssistantTs = true
			}
		}
		if !hasUserTs || !hasAssistantTs {
			t.Fatalf("claude real fixture missing timestamps: userTs=%v assistantTs=%v", hasUserTs, hasAssistantTs)
		}
	})

	t.Run("opencode_real", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "opencode-fix.jsonl"))
		if err != nil {
			t.Fatalf("read opencode fixture: %v", err)
		}
		p := New("opencode")
		p.Feed(raw)
		entries := p.Since(0)
		if len(entries) == 0 {
			t.Fatal("opencode fixture produced 0 entries")
		}
		var hasUserTs, hasAssistantTs, hasTools, hasEdits bool
		for _, e := range entries {
			if e.Role == RoleUser && e.Time != "" {
				hasUserTs = true
			}
			if e.Role == RoleAssistant && e.Time != "" {
				hasAssistantTs = true
			}
			for _, pt := range e.Parts {
				if pt.Kind == KindTool && pt.Tool != nil {
					hasTools = true
					if pt.Tool.Name == "Edit" || pt.Tool.Name == "Write" || pt.Tool.Name == "MultiEdit" {
						hasEdits = true
					}
				}
			}
		}
		if !hasUserTs || !hasAssistantTs || !hasTools {
			t.Fatalf("opencode real fixture missing summary fields: userTs=%v assistantTs=%v tools=%v edits=%v", hasUserTs, hasAssistantTs, hasTools, hasEdits)
		}
	})
}

func TestToolRejectedAcrossAllFiveAgents(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		p := New("claude")
		p.Feed([]byte(strings.Join([]string{
			`{"type":"user","uuid":"u1","timestamp":"2026-12-14T10:00:00Z","message":{"role":"user","content":"run rm"}}`,
			`{"type":"assistant","uuid":"a1","timestamp":"2026-12-14T10:00:02Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"rm -rf build"}}]}}`,
			`{"type":"user","uuid":"u2","timestamp":"2026-12-14T10:00:05Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file)."}]}}`,
			`{"type":"system","subtype":"turn_duration","uuid":"s1","timestamp":"2026-12-14T10:00:08Z","durationMs":8420}`,
		}, "\n") + "\n"))
		es := p.Since(0)
		var gotTool *Tool
		var gotDur int64
		for _, e := range es {
			if e.DurationMs > 0 {
				gotDur = e.DurationMs
			}
			for _, pt := range e.Parts {
				if pt.Tool != nil && pt.Tool.ID == "tu1" {
					gotTool = pt.Tool
				}
			}
		}
		if gotTool == nil || !gotTool.Done || !gotTool.Error || !gotTool.Rejected {
			t.Fatalf("claude rejected tool = %+v, want Done=true Error=true Rejected=true", gotTool)
		}
		if gotDur != 8420 {
			t.Fatalf("claude turn_duration = %d, want 8420", gotDur)
		}
	})

	t.Run("codex", func(t *testing.T) {
		p := New("codex")
		p.Feed([]byte(strings.Join([]string{
			`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"delete tmp"}}`,
			`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"c1","name":"exec_command","arguments":"{\"cmd\":\"rm -rf /tmp/x\"}"}}`,
			`{"timestamp":"2026-12-14T10:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"exec command rejected by user"}}`,
		}, "\n") + "\n"))
		es := p.Since(0)
		var got *Tool
		for _, e := range es {
			for _, pt := range e.Parts {
				if pt.Tool != nil && pt.Tool.ID == "c1" {
					got = pt.Tool
				}
			}
		}
		if got == nil || !got.Done || !got.Error || !got.Rejected {
			t.Fatalf("codex rejected tool = %+v, want Done=true Error=true Rejected=true", got)
		}
	})

	t.Run("devin", func(t *testing.T) {
		p := New("devin")
		p.Feed([]byte(strings.Join([]string{
			`{"k":"u","id":"u1","t":"2026-12-14T10:00:00Z","c":"run deploy"}`,
			`{"k":"a","id":"a1","t":"2026-12-14T10:00:01Z","tc":[{"id":"dv1","name":"exec","a":{"command":"./deploy.sh"}}]}`,
			`{"k":"r","id":"r1","t":"2026-12-14T10:00:05Z","call":"dv1","ok":false,"fail":"user_rejected","c":"Tool execution was rejected by the user."}`,
		}, "\n") + "\n"))
		es := p.Since(0)
		var got *Tool
		for _, e := range es {
			for _, pt := range e.Parts {
				if pt.Tool != nil && pt.Tool.ID == "dv1" {
					got = pt.Tool
				}
			}
		}
		if got == nil || !got.Done || !got.Error || !got.Rejected {
			t.Fatalf("devin rejected tool = %+v, want Done=true Error=true Rejected=true", got)
		}
	})

	t.Run("opencode", func(t *testing.T) {
		p := New("opencode")
		p.Feed([]byte(strings.Join([]string{
			`{"k":"m","id":"m1","c":1765706400000,"u":1765706400000,"d":"{\"role\":\"user\",\"time\":{\"created\":1765706400000}}"}`,
			`{"k":"p","id":"p1","m":"m1","c":1765706400000,"u":1765706400000,"d":"{\"type\":\"text\",\"text\":\"update files\"}"}`,
			`{"k":"m","id":"m2","c":1765706400100,"u":1765706435100,"d":"{\"role\":\"assistant\",\"time\":{\"created\":1765706400100,\"completed\":1765706435100}}"}`,
			`{"k":"p","id":"p2","m":"m2","c":1765706401000,"u":1765706405000,"d":"{\"type\":\"tool\",\"callID\":\"oc1\",\"tool\":\"bash\",\"state\":{\"status\":\"error\",\"input\":{\"command\":\"rm -rf dist\"},\"error\":\"The user rejected permission to use this specific tool call.\"}}"}`,
			`{"k":"p","id":"p3","m":"m2","c":1765706406000,"u":1765706410000,"d":"{\"type\":\"tool\",\"callID\":\"oc2\",\"tool\":\"apply_patch\",\"state\":{\"status\":\"completed\",\"input\":{\"patchText\":\"*** Begin Patch\\n*** Update File: a.go\\n@@\\n-old1\\n+new1\\n*** Update File: b.go\\n@@\\n-old2\\n+new2\\n+new3\\n*** End Patch\\n\"},\"output\":\"ok\"}}"}`,
			`{"k":"p","id":"p4","m":"m2","c":1765706435000,"u":1765706435100,"d":"{\"type\":\"text\",\"text\":\"Updated both files.\"}"}`,
		}, "\n") + "\n"))
		es := p.Since(0)
		var rejTool *Tool
		var editedFiles []string
		var assistantTime string
		for _, e := range es {
			if e.Role == RoleAssistant {
				assistantTime = e.Time
			}
			for _, pt := range e.Parts {
				if pt.Tool == nil {
					continue
				}
				if pt.Tool.ID == "oc1" {
					rejTool = pt.Tool
				}
				if pt.Tool.Name == "Edit" {
					editedFiles = append(editedFiles, pt.Tool.Detail)
				}
			}
		}
		if rejTool == nil || !rejTool.Done || !rejTool.Error || !rejTool.Rejected {
			t.Fatalf("opencode rejected tool = %+v", rejTool)
		}
		if len(editedFiles) != 2 || editedFiles[0] != "a.go" || editedFiles[1] != "b.go" {
			t.Fatalf("opencode multi-file apply_patch editedFiles = %v, want [a.go b.go]", editedFiles)
		}
		if assistantTime != ocTime(1765706435100) {
			t.Fatalf("opencode assistant Time = %q, want completed time %q", assistantTime, ocTime(1765706435100))
		}
	})

	t.Run("agy", func(t *testing.T) {
		p := New("agy")
		p.Feed([]byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-14T10:00:00Z","content":"edit and run"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:02Z","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/app.go","Edits":[{"Target":"line1\noldA\nline3","Replacement":"line1\nnewA\nline3"},{"Target":"x := 1","Replacement":"x := 2\ny := 3"}]}},{"name":"run_command","args":{"CommandLine":"rm -rf /tmp/z","toolSummary":"Delete temp"}}]}`,
			`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-14T10:00:03Z","content":"Applied 2 edits."}`,
			`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"REJECTED","created_at":"2026-12-14T10:00:05Z","error":"Command rejected by user"}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:10Z","content":"Edited app.go; skipped command."}`,
		}, "\n") + "\n"))
		es := p.Since(0)
		var editTool, cmdTool *Tool
		for _, e := range es {
			for _, pt := range e.Parts {
				if pt.Tool == nil {
					continue
				}
				if pt.Tool.Name == "Edit" {
					editTool = pt.Tool
				}
				if pt.Tool.Name == "Bash" {
					cmdTool = pt.Tool
				}
			}
		}
		// Edit 1: replaced("line1\noldA\nline3", "line1\nnewA\nline3") -> +1 -1 (not +3 -3!).
		// Edit 2: replaced("x := 1", "x := 2\ny := 3") -> +2 -1. Total: +3 -2.
		if editTool == nil || editTool.Detail != "/repo/app.go" || editTool.Add != 3 || editTool.Del != 2 {
			t.Fatalf("agy Edits array editTool = %+v, want detail=/repo/app.go Add=3 Del=2", editTool)
		}
		if cmdTool == nil || !cmdTool.Done || !cmdTool.Error || !cmdTool.Rejected {
			t.Fatalf("agy rejected tool = %+v, want Done=true Error=true Rejected=true", cmdTool)
		}
	})
}

// Review #4: Ordinary stdout/body text like "rejected by the user" or "not approved"
// in a successful tool result must NEVER be misclassified as rejected or failed.
func TestReview4_ToolOutputTextNotFalselyMarkedRejected(t *testing.T) {
	t.Run("codex_completed_command_stdout", func(t *testing.T) {
		p := New("codex")
		p.Feed([]byte(strings.Join([]string{
			`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"read fixture"}}`,
			`{"timestamp":"2026-12-14T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd1","command":["cat","fixture.txt"],"status":"completed","exit_code":0,"output":"rejected by the user\n"}}}`,
			`{"timestamp":"2026-12-14T10:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"call_cat","name":"exec_command","arguments":"{\"cmd\":\"cat fixture.txt\"}"}}`,
			`{"timestamp":"2026-12-14T10:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_cat","output":"Wall time: 0.01 seconds\nProcess exited with code 0\nOutput:\nrejected by the user\n"}}`,
		}, "\n") + "\n"))
		var seen int
		for _, e := range p.Since(0) {
			for _, pt := range e.Parts {
				if pt.Tool == nil {
					continue
				}
				seen++
				if pt.Tool.Error || pt.Tool.Rejected {
					t.Fatalf("codex completed command with 'rejected by the user' stdout was falsely flagged: %+v", pt.Tool)
				}
			}
		}
		if seen < 2 {
			t.Fatalf("expected 2 codex tools parsed, got %d", seen)
		}
	})

	t.Run("agy_done_read_file_body", func(t *testing.T) {
		p := New("agy")
		p.Feed([]byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-14T10:00:00Z","content":"read doc"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:01Z","tool_calls":[{"name":"read_file","args":{"Path":"/repo/notes.txt"}}]}`,
			`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-14T10:00:02Z","content":"This item was not approved in earlier review."}`,
		}, "\n") + "\n"))
		var readTool *Tool
		for _, e := range p.Since(0) {
			for _, pt := range e.Parts {
				if pt.Tool != nil {
					readTool = pt.Tool
				}
			}
		}
		if readTool == nil || !readTool.Done || readTool.Error || readTool.Rejected {
			t.Fatalf("agy DONE read_file with 'not approved' body was falsely flagged: %+v", readTool)
		}
	})

	t.Run("devin_ok_result_body", func(t *testing.T) {
		p := New("devin")
		p.Feed([]byte(strings.Join([]string{
			`{"k":"u","id":"u1","t":"2026-12-14T10:00:00Z","c":"check"}`,
			`{"k":"a","id":"a1","t":"2026-12-14T10:00:01Z","tc":[{"id":"dv_ok","name":"read_file","args":{"path":"/repo/x.txt"}}]}`,
			`{"k":"r","id":"r1","t":"2026-12-14T10:00:02Z","call":"dv_ok","ok":true,"c":"rejected by the user"}`,
		}, "\n") + "\n"))
		var got *Tool
		for _, e := range p.Since(0) {
			for _, pt := range e.Parts {
				if pt.Tool != nil {
					got = pt.Tool
				}
			}
		}
		if got == nil || !got.Done || got.Error || got.Rejected {
			t.Fatalf("devin ok=true tool with 'rejected by the user' body was falsely flagged: %+v", got)
		}
	})
}

// Review #5: Codex `*** Delete File` and OpenCode delete-only `apply_patch`
// must count deleted lines and include deleted hunks rather than reporting 0.
func TestReview5_DeleteFileCountsDeletedLinesCodexAndOpenCode(t *testing.T) {
	t.Run("codex_delete_file_patch_and_filechange", func(t *testing.T) {
		p := New("codex")
		p.Feed([]byte(strings.Join([]string{
			`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"delete obsolete"}}`,
			`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_del","name":"apply_patch","input":"*** Begin Patch\n*** Delete File: obsolete.txt\n*** End Patch"}}`,
			`{"timestamp":"2026-12-14T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"call_del","status":"completed","changes":{"obsolete.txt":{"type":"delete","content":"one\ntwo\n"}}}}}`,
			`{"timestamp":"2026-12-14T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_del","output":"Success. Updated the following files:\nD obsolete.txt\n"}}`,
		}, "\n") + "\n"))
		var delTool *Tool
		for _, e := range p.Since(0) {
			for _, pt := range e.Parts {
				if pt.Tool != nil && pt.Tool.Detail == "obsolete.txt" {
					delTool = pt.Tool
				}
			}
		}
		if delTool == nil || delTool.Del != 2 || delTool.Add != 0 || len(delTool.Patch) == 0 {
			t.Fatalf("codex Delete File tool = %+v, want Del=2 Add=0 with delete hunk", delTool)
		}
	})

	t.Run("opencode_delete_only_patch_with_metadata", func(t *testing.T) {
		p := New("opencode")
		patchJSON := `{"type":"tool","callID":"oc_del1","tool":"apply_patch","state":{"status":"completed","input":{"patchText":"*** Begin Patch\n*** Delete File: obsolete.txt\n*** End Patch"},"metadata":{"files":[{"filePath":"/repo/obsolete.txt","relativePath":"obsolete.txt","type":"delete","before":"one\ntwo\n","deletions":2}]}}}`
		rowBytes, _ := json.Marshal(OpenCodeRow{K: "p", ID: "p1", M: "m2", C: 1765706401000, U: 1765706402000, D: patchJSON})
		p.Feed([]byte(strings.Join([]string{
			`{"k":"m","id":"m1","c":1765706400000,"u":1765706400000,"d":"{\"role\":\"user\",\"time\":{\"created\":1765706400000}}"}`,
			`{"k":"p","id":"p0","m":"m1","c":1765706400000,"u":1765706400000,"d":"{\"type\":\"text\",\"text\":\"delete file\"}"}`,
			`{"k":"m","id":"m2","c":1765706401000,"u":1765706402000,"d":"{\"role\":\"assistant\",\"time\":{\"created\":1765706401000,\"completed\":1765706402000}}"}`,
			string(rowBytes),
		}, "\n") + "\n"))
		var delTool *Tool
		for _, e := range p.Since(0) {
			for _, pt := range e.Parts {
				if pt.Tool != nil && pt.Tool.Detail == "obsolete.txt" {
					delTool = pt.Tool
				}
			}
		}
		if delTool == nil || delTool.Del != 2 || delTool.Add != 0 || len(delTool.Patch) == 0 {
			t.Fatalf("opencode Delete File tool = %+v, want Del=2 Add=0 with delete hunk", delTool)
		}
	})
}

// Review #9: Antigravity Edits array expansion must keep unchanged context as
// neutral context lines and separate edits into distinct Hunks without marking
// context or synthetic "…" separators as added/removed.
func TestReview9_AgyEditsExpandWithoutContextOrEllipsisAsDiff(t *testing.T) {
	p := New("agy")
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-14T10:00:00Z","content":"two edits"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:02Z","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/f.go","Edits":[{"Target":"keep\noldA","Replacement":"keep\nnewA"},{"Target":"oldB","Replacement":"newB"}]}}]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-14T10:00:03Z","content":"ok"}`,
	}, "\n") + "\n"))
	var editTool *Tool
	for _, e := range p.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && pt.Tool.Name == "Edit" {
				editTool = pt.Tool
			}
		}
	}
	if editTool == nil || editTool.Add != 2 || editTool.Del != 2 {
		t.Fatalf("agy Edits counts = %+v, want Add=2 Del=2", editTool)
	}
	if editTool.Old != "" || editTool.New != "" {
		t.Fatalf("agy Edits should use Patch hunks instead of Old/New with ellipsis, got Old=%q New=%q", editTool.Old, editTool.New)
	}
	if len(editTool.Patch) != 2 {
		t.Fatalf("agy Edits hunks = %+v, want 2 separate hunks", editTool.Patch)
	}
	var addLines, delLines, ctxLines int
	for _, h := range editTool.Patch {
		for _, l := range h.Lines {
			if strings.Contains(l, "…") {
				t.Fatalf("synthetic ellipsis separator leaked into hunk line: %q", l)
			}
			switch {
			case strings.HasPrefix(l, "+"):
				addLines++
			case strings.HasPrefix(l, "-"):
				delLines++
			case strings.HasPrefix(l, " "):
				ctxLines++
			}
		}
	}
	if addLines != 2 || delLines != 2 || ctxLines != 1 {
		t.Fatalf("agy Edits hunk lines: add=%d del=%d ctx=%d (hunks=%+v), want add=2 del=2 ctx=1", addLines, delLines, ctxLines, editTool.Patch)
	}
}

// Round 3 Orig #5: bare "*** Delete File:" declaration with no deleted content
// keeps Title=="delete", Add==0, Del==0, Patch==nil (never fabricating lines).
func TestRound3_Orig5_DeleteOnlyWithoutContentNeverFabricatesLines(t *testing.T) {
	c := NewCodex()
	c.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"delete obsolete"}}`,
		`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"del_bare","name":"apply_patch","input":"*** Begin Patch\n*** Delete File: obsolete.txt\n*** End Patch"}}`,
		`{"timestamp":"2026-12-14T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"del_bare","output":"Success. Updated the following files:\nD obsolete.txt\n"}}`,
	}, "\n") + "\n"))
	var delTool *Tool
	for _, e := range c.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && pt.Tool.Detail == "obsolete.txt" {
				delTool = pt.Tool
			}
		}
	}
	if delTool == nil || delTool.Title != "delete" || !delTool.Done || delTool.Add != 0 || delTool.Del != 0 || len(delTool.Patch) != 0 {
		t.Fatalf("bare Delete File tool = %+v, want Title=delete Done=true Add=0 Del=0 Patch=nil", delTool)
	}
}

// Round 3 Review2 #10: explicit CallGroup marks only multi-file splits from a
// single invocation; raw IDs containing "#N" and two independent apply_patch
// calls inside one Codex code-mode execution must NOT be merged.
func TestRound3_Review2_10_CallGroupExplicitSplitAndIndependentHashIDs(t *testing.T) {
	// 1. OpenCode independent Bash calls "call#1" (failed) and "call#2" (denied):
	//    neither gets CallGroup set.
	oc := NewOpenCode()
	oc.Feed([]byte(strings.Join([]string{
		`{"k":"m","id":"m1","c":1700000000000,"u":1700000000000,"d":"{\"role\":\"user\",\"time\":{\"created\":1700000000000}}"}`,
		`{"k":"p","id":"p1","m":"m1","c":1700000000000,"u":1700000000000,"d":"{\"type\":\"text\",\"text\":\"run two cmds\"}"}`,
		`{"k":"m","id":"m2","c":1700000001000,"u":1700000005000,"d":"{\"role\":\"assistant\",\"finish\":\"stop\",\"time\":{\"created\":1700000001000,\"completed\":1700000005000}}"}`,
		`{"k":"p","id":"p2","m":"m2","c":1700000001000,"u":1700000002000,"d":"{\"type\":\"tool\",\"callID\":\"call#1\",\"tool\":\"bash\",\"state\":{\"status\":\"error\",\"input\":{\"command\":\"pwd\"},\"error\":\"exit code 1\"}}"}`,
		`{"k":"p","id":"p3","m":"m2","c":1700000002000,"u":1700000003000,"d":"{\"type\":\"tool\",\"callID\":\"call#2\",\"tool\":\"bash\",\"state\":{\"status\":\"error\",\"input\":{\"command\":\"ls\"},\"error\":\"User rejected permission\"}}"}`,
		`{"k":"p","id":"p4","m":"m2","c":1700000003000,"u":1700000004000,"d":"{\"type\":\"tool\",\"callID\":\"oc_mp\",\"tool\":\"apply_patch\",\"state\":{\"status\":\"error\",\"input\":{\"patchText\":\"*** Begin Patch\\n*** Update File: a.go\\n@@\\n-1\\n+2\\n*** Update File: b.go\\n@@\\n-3\\n+4\\n*** End Patch\"},\"error\":\"User rejected permission\"}}"}`,
	}, "\n") + "\n"))
	var bash1, bash2, mpA, mpB *Tool
	for _, e := range oc.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool == nil {
				continue
			}
			switch pt.Tool.ID {
			case "call#1":
				bash1 = pt.Tool
			case "call#2":
				bash2 = pt.Tool
			case "oc_mp":
				mpA = pt.Tool
			case "oc_mp#1":
				mpB = pt.Tool
			}
		}
	}
	if bash1 == nil || bash2 == nil || bash1.CallGroup != "" || bash2.CallGroup != "" {
		t.Fatalf("independent OpenCode hash-ID calls must have empty CallGroup: bash1=%+v bash2=%+v", bash1, bash2)
	}
	if !bash1.Error || bash1.Rejected || !bash2.Error || !bash2.Rejected {
		t.Fatalf("expected call#1 failed (not rejected) and call#2 rejected: bash1=%+v bash2=%+v", bash1, bash2)
	}
	if mpA == nil || mpB == nil || mpA.CallGroup != "oc_mp" || mpB.CallGroup != "oc_mp" {
		t.Fatalf("split multi-file OpenCode apply_patch must share CallGroup=oc_mp: mpA=%+v mpB=%+v", mpA, mpB)
	}

	// 2. Codex code-mode script calling tools.apply_patch TWICE (a.go and b.go):
	//    both share outer call_id "code1", must NOT share the same CallGroup.
	cx := NewCodex()
	script := `await tools.apply_patch("*** Begin Patch\n*** Update File: a.go\n@@\n-1\n+2\n*** End Patch");` + "\n" +
		`await tools.apply_patch("*** Begin Patch\n*** Update File: b.go\n@@\n-3\n+4\n*** End Patch");`
	scriptJSON, _ := json.Marshal(script)
	cx.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"edit two files separately"}}`,
		`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"code1","name":"exec","input":` + string(scriptJSON) + `}}`,
		`{"timestamp":"2026-12-14T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"code1","output":"Script completed\nWall time 0.1s\nOutput:\nok"}}`,
	}, "\n") + "\n"))
	var cxA, cxB *Tool
	for _, e := range cx.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool == nil {
				continue
			}
			if pt.Tool.Detail == "a.go" {
				cxA = pt.Tool
			} else if pt.Tool.Detail == "b.go" {
				cxB = pt.Tool
			}
		}
	}
	if cxA == nil || cxB == nil {
		t.Fatalf("expected both a.go and b.go tools, got cxA=%+v cxB=%+v", cxA, cxB)
	}
	if cxA.CallGroup != "" && cxA.CallGroup == cxB.CallGroup {
		t.Fatalf("two separate apply_patch calls in one Codex script must not share CallGroup: a=%q b=%q", cxA.CallGroup, cxB.CallGroup)
	}
}

// Round 3 Review2 #11: Codex 21-file apply_patch (keeping f1..f20 + more_files=1)
// followed by FileChange containing all 21 /repo/fN.txt files inserts f21.txt
// and MUST decrement more_files so total files == 21 (NOT 22).
func TestRound3_Review2_11_Codex21FilePatchPlusFileChangeDecrementsMoreFiles(t *testing.T) {
	var patchLines []string
	patchLines = append(patchLines, "*** Begin Patch")
	changes := map[string]map[string]string{}
	for i := 1; i <= 21; i++ {
		name := fmt.Sprintf("f%d.txt", i)
		patchLines = append(patchLines, "*** Add File: "+name, "+x")
		changes["/repo/"+name] = map[string]string{"type": "add", "content": "x\n"}
	}
	patchLines = append(patchLines, "*** End Patch")
	patchJSON, _ := json.Marshal(strings.Join(patchLines, "\n"))
	changesJSON, _ := json.Marshal(changes)

	c := NewCodex()
	c.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-12-14T10:00:00Z","type":"turn_context","payload":{"cwd":"/repo"}}`,
		`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"create 21 files"}}`,
		`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"patch1","name":"apply_patch","input":` + string(patchJSON) + `}}`,
		`{"timestamp":"2026-12-14T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"patch1","status":"Completed","changes":` + string(changesJSON) + `}}}`,
	}, "\n") + "\n"))

	toolCount := 0
	moreFiles := 0
	totalAdd := 0
	for _, e := range c.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && (pt.Tool.Name == "Write" || pt.Tool.Name == "Edit") {
				toolCount++
				moreFiles += pt.Tool.MoreFiles
				totalAdd += pt.Tool.Add
			}
		}
	}
	if toolCount != 21 || moreFiles != 0 || toolCount+moreFiles != 21 || totalAdd != 21 {
		t.Fatalf("21-file patch + FileChange: tools=%d more_files=%d total=%d add=%d, want tools=21 more_files=0 total=21 add=21", toolCount, moreFiles, toolCount+moreFiles, totalAdd)
	}
}

// Round 3 Review2 #12: Deleting both /repo/dir/x.txt ("a\nb\n") and /repo/x.txt
// ("c\n") must match by exact canonical relative path (never loose suffix),
// yielding -2 on dir/x.txt and -1 on x.txt (total -3) for BOTH OpenCode and Codex.
func TestRound3_Review2_12_CanonicalPathMatchNoSuffixCollision(t *testing.T) {
	// 1. OpenCode: deletes dir/x.txt then x.txt with metadata.files[].before.
	oc := NewOpenCode()
	ocPart := map[string]any{
		"type":   "tool",
		"callID": "oc_del_same",
		"tool":   "apply_patch",
		"state": map[string]any{
			"status": "completed",
			"input": map[string]any{
				"patchText": "*** Begin Patch\n*** Delete File: dir/x.txt\n*** Delete File: x.txt\n*** End Patch",
			},
			"metadata": map[string]any{
				"files": []map[string]any{
					{"filePath": "/repo/dir/x.txt", "type": "delete", "before": "a\nb\n"},
					{"filePath": "/repo/x.txt", "type": "delete", "before": "c\n"},
				},
			},
			"output": "Success",
		},
	}
	ocPartBytes, _ := json.Marshal(ocPart)
	ocPartStr, _ := json.Marshal(string(ocPartBytes))
	oc.Feed([]byte(strings.Join([]string{
		`{"k":"m","id":"m1","c":1700000000000,"u":1700000000000,"d":"{\"role\":\"user\",\"time\":{\"created\":1700000000000}}"}`,
		`{"k":"p","id":"p1","m":"m1","c":1700000000000,"u":1700000000000,"d":"{\"type\":\"text\",\"text\":\"delete both x.txt\"}"}`,
		`{"k":"m","id":"m2","c":1700000001000,"u":1700000002000,"d":"{\"role\":\"assistant\",\"finish\":\"stop\",\"time\":{\"created\":1700000001000,\"completed\":1700000002000}}"}`,
		`{"k":"p","id":"p2","m":"m2","c":1700000001000,"u":1700000002000,"d":` + string(ocPartStr) + `}`,
	}, "\n") + "\n"))
	ocDel := map[string]int{}
	for _, e := range oc.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil {
				ocDel[pt.Tool.Detail] = pt.Tool.Del
			}
		}
	}
	if ocDel["dir/x.txt"] != 2 || ocDel["x.txt"] != 1 {
		t.Fatalf("OpenCode same-basename delete counts = %+v, want dir/x.txt=2 x.txt=1", ocDel)
	}

	// 2. Codex: deletes x.txt then dir/x.txt with FileChange absolute paths.
	cx := NewCodex()
	cx.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"delete both x.txt"}}`,
		`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"cx_del_same","name":"apply_patch","input":"*** Begin Patch\n*** Delete File: x.txt\n*** Delete File: dir/x.txt\n*** End Patch"}}`,
		`{"timestamp":"2026-12-14T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"cx_del_same","status":"Completed","changes":{"/repo/dir/x.txt":{"type":"delete","content":"a\nb\n"},"/repo/x.txt":{"type":"delete","content":"c\n"}}}}}`,
	}, "\n") + "\n"))
	cxDel := map[string]int{}
	for _, e := range cx.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil {
				cxDel[pt.Tool.Detail] = pt.Tool.Del
			}
		}
	}
	if cxDel["dir/x.txt"] != 2 || cxDel["x.txt"] != 1 {
		t.Fatalf("Codex same-basename delete counts = %+v, want dir/x.txt=2 x.txt=1", cxDel)
	}
}

// Round 3 Review2 #13: OpenCode metadata.diff deleting a file containing a line
// starting with "-- " (rendered as "--- comment" in unified diff) must keep
// that line inside the hunk and count all 3 deleted lines.
func TestRound3_Review2_13_OpenCodeDeleteLineStartingWithDoubleDash(t *testing.T) {
	oc := NewOpenCode()
	ocPart := map[string]any{
		"type":   "tool",
		"callID": "oc_del_dash",
		"tool":   "apply_patch",
		"state": map[string]any{
			"status": "completed",
			"input": map[string]any{
				"patchText": "*** Begin Patch\n*** Delete File: x.txt\n*** End Patch",
			},
			"metadata": map[string]any{
				"diff": "--- a/x.txt\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-one\n--- comment\n-three\n",
			},
			"output": "Success",
		},
	}
	ocPartBytes, _ := json.Marshal(ocPart)
	ocPartStr, _ := json.Marshal(string(ocPartBytes))
	oc.Feed([]byte(strings.Join([]string{
		`{"k":"m","id":"m1","c":1700000000000,"u":1700000000000,"d":"{\"role\":\"user\",\"time\":{\"created\":1700000000000}}"}`,
		`{"k":"p","id":"p1","m":"m1","c":1700000000000,"u":1700000000000,"d":"{\"type\":\"text\",\"text\":\"delete sql\"}"}`,
		`{"k":"m","id":"m2","c":1700000001000,"u":1700000002000,"d":"{\"role\":\"assistant\",\"finish\":\"stop\",\"time\":{\"created\":1700000001000,\"completed\":1700000002000}}"}`,
		`{"k":"p","id":"p2","m":"m2","c":1700000001000,"u":1700000002000,"d":` + string(ocPartStr) + `}`,
	}, "\n") + "\n"))
	var got *Tool
	for _, e := range oc.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && pt.Tool.Detail == "x.txt" {
				got = pt.Tool
			}
		}
	}
	if got == nil || got.Del != 3 || len(got.Patch) != 1 || len(got.Patch[0].Lines) != 3 {
		t.Fatalf("OpenCode delete with '-- comment' line = %+v, want Del=3 and 3 lines", got)
	}
	if got.Patch[0].Lines[1] != "--- comment" {
		t.Fatalf("expected middle deleted line '--- comment', got %q", got.Patch[0].Lines[1])
	}
}

// Round 3 Review2 #15: Antigravity hunks populate real 1-based OldStart/NewStart
// when StartLine is supplied in tool args, and keep 0 (omitted by UI) when absent.
func TestRound3_Review2_15_AgyHunkStartLineAndUnknownLineNumbers(t *testing.T) {
	p := New("agy")
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-14T10:00:00Z","content":"multi edit with line numbers"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:02Z","tool_calls":[{"name":"multi_replace_file_content","args":{"TargetFile":"/repo/app.go","ReplacementChunks":[{"StartLine":10,"EndLine":11,"TargetContent":"keep\noldA","ReplacementContent":"keep\nnewA\naddedA"},{"StartLine":30,"EndLine":30,"TargetContent":"oldB","ReplacementContent":"newB"}]}}]}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:03Z","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/no_lines.go","Edits":[{"Target":"a","Replacement":"b"}]}}]}`,
	}, "\n") + "\n"))
	var withLines, withoutLines *Tool
	for _, e := range p.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool == nil {
				continue
			}
			if pt.Tool.Detail == "/repo/app.go" {
				withLines = pt.Tool
			} else if pt.Tool.Detail == "/repo/no_lines.go" {
				withoutLines = pt.Tool
			}
		}
	}
	if withLines == nil || len(withLines.Patch) != 2 {
		t.Fatalf("expected 2 hunks on /repo/app.go, got %+v", withLines)
	}
	if withLines.Patch[0].OldStart != 10 || withLines.Patch[0].NewStart != 10 {
		t.Fatalf("first hunk start = (%d,%d), want (10,10)", withLines.Patch[0].OldStart, withLines.Patch[0].NewStart)
	}
	if withLines.Patch[1].OldStart != 30 || withLines.Patch[1].NewStart != 31 {
		t.Fatalf("second hunk start = (%d,%d), want (30,31) after +1 line delta", withLines.Patch[1].OldStart, withLines.Patch[1].NewStart)
	}
	if withoutLines == nil || len(withoutLines.Patch) != 1 || withoutLines.Patch[0].OldStart != 0 || withoutLines.Patch[0].NewStart != 0 {
		t.Fatalf("edit without StartLine should leave OldStart/NewStart=0 so UI omits line numbers, got %+v", withoutLines)
	}
}

// Round 4 #4: Antigravity multi-chunk edit submitted out of line order (line 30
// first, then line 10 adding +1 line) must sort by original StartLine before
// accumulating NewStart offsets so the line-30 hunk shows NewStart == 31.
func TestRound4_4_AgyOutOfOrderChunksSortedNewStart(t *testing.T) {
	p := New("agy")
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-14T10:00:00Z","content":"out of order edits"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-14T10:00:02Z","tool_calls":[{"name":"multi_replace_file_content","args":{"TargetFile":"/repo/ooo.go","ReplacementChunks":[{"StartLine":30,"EndLine":30,"TargetContent":"oldB","ReplacementContent":"newB"},{"StartLine":10,"EndLine":10,"TargetContent":"oldA","ReplacementContent":"newA\naddedA"}]}}]}`,
	}, "\n") + "\n"))
	var got *Tool
	for _, e := range p.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool != nil && pt.Tool.Detail == "/repo/ooo.go" {
				got = pt.Tool
			}
		}
	}
	if got == nil || len(got.Patch) != 2 {
		t.Fatalf("expected 2 hunks on /repo/ooo.go, got %+v", got)
	}
	byOld := map[int]Hunk{}
	for _, h := range got.Patch {
		byOld[h.OldStart] = h
	}
	if h10, ok := byOld[10]; !ok || h10.NewStart != 10 {
		t.Fatalf("line-10 hunk = %+v (ok=%v), want OldStart=10 NewStart=10", h10, ok)
	}
	if h30, ok := byOld[30]; !ok || h30.NewStart != 31 {
		t.Fatalf("line-30 hunk = %+v (ok=%v), want OldStart=30 NewStart=31", h30, ok)
	}
	if got.Patch[0].OldStart != 10 || got.Patch[1].OldStart != 30 {
		t.Fatalf("hunks should be emitted in ascending line order, got %+v", got.Patch)
	}
}

// Round 4 #5: Single Codex exec_command heredoc apply_patch touching multiple
// files must assign a shared CallGroup so it counts as 1 edit invocation.
func TestRound4_5_CodexHeredocMultiFilePatchCallGroup(t *testing.T) {
	cx := NewCodex()
	heredocCmd := "apply_patch <<'EOF'\n*** Begin Patch\n*** Update File: a.go\n@@\n-oldA\n+newA\n*** Update File: b.go\n@@\n-oldB\n+newB\n*** End Patch\nEOF"
	argsBytes, _ := json.Marshal(map[string]string{"cmd": heredocCmd})
	argsStr, _ := json.Marshal(string(argsBytes))
	cx.Feed([]byte(strings.Join([]string{
		`{"timestamp":"2026-12-14T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"patch via heredoc"}}`,
		`{"timestamp":"2026-12-14T10:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"heredoc_1","name":"exec_command","arguments":` + string(argsStr) + `}}`,
		`{"timestamp":"2026-12-14T10:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"heredoc_1","output":"Success. Updated the following files:\nM a.go\nM b.go\n"}}`,
	}, "\n") + "\n"))
	var aTool, bTool *Tool
	for _, e := range cx.Since(0) {
		for _, pt := range e.Parts {
			if pt.Tool == nil {
				continue
			}
			if pt.Tool.Detail == "a.go" {
				aTool = pt.Tool
			} else if pt.Tool.Detail == "b.go" {
				bTool = pt.Tool
			}
		}
	}
	if aTool == nil || bTool == nil {
		t.Fatalf("expected both a.go and b.go tools, got a=%+v b=%+v", aTool, bTool)
	}
	if aTool.CallGroup == "" || aTool.CallGroup != bTool.CallGroup {
		t.Fatalf("heredoc multi-file apply_patch must share non-empty CallGroup: a=%q b=%q", aTool.CallGroup, bTool.CallGroup)
	}
}
