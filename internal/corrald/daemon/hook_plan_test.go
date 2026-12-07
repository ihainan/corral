//go:build linux

package daemon

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestHookExitPlanModeChoicesAndOversizedTruncation(t *testing.T) {
	dir, err := os.MkdirTemp("", "hp-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "c.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	defer os.Remove(sock)

	serveOne := func(t *testing.T, handler func(req proto.Request) (any, *proto.RPCError)) <-chan struct{} {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
			c, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
			var req proto.Request
			if err := proto.ReadJSON(c, &req); err != nil {
				return
			}
			res, rpcErr := handler(req)
			var raw json.RawMessage
			if rpcErr == nil {
				b, _ := json.Marshal(res)
				raw = b
			}
			_ = proto.WriteJSON(c, proto.Response{ID: req.ID, Result: raw, Error: rpcErr})
		}()
		return done
	}

	planInJSON := `{"session_id":"s-plan","permission_mode":"plan","hook_event_name":"PermissionRequest","tool_name":"ExitPlanMode","tool_input":{"plan":"# Refactor\n1. Add handler\n2. Add tests","planFilePath":"/home/u/.claude/plans/refactor.md"},"permission_suggestions":[{"type":"setMode","mode":"auto","destination":"session"}]}`

	choices := []struct {
		name     string
		behavior string
		mode     string
		message  string
	}{
		{"allow_acceptEdits", proto.PermissionBehaviorAllow, proto.PermissionModeAcceptEdits, ""},
		{"allow_default", proto.PermissionBehaviorAllow, proto.PermissionModeDefault, ""},
		{"allow_auto", proto.PermissionBehaviorAllow, proto.PermissionModeAuto, ""},
		{"deny_keep_planning", proto.PermissionBehaviorDeny, "", "Please split step 2"},
	}

	for _, tc := range choices {
		t.Run(tc.name, func(t *testing.T) {
			var gotParams proto.PermissionRegisterParams
			done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
				_ = json.Unmarshal(req.Params, &gotParams)
				var perms json.RawMessage
				var updatedIn json.RawMessage
				if tc.behavior == proto.PermissionBehaviorAllow {
					var err error
					perms, err = proto.BuildExitPlanSetModePermissions(tc.mode)
					if err != nil {
						t.Errorf("BuildExitPlanSetModePermissions: %v", err)
					}
					updatedIn = gotParams.ToolInput
				}
				out, err := proto.BuildPermissionHookOutputWithPermissions(gotParams.ToolName, tc.behavior, tc.message, updatedIn, perms)
				if err != nil {
					t.Errorf("BuildPermissionHookOutputWithPermissions: %v", err)
				}
				return proto.PermissionRegisterResult{
					Action: proto.PermissionActionDecision,
					Output: out,
					Reason: proto.PermissionReasonCorral,
				}, nil
			})

			var stdout bytes.Buffer
			rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, strings.NewReader(planInJSON), &stdout)
			<-done
			if rc != 0 {
				t.Fatalf("rc = %d, want 0", rc)
			}
			if gotParams.ToolName != "ExitPlanMode" || gotParams.PlanTruncated {
				t.Fatalf("gotParams = %+v, want ExitPlanMode non-truncated", gotParams)
			}
			if modes := proto.ExtractSuggestedPlanModes(gotParams.PermissionSuggestions); len(modes) != 1 || modes[0] != "auto" {
				t.Fatalf("forwarded permission_suggestions modes = %v, want [auto]", modes)
			}

			var resp struct {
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
			if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil {
				t.Fatalf("unmarshal stdout: %v (%s)", err, stdout.String())
			}
			dec := resp.HookSpecificOutput.Decision
			if dec.Behavior != tc.behavior {
				t.Fatalf("behavior = %q, want %q", dec.Behavior, tc.behavior)
			}
			if tc.behavior == proto.PermissionBehaviorAllow {
				if dec.UpdatedInput["plan"] != "# Refactor\n1. Add handler\n2. Add tests" {
					t.Fatalf("updatedInput.plan = %#v", dec.UpdatedInput["plan"])
				}
				if dec.UpdatedInput["planFilePath"] != "/home/u/.claude/plans/refactor.md" {
					t.Fatalf("updatedInput.planFilePath = %#v", dec.UpdatedInput["planFilePath"])
				}
				if len(dec.UpdatedPermissions) != 1 || dec.UpdatedPermissions[0].Type != "setMode" || dec.UpdatedPermissions[0].Mode != tc.mode || dec.UpdatedPermissions[0].Destination != "session" {
					t.Fatalf("updatedPermissions = %+v, want setMode/%s/session", dec.UpdatedPermissions, tc.mode)
				}
			} else {
				if dec.Message != tc.message {
					t.Fatalf("deny message = %q, want %q", dec.Message, tc.message)
				}
				if len(dec.UpdatedInput) != 0 || len(dec.UpdatedPermissions) != 0 {
					t.Fatalf("deny unexpectedly carried updatedInput/updatedPermissions: %s", stdout.String())
				}
			}
		})
	}

	t.Run("oversized plan registers truncated head and restores full updatedInput on allow", func(t *testing.T) {
		headMarker := "# Oversized Plan\n"
		tailMarker := "\n## FINAL_TAIL_MARKER_PRESERVED"
		// Exceed 256 KiB tool_input with multi-byte UTF-8 lines.
		bigPlan := headMarker + strings.Repeat("步骤说明：保持兼容性并补充测试。\n", 9000) + tailMarker
		if len(bigPlan) <= proto.MaxPermissionToolInputBytes {
			t.Fatalf("test plan too small: %d bytes", len(bigPlan))
		}
		fullInput, _ := json.Marshal(map[string]any{
			"plan":         bigPlan,
			"planFilePath": "/home/u/.claude/plans/huge.md",
		})
		hookIn, _ := json.Marshal(map[string]any{
			"session_id":      "s-big-plan",
			"permission_mode": "plan",
			"hook_event_name": "PermissionRequest",
			"tool_name":       "ExitPlanMode",
			"tool_input":      json.RawMessage(fullInput),
		})

		var gotParams proto.PermissionRegisterParams
		done := serveOne(t, func(req proto.Request) (any, *proto.RPCError) {
			_ = json.Unmarshal(req.Params, &gotParams)
			perms, _ := proto.BuildExitPlanSetModePermissions(proto.PermissionModeAcceptEdits)
			out, err := proto.BuildPermissionHookOutputWithPermissions(gotParams.ToolName, proto.PermissionBehaviorAllow, "", gotParams.ToolInput, perms)
			if err != nil {
				t.Errorf("BuildPermissionHookOutputWithPermissions: %v", err)
			}
			return proto.PermissionRegisterResult{
				Action: proto.PermissionActionDecision,
				Output: out,
				Reason: proto.PermissionReasonCorral,
			}, nil
		})

		var stdout bytes.Buffer
		rc := runPermissionRequestHook([]string{"--socket", sock, "--timeout", "5"}, bytes.NewReader(hookIn), &stdout)
		<-done
		if rc != 0 {
			t.Fatalf("rc = %d, want 0", rc)
		}
		if !gotParams.PlanTruncated {
			t.Fatal("expected PlanTruncated=true for >256 KiB plan")
		}
		if len(gotParams.ToolInput) > proto.MaxPermissionToolInputBytes {
			t.Fatalf("wire tool_input len = %d, exceeds limit %d", len(gotParams.ToolInput), proto.MaxPermissionToolInputBytes)
		}
		var wireIn struct {
			Plan         string `json:"plan"`
			PlanFilePath string `json:"planFilePath"`
		}
		if err := json.Unmarshal(gotParams.ToolInput, &wireIn); err != nil {
			t.Fatalf("unmarshal wire tool_input: %v", err)
		}
		if !strings.HasPrefix(wireIn.Plan, headMarker) || !utf8.ValidString(wireIn.Plan) {
			t.Fatalf("wire plan head invalid or corrupted UTF-8")
		}
		if strings.Contains(wireIn.Plan, tailMarker) {
			t.Fatalf("wire plan should have been truncated before tail")
		}
		if wireIn.PlanFilePath != "/home/u/.claude/plans/huge.md" {
			t.Fatalf("wire planFilePath = %q", wireIn.PlanFilePath)
		}

		// Stdout decision MUST restore the full unmodified plan into updatedInput.
		var resp struct {
			HookSpecificOutput struct {
				Decision struct {
					Behavior     string `json:"behavior"`
					UpdatedInput struct {
						Plan         string `json:"plan"`
						PlanFilePath string `json:"planFilePath"`
					} `json:"updatedInput"`
					UpdatedPermissions []proto.PermissionUpdateSetMode `json:"updatedPermissions"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp); err != nil {
			t.Fatalf("unmarshal stdout: %v", err)
		}
		if resp.HookSpecificOutput.Decision.Behavior != proto.PermissionBehaviorAllow {
			t.Fatalf("behavior = %q", resp.HookSpecificOutput.Decision.Behavior)
		}
		if resp.HookSpecificOutput.Decision.UpdatedInput.Plan != bigPlan {
			t.Fatalf("restored plan len = %d, want full %d", len(resp.HookSpecificOutput.Decision.UpdatedInput.Plan), len(bigPlan))
		}
		if len(resp.HookSpecificOutput.Decision.UpdatedPermissions) != 1 || resp.HookSpecificOutput.Decision.UpdatedPermissions[0].Mode != proto.PermissionModeAcceptEdits {
			t.Fatalf("updatedPermissions = %+v", resp.HookSpecificOutput.Decision.UpdatedPermissions)
		}
	})
}
