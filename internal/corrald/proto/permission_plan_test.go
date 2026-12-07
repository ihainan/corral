package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExitPlanModeHookOutputChoices(t *testing.T) {
	planInput := json.RawMessage(`{"plan":"# Plan\n1. Check a < b && c > d\n","planFilePath":"/home/u/.claude/plans/p.md"}`)

	modes := []struct {
		inMode   string
		wantMode string
	}{
		{"acceptEdits", PermissionModeAcceptEdits},
		{"default", PermissionModeDefault},
		{"manual", PermissionModeDefault},
		{"auto", PermissionModeAuto},
		{"bypassPermissions", PermissionModeBypassPermissions},
	}

	for _, tc := range modes {
		t.Run("allow_"+tc.inMode, func(t *testing.T) {
			perms, err := BuildExitPlanSetModePermissions(tc.inMode)
			if err != nil {
				t.Fatalf("BuildExitPlanSetModePermissions(%q): %v", tc.inMode, err)
			}
			out, err := BuildPermissionHookOutputWithPermissions("ExitPlanMode", PermissionBehaviorAllow, "", planInput, perms)
			if err != nil {
				t.Fatalf("BuildPermissionHookOutputWithPermissions: %v", err)
			}
			// Must not HTML-escape Markdown characters in updatedInput.
			if strings.Contains(string(out), `\u003c`) || strings.Contains(string(out), `\u0026`) {
				t.Fatalf("output unexpectedly HTML-escaped Markdown: %s", string(out))
			}

			var parsed struct {
				HookSpecificOutput struct {
					HookEventName string `json:"hookEventName"`
					Decision      struct {
						Behavior           string                    `json:"behavior"`
						Message            string                    `json:"message"`
						UpdatedInput       map[string]any            `json:"updatedInput"`
						UpdatedPermissions []PermissionUpdateSetMode `json:"updatedPermissions"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(out, &parsed); err != nil {
				t.Fatalf("unmarshal output: %v (%s)", err, string(out))
			}
			if parsed.HookSpecificOutput.HookEventName != "PermissionRequest" {
				t.Fatalf("hookEventName = %q, want PermissionRequest", parsed.HookSpecificOutput.HookEventName)
			}
			dec := parsed.HookSpecificOutput.Decision
			if dec.Behavior != PermissionBehaviorAllow {
				t.Fatalf("behavior = %q, want allow", dec.Behavior)
			}
			if dec.UpdatedInput["plan"] != "# Plan\n1. Check a < b && c > d\n" {
				t.Fatalf("updatedInput.plan = %#v", dec.UpdatedInput["plan"])
			}
			if dec.UpdatedInput["planFilePath"] != "/home/u/.claude/plans/p.md" {
				t.Fatalf("updatedInput.planFilePath = %#v", dec.UpdatedInput["planFilePath"])
			}
			if len(dec.UpdatedPermissions) != 1 {
				t.Fatalf("updatedPermissions len = %d, want 1", len(dec.UpdatedPermissions))
			}
			gotPerm := dec.UpdatedPermissions[0]
			if gotPerm.Type != "setMode" || gotPerm.Mode != tc.wantMode || gotPerm.Destination != PermissionDestinationSession {
				t.Fatalf("updatedPermissions[0] = %+v, want setMode/%s/session", gotPerm, tc.wantMode)
			}
		})
	}

	t.Run("deny_with_feedback", func(t *testing.T) {
		out, err := BuildPermissionHookOutputWithPermissions("ExitPlanMode", PermissionBehaviorDeny, "  Keep existing API  ", nil, nil)
		if err != nil {
			t.Fatalf("deny output: %v", err)
		}
		want := `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Keep existing API"}}}`
		if string(out) != want {
			t.Fatalf("got  %s\nwant %s", string(out), want)
		}
	})

	t.Run("deny_without_feedback", func(t *testing.T) {
		out, err := BuildPermissionHookOutputWithPermissions("ExitPlanMode", PermissionBehaviorDeny, "", nil, nil)
		if err != nil {
			t.Fatalf("deny output: %v", err)
		}
		want := `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny"}}}`
		if string(out) != want {
			t.Fatalf("got  %s\nwant %s", string(out), want)
		}
	})
}

func TestExitPlanModeHookOutputValidationRejectsUnsafePayloads(t *testing.T) {
	validInput := json.RawMessage(`{"plan":"# Plan"}`)
	validPerms, err := BuildExitPlanSetModePermissions(PermissionModeAcceptEdits)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		tool     string
		behavior string
		input    json.RawMessage
		perms    json.RawMessage
	}{
		{"ExitPlanMode allow missing updatedInput", "ExitPlanMode", PermissionBehaviorAllow, nil, validPerms},
		{"ExitPlanMode allow non-object updatedInput", "ExitPlanMode", PermissionBehaviorAllow, json.RawMessage(`["bad"]`), validPerms},
		{"ExitPlanMode allow userSettings destination", "ExitPlanMode", PermissionBehaviorAllow, validInput, json.RawMessage(`[{"type":"setMode","mode":"acceptEdits","destination":"userSettings"}]`)},
		{"ExitPlanMode allow localSettings destination", "ExitPlanMode", PermissionBehaviorAllow, validInput, json.RawMessage(`[{"type":"setMode","mode":"acceptEdits","destination":"localSettings"}]`)},
		{"ExitPlanMode allow addRules type", "ExitPlanMode", PermissionBehaviorAllow, validInput, json.RawMessage(`[{"type":"addRules","mode":"acceptEdits","destination":"session"}]`)},
		{"ExitPlanMode allow invalid mode", "ExitPlanMode", PermissionBehaviorAllow, validInput, json.RawMessage(`[{"type":"setMode","mode":"dontAsk","destination":"session"}]`)},
		{"ExitPlanMode allow unknown field", "ExitPlanMode", PermissionBehaviorAllow, validInput, json.RawMessage(`[{"type":"setMode","mode":"default","destination":"session","extra":1}]`)},
		{"ExitPlanMode deny with updatedInput", "ExitPlanMode", PermissionBehaviorDeny, validInput, nil},
		{"ExitPlanMode deny with updatedPermissions", "ExitPlanMode", PermissionBehaviorDeny, nil, validPerms},
		{"Bash allow with updatedPermissions", "Bash", PermissionBehaviorAllow, nil, validPerms},
		{"AskUserQuestion allow with updatedPermissions", "AskUserQuestion", PermissionBehaviorAllow, json.RawMessage(`{"questions":[],"answers":{}}`), validPerms},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := BuildPermissionHookOutputWithPermissions(tc.tool, tc.behavior, "", tc.input, tc.perms); err == nil {
				t.Fatalf("expected error, got output %s", string(out))
			}
		})
	}
}

func TestExtractSuggestedPlanModes(t *testing.T) {
	raw := json.RawMessage(`[
		{"type":"addRules","rules":[{"toolName":"Bash"}],"behavior":"allow","destination":"localSettings"},
		{"type":"setMode","mode":"auto","destination":"session"},
		{"type":"setMode","mode":"manual","destination":"session"},
		{"type":"setMode","mode":"auto","destination":"session"},
		{"type":"setMode","mode":"plan","destination":"session"}
	]`)
	got := ExtractSuggestedPlanModes(raw)
	if len(got) != 2 || got[0] != PermissionModeAuto || got[1] != PermissionModeDefault {
		t.Fatalf("ExtractSuggestedPlanModes = %v, want [auto default]", got)
	}
}
