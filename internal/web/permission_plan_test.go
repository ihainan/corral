package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestFormatExitPlanDecisionChoices(t *testing.T) {
	req := proto.PermissionRequestInfo{
		ID:       "req-plan-1",
		ToolName: "ExitPlanMode",
		ToolInput: json.RawMessage(`{
			"plan": "# Plan\n1. Add endpoint\n2. Verify a < b && c > d\n",
			"planFilePath": "/home/u/.claude/plans/endpoint.md"
		}`),
	}

	for _, tc := range []struct {
		name       string
		behavior   string
		mode       string
		message    string
		wantChoice string
		wantMode   string
	}{
		{"acceptEdits", proto.PermissionBehaviorAllow, "acceptEdits", "", "acceptEdits", "acceptEdits"},
		{"default", proto.PermissionBehaviorAllow, "default", "", "default", "default"},
		{"manual_alias", proto.PermissionBehaviorAllow, "manual", "", "default", "default"},
		{"auto", proto.PermissionBehaviorAllow, "auto", "", "auto", "auto"},
		{"bypassPermissions", proto.PermissionBehaviorAllow, "bypassPermissions", "", "bypassPermissions", "bypassPermissions"},
		{"keep_planning_with_feedback", proto.PermissionBehaviorDeny, "", "  Please keep old flag  ", "keep_planning", ""},
		{"keep_planning_empty", proto.PermissionBehaviorDeny, "", "", "keep_planning", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params, choice, err := formatExitPlanDecision(req, tc.behavior, tc.message, tc.mode, []string{"auto", "bypassPermissions"})
			if err != nil {
				t.Fatalf("formatExitPlanDecision: %v", err)
			}
			if choice != tc.wantChoice {
				t.Fatalf("choice = %q, want %q", choice, tc.wantChoice)
			}
			out, err := proto.BuildPermissionHookOutputWithPermissions(req.ToolName, params.Behavior, params.Message, params.UpdatedInput, params.UpdatedPermissions)
			if err != nil {
				t.Fatalf("BuildPermissionHookOutputWithPermissions: %v", err)
			}
			var parsed struct {
				HookSpecificOutput struct {
					HookEventName string `json:"hookEventName"`
					Decision      struct {
						Behavior           string                          `json:"behavior"`
						Message            string                          `json:"message"`
						UpdatedInput       map[string]any                  `json:"updatedInput"`
						UpdatedPermissions []proto.PermissionUpdateSetMode `json:"updatedPermissions"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(out, &parsed); err != nil {
				t.Fatalf("unmarshal hook out: %v", err)
			}
			dec := parsed.HookSpecificOutput.Decision
			if dec.Behavior != tc.behavior {
				t.Fatalf("behavior = %q, want %q", dec.Behavior, tc.behavior)
			}
			if tc.behavior == proto.PermissionBehaviorAllow {
				if dec.UpdatedInput["planFilePath"] != "/home/u/.claude/plans/endpoint.md" {
					t.Fatalf("updatedInput.planFilePath = %#v", dec.UpdatedInput["planFilePath"])
				}
				if len(dec.UpdatedPermissions) != 1 || dec.UpdatedPermissions[0].Type != "setMode" || dec.UpdatedPermissions[0].Mode != tc.wantMode || dec.UpdatedPermissions[0].Destination != "session" {
					t.Fatalf("updatedPermissions = %+v, want setMode/%s/session", dec.UpdatedPermissions, tc.wantMode)
				}
			} else {
				if dec.Message != strings.TrimSpace(tc.message) {
					t.Fatalf("message = %q, want %q", dec.Message, strings.TrimSpace(tc.message))
				}
				if len(dec.UpdatedInput) != 0 || len(dec.UpdatedPermissions) != 0 {
					t.Fatalf("deny should not include updatedInput/updatedPermissions: %s", string(out))
				}
			}
		})
	}

	t.Run("errors", func(t *testing.T) {
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorAllow, "", "", nil); err == nil {
			t.Fatal("expected error when ExitPlanMode allow omits mode")
		}
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorAllow, "", "plan", nil); err == nil {
			t.Fatal("expected error for unsupported mode=plan")
		}
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorDeny, "feedback", "acceptEdits", nil); err == nil {
			t.Fatal("expected error when mode is provided on deny")
		}
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorDeny, strings.Repeat("a", maxPermDenyMessage+1), "", nil); err == nil {
			t.Fatal("expected error when feedback exceeds maxPermDenyMessage")
		}
	})
}

func TestEnrichPlanPermissionRequestsFromClaudeTranscriptModes(t *testing.T) {
	cl := convo.NewClaude()
	// Session started in auto mode, then switched into plan mode.
	logData := strings.Join([]string{
		`{"type":"user","uuid":"u1","permissionMode":"auto","message":{"role":"user","content":"Plan a refactor"}}`,
		`{"type":"user","uuid":"u2","permissionMode":"plan","message":{"role":"user","content":"Now write the plan"}}`,
	}, "\n") + "\n"
	cl.Feed([]byte(logData))

	st := &convoState{agent: "claude", parser: cl}
	reqs := []convoPermissionRequest{
		{ID: "p1", ToolName: "ExitPlanMode"},
		{ID: "p2", ToolName: "Bash"},
	}
	enrichPlanPermissionRequests(st, reqs)

	if len(reqs[0].AvailableModes) != 1 || reqs[0].AvailableModes[0] != "auto" {
		t.Fatalf("ExitPlanMode AvailableModes = %v, want [auto]", reqs[0].AvailableModes)
	}
	if len(reqs[1].AvailableModes) != 0 {
		t.Fatalf("Bash should not receive AvailableModes, got %v", reqs[1].AvailableModes)
	}
}

// auto and bypassPermissions only when the terminal would offer them: suggested for this request or used by the session.
func TestFormatExitPlanDecisionOptionalModesOnlyWhenOffered(t *testing.T) {
	req := proto.PermissionRequestInfo{ID: "p1", ToolName: "ExitPlanMode", ToolInput: json.RawMessage(`{}`)}
	for _, m := range []string{"auto", "bypassPermissions"} {
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorAllow, "", m, nil); err == nil {
			t.Fatalf("%s granted though neither suggested nor used by the session", m)
		}
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorAllow, "", m, []string{m}); err != nil {
			t.Fatalf("%s refused though the session uses it: %v", m, err)
		}
		withSug := req
		withSug.PermissionSuggestions = json.RawMessage(`[{"type":"setMode","mode":"` + m + `","destination":"session"}]`)
		if _, _, err := formatExitPlanDecision(withSug, proto.PermissionBehaviorAllow, "", m, nil); err != nil {
			t.Fatalf("%s refused though Claude Code suggested it: %v", m, err)
		}
	}
	for _, m := range []string{"acceptEdits", "default"} {
		if _, _, err := formatExitPlanDecision(req, proto.PermissionBehaviorAllow, "", m, nil); err != nil {
			t.Fatalf("%s refused: %v", m, err)
		}
	}
}
