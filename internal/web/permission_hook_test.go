package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/askhook"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestPermissionRequestMappingIsolation(t *testing.T) {
	req := proto.PermissionRequestInfo{
		ID:             "req-1",
		SessionID:      "11111111-1111-1111-1111-111111111111",
		TranscriptPath: "/home/alice/.claude/projects/p/11111111-1111-1111-1111-111111111111.jsonl",
		ToolName:       "Bash",
		ToolInput:      json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs:    time.Now().UnixMilli(),
		ExpiresAtMs:    time.Now().Add(10 * time.Minute).UnixMilli(),
	}

	var st permHookStore
	st.upsertRequest(10, 100, req)

	// Same owner, host, session_id -> matches.
	got, _ := st.matchForConversation(10, 100, "claude", req.SessionID, "")
	if got == nil || got.ID != "req-1" {
		t.Fatalf("same owner/host/session_id: got %v, want req-1", got)
	}

	// Same owner, host, transcript_path -> matches.
	got, _ = st.matchForConversation(10, 100, "claude", "", req.TranscriptPath)
	if got == nil || got.ID != "req-1" {
		t.Fatalf("same owner/host/transcript_path: got %v, want req-1", got)
	}

	// Different owner -> MUST NOT match.
	if got, _ := st.matchForConversation(11, 100, "claude", req.SessionID, req.TranscriptPath); got != nil {
		t.Fatalf("different owner leaked request: %v", got)
	}

	// Different host -> MUST NOT match.
	if got, _ := st.matchForConversation(10, 101, "claude", req.SessionID, req.TranscriptPath); got != nil {
		t.Fatalf("different host leaked request: %v", got)
	}

	// Different session_id -> MUST NOT match even on same host/owner.
	if got, _ := st.matchForConversation(10, 100, "claude", "22222222-2222-2222-2222-222222222222", req.TranscriptPath); got != nil {
		t.Fatalf("different session_id leaked request: %v", got)
	}

	// Different agent kind -> MUST NOT match.
	if got, _ := st.matchForConversation(10, 100, "codex", req.SessionID, req.TranscriptPath); got != nil {
		t.Fatalf("non-claude agent leaked request: %v", got)
	}
}

func TestFormatPermissionDecisionAnswersAndOutputs(t *testing.T) {
	t.Run("multi-select joined with comma-space and two questions with typed text", func(t *testing.T) {
		questionsRaw := `[{"question":"Which checks should run?","header":"Checks","multiSelect":true,"options":[{"label":"Lint","description":"Run linter"},{"label":"Unit","description":"Run unit tests"},{"label":"E2E","description":"Run end-to-end"}]},{"question":"Target branch?","header":"Branch","multiSelect":false,"options":[{"label":"main"},{"label":"release"}]}]`
		req := proto.PermissionRequestInfo{
			ID:        "req-ask",
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":` + questionsRaw + `}`),
		}
		params, err := formatPermissionDecision(req, proto.PermissionBehaviorAllow, "", []permissionQuestionAnswer{
			{Question: "Which checks should run?", Selected: []string{"Lint", "E2E"}},
			{Question: "Target branch?", Text: "feat/custom-branch"},
		})
		if err != nil {
			t.Fatalf("formatPermissionDecision: %v", err)
		}
		out, err := proto.BuildPermissionHookOutput(req.ToolName, params.Behavior, params.Message, params.UpdatedInput)
		if err != nil {
			t.Fatalf("BuildPermissionHookOutput: %v", err)
		}
		var parsed struct {
			HookSpecificOutput struct {
				HookEventName string `json:"hookEventName"`
				Decision      struct {
					Behavior     string `json:"behavior"`
					UpdatedInput struct {
						Questions json.RawMessage   `json:"questions"`
						Answers   map[string]string `json:"answers"`
					} `json:"updatedInput"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal output: %v", err)
		}
		if parsed.HookSpecificOutput.HookEventName != "PermissionRequest" {
			t.Fatalf("hookEventName = %q", parsed.HookSpecificOutput.HookEventName)
		}
		if parsed.HookSpecificOutput.Decision.Behavior != "allow" {
			t.Fatalf("behavior = %q", parsed.HookSpecificOutput.Decision.Behavior)
		}
		if got := parsed.HookSpecificOutput.Decision.UpdatedInput.Answers["Which checks should run?"]; got != "Lint, E2E" {
			t.Fatalf("multi-select answer = %q, want %q", got, "Lint, E2E")
		}
		if got := parsed.HookSpecificOutput.Decision.UpdatedInput.Answers["Target branch?"]; got != "feat/custom-branch" {
			t.Fatalf("typed text answer = %q, want %q", got, "feat/custom-branch")
		}
		if string(parsed.HookSpecificOutput.Decision.UpdatedInput.Questions) != questionsRaw {
			t.Fatalf("questions altered:\ngot:  %s\nwant: %s", string(parsed.HookSpecificOutput.Decision.UpdatedInput.Questions), questionsRaw)
		}
	})

	t.Run("ordinary tool allow and deny with message", func(t *testing.T) {
		req := proto.PermissionRequestInfo{
			ID:        "req-bash",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"rm -rf tmp"}`),
		}
		allowParams, err := formatPermissionDecision(req, "allow", "ignored", nil)
		if err != nil {
			t.Fatalf("allow: %v", err)
		}
		allowOut, err := proto.BuildPermissionHookOutput(req.ToolName, allowParams.Behavior, allowParams.Message, allowParams.UpdatedInput)
		if err != nil {
			t.Fatal(err)
		}
		if string(allowOut) != `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}` {
			t.Fatalf("allow output = %s", string(allowOut))
		}

		denyParams, err := formatPermissionDecision(req, "deny", "don't delete tmp", nil)
		if err != nil {
			t.Fatalf("deny: %v", err)
		}
		denyOut, err := proto.BuildPermissionHookOutput(req.ToolName, denyParams.Behavior, denyParams.Message, denyParams.UpdatedInput)
		if err != nil {
			t.Fatal(err)
		}
		if string(denyOut) != `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"don't delete tmp"}}}` {
			t.Fatalf("deny output = %s", string(denyOut))
		}
	})
}

func TestInlineSettingsMergesBothHooksAndQuotesPaths(t *testing.T) {
	binPath := `/home/alice o'brien/.local/lib/corral/corrald`
	sockPath := `/home/alice o'brien/.local/state/corral/corrald/aabbccddeeff/corrald.sock`

	args := agentArgs("claude", agentStart{
		claudeVersion:  "2.1.300", // below askhook.NoHookMinVersion -> needs PreToolUse askhook
		permHookBin:    binPath,
		permHookSocket: sockPath,
	})
	var settingsJSON string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--settings" {
			settingsJSON = args[i+1]
		}
	}
	if settingsJSON == "" {
		t.Fatalf("missing --settings in args: %v", args)
	}
	var parsed struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
			PermissionRequest []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Timeout int    `json:"timeout"`
				} `json:"hooks"`
			} `json:"PermissionRequest"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settingsJSON), &parsed); err != nil {
		t.Fatalf("invalid merged --settings JSON: %v\nraw: %s", err, settingsJSON)
	}
	if len(parsed.Hooks.PreToolUse) != 1 || parsed.Hooks.PreToolUse[0].Matcher != askhook.Matcher {
		t.Fatalf("PreToolUse hook missing or malformed: %+v", parsed.Hooks.PreToolUse)
	}
	if len(parsed.Hooks.PermissionRequest) != 1 {
		t.Fatalf("PermissionRequest hook missing: %+v", parsed.Hooks.PermissionRequest)
	}
	pr := parsed.Hooks.PermissionRequest[0]
	if pr.Matcher != "*" || len(pr.Hooks) != 1 || pr.Hooks[0].Type != "command" || pr.Hooks[0].Timeout != 660 {
		t.Fatalf("PermissionRequest entry unexpected: %+v", pr)
	}
	wantCmd := `'/'` // verify QuoteShell single-quoting around paths with spaces & single quote
	_ = wantCmd
	if !strings.Contains(pr.Hooks[0].Command, `'/home/alice o'\''brien/.local/lib/corral/corrald'`) {
		t.Fatalf("binary path not properly shell-quoted: %q", pr.Hooks[0].Command)
	}
	if !strings.Contains(pr.Hooks[0].Command, `--socket '/home/alice o'\''brien/.local/state/corral/corrald/aabbccddeeff/corrald.sock'`) {
		t.Fatalf("socket path not properly shell-quoted: %q", pr.Hooks[0].Command)
	}

	// Host without FeaturePermissionHook (empty permHookBin/Socket): no PermissionRequest hook.
	noPermArgs := agentArgs("claude", agentStart{claudeVersion: "2.1.300"})
	if len(noPermArgs) != 2 || noPermArgs[0] != "--settings" || noPermArgs[1] != askhook.Inline() {
		t.Fatalf("expected askhook.Inline() only without permission_hook, got %v", noPermArgs)
	}

	// Newer Claude Code where askhook is unnecessary, with permission_hook: only PermissionRequest hook.
	newVerArgs := agentArgs("claude", agentStart{
		claudeVersion:  "2.1.334",
		permHookBin:    "/home/u/.local/lib/corral/corrald",
		permHookSocket: "/home/u/.local/state/corral/corrald/abc/corrald.sock",
	})
	if len(newVerArgs) != 2 || newVerArgs[0] != "--settings" {
		t.Fatalf("expected single --settings arg, got %v", newVerArgs)
	}
	if strings.Contains(newVerArgs[1], "PreToolUse") || !strings.Contains(newVerArgs[1], "PermissionRequest") {
		t.Fatalf("expected only PermissionRequest for new Claude Code, got %s", newVerArgs[1])
	}

	// Newer Claude Code without permission_hook: no --settings at all.
	if bareArgs := agentArgs("claude", agentStart{claudeVersion: "2.1.334"}); len(bareArgs) != 0 {
		t.Fatalf("expected no --settings for new Claude Code without permission_hook, got %v", bareArgs)
	}
}

func TestConversationPermissionOwnershipAndAuditPrivacy(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	sshSrv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	// Retrieve Alice's user ID.
	me := alice.do("GET", "/api/me", nil).json()
	aliceID := int64(me["id"].(float64))

	// Seed a resolved entry in permHooks to verify already_resolved + audit privacy without needing a live daemon.
	h.srv.permHooks.upsertRequest(aliceID, hostID, proto.PermissionRequestInfo{
		ID:        "perm-audit-1",
		SessionID: "11111111-1111-1111-1111-111111111111",
		ToolName:  "Bash",
		ToolInput: json.RawMessage(`{"command":"SECRET_CMD_DO_NOT_AUDIT"}`),
	})
	h.srv.permHooks.markResolved(aliceID, hostID, proto.PermissionResolvedEventData{
		ID:        "perm-audit-1",
		SessionID: "11111111-1111-1111-1111-111111111111",
		ToolName:  "Bash",
		Reason:    proto.PermissionReasonTerminal,
	})

	// Bob cannot decide on Alice's session (404).
	r = bob.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"behavior":   "deny",
		"message":    "SECRET_BOB_MSG",
	})
	mustStatus(t, r, http.StatusNotFound, "non-owner cannot decide")

	// Alice gets 409 already_resolved with resolved_by: terminal.
	r = alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"behavior":   "deny",
		"message":    "SECRET_DENY_CONTENT_XYZ",
	})
	mustStatus(t, r, http.StatusConflict, "already resolved")
	body := r.json()
	extra, _ := body["extra"].(map[string]any)
	if body["error"] != "already_resolved" || extra["resolved_by"] != "terminal" {
		t.Fatalf("unexpected conflict body: %v", body)
	}

	// Verify audit entry recorded session.permission_answer with tool & decision,
	// and NEVER the tool_input or deny message content.
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, `"session.permission_answer"`) || !strings.Contains(rawAudit, `"Bash"`) || !strings.Contains(rawAudit, `"deny"`) {
		t.Fatalf("audit missing expected fields: %s", rawAudit)
	}
	if strings.Contains(rawAudit, "SECRET_CMD_DO_NOT_AUDIT") || strings.Contains(rawAudit, "SECRET_DENY_CONTENT_XYZ") {
		t.Fatalf("audit leaked secret content: %s", rawAudit)
	}
}
