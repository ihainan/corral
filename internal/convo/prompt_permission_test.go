package convo

import (
	"encoding/json"
	"testing"
)

func TestCanonicalJSONEqual(t *testing.T) {
	if !CanonicalJSONEqual(json.RawMessage(`{"b":2,"a":1}`), json.RawMessage(`{ "a" : 1 , "b" : 2 }`)) {
		t.Fatal("expected reordered JSON objects to be equal")
	}
	if !CanonicalJSONEqual(nil, json.RawMessage(`{}`)) {
		t.Fatal("expected empty and {} to be equal")
	}
	if CanonicalJSONEqual(json.RawMessage(`{"command":"ls"}`), json.RawMessage(`{"command":"pwd"}`)) {
		t.Fatal("expected different values not to be equal")
	}
}

func TestClaudePermissionTrackerLifecycle(t *testing.T) {
	userLine := `{"type":"user","message":{"content":"please check files"}}` + "\n"
	tool1 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls -la","description":"list"}}]}}` + "\n"
	res1 := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}}` + "\n"
	tool2 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"description":"list","command":"ls -la"}}]}}` + "\n"
	res2 := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"ok2"}]}}` + "\n"

	// Repeated identical tool call in the same turn: toolu_1 already answered
	// before toolu_2 hook registers must NOT resolve toolu_2.
	tr := ClaudePermissionTracker{
		ToolName:  "Bash",
		ToolInput: json.RawMessage(`{"command":"ls -la","description":"list"}`),
	}
	tr.Init([]byte(userLine + tool1 + res1 + tool2))
	if tr.MatchedID != "toolu_2" {
		t.Fatalf("expected MatchedID toolu_2, got %q", tr.MatchedID)
	}
	if tr.CheckResolved([]byte(userLine + tool1 + res1 + tool2)) {
		t.Fatal("toolu_2 should still be pending")
	}
	if !tr.CheckResolved([]byte(userLine + tool1 + res1 + tool2 + res2)) {
		t.Fatal("toolu_2 should be resolved after tool_result arrives")
	}
}

func TestClaudePermissionTrackerTurnEndAndNewHumanTurn(t *testing.T) {
	userLine := `{"type":"user","message":{"content":"run test"}}` + "\n"
	tool1 := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_a","name":"Bash","input":{"command":"go test"}}]}}` + "\n"
	turnEnd := `{"type":"system","subtype":"turn_duration","durationMs":1200}` + "\n"
	nextHuman := `{"type":"user","message":{"content":"never mind"}}` + "\n"

	t.Run("turn_duration ends pending tool", func(t *testing.T) {
		tr := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test"}`)}
		tr.Init([]byte(userLine + tool1))
		if tr.CheckResolved([]byte(userLine + tool1)) {
			t.Fatal("should be pending before turn_duration")
		}
		if !tr.CheckResolved([]byte(userLine + tool1 + turnEnd)) {
			t.Fatal("should be resolved after turn_duration")
		}
	})

	t.Run("new human turn ends pending tool", func(t *testing.T) {
		tr := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test"}`)}
		tr.Init([]byte(userLine + tool1))
		if !tr.CheckResolved([]byte(userLine + tool1 + nextHuman)) {
			t.Fatal("should be resolved after a new human message starts a new turn")
		}
	})

	t.Run("fast terminal answer before first poll", func(t *testing.T) {
		tr := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"go test"}`)}
		tr.Init([]byte(userLine))
		res := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"ok"}]}}` + "\n"
		if !tr.CheckResolved([]byte(userLine + tool1 + res)) {
			t.Fatal("should detect tool_use + tool_result written between registration and poll")
		}
	})
}

func TestClaudePermissionTrackerReal21334Shapes(t *testing.T) {
	userAsk := `{"parentUuid":null,"isSidechain":false,"userType":"external","cwd":"/tmp/demo","sessionId":"11111111-1111-1111-1111-111111111111","version":"2.1.334","type":"user","uuid":"u-ask-1","timestamp":"2026-12-07T04:00:00.000Z","message":{"role":"user","content":"Ask me whether to use Light or Dark theme."}}` + "\n"
	assistantAsk := `{"parentUuid":"u-ask-1","isSidechain":false,"userType":"external","cwd":"/tmp/demo","sessionId":"11111111-1111-1111-1111-111111111111","version":"2.1.334","type":"assistant","uuid":"a-ask-1","timestamp":"2026-12-07T04:00:01.000Z","message":{"id":"msg_01","type":"message","role":"assistant","model":"claude-opus-4-6","stop_reason":null,"content":[{"type":"tool_use","id":"toolu_01AskTheme","name":"AskUserQuestion","input":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light","description":"Light appearance"},{"label":"Dark","description":"Dark appearance"}],"multiSelect":false}]}}]}}` + "\n"
	userAskResult := `{"parentUuid":"a-ask-1","isSidechain":false,"userType":"external","cwd":"/tmp/demo","sessionId":"11111111-1111-1111-1111-111111111111","version":"2.1.334","type":"user","uuid":"u-ask-res-1","timestamp":"2026-12-07T04:00:04.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01AskTheme","content":"User has answered your questions: \"Which theme should the app use?\"=\"Dark\". You can now continue with the user's answers in mind."}]},"toolUseResult":{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light","description":"Light appearance"},{"label":"Dark","description":"Dark appearance"}],"multiSelect":false}],"answers":{"Which theme should the app use?":"Dark"}}}` + "\n"

	t.Run("AskUserQuestion answered in terminal with exact input", func(t *testing.T) {
		tr := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light","description":"Light appearance"},{"label":"Dark","description":"Dark appearance"}],"multiSelect":false}]}`),
		}
		tr.Init([]byte(userAsk + assistantAsk))
		if tr.MatchedID != "toolu_01AskTheme" {
			t.Fatalf("MatchedID = %q, want toolu_01AskTheme", tr.MatchedID)
		}
		if tr.CheckResolved([]byte(userAsk + assistantAsk)) {
			t.Fatal("should stay pending before answer row")
		}
		if !tr.CheckResolved([]byte(userAsk + assistantAsk + userAskResult)) {
			t.Fatal("should resolve immediately when AskUserQuestion tool_result row is written")
		}
	})

	t.Run("AskUserQuestion answered in terminal when hook tool_input differs in optional fields", func(t *testing.T) {
		// Hook tool_input has answers/annotations added or multiSelect omitted relative to raw tool_use.input.
		tr := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}],"answers":{},"annotations":{}}`),
		}
		tr.Init([]byte(userAsk + assistantAsk))
		if tr.MatchedID != "toolu_01AskTheme" {
			t.Fatalf("semantic match failed: MatchedID = %q, want toolu_01AskTheme", tr.MatchedID)
		}
		if tr.CheckResolved([]byte(userAsk + assistantAsk)) {
			t.Fatal("should stay pending before answer row")
		}
		if !tr.CheckResolved([]byte(userAsk + assistantAsk + userAskResult)) {
			t.Fatal("should resolve when AskUserQuestion tool_result row is written")
		}
	})

	t.Run("AskUserQuestion held back from transcript until terminal answer", func(t *testing.T) {
		tr := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}],"answers":{}}`),
		}
		// At registration time, only the user prompt is in the transcript (tool_use not flushed yet).
		tr.Init([]byte(userAsk))
		if tr.CheckResolved([]byte(userAsk)) {
			t.Fatal("should stay pending before answer")
		}
		// Terminal answers -> assistant tool_use and user tool_result with toolUseResult.answers appear.
		if !tr.CheckResolved([]byte(userAsk + assistantAsk + userAskResult)) {
			t.Fatal("should resolve when held-back AskUserQuestion tool_use + tool_result appear")
		}
	})

	t.Run("AskUserQuestion resolved via toolUseResult.answers even if assistant tool_use rolled off tail", func(t *testing.T) {
		tr := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme should the app use?","header":"Theme","options":[{"label":"Light"},{"label":"Dark"}]}]}`),
		}
		tr.Init([]byte(userAsk))
		if !tr.CheckResolved([]byte(userAsk + userAskResult)) {
			t.Fatal("should resolve from toolUseResult.answers when tool_use row is absent from tail")
		}
	})

	t.Run("Bash approved in terminal (normal tool_result) with extra hook fields", func(t *testing.T) {
		userBash := `{"type":"user","uuid":"u-bash-1","version":"2.1.334","message":{"role":"user","content":"check pwd"}}` + "\n"
		assistantBash := `{"type":"assistant","uuid":"a-bash-1","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01BashYes","name":"Bash","input":{"command":"pwd","description":"Print working directory"}}]}}` + "\n"
		bashYesResult := `{"type":"user","uuid":"u-bash-res-1","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01BashYes","content":"/tmp/demo","is_error":false}]},"toolUseResult":{"stdout":"/tmp/demo\n","stderr":"","interrupted":false,"isImage":false}}` + "\n"

		tr := ClaudePermissionTracker{
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"pwd","description":"Print working directory","timeout":120000}`),
		}
		tr.Init([]byte(userBash + assistantBash))
		if tr.MatchedID != "toolu_01BashYes" {
			t.Fatalf("MatchedID = %q, want toolu_01BashYes", tr.MatchedID)
		}
		if tr.CheckResolved([]byte(userBash + assistantBash)) {
			t.Fatal("should stay pending before Bash result")
		}
		if !tr.CheckResolved([]byte(userBash + assistantBash + bashYesResult)) {
			t.Fatal("should resolve after normal Bash tool_result")
		}
	})

	t.Run("Bash rejected in terminal (is_error tool_result and string toolUseResult)", func(t *testing.T) {
		userBash := `{"type":"user","uuid":"u-bash-2","version":"2.1.334","message":{"role":"user","content":"run rm"}}` + "\n"
		assistantBash := `{"type":"assistant","uuid":"a-bash-2","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01BashNo","name":"Bash","input":{"command":"rm -rf build"}}]}}` + "\n"
		bashNoResult := `{"type":"user","uuid":"u-bash-res-2","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01BashNo","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."}]},"toolUseResult":"User rejected tool use"}` + "\n"

		tr := ClaudePermissionTracker{
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"rm -rf build"}`),
		}
		tr.Init([]byte(userBash + assistantBash))
		if tr.MatchedID != "toolu_01BashNo" {
			t.Fatalf("MatchedID = %q, want toolu_01BashNo", tr.MatchedID)
		}
		if !tr.CheckResolved([]byte(userBash + assistantBash + bashNoResult)) {
			t.Fatal("should resolve after rejected Bash tool_result")
		}
	})

	t.Run("long turn without human message in tail still resolves on turn_duration", func(t *testing.T) {
		otherTool := `{"type":"assistant","uuid":"a-old","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_old","name":"Read","input":{"file_path":"a.go"}}]}}` + "\n"
		otherRes := `{"type":"user","uuid":"u-old","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_old","content":"package a"}]}}` + "\n"
		turnEnd := `{"type":"system","subtype":"turn_duration","durationMs":2500}` + "\n"
		tr := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme?"}]}`),
		}
		tr.Init([]byte(otherTool + otherRes))
		if tr.CheckResolved([]byte(otherTool + otherRes)) {
			t.Fatal("should remain pending before turn_duration")
		}
		if !tr.CheckResolved([]byte(otherTool + otherRes + turnEnd)) {
			t.Fatal("should resolve on turn_duration even when HumanCount is 0 in tail")
		}
	})

	t.Run("concurrent identical tool calls do not share a single tool_use_id", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-conc","message":{"role":"user","content":"run twice"}}` + "\n"
		a1 := `{"type":"assistant","uuid":"a-c1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_c1","name":"Bash","input":{"command":"ls"}},{"type":"tool_use","id":"toolu_c2","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
		r1 := `{"type":"user","uuid":"r-c1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_c1","content":"ok"}]}}` + "\n"
		r2 := `{"type":"user","uuid":"r-c2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_c2","content":"ok"}]}}` + "\n"

		tr1 := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}
		tr2 := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}
		tr1.InitExcluding([]byte(u+a1), nil)
		tr2.InitExcluding([]byte(u+a1), map[string]bool{tr1.MatchedID: true})
		if tr1.MatchedID == "" || tr2.MatchedID == "" || tr1.MatchedID == tr2.MatchedID {
			t.Fatalf("expected distinct MatchedIDs, got tr1=%q tr2=%q", tr1.MatchedID, tr2.MatchedID)
		}
		afterFirst := []byte(u + a1 + r1)
		res1 := tr1.CheckResolvedExcluding(afterFirst, map[string]bool{tr2.MatchedID: true})
		res2 := tr2.CheckResolvedExcluding(afterFirst, map[string]bool{tr1.MatchedID: true})
		if res1 == res2 {
			t.Fatalf("after only toolu_c1 resolved, expected exactly one tracker to resolve (tr1=%v, tr2=%v)", res1, res2)
		}
		afterBoth := []byte(u + a1 + r1 + r2)
		if !tr1.CheckResolvedExcluding(afterBoth, nil) || !tr2.CheckResolvedExcluding(afterBoth, nil) {
			t.Fatal("expected both trackers to resolve after both tool_results arrive")
		}
	})
}
