package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type waitingStepFixtureFile struct {
	Cases []struct {
		Name            string   `json:"name"`
		Agent           string   `json:"agent"`
		WaitingToolName string   `json:"waiting_tool_name"`
		ExpectID        string   `json:"expect_id"`
		ExpectName      string   `json:"expect_name"`
		ExpectWaitKind  string   `json:"expect_wait_kind"`
		Entries         []*Entry `json:"entries"`
	} `json:"cases"`
}

// TestWaitingStepFixtureAlignment cross-validates backend waiting-tool selection
// against the shared fixture consumed by web/scripts/test-runbar-active-step.mjs.
func TestWaitingStepFixtureAlignment(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "waiting-step-cases.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx waitingStepFixtureFile
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if len(fx.Cases) < 5 {
		t.Fatalf("expected fixtures for all 5 agents, got %d", len(fx.Cases))
	}

	// Verify OpenCode.OpenTool() produces the exact same waiting tool as the fixture
	// when a Bash call started earlier and a question/edit call came after it.
	for _, tc := range fx.Cases {
		if tc.Agent != "opencode" {
			continue
		}
		oc := NewOpenCode()
		oc.entries = append([]*Entry(nil), tc.Entries...)
		got := oc.OpenTool()
		if got == nil {
			t.Fatalf("%s: OpenCode.OpenTool() = nil, want %s (%s)", tc.Name, tc.ExpectID, tc.ExpectName)
		}
		if got.ID != tc.ExpectID || got.Name != tc.ExpectName {
			t.Fatalf("%s: OpenCode.OpenTool() = (%s, %s), want (%s, %s)", tc.Name, got.ID, got.Name, tc.ExpectID, tc.ExpectName)
		}
	}

	// Verify real OpenCode JSONL stream (Bash running earlier + question tool later)
	// yields OpenTool() == AskUserQuestion matching opencode_bash_then_question.
	ocStream := NewOpenCode()
	ocStream.Feed([]byte(
		`{"k":"m","id":"m1","c":1700000000000,"u":1700000000000,"d":"{\"role\":\"user\",\"time\":{\"created\":1700000000000}}"}` + "\n" +
			`{"k":"p","id":"p1","m":"m1","c":1700000000000,"u":1700000000000,"d":"{\"type\":\"text\",\"text\":\"deploy\"}"}` + "\n" +
			`{"k":"m","id":"m2","c":1700000001000,"u":1700000005000,"d":"{\"role\":\"assistant\",\"time\":{\"created\":1700000001000}}"}` + "\n" +
			`{"k":"p","id":"p2","m":"m2","c":1700000001000,"u":1700000001000,"d":"{\"type\":\"tool\",\"callID\":\"call_b1\",\"tool\":\"bash\",\"state\":{\"status\":\"running\",\"input\":{\"command\":\"sleep 60\"},\"time\":{\"start\":1700000001000}}}"}` + "\n" +
			`{"k":"p","id":"p3","m":"m2","c":1700000005000,"u":1700000005000,"d":"{\"type\":\"tool\",\"callID\":\"call_q1\",\"tool\":\"question\",\"state\":{\"status\":\"running\",\"input\":{\"questions\":[{\"question\":\"Which region?\",\"options\":[{\"label\":\"us-east\"}]}]},\"time\":{\"start\":1700000005000}}}"}` + "\n",
	))
	gotStream := ocStream.OpenTool()
	if gotStream == nil || gotStream.ID != "call_q1" || gotStream.Name != "AskUserQuestion" {
		t.Fatalf("OpenCode stream OpenTool() = %+v, want call_q1 / AskUserQuestion", gotStream)
	}
}

type exportedFixture struct {
	Name    string  `json:"name"`
	Agent   string  `json:"agent"`
	Entries []Entry `json:"entries"`
}

// TestFiveAgentRealFixturesParse parses existing fixtures across all 5 agents
// (Codex rollouts, OpenCode, Devin, Claude, Agy). When DUMP_FIVE_AGENT_FIXTURES
// is set, writes the parsed entries to that JSON file for frontend cross-checks.
func TestFiveAgentRealFixturesParse(t *testing.T) {
	var out []exportedFixture

	feedFile := func(name, agent, relPath string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", relPath))
		if err != nil {
			t.Fatalf("read %s: %v", relPath, err)
		}
		p := New(agent)
		p.Feed(raw)
		entries := p.Since(0)
		if len(entries) == 0 {
			t.Fatalf("%s (%s): parsed 0 entries", name, agent)
		}
		out = append(out, exportedFixture{Name: name, Agent: agent, Entries: entries})
	}

	codexFiles, err := filepath.Glob(filepath.Join("testdata", "codex-rollouts", "*.jsonl"))
	if err != nil || len(codexFiles) == 0 {
		t.Fatalf("glob codex rollouts: %v (len=%d)", err, len(codexFiles))
	}
	for _, f := range codexFiles {
		base := filepath.Base(f)
		feedFile("codex/"+base, "codex", filepath.Join("codex-rollouts", base))
	}
	feedFile("opencode/opencode-fix.jsonl", "opencode", "opencode-fix.jsonl")

	// Devin fixture exercising thinking, read, edit, exec, todo_write, and interrupted turn.
	dv := NewDevin()
	dv.Feed([]byte(
		`{"k":"s","title":"Devin fix","model":"swe-2-flash-medium","mode":"normal"}` + "\n" +
			`{"k":"u","n":1,"id":"du1","t":"2026-12-02T12:41:45Z","c":"Run command and update file."}` + "\n" +
			`{"k":"a","n":2,"id":"da1","t":"2026-12-02T12:41:46Z","th":"Check file before running exec.","tc":[{"id":"dv_r1","name":"read","a":{"path":"/repo/main.go"}},{"id":"dv_e1","name":"edit","a":{"path":"/repo/main.go","old_str":"a","new_str":"b"}},{"id":"dv_t1","name":"todo_write","a":{"todos":[{"content":"Step 1","status":"completed"}]}}],"fin":"tool_calls"}` + "\n" +
			`{"k":"r","n":3,"call":"dv_r1","ok":true,"c":"package main"}` + "\n" +
			`{"k":"r","n":4,"call":"dv_e1","ok":true,"c":"ok","ops":[{"op":"edit","path":"/repo/main.go","add":1,"del":1}]}` + "\n" +
			`{"k":"r","n":5,"call":"dv_t1","ok":true,"c":"ok"}` + "\n" +
			`{"k":"a","n":6,"id":"da2","t":"2026-12-02T12:41:50Z","tc":[{"id":"dv_x1","name":"exec","a":{"command":"touch approved-by-devin.txt"}}],"fin":"tool_calls"}` + "\n" +
			`{"k":"int","n":7,"id":"di1","t":"2026-12-02T12:41:55Z"}` + "\n",
	))
	if entries := dv.Since(0); len(entries) == 0 {
		t.Fatalf("devin fixture parsed 0 entries")
	} else {
		out = append(out, exportedFixture{Name: "devin/turns-tools-interrupted", Agent: "devin", Entries: entries})
	}

	// Claude fixture exercising empty thinking, task-list calls, edits, and bash.
	cl := NewClaude()
	cl.Feed([]byte(
		`{"type":"user","uuid":"u1","timestamp":"2026-11-20T08:00:00Z","message":{"content":"Update files and track tasks"}}` + "\n" +
			`{"type":"assistant","uuid":"a1","timestamp":"2026-11-20T08:00:01Z","message":{"content":[{"type":"thinking","thinking":""},{"type":"thinking","thinking":"Inspect config first"},{"type":"tool_use","id":"c_task1","name":"TaskCreate","input":{"subject":"Read config"}},{"type":"tool_use","id":"c_read1","name":"Read","input":{"file_path":"/repo/cfg.json"}}]}}` + "\n" +
			`{"type":"user","uuid":"r1","timestamp":"2026-11-20T08:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"c_task1","content":"Task #1 created"},{"type":"tool_result","tool_use_id":"c_read1","content":"{\"ok\":true}"}]}}` + "\n" +
			`{"type":"assistant","uuid":"a2","timestamp":"2026-11-20T08:00:03Z","message":{"content":[{"type":"tool_use","id":"c_edit1","name":"Edit","input":{"file_path":"/repo/a.go","old_string":"x\ny","new_string":"x\nz\nw"}},{"type":"tool_use","id":"c_todo1","name":"TodoWrite","input":{"todos":[{"content":"Read config","status":"completed"}]}}]}}` + "\n" +
			`{"type":"user","uuid":"r2","timestamp":"2026-11-20T08:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"c_edit1","content":"ok"},{"type":"tool_result","tool_use_id":"c_todo1","content":"ok"}]}}` + "\n" +
			`{"type":"assistant","uuid":"a3","timestamp":"2026-11-20T08:00:05Z","message":{"content":[{"type":"text","text":"Updated."}]}}` + "\n",
	))
	out = append(out, exportedFixture{Name: "claude/turns-tasks-empty-thinking", Agent: "claude", Entries: cl.Since(0)})

	// Agy fixture exercising thinking, read, bash error, task_list update_steps, and ask_question.
	ag := NewAgy()
	ag.Feed([]byte(
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-20T08:31:12Z","content":"<USER_REQUEST>\nFix the bug\n</USER_REQUEST>"}` + "\n" +
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:31:15Z","model":"gemini-4-neon-high","thinking":"Let me inspect the file and run tests.","tool_calls":[{"name":"read_file","args":{"Path":"/repo/main.go","StartLine":1,"EndLine":50}},{"name":"run_command","args":{"CommandLine":"go test ./...","toolSummary":"Run Go tests","WaitMsBeforeAsync":5000}}]}` + "\n" +
			`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-20T08:31:16Z","content":"Created At: 2026-11-20T16:31:15+08:00\nCompleted At: 2026-11-20T16:31:16+08:00\npackage main\nfunc main() {}"}` + "\n" +
			`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"ERROR","created_at":"2026-11-20T08:31:17Z","content":"Created At: 2026-11-20T16:31:16+08:00\nCompleted At: 2026-11-20T16:31:17+08:00\nCommand exited with code 1.\nFAIL"}` + "\n" +
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-20T08:31:20Z","model":"gemini-4-neon-high","content":"All done."}` + "\n",
	))
	out = append(out, exportedFixture{Name: "agy/basic-turn-and-tools", Agent: "agy", Entries: ag.Since(0)})

	if dumpPath := os.Getenv("DUMP_FIVE_AGENT_FIXTURES"); dumpPath != "" {
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			t.Fatalf("marshal dump: %v", err)
		}
		if err := os.WriteFile(dumpPath, b, 0o644); err != nil {
			t.Fatalf("write dump %s: %v", dumpPath, err)
		}
	}
}
