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

	t.Run("no tier-3 false release: A answered or denied in terminal while B (same tool, different input) stays pending", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-diff","message":{"role":"user","content":"run two commands"}}` + "\n"
		aBash := `{"type":"assistant","uuid":"a-diff-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_bash_A","name":"Bash","input":{"command":"echo A"}}]}}` + "\n"
		resAAllow := `{"type":"user","uuid":"r-diff-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash_A","content":"A"}]}}` + "\n"
		resADeny := `{"type":"user","uuid":"r-diff-2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash_A","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]},"toolUseResult":"User rejected tool use"}` + "\n"
		bBash := `{"type":"assistant","uuid":"a-diff-2","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_bash_B","name":"Bash","input":{"command":"echo B"}}]}}` + "\n"
		resB := `{"type":"user","uuid":"r-diff-3","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_bash_B","content":"B"}]}}` + "\n"

		// Request B registers before B's tool_use is flushed (only A is in the turn).
		// Must NOT bind to A (no tier 3!).
		trB := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo B"}`)}
		trB.Init([]byte(u + aBash))
		if trB.MatchedID != "" {
			t.Fatalf("B falsely bound to unrelated Bash call A: MatchedID=%q", trB.MatchedID)
		}
		if trB.CheckResolved([]byte(u + aBash + resAAllow)) {
			t.Fatal("B falsely resolved when unrelated Bash A was allowed in terminal")
		}
		if trB.CheckResolved([]byte(u + aBash + resADeny)) {
			t.Fatal("B falsely resolved when unrelated Bash A was denied in terminal")
		}
		// Once B's own tool_use appears (unanswered), B binds to B and still stays pending.
		if trB.CheckResolved([]byte(u + aBash + resADeny + bBash)) {
			t.Fatal("B falsely resolved before B's own tool_result arrived")
		}
		if trB.MatchedID != "toolu_bash_B" {
			t.Fatalf("expected B to bind to toolu_bash_B, got %q", trB.MatchedID)
		}
		if !trB.CheckResolved([]byte(u + aBash + resADeny + bBash + resB)) {
			t.Fatal("expected B to resolve once B's own tool_result arrived")
		}
	})

	t.Run("tier-2 semantic match requires unique unclaimed call in turn", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-ed","message":{"role":"user","content":"edit file twice"}}` + "\n"
		// Two Edit calls to the same file_path with different edits; hook adds an optional field so Pass 1 does not match.
		aEdits := `{"type":"assistant","uuid":"a-ed","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_ed1","name":"Edit","input":{"file_path":"main.go","old_string":"a","new_string":"b"}},{"type":"tool_use","id":"toolu_ed2","name":"Edit","input":{"file_path":"main.go","old_string":"c","new_string":"d"}}]}}` + "\n"
		resEd1 := `{"type":"user","uuid":"r-ed1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ed1","content":"ok"}]}}` + "\n"

		tr := ClaudePermissionTracker{
			ToolName:  "Edit",
			ToolInput: json.RawMessage(`{"file_path":"main.go","old_string":"c","new_string":"d","replace_all":false}`),
		}
		tr.Init([]byte(u + aEdits))
		if tr.MatchedID != "" {
			t.Fatalf("ambiguous tier-2 match should not bind, got MatchedID=%q", tr.MatchedID)
		}
		// Answering ed1 while ed2 is still pending must not resolve tr.
		if tr.CheckResolved([]byte(u + aEdits + resEd1)) {
			t.Fatal("ambiguous tier-2 match falsely resolved when only one of two matching Edit calls was answered")
		}
		// Once ed1 is claimed by another tracker/resolved record, ed2 is uniquely unclaimed so tr binds to ed2 and stays pending.
		if tr.CheckResolvedExcluding([]byte(u+aEdits+resEd1), map[string]bool{"toolu_ed1": true}) {
			t.Fatal("expected tr to bind to unanswered ed2 and stay pending")
		}
		if tr.MatchedID != "toolu_ed2" {
			t.Fatalf("expected MatchedID=toolu_ed2, got %q", tr.MatchedID)
		}
	})

	t.Run("AskUserQuestion requires exact question set and order; single overlapping question does not bind or resolve", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-ask-ov","message":{"role":"user","content":"ask"}}` + "\n"
		askCallA := `{"type":"assistant","uuid":"a-ask-ov","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_ask_A","name":"AskUserQuestion","input":{"questions":[{"question":"Which theme?","options":[{"label":"Light"},{"label":"Dark"}]},{"question":"Which font?","options":[{"label":"Mono"},{"label":"Sans"}]}]}}]}}` + "\n"
		askAnsA := `{"type":"user","uuid":"r-ask-ov","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ask_A","content":"answered"}]},"toolUseResult":{"answers":{"Which theme?":"Dark","Which font?":"Mono"}}}` + "\n"
		askAnsSubset := `{"type":"user","uuid":"r-ask-sub","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ask_sub","content":"answered"}]},"toolUseResult":{"answers":{"Which theme?":"Dark"}}}` + "\n"

		// Request B shares "Which theme?" but has a different second question.
		trOverlap := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which theme?","options":[{"label":"Light"}]},{"question":"Which layout?","options":[{"label":"Compact"}]}]}`),
		}
		trOverlap.Init([]byte(u + askCallA))
		if trOverlap.MatchedID != "" {
			t.Fatalf("AskUserQuestion with only one overlapping question bound to %q", trOverlap.MatchedID)
		}
		if trOverlap.CheckResolved([]byte(u + askCallA + askAnsA)) {
			t.Fatal("AskUserQuestion with one overlapping question falsely resolved on A's answer")
		}
		// Even when assistant tool_use rolled off tail, toolUseResult.answers with only one overlapping question must NOT resolve.
		if trOverlap.CheckResolved([]byte(u + askAnsA)) {
			t.Fatal("AskUserQuestion falsely resolved on toolUseResult.answers with mismatched question set")
		}
		if trOverlap.CheckResolved([]byte(u + askAnsSubset)) {
			t.Fatal("AskUserQuestion falsely resolved on subset toolUseResult.answers")
		}

		// Same set in DIFFERENT order must not bind via tier-2.
		trReordered := ClaudePermissionTracker{
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":[{"question":"Which font?","options":[{"label":"Mono"}]},{"question":"Which theme?","options":[{"label":"Dark"}]}]}`),
		}
		trReordered.Init([]byte(u + askCallA))
		if trReordered.MatchedID != "" {
			t.Fatalf("AskUserQuestion with reordered questions bound to %q", trReordered.MatchedID)
		}
		if trReordered.CheckResolved([]byte(u + askCallA + askAnsA)) {
			t.Fatal("AskUserQuestion with reordered questions falsely resolved when tool_use A is present in turn")
		}
	})

	t.Run("bound tool_use_id scrolled out of tail window is unknown, not answered", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-scroll","message":{"role":"user","content":"long turn"}}` + "\n"
		aTarget := `{"type":"assistant","uuid":"a-scroll-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_scrolled","name":"Bash","input":{"command":"sleep 1"}}]}}` + "\n"
		otherTool := `{"type":"assistant","uuid":"a-scroll-2","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_other","name":"Read","input":{"file_path":"big.txt"}}]}}` + "\n"
		otherRes := `{"type":"user","uuid":"r-scroll-2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_other","content":"lots of output"}]}}` + "\n"
		targetRes := `{"type":"user","uuid":"r-scroll-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_scrolled","content":"done"}]}}` + "\n"

		tr := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"sleep 1"}`)}
		tr.Init([]byte(u + aTarget))
		if tr.MatchedID != "toolu_scrolled" {
			t.Fatalf("MatchedID = %q, want toolu_scrolled", tr.MatchedID)
		}
		// Simulate tail window rolling past both u and aTarget (only otherTool + otherRes remain in tail).
		if tr.CheckResolved([]byte(otherTool + otherRes)) {
			t.Fatal("bound tool_use_id scrolled out of tail window must be unknown (false), not answered")
		}
		// Once its actual tool_result arrives in the tail, it resolves.
		if !tr.CheckResolved([]byte(otherTool + otherRes + targetRes)) {
			t.Fatal("bound tool_use_id should resolve once its tool_result appears in tail")
		}
	})

	t.Run("explicit ToolUseID binds directly and skips matching", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-direct","message":{"role":"user","content":"direct"}}` + "\n"
		aOther := `{"type":"assistant","uuid":"a-direct-1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_other_same","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
		resOther := `{"type":"user","uuid":"r-direct-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_other_same","content":"ok"}]}}` + "\n"
		resDirect := `{"type":"user","uuid":"r-direct-2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_exact_99","content":"ok"}]}}` + "\n"

		tr := ClaudePermissionTracker{
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"ls"}`),
			ToolUseID: "toolu_exact_99",
		}
		// Even before toolu_exact_99 is flushed to the transcript, it binds directly and does NOT resolve on toolu_other_same.
		tr.Init([]byte(u + aOther))
		if tr.MatchedID != "toolu_exact_99" {
			t.Fatalf("MatchedID = %q, want toolu_exact_99", tr.MatchedID)
		}
		if tr.CheckResolved([]byte(u + aOther + resOther)) {
			t.Fatal("direct ToolUseID falsely resolved on another identical call's result or missing row")
		}
		if !tr.CheckResolved([]byte(u + aOther + resOther + resDirect)) {
			t.Fatal("direct ToolUseID did not resolve when its own tool_result arrived")
		}
	})

	t.Run("unpinned identical concurrent inputs never both release on one result", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-unp","message":{"role":"user","content":"twice"}}` + "\n"
		a := `{"type":"assistant","uuid":"a-unp","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_u1","name":"Bash","input":{"command":"ls"}},{"type":"tool_use","id":"toolu_u2","name":"Bash","input":{"command":"ls"}}]}}` + "\n"
		r1 := `{"type":"user","uuid":"r-unp1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_u2","content":"ok"}]}}` + "\n"
		r2 := `{"type":"user","uuid":"r-unp2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_u1","content":"ok"}]}}` + "\n"

		// Neither tracker saw the tool_use rows at Init.
		tr1 := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}
		tr2 := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}
		tr1.InitExcluding([]byte(u), nil)
		tr2.InitExcluding([]byte(u), nil)

		afterOne := []byte(u + a + r1)
		res1 := tr1.CheckResolvedExcluding(afterOne, nil)
		claimed := map[string]bool{}
		if tr1.MatchedID != "" {
			claimed[tr1.MatchedID] = true
		}
		res2 := tr2.CheckResolvedExcluding(afterOne, claimed)
		if res1 == res2 {
			t.Fatalf("expected exactly one tracker to resolve on single result, got res1=%v (id=%q) res2=%v (id=%q)", res1, tr1.MatchedID, res2, tr2.MatchedID)
		}
		if tr1.MatchedID == "" || tr2.MatchedID == "" || tr1.MatchedID == tr2.MatchedID {
			t.Fatalf("expected distinct claimed IDs, got tr1=%q tr2=%q", tr1.MatchedID, tr2.MatchedID)
		}
		afterBoth := []byte(u + a + r1 + r2)
		if !res1 && !tr1.CheckResolvedExcluding(afterBoth, map[string]bool{tr2.MatchedID: true}) {
			t.Fatal("tr1 should resolve after second result arrives")
		}
		if !res2 && !tr2.CheckResolvedExcluding(afterBoth, map[string]bool{tr1.MatchedID: true}) {
			t.Fatal("tr2 should resolve after second result arrives")
		}
	})

	t.Run("real 2.1.334 sequence: A approved, A result written, B tool_use written, B registers and binds to B", func(t *testing.T) {
		u := `{"type":"user","uuid":"u-seq","version":"2.1.334","message":{"role":"user","content":"run A then B"}}` + "\n"
		toolA := `{"type":"assistant","uuid":"a-seq-1","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01SeqA","name":"Bash","input":{"command":"echo A","description":"first"}}]}}` + "\n"
		resA := `{"type":"user","uuid":"r-seq-1","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01SeqA","content":"A","is_error":false}]},"toolUseResult":{"stdout":"A\n","stderr":"","interrupted":false,"isImage":false}}` + "\n"
		toolB := `{"type":"assistant","uuid":"a-seq-2","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01SeqB","name":"Bash","input":{"command":"echo B","description":"second"}}]}}` + "\n"
		resBReject := `{"type":"user","uuid":"r-seq-2","version":"2.1.334","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01SeqB","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]},"toolUseResult":"User rejected tool use"}` + "\n"

		// A registers when tool_use A is already in transcript.
		trA := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo A","description":"first"}`)}
		trA.Init([]byte(u + toolA))
		if trA.MatchedID != "toolu_01SeqA" {
			t.Fatalf("trA.MatchedID = %q, want toolu_01SeqA", trA.MatchedID)
		}

		// After A is decided and resA + toolB are written, B registers (including with an extra normalized hook field
		// so Pass 2 identifying field binds uniquely among calls without a result).
		trB := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo B","description":"second","timeout":120000}`)}
		trB.Init([]byte(u + toolA + resA + toolB))
		if trB.MatchedID != "toolu_01SeqB" {
			t.Fatalf("trB.MatchedID = %q, want toolu_01SeqB", trB.MatchedID)
		}
		if trB.CheckResolved([]byte(u + toolA + resA + toolB)) {
			t.Fatal("B must stay pending before its own result")
		}
		if !trB.CheckResolved([]byte(u + toolA + resA + toolB + resBReject)) {
			t.Fatal("B must resolve when its rejection tool_result arrives")
		}

		// Also verify repeated identical command: A already has a result, so B binds only to unanswered tool_use B.
		toolBSame := `{"type":"assistant","uuid":"a-seq-3","version":"2.1.334","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_01SeqBSame","name":"Bash","input":{"command":"echo A","description":"first"}}]}}` + "\n"
		trBSame := ClaudePermissionTracker{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"echo A","description":"first","timeout":120000}`)}
		trBSame.Init([]byte(u + toolA + resA + toolBSame))
		if trBSame.MatchedID != "toolu_01SeqBSame" {
			t.Fatalf("trBSame.MatchedID = %q, want toolu_01SeqBSame (answered A must never be a candidate)", trBSame.MatchedID)
		}
		if trBSame.CheckResolved([]byte(u + toolA + resA + toolBSame)) {
			t.Fatal("trBSame must stay pending while only A has a result")
		}
	})
}
