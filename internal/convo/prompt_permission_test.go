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
