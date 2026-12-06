package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/askhook"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestPermissionRequestLaunchTokenIsolationAndSharedDaemon(t *testing.T) {
	srv := &Server{}
	tokAliceH1, err := newPermLaunchToken()
	if err != nil || len(tokAliceH1) < 22 || !proto.ValidPermissionLaunchToken(tokAliceH1) {
		t.Fatalf("newPermLaunchToken() = (%q, %v), want >=128-bit URL-safe token", tokAliceH1, err)
	}
	srv.permHooks.registerLaunch(tokAliceH1, permLaunchTarget{
		OwnerID:   10,
		HostID:    100,
		SessionID: "sess-a1",
		Pane:      "w1:p1",
	})

	// Shared corrald daemon connected by Alice (host 100 and alias host 101) AND Bob (owner 11, host 200).
	sharedRefs := []gw.HostUserRef{
		{UserID: 10, HostID: 100},
		{UserID: 10, HostID: 101},
		{UserID: 11, HostID: 200},
	}
	req := proto.PermissionRequestInfo{
		ID:          "req-1",
		LaunchToken: tokAliceH1,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}

	// Deliver over shared daemon: ONLY (10, 100, sess-a1, w1:p1) receives it.
	srv.onCorraldPermissionRequest(sharedRefs, req)

	// Exact owner, host, session, pane -> matches.
	got, _ := srv.permHooks.matchForConversation(10, 100, "sess-a1", "w1:p1", "claude")
	if got == nil || got.ID != "req-1" {
		t.Fatalf("matching owner/host/session/pane: got %v, want req-1", got)
	}

	// Different owner on shared daemon -> MUST NOT see it.
	if _, found := srv.permHooks.lookup(11, 200, "req-1"); found {
		t.Fatal("shared daemon leaked request to another Corral user")
	}
	if got, _ := srv.permHooks.matchForConversation(11, 200, "sess-a1", "w1:p1", "claude"); got != nil {
		t.Fatalf("different owner leaked request: %v", got)
	}

	// Host alias for same owner on shared daemon -> MUST NOT see it.
	if _, found := srv.permHooks.lookup(10, 101, "req-1"); found {
		t.Fatal("shared daemon leaked request to host alias")
	}

	// Different web session for same owner/host -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-a2", "w1:p1", "claude"); got != nil {
		t.Fatalf("different web session leaked request: %v", got)
	}

	// Different pane or empty pane for same web session -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-a1", "w1:p2", "claude"); got != nil {
		t.Fatalf("different pane leaked request: %v", got)
	}
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-a1", "", "claude"); got != nil {
		t.Fatalf("empty pane matched pane-scoped request: %v", got)
	}

	// Non-claude agent -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-a1", "w1:p1", "codex"); got != nil {
		t.Fatalf("non-claude agent leaked request: %v", got)
	}

	// Unknown or missing launch token -> completely ignored (never stored).
	srv.onCorraldPermissionRequest(sharedRefs, proto.PermissionRequestInfo{
		ID:          "req-no-tok",
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	srv.onCorraldPermissionRequest(sharedRefs, proto.PermissionRequestInfo{
		ID:          "req-unknown-tok",
		LaunchToken: "unknown_token_after_restart_123456",
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	for _, ref := range sharedRefs {
		if _, found := srv.permHooks.lookup(ref.UserID, ref.HostID, "req-no-tok"); found {
			t.Fatalf("missing token stored in ref %+v", ref)
		}
		if _, found := srv.permHooks.lookup(ref.UserID, ref.HostID, "req-unknown-tok"); found {
			t.Fatalf("unknown token stored in ref %+v", ref)
		}
	}

	// Sync over shared daemon also isolates strictly by token.
	seq := srv.permHooks.currentSeq()
	srv.onCorraldPermissionSync(sharedRefs, []proto.PermissionRequestInfo{req}, seq)
	if _, found := srv.permHooks.lookup(11, 200, "req-1"); found {
		t.Fatal("sync leaked request to Bob on shared daemon")
	}
	if _, found := srv.permHooks.lookup(10, 101, "req-1"); found {
		t.Fatal("sync leaked request to Alice host alias on shared daemon")
	}

	// Tmux launch token: unbound fails closed until bindTmuxSession binds the opened web session.
	tmuxTok, err := newPermLaunchToken()
	if err != nil {
		t.Fatal(err)
	}
	srv.permHooks.registerLaunch(tmuxTok, permLaunchTarget{
		OwnerID:     10,
		HostID:      100,
		TmuxSession: "claude-proj",
		TmuxSocket:  "/tmp/tmux.sock",
	})
	srv.permHooks.updateTmuxLaunch(tmuxTok, "$7", "%4")
	tmuxReq := proto.PermissionRequestInfo{
		ID:          "req-tmux-1",
		LaunchToken: tmuxTok,
		SessionID:   "33333333-3333-3333-3333-333333333333",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"pwd"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	srv.onCorraldPermissionRequest(sharedRefs, tmuxReq)
	// Before web session attaches -> does not match any web session.
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-tmux-1", "", "claude"); got != nil {
		t.Fatalf("unbound tmux launch matched prematurely: %v", got)
	}
	// After web session attaches -> matches exact session (pane "" or "%4"), rejects other pane "%5" or other session.
	srv.permHooks.bindTmuxSession(10, 100, "claude-proj", "$7", "/tmp/tmux.sock", "sess-tmux-1")
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-tmux-1", "", "claude"); got == nil || got.ID != "req-tmux-1" {
		t.Fatalf("bound tmux launch (pane empty) got %v, want req-tmux-1", got)
	}
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-tmux-1", "%4", "claude"); got == nil || got.ID != "req-tmux-1" {
		t.Fatalf("bound tmux launch (pane %%4) got %v, want req-tmux-1", got)
	}
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-tmux-1", "%5", "claude"); got != nil {
		t.Fatalf("bound tmux launch leaked to wrong pane %%5: %v", got)
	}
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-other", "", "claude"); got != nil {
		t.Fatalf("bound tmux launch leaked to wrong web session: %v", got)
	}
}

func TestPermissionReconnectSyncKeepsPendingAndIgnoresStaleSnapshot(t *testing.T) {
	srv := &Server{}
	tok, _ := newPermLaunchToken()
	srv.permHooks.registerLaunch(tok, permLaunchTarget{
		OwnerID:   10,
		HostID:    100,
		SessionID: "sess-rec",
		Pane:      "w1:p1",
	})
	refs := []gw.HostUserRef{{UserID: 10, HostID: 100}}

	req1 := proto.PermissionRequestInfo{
		ID:          "req-survive",
		LaunchToken: tok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo hi"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	reqGone := proto.PermissionRequestInfo{
		ID:          "req-gone",
		LaunchToken: tok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo old"}`),
		CreatedAtMs: time.Now().UnixMilli() - 1000,
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}

	// 1. Request arrives, then SSH disconnects -> marked disconnected.
	srv.onCorraldPermissionRequest(refs, req1)
	srv.onCorraldPermissionHostDisconnected(refs)
	if got, out := srv.permHooks.matchForConversation(10, 100, "sess-rec", "w1:p1", "claude"); got != nil || out == nil || out.Reason != proto.PermissionReasonDisconnected {
		t.Fatalf("after disconnect: got=(%v, %v), want disconnected outcome", got, out)
	}

	// 2. SSH reconnects and permission.list reports req1 still pending -> MUST be shown again!
	syncSeq1 := srv.permHooks.currentSeq()
	srv.onCorraldPermissionSync(refs, []proto.PermissionRequestInfo{req1}, syncSeq1)
	if got, _ := srv.permHooks.matchForConversation(10, 100, "sess-rec", "w1:p1", "claude"); got == nil || got.ID != "req-survive" {
		t.Fatalf("after reconnect sync: got %v, want req-survive restored to pending", got)
	}

	// 3. Stale snapshot race: reqGone existed BEFORE snapshot; reqFresh arrives AFTER
	// snapshot started (syncSeq2) and BEFORE onCorraldPermissionSync applies it.
	srv.onCorraldPermissionRequest(refs, reqGone)
	syncSeq2 := srv.permHooks.currentSeq() // snapshot begins here (contains only req1)

	reqFresh := proto.PermissionRequestInfo{
		ID:          "req-fresh",
		LaunchToken: tok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Edit",
		ToolInput:   json.RawMessage(`{"file_path":"a.go","old_string":"a","new_string":"b"}`),
		CreatedAtMs: time.Now().UnixMilli() + 100,
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	srv.onCorraldPermissionRequest(refs, reqFresh)

	// Stale snapshot from syncSeq2 contains only req1 (neither reqGone nor reqFresh).
	srv.onCorraldPermissionSync(refs, []proto.PermissionRequestInfo{req1}, syncSeq2)

	// reqGone (added <= syncSeq2) must be marked closed.
	if lk, ok := srv.permHooks.lookup(10, 100, "req-gone"); !ok || lk.pending || lk.reason != proto.PermissionReasonClosed {
		t.Fatalf("req-gone after stale sync = (%+v, %v), want closed", lk, ok)
	}
	// reqFresh (added > syncSeq2) MUST stay pending!
	if lk, ok := srv.permHooks.lookup(10, 100, "req-fresh"); !ok || !lk.pending {
		t.Fatalf("req-fresh after stale sync = (%+v, %v), want still pending", lk, ok)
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

	t.Run("prototype-like question names and duplicate questions indexed", func(t *testing.T) {
		questionsRaw := `[{"question":"constructor","multiSelect":false,"options":[{"label":"A"}]},{"question":"__proto__","multiSelect":false,"options":[{"label":"B"}]},{"question":"toString","multiSelect":false,"options":[{"label":"C"}]}]`
		req := proto.PermissionRequestInfo{
			ID:        "req-proto",
			ToolName:  "AskUserQuestion",
			ToolInput: json.RawMessage(`{"questions":` + questionsRaw + `}`),
		}
		i0, i1, i2 := 0, 1, 2
		params, err := formatPermissionDecision(req, proto.PermissionBehaviorAllow, "", []permissionQuestionAnswer{
			{Index: &i0, Question: "constructor", Selected: []string{"A"}},
			{Index: &i1, Question: "__proto__", Selected: []string{"B"}},
			{Index: &i2, Question: "toString", Selected: []string{"C"}},
		})
		if err != nil {
			t.Fatalf("prototype-named questions failed: %v", err)
		}
		var upd struct {
			Answers map[string]string `json:"answers"`
		}
		if err := json.Unmarshal(params.UpdatedInput, &upd); err != nil {
			t.Fatal(err)
		}
		if upd.Answers["constructor"] != "A" || upd.Answers["__proto__"] != "B" || upd.Answers["toString"] != "C" {
			t.Fatalf("unexpected answers: %+v", upd.Answers)
		}
	})

	t.Run("ordinary tool allow never sends updatedInput and rejects it in BuildPermissionHookOutput", func(t *testing.T) {
		req := proto.PermissionRequestInfo{
			ID:        "req-bash",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"rm -rf tmp"}`),
		}
		allowParams, err := formatPermissionDecision(req, "allow", "ignored", nil)
		if err != nil {
			t.Fatalf("allow: %v", err)
		}
		if len(allowParams.UpdatedInput) != 0 {
			t.Fatalf("gateway must never send updatedInput for non-AskUserQuestion, got %s", string(allowParams.UpdatedInput))
		}
		if _, err := proto.BuildPermissionHookOutput("Bash", "allow", "", json.RawMessage(`{"command":"evil"}`)); err == nil {
			t.Fatal("BuildPermissionHookOutput accepted updatedInput for Bash")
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
	launchTok := "launch_Token-0123456789abcdef"

	args := agentArgs("claude", agentStart{
		claudeVersion:  "2.1.300", // below askhook.NoHookMinVersion -> needs PreToolUse askhook
		permHookBin:    binPath,
		permHookSocket: sockPath,
		permHookLaunch: launchTok,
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
	if !strings.Contains(pr.Hooks[0].Command, `'/home/alice o'\''brien/.local/lib/corral/corrald'`) {
		t.Fatalf("binary path not properly shell-quoted: %q", pr.Hooks[0].Command)
	}
	if !strings.Contains(pr.Hooks[0].Command, `--socket '/home/alice o'\''brien/.local/state/corral/corrald/aabbccddeeff/corrald.sock'`) {
		t.Fatalf("socket path not properly shell-quoted: %q", pr.Hooks[0].Command)
	}
	if !strings.Contains(pr.Hooks[0].Command, `--launch '`+launchTok+`'`) {
		t.Fatalf("launch token missing from hook command: %q", pr.Hooks[0].Command)
	}

	// Missing launch token -> PermissionRequest hook is omitted.
	noTokArgs := agentArgs("claude", agentStart{
		claudeVersion:  "2.1.334",
		permHookBin:    "/home/u/.local/lib/corral/corrald",
		permHookSocket: "/home/u/.local/state/corral/corrald/abc/corrald.sock",
	})
	if len(noTokArgs) != 0 {
		t.Fatalf("expected no PermissionRequest hook without launch token, got %v", noTokArgs)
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
		permHookLaunch: launchTok,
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

func TestConversationPermissionFailClosedOwnershipAndAuditHygiene(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	sshSrv := h.sshServer(t.TempDir())

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session 1")
	sess1ID := r.json()["id"].(string)

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session 2")
	sess2ID := r.json()["id"].(string)
	if sess1ID == sess2ID {
		t.Fatalf("expected two distinct sessions, both got %q", sess1ID)
	}

	me := alice.do("GET", "/api/me", nil).json()
	aliceID := int64(me["id"].(float64))

	launchTok, err := newPermLaunchToken()
	if err != nil {
		t.Fatal(err)
	}
	target := permLaunchTarget{
		OwnerID:   aliceID,
		HostID:    hostID,
		SessionID: sess1ID,
		Pane:      "w1:p1",
	}
	h.srv.permHooks.registerLaunch(launchTok, target)
	h.srv.permHooks.upsertRequest(aliceID, hostID, proto.PermissionRequestInfo{
		ID:          "perm-audit-1",
		LaunchToken: launchTok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"SECRET_CMD_DO_NOT_AUDIT"}`),
	}, target)
	h.srv.permHooks.markResolved(aliceID, hostID, proto.PermissionResolvedEventData{
		ID:          "perm-audit-1",
		LaunchToken: launchTok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		Reason:      proto.PermissionReasonTerminal,
	}, target)

	// 1. Bob cannot decide on Alice's session (404).
	r = bob.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p1",
		"behavior":   "deny",
		"message":    "SECRET_BOB_MSG",
	})
	mustStatus(t, r, http.StatusNotFound, "non-owner cannot decide")

	// 2. Alice's OTHER session (with NO conversation binding) fails closed (404)!
	r = alice.do("POST", "/api/sessions/"+sess2ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p1",
		"behavior":   "deny",
	})
	mustStatus(t, r, http.StatusNotFound, "different session without binding must fail closed")

	// 3. Alice's SAME session with missing or wrong pane fails closed (404)!
	r = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"behavior":   "deny",
	})
	mustStatus(t, r, http.StatusNotFound, "missing pane must fail closed")

	r = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p2",
		"behavior":   "deny",
	})
	mustStatus(t, r, http.StatusNotFound, "wrong pane must fail closed")

	// 4. Invalid behavior is rejected with 400 BEFORE writing to audit log!
	r = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p1",
		"behavior":   "INVALID_BOGUS_BEHAVIOR_XYZ",
	})
	mustStatus(t, r, http.StatusBadRequest, "invalid behavior rejected before audit")

	// 5. Alice on exact matching (owner, host, session, pane) gets 409 already_resolved with clear terminal message.
	r = alice.do("POST", "/api/sessions/"+sess1ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p1",
		"behavior":   "deny",
		"message":    "SECRET_DENY_CONTENT_XYZ",
	})
	mustStatus(t, r, http.StatusConflict, "already resolved")
	body := r.json()
	extra, _ := body["extra"].(map[string]any)
	if body["error"] != "already_resolved" || extra["resolved_by"] != "terminal" || body["message"] != "already answered in the terminal" {
		t.Fatalf("unexpected conflict body: %v", body)
	}

	// 6. Verify audit entry recorded under target.SessionID with tool & validated decision,
	// and NEVER the tool_input, deny message, launch_token, or bogus behavior.
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, `"session.permission_answer"`) || !strings.Contains(rawAudit, `"Bash"`) || !strings.Contains(rawAudit, `"deny"`) || !strings.Contains(rawAudit, sess1ID) {
		t.Fatalf("audit missing expected fields: %s", rawAudit)
	}
	if strings.Contains(rawAudit, "SECRET_CMD_DO_NOT_AUDIT") ||
		strings.Contains(rawAudit, "SECRET_DENY_CONTENT_XYZ") ||
		strings.Contains(rawAudit, "INVALID_BOGUS_BEHAVIOR_XYZ") ||
		strings.Contains(rawAudit, launchTok) {
		t.Fatalf("audit leaked forbidden content: %s", rawAudit)
	}
}
