//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestPermissionRegistryExitPlanModeLifecycle(t *testing.T) {
	var mu sync.Mutex
	var events []proto.Event
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(name string, data any) (proto.Event, error) {
			b, _ := json.Marshal(data)
			ev := proto.Event{Event: name, Data: b}
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			return ev, nil
		},
		HoldTimeout:  5 * time.Second,
		PollInterval: 20 * time.Millisecond,
	})
	defer reg.Close()

	// 1. Subagent ExitPlanMode is rejected immediately (main agent only).
	subRes, rpcErr := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
		SessionID: "sess-1",
		ToolName:  "ExitPlanMode",
		ToolInput: json.RawMessage(`{"plan":"# Subagent plan"}`),
		AgentID:   "sub-123",
		AgentType: "Plan",
	})
	if rpcErr != nil {
		t.Fatalf("unexpected rpcErr: %v", rpcErr)
	}
	if subRes.Action != proto.PermissionActionRelease || subRes.Reason != "unsupported_tool" {
		t.Fatalf("subagent ExitPlanMode result = %+v, want release/unsupported_tool", subRes)
	}

	// 2. Main-agent ExitPlanMode registers with suggestions and plan_truncated, and decides with updatedInput + updatedPermissions.
	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		r, err := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			SessionID:             "sess-main",
			PermissionMode:        "plan",
			ToolName:              "ExitPlanMode",
			ToolInput:             json.RawMessage(`{"plan":"# Main Plan\n1. Ship it","planFilePath":"/tmp/plan.md"}`),
			PermissionSuggestions: json.RawMessage(`[{"type":"setMode","mode":"auto","destination":"session"}]`),
			PlanTruncated:         true,
		})
		if err != nil {
			t.Errorf("Register error: %v", err)
		}
		resCh <- r
	}()

	var pending proto.PermissionRequestInfo
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list := reg.List()
		if len(list) == 1 {
			pending = list[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending.ID == "" {
		t.Fatal("ExitPlanMode request did not appear in registry")
	}
	if pending.ToolName != "ExitPlanMode" || !pending.PlanTruncated {
		t.Fatalf("pending = %+v, want ExitPlanMode with PlanTruncated=true", pending)
	}
	if modes := proto.ExtractSuggestedPlanModes(pending.PermissionSuggestions); len(modes) != 1 || modes[0] != proto.PermissionModeAuto {
		t.Fatalf("pending permission_suggestions modes = %v, want [auto]", modes)
	}

	perms, err := proto.BuildExitPlanSetModePermissions(proto.PermissionModeAuto)
	if err != nil {
		t.Fatal(err)
	}
	decRes, decErr := reg.Decide(proto.PermissionDecideParams{
		ID:                 pending.ID,
		Behavior:           proto.PermissionBehaviorAllow,
		UpdatedInput:       pending.ToolInput,
		UpdatedPermissions: perms,
	})
	if decErr != nil || !decRes.OK {
		t.Fatalf("Decide = %+v, err = %v", decRes, decErr)
	}

	regRes := <-resCh
	if regRes.Action != proto.PermissionActionDecision {
		t.Fatalf("register result = %+v, want decision", regRes)
	}
	outStr := string(regRes.Output)
	if !strings.Contains(outStr, `"mode":"auto"`) || !strings.Contains(outStr, `"destination":"session"`) || !strings.Contains(outStr, `"plan":"# Main Plan\n1. Ship it"`) {
		t.Fatalf("unexpected hook output: %s", outStr)
	}
}

func TestPermissionRegistryExitPlanModeResolvedInTerminalWithEmptyTranscriptInput(t *testing.T) {
	// Claude Code logs the model's literal ExitPlanMode tool_use with empty {}
	// input while injecting plan + planFilePath into the hook. Verify that
	// ClaudePermissionTracker binds to that ExitPlanMode call and releases the
	// hook as reason=terminal once tool_result appears.
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "sess-plan.jsonl")
	initial := `{"type":"user","uuid":"u1","message":{"role":"user","content":"Make a plan"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_plan_1","name":"ExitPlanMode","input":{}}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	reg := NewPermissionRegistry(PermissionRegistryOptions{
		Reader:       newCapReader(tmp),
		HoldTimeout:  5 * time.Second,
		PollInterval: 15 * time.Millisecond,
	})
	defer reg.Close()

	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		r, _ := reg.Register(context.Background(), nil, proto.PermissionRegisterParams{
			SessionID:      "sess-plan",
			TranscriptPath: logPath,
			PermissionMode: "plan",
			ToolName:       "ExitPlanMode",
			ToolInput:      json.RawMessage(`{"plan":"# Plan\n1. Do work","planFilePath":"/home/u/.claude/plans/p.md"}`),
		})
		resCh <- r
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(reg.List()) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(reg.List()) != 1 {
		t.Fatal("ExitPlanMode request did not register")
	}

	// Simulate answering the ExitPlanMode prompt in the terminal.
	resultRow := `{"type":"user","uuid":"u2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_plan_1","content":"User approved the plan."}]}}` + "\n"
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(resultRow)
	_ = f.Close()

	select {
	case res := <-resCh:
		if res.Action != proto.PermissionActionRelease || res.Reason != proto.PermissionReasonTerminal {
			t.Fatalf("got %+v, want release/terminal", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for terminal resolution of ExitPlanMode")
	}
}
