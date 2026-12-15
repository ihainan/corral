package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/askhook"
	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

func setSendAlertHook(t *testing.T, fn func(userID int64, note notify.Note) bool) {
	t.Helper()
	notifyTimingMu.Lock()
	orig := sendAlertHook
	sendAlertHook = fn
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		sendAlertHook = orig
		notifyTimingMu.Unlock()
	})
}

func testPermVault(t *testing.T, seed byte) *vault.Vault {
	t.Helper()
	v, err := vault.New(bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func herdrPermCtx(ownerID, hostID int64, webSessionID, herdrSocket, herdrWorkspace, pane string) permSessionCtx {
	return permSessionCtx{
		OwnerID:        ownerID,
		HostID:         hostID,
		WebSessionID:   webSessionID,
		Persistence:    store.PersistHerdr,
		HerdrSocket:    herdrSocket,
		HerdrWorkspace: herdrWorkspace,
		Pane:           pane,
	}
}

func tmuxPermCtx(ownerID, hostID int64, webSessionID, tmuxName, tmuxID, tmuxSocket, pane string) permSessionCtx {
	return permSessionCtx{
		OwnerID:       ownerID,
		HostID:        hostID,
		WebSessionID:  webSessionID,
		Persistence:   store.PersistTmux,
		TmuxSession:   tmuxName,
		TmuxSessionID: tmuxID,
		TmuxSocket:    tmuxSocket,
		Pane:          pane,
	}
}

func TestPermissionRequestLaunchTokenIsolationAndSharedDaemon(t *testing.T) {
	srv := &Server{permHooks: permHookStore{signer: testPermVault(t, 0x51)}}
	const herdrSock1 = "/run/user/1000/herdr/default.sock"
	const herdrSock2 = "/run/user/1000/herdr/other.sock"
	tokAliceH1, err := srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:        10,
		HostID:         100,
		HerdrSocket:    herdrSock1,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	})
	if err != nil || len(tokAliceH1) < 22 || len(tokAliceH1) >= 200 || !proto.ValidPermissionLaunchToken(tokAliceH1) {
		t.Fatalf("mintLaunchToken() = (%q (len=%d), %v), want URL-safe <200 char token", tokAliceH1, len(tokAliceH1), err)
	}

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

	// Deliver over shared daemon: ONLY (10, 100, herdrSock1, w1, w1:p1) receives it.
	srv.onCorraldPermissionRequest(sharedRefs, req)

	// Exact owner, host, herdr socket, workspace, pane -> matches.
	got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a1", herdrSock1, "w1", "w1:p1"), "claude")
	if got == nil || got.ID != "req-1" {
		t.Fatalf("matching owner/host/herdr/pane: got %v, want req-1", got)
	}

	// Another web session of the SAME owner on the SAME host attached to the SAME herdr pane -> ALSO matches.
	got2, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a2-restored", herdrSock1, "w1", "w1:p1"), "claude")
	if got2 == nil || got2.ID != "req-1" {
		t.Fatalf("second web session on same herdr pane: got %v, want req-1", got2)
	}

	// Different owner on shared daemon -> MUST NOT see it.
	if _, found := srv.permHooks.lookup(11, 200, "req-1"); found {
		t.Fatal("shared daemon leaked request to another Corral user")
	}
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(11, 200, "sess-a1", herdrSock1, "w1", "w1:p1"), "claude"); got != nil {
		t.Fatalf("different owner leaked request: %v", got)
	}

	// Host alias for same owner on shared daemon -> MUST NOT see it.
	if _, found := srv.permHooks.lookup(10, 101, "req-1"); found {
		t.Fatal("shared daemon leaked request to host alias")
	}

	// Different herdr server socket on same host (even with same pane id) -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a2", herdrSock2, "w1", "w1:p1"), "claude"); got != nil {
		t.Fatalf("different herdr socket leaked request: %v", got)
	}
	// Unbound herdr socket -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a2", "", "w1", "w1:p1"), "claude"); got != nil {
		t.Fatalf("unbound herdr socket matched request: %v", got)
	}
	// Different herdr workspace reported by snapshot -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a1", herdrSock1, "w2", "w1:p1"), "claude"); got != nil {
		t.Fatalf("different herdr workspace leaked request: %v", got)
	}

	// Different pane or empty pane for same herdr server -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a1", herdrSock1, "w1", "w1:p2"), "claude"); got != nil {
		t.Fatalf("different pane leaked request: %v", got)
	}
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a1", herdrSock1, "w1", ""), "claude"); got != nil {
		t.Fatalf("empty pane matched pane-scoped request: %v", got)
	}

	// Non-claude agent -> MUST NOT match.
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-a1", herdrSock1, "w1", "w1:p1"), "codex"); got != nil {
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

	// Tmux launch token: target is (owner, host, tmux socket, tmux session id [, pane]).
	// Any web session of the same owner+host attached to that tmux session id+socket sees the card.
	tmuxTok, err := srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:     10,
		HostID:      100,
		TmuxSession: "claude-proj",
		TmuxSocket:  "/tmp/tmux.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.permHooks.updateTmuxLaunch(tmuxTok, "$7", "%4")
	// Later updateTmuxLaunch MUST NOT overwrite an already-set TmuxSessionID.
	srv.permHooks.updateTmuxLaunch(tmuxTok, "$99", "%9")
	if tgt, ok := srv.permHooks.lookupLaunch(tmuxTok); !ok || tgt.TmuxSessionID != "$7" || tgt.TmuxPane != "%4" {
		t.Fatalf("updateTmuxLaunch overwrote immutable tmux identity: %+v", tgt)
	}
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

	// Two distinct web sessions attached to the same tmux session ($7) BOTH see the card
	// (even if the tmux session was renamed on one of them).
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-tmux-1", "claude-proj", "$7", "/tmp/tmux.sock", ""), "claude"); got == nil || got.ID != "req-tmux-1" {
		t.Fatalf("tmux web session 1 (pane empty) got %v, want req-tmux-1", got)
	}
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-tmux-2", "renamed-proj", "$7", "/tmp/tmux.sock", "%4"), "claude"); got == nil || got.ID != "req-tmux-1" {
		t.Fatalf("tmux web session 2 (pane %%4, renamed) got %v, want req-tmux-1", got)
	}
	// Wrong pane in the same tmux session -> refused.
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-tmux-1", "claude-proj", "$7", "/tmp/tmux.sock", "%5"), "claude"); got != nil {
		t.Fatalf("tmux launch leaked to wrong pane %%5: %v", got)
	}
	// Same tmux name, DIFFERENT tmux session ID ($8 != $7) -> refused!
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-reused", "claude-proj", "$8", "/tmp/tmux.sock", ""), "claude"); got != nil {
		t.Fatalf("tmux launch leaked to different tmux session id with same name: %v", got)
	}
	// Same tmux name, unbound web session (TmuxSessionID == "") when target has $7 -> refused (fail closed)!
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-unbound", "claude-proj", "", "/tmp/tmux.sock", ""), "claude"); got != nil {
		t.Fatalf("tmux launch matched web session without bound tmux session id: %v", got)
	}
	// Different tmux socket -> refused!
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-other-sock", "claude-proj", "$7", "/tmp/other.sock", ""), "claude"); got != nil {
		t.Fatalf("tmux launch leaked across tmux sockets: %v", got)
	}
	// Non-tmux web session -> refused (does not match tmux req-tmux-1)!
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-herdr", herdrSock2, "w1", "w1:p9"), "claude"); got != nil {
		t.Fatalf("tmux launch leaked to non-tmux web session: %v", got)
	}
	// Different owner on same host -> refused!
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(11, 200, "sess-bob", "claude-proj", "$7", "/tmp/tmux.sock", ""), "claude"); got != nil {
		t.Fatalf("tmux launch leaked to another owner: %v", got)
	}

	// Name-only matching is used ONLY when the target has no tmux session ID yet.
	nameOnlyTok, err := srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:     10,
		HostID:      100,
		TmuxSession: "claude-no-id",
		TmuxSocket:  "/tmp/tmux.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.onCorraldPermissionRequest(sharedRefs, proto.PermissionRequestInfo{
		ID:          "req-tmux-noid",
		LaunchToken: nameOnlyTok,
		SessionID:   "44444444-4444-4444-4444-444444444444",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"whoami"}`),
		CreatedAtMs: time.Now().UnixMilli() + 10,
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-noid", "claude-no-id", "$12", "/tmp/tmux.sock", ""), "claude"); got == nil || got.ID != "req-tmux-noid" {
		t.Fatalf("name-only fallback (when target has no id) got %v, want req-tmux-noid", got)
	}
	if got, _ := srv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "sess-noid-other", "other-name", "$12", "/tmp/tmux.sock", ""), "claude"); got != nil {
		t.Fatalf("name-only fallback matched wrong name: %v", got)
	}
}

func TestPermissionReconnectSyncKeepsPendingAndIgnoresStaleSnapshot(t *testing.T) {
	srv := &Server{permHooks: permHookStore{signer: testPermVault(t, 0x52)}}
	const herdrSock = "/run/user/1000/herdr/rec.sock"
	tok, err := srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:        10,
		HostID:         100,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	})
	if err != nil {
		t.Fatal(err)
	}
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
	if got, out := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-rec", herdrSock, "w1", "w1:p1"), "claude"); got != nil || out == nil || out.Reason != proto.PermissionReasonDisconnected {
		t.Fatalf("after disconnect: got=(%v, %v), want disconnected outcome", got, out)
	}

	// 2. SSH reconnects and permission.list reports req1 still pending -> MUST be shown again!
	syncSeq1 := srv.permHooks.currentSeq()
	srv.onCorraldPermissionSync(refs, []proto.PermissionRequestInfo{req1}, syncSeq1)
	if got, _ := srv.permHooks.matchForConversation(herdrPermCtx(10, 100, "sess-rec", herdrSock, "w1", "w1:p1"), "claude"); got == nil || got.ID != "req-survive" {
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

	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "open session 3")
	sess3ID := r.json()["id"].(string)

	me := alice.do("GET", "/api/me", nil).json()
	aliceID := int64(me["id"].(float64))

	// Bind sess1 and sess3 to the SAME herdr server; bind sess2 to a DIFFERENT herdr server.
	const herdrSock1 = "/tmp/herdr-audit-1.sock"
	const herdrSock2 = "/tmp/herdr-audit-2.sock"
	for _, pair := range []struct {
		sid  string
		sock string
	}{
		{sess1ID, herdrSock1},
		{sess2ID, herdrSock2},
		{sess3ID, herdrSock1},
	} {
		s, err := h.srv.terms.Get(aliceID, pair.sid)
		if err != nil {
			t.Fatal(err)
		}
		s.Persistence = store.PersistHerdr
		s.SetHerdrIdentity(pair.sock, "/tmp/herdr-dir")
		h.srv.herdrSocks.set(pair.sid, pair.sock)
	}

	target := permLaunchTarget{
		OwnerID:        aliceID,
		HostID:         hostID,
		HerdrSocket:    herdrSock1,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	}
	launchTok, err := h.srv.permHooks.mintLaunchToken(target)
	if err != nil {
		t.Fatal(err)
	}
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

	// 2. Alice's OTHER herdr server session (different herdr socket) fails closed (404)!
	r = alice.do("POST", "/api/sessions/"+sess2ID+"/conversation/permission", map[string]any{
		"request_id": "perm-audit-1",
		"pane":       "w1:p1",
		"behavior":   "deny",
	})
	mustStatus(t, r, http.StatusNotFound, "different herdr server must fail closed")

	// 3. Alice's SAME herdr server with missing or wrong pane fails closed (404)!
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

	// 5. Alice on BOTH web sessions attached to the SAME herdr server+pane gets 409 already_resolved (authorized).
	for _, sid := range []string{sess1ID, sess3ID} {
		r = alice.do("POST", "/api/sessions/"+sid+"/conversation/permission", map[string]any{
			"request_id": "perm-audit-1",
			"pane":       "w1:p1",
			"behavior":   "deny",
			"message":    "SECRET_DENY_CONTENT_XYZ",
		})
		mustStatus(t, r, http.StatusConflict, "already resolved on "+sid)
		body := r.json()
		extra, _ := body["extra"].(map[string]any)
		if body["error"] != "already_resolved" || extra["resolved_by"] != "terminal" || body["message"] != "already answered in the terminal" {
			t.Fatalf("unexpected conflict body on %s: %v", sid, body)
		}
	}

	// 6. Verify audit entry recorded under each answering web session with tool & validated decision,
	// and NEVER the tool_input, deny message, launch_token, or bogus behavior.
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, `"session.permission_answer"`) || !strings.Contains(rawAudit, `"Bash"`) || !strings.Contains(rawAudit, `"deny"`) || !strings.Contains(rawAudit, sess1ID) || !strings.Contains(rawAudit, sess3ID) {
		t.Fatalf("audit missing expected fields: %s", rawAudit)
	}
	if strings.Contains(rawAudit, "SECRET_CMD_DO_NOT_AUDIT") ||
		strings.Contains(rawAudit, "SECRET_DENY_CONTENT_XYZ") ||
		strings.Contains(rawAudit, "INVALID_BOGUS_BEHAVIOR_XYZ") ||
		strings.Contains(rawAudit, launchTok) {
		t.Fatalf("audit leaked forbidden content: %s", rawAudit)
	}
}

func TestConversationPermissionTmuxSessionsAndAudit(t *testing.T) {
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
	mustStatus(t, r, 201, "create alice host")
	aliceHostID := int64(r.json()["id"].(float64))

	r = bob.do("POST", "/api/hosts", map[string]any{
		"name": "box-bob", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create bob host")
	bobHostID := int64(r.json()["id"].(float64))

	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))
	bobID := int64(bob.do("GET", "/api/me", nil).json()["id"].(float64))

	openTmuxSess := func(u *client, ownerID, hostID int64, tmuxName, tmuxID, tmuxSock string) string {
		t.Helper()
		resp := u.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, resp, 201, "open session")
		sid := resp.json()["id"].(string)
		sess, err := h.srv.terms.Get(ownerID, sid)
		if err != nil {
			t.Fatalf("terms.Get(%d, %s): %v", ownerID, sid, err)
		}
		sess.Persistence = store.PersistTmux
		sess.TmuxSession = tmuxName
		sess.TmuxSocket = tmuxSock
		if tmuxID != "" {
			sess.SetTmuxSessionID(tmuxID)
		}
		return sid
	}

	// Alice opens two web sessions on the SAME tmux session ($7, /tmp/tmux.sock),
	// one web session on a DIFFERENT tmux session with the SAME name ($8),
	// one web session on a DIFFERENT socket, and one unbound session.
	// Bob opens a web session on the same host with the same tmux session id ($7) and socket.
	sessTab1 := openTmuxSess(alice, aliceID, aliceHostID, "claude-app", "$7", "/tmp/tmux.sock")
	sessTab2 := openTmuxSess(alice, aliceID, aliceHostID, "claude-app-renamed", "$7", "/tmp/tmux.sock")
	sessSameNameDiffID := openTmuxSess(alice, aliceID, aliceHostID, "claude-app", "$8", "/tmp/tmux.sock")
	sessOtherSock := openTmuxSess(alice, aliceID, aliceHostID, "claude-app", "$7", "/tmp/other.sock")
	sessUnbound := openTmuxSess(alice, aliceID, aliceHostID, "claude-app", "", "/tmp/tmux.sock")
	sessBob := openTmuxSess(bob, bobID, bobHostID, "claude-app", "$7", "/tmp/tmux.sock")

	launchTok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:     aliceID,
		HostID:      aliceHostID,
		TmuxSession: "claude-app",
		TmuxSocket:  "/tmp/tmux.sock",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv.permHooks.updateTmuxLaunch(launchTok, "$7", "%4")

	reqInfo := proto.PermissionRequestInfo{
		ID:          "perm-tmux-multi-1",
		LaunchToken: launchTok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo SECRET_TMUX_CMD"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{
		{UserID: aliceID, HostID: aliceHostID},
		{UserID: bobID, HostID: bobHostID},
	}, reqInfo)

	// Calling bindTmuxPermissionLaunches on tab 2 must NOT take visibility away from tab 1.
	sTab1, _ := h.srv.terms.Get(aliceID, sessTab1)
	sTab2, _ := h.srv.terms.Get(aliceID, sessTab2)
	sDiffID, _ := h.srv.terms.Get(aliceID, sessSameNameDiffID)
	sOtherSock, _ := h.srv.terms.Get(aliceID, sessOtherSock)
	sUnbound, _ := h.srv.terms.Get(aliceID, sessUnbound)
	sBob, _ := h.srv.terms.Get(bobID, sessBob)
	h.srv.bindTmuxPermissionLaunches(sTab1)
	h.srv.bindTmuxPermissionLaunches(sTab2)

	checkCard := func(sessID string, sess *term.Session, pane string, wantID string) {
		t.Helper()
		ans := convoAnswer{}
		h.srv.attachConversationPermission(sess, pane, &convoState{agent: "claude"}, &ans)
		if wantID == "" {
			if ans.PermissionRequest != nil {
				t.Fatalf("session %s (pane %q) unexpectedly saw card %+v", sessID, pane, ans.PermissionRequest)
			}
			return
		}
		if ans.PermissionRequest == nil || ans.PermissionRequest.ID != wantID {
			t.Fatalf("session %s (pane %q) got card %+v, want %q", sessID, pane, ans.PermissionRequest, wantID)
		}
	}

	// Both web sessions on $7 see the card (empty pane or %4); wrong pane %5 does not.
	checkCard(sessTab1, sTab1, "", "perm-tmux-multi-1")
	checkCard(sessTab2, sTab2, "", "perm-tmux-multi-1")
	checkCard(sessTab2, sTab2, "%4", "perm-tmux-multi-1")
	checkCard(sessTab1, sTab1, "%5", "")
	// Different tmux session with same name ($8), different socket, unbound, and Bob's session do NOT see it.
	checkCard(sessSameNameDiffID, sDiffID, "", "")
	checkCard(sessOtherSock, sOtherSock, "", "")
	checkCard(sessUnbound, sUnbound, "", "")
	checkCard(sessBob, sBob, "", "")

	// HTTP answer endpoint refuses (404, fail closed) from:
	// - different tmux session with same name ($8)
	// - different socket
	// - unbound tmux session
	// - wrong pane (%5) on the right tmux session
	// - Bob's session on the same host
	for _, tc := range []struct {
		name string
		u    *client
		sid  string
		pane string
	}{
		{"same-name-different-id", alice, sessSameNameDiffID, ""},
		{"different-socket", alice, sessOtherSock, ""},
		{"unbound-tmux-id", alice, sessUnbound, ""},
		{"wrong-pane", alice, sessTab1, "%5"},
		{"other-owner-bob", bob, sessBob, ""},
		{"bob-on-alice-session", bob, sessTab1, ""},
	} {
		resp := tc.u.do("POST", "/api/sessions/"+tc.sid+"/conversation/permission", map[string]any{
			"request_id": "perm-tmux-multi-1",
			"pane":       tc.pane,
			"behavior":   "allow",
		})
		mustStatus(t, resp, http.StatusNotFound, tc.name)
	}

	// Mark resolved to verify BOTH tab 1 and tab 2 pass authorization (returning 409 already_resolved,
	// never 404) and that audit records the exact web session that submitted + tmux_session_id "$7".
	tgt, _ := h.srv.permHooks.lookupLaunch(launchTok)
	h.srv.permHooks.markResolved(aliceID, aliceHostID, proto.PermissionResolvedEventData{
		ID:          "perm-tmux-multi-1",
		LaunchToken: launchTok,
		SessionID:   reqInfo.SessionID,
		ToolName:    "Bash",
		Reason:      proto.PermissionReasonTerminal,
	}, tgt)

	for _, sid := range []string{sessTab1, sessTab2} {
		resp := alice.do("POST", "/api/sessions/"+sid+"/conversation/permission", map[string]any{
			"request_id": "perm-tmux-multi-1",
			"behavior":   "deny",
		})
		mustStatus(t, resp, http.StatusConflict, "authorized tmux web session "+sid)
	}

	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, sessTab1) || !strings.Contains(rawAudit, sessTab2) {
		t.Fatalf("audit must record the web session each decision came from (tab1=%s, tab2=%s): %s", sessTab1, sessTab2, rawAudit)
	}
	if !strings.Contains(rawAudit, `"tmux_session_id":"$7"`) {
		t.Fatalf("audit missing tmux_session_id $7: %s", rawAudit)
	}
	if strings.Contains(rawAudit, "SECRET_TMUX_CMD") || strings.Contains(rawAudit, launchTok) {
		t.Fatalf("audit leaked secret content: %s", rawAudit)
	}
}

func TestPermissionLaunchTokenSelfVerifyingAcrossRestart(t *testing.T) {
	mk1 := bytes.Repeat([]byte{0x71}, 32)
	mk2 := bytes.Repeat([]byte{0x72}, 32)
	v1, err := vault.New(mk1)
	if err != nil {
		t.Fatal(err)
	}
	vOther, err := vault.New(mk2)
	if err != nil {
		t.Fatal(err)
	}
	vRotated, err := vault.New(mk2, mk1)
	if err != nil {
		t.Fatal(err)
	}

	// Gateway instance #1 mints tokens before restart.
	oldSrv := &Server{permHooks: permHookStore{signer: v1}}
	tmuxIDTok, err := oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       10,
		HostID:        100,
		TmuxSocket:    "/tmp/tmux-1000/default",
		TmuxSessionID: "$17",
		TmuxPane:      "%9",
	})
	if err != nil {
		t.Fatalf("mint tmux-id token: %v", err)
	}
	tmuxNameTok, err := oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:     10,
		HostID:      100,
		TmuxSocket:  "/tmp/tmux-1000/default",
		TmuxSession: "claude-work-abcde",
	})
	if err != nil {
		t.Fatalf("mint tmux-name token: %v", err)
	}
	const herdrSock = "/run/user/1000/herdr/default.sock"
	herdrTok, err := oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:        10,
		HostID:         100,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p2",
	})
	if err != nil {
		t.Fatalf("mint herdr token: %v", err)
	}
	for name, tok := range map[string]string{
		"tmux-id":   tmuxIDTok,
		"tmux-name": tmuxNameTok,
		"herdr":     herdrTok,
	} {
		if !proto.ValidPermissionLaunchToken(tok) || len(tok) >= 200 {
			t.Fatalf("%s token invalid or too long: len=%d tok=%q", name, len(tok), tok)
		}
	}

	// Simulated gateway restart: brand-new permHookStore with empty launches cache, same persisted secret.
	newSrv := &Server{permHooks: permHookStore{signer: v1}}
	refs := []gw.HostUserRef{{UserID: 10, HostID: 100}}

	// 1. Tmux token with $17/%9 routes after restart even with empty cache.
	newSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-restart-tmux-id",
		LaunchToken: tmuxIDTok,
		SessionID:   "11111111-1111-1111-1111-111111111111",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	if got, _ := newSrv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "new-web-tab", "renamed", "$17", "/tmp/tmux-1000/default", "%9"), "claude"); got == nil || got.ID != "req-restart-tmux-id" {
		t.Fatalf("tmux-id token failed to route after restart: got %+v", got)
	}
	// Wrong tmux session id or wrong pane still rejected after restart.
	if got, _ := newSrv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "new-web-tab", "renamed", "$18", "/tmp/tmux-1000/default", "%9"), "claude"); got != nil {
		t.Fatalf("tmux-id token matched wrong session id after restart: %+v", got)
	}
	if got, _ := newSrv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "new-web-tab", "renamed", "$17", "/tmp/tmux-1000/default", "%10"), "claude"); got != nil {
		t.Fatalf("tmux-id token matched wrong pane after restart: %+v", got)
	}

	// 2. Tmux token minted before tmux session id was known still routes by name after restart.
	newSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-restart-tmux-name",
		LaunchToken: tmuxNameTok,
		SessionID:   "22222222-2222-2222-2222-222222222222",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"pwd"}`),
		CreatedAtMs: time.Now().UnixMilli() + 10,
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	if got, _ := newSrv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "new-web-tab-2", "claude-work-abcde", "$22", "/tmp/tmux-1000/default", ""), "claude"); got == nil || got.ID != "req-restart-tmux-name" {
		t.Fatalf("tmux-name token failed to route after restart: got %+v", got)
	}
	if got, _ := newSrv.permHooks.matchForConversation(tmuxPermCtx(10, 100, "new-web-tab-2", "other-session", "$22", "/tmp/tmux-1000/default", ""), "claude"); got != nil {
		t.Fatalf("tmux-name token matched wrong session name after restart: %+v", got)
	}

	// 3. Herdr token routes after restart (under a brand-new web session ID) and still verifies after master-key rotation (previous key).
	rotSrv := &Server{permHooks: permHookStore{signer: vRotated}}
	rotSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-restart-herdr",
		LaunchToken: herdrTok,
		SessionID:   "33333333-3333-3333-3333-333333333333",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"whoami"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	if got, _ := rotSrv.permHooks.matchForConversation(herdrPermCtx(10, 100, "brand-new-restored-web-session-id", herdrSock, "w1", "w1:p2"), "claude"); got == nil || got.ID != "req-restart-herdr" {
		t.Fatalf("herdr token failed after restart with new web session id and rotated key: got %+v", got)
	}
	if got, _ := rotSrv.permHooks.matchForConversation(herdrPermCtx(10, 100, "brand-new-restored-web-session-id", "/run/user/1000/herdr/other.sock", "w1", "w1:p2"), "claude"); got != nil {
		t.Fatalf("herdr token matched wrong herdr socket after restart: got %+v", got)
	}
	if got, _ := rotSrv.permHooks.matchForConversation(herdrPermCtx(10, 100, "brand-new-restored-web-session-id", herdrSock, "w2", "w1:p2"), "claude"); got != nil {
		t.Fatalf("herdr token matched wrong herdr workspace after restart: got %+v", got)
	}

	// 3b. Non-canonical base64url encoding (trailing unused bits set in final character) MUST be rejected by Strict().
	// Pick/mint a valid token whose raw byte length is not a multiple of 3 so its last base64 char has unused low bits.
	strictTok := herdrTok
	strictRaw, err := base64.RawURLEncoding.Strict().DecodeString(strictTok)
	if err != nil {
		t.Fatalf("strict decode of minted token failed: %v", err)
	}
	if len(strictRaw)%3 == 0 {
		strictTok, err = oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
			OwnerID:        10,
			HostID:         100,
			HerdrSocket:    herdrSock,
			HerdrWorkspace: "w1",
			Pane:           "w1:p22",
		})
		if err != nil {
			t.Fatal(err)
		}
		strictRaw, err = base64.RawURLEncoding.Strict().DecodeString(strictTok)
		if err != nil || len(strictRaw)%3 == 0 {
			t.Fatalf("failed to obtain non-multiple-of-3 token: len=%d err=%v", len(strictRaw), err)
		}
	}
	const rawURLAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	lastIdx := strings.IndexByte(rawURLAlphabet, strictTok[len(strictTok)-1])
	if lastIdx < 0 {
		t.Fatalf("unexpected base64 char %q", strictTok[len(strictTok)-1])
	}
	nonCanonicalTok := strictTok[:len(strictTok)-1] + string(rawURLAlphabet[lastIdx^1])
	if nonCanonicalTok == strictTok {
		t.Fatal("failed to construct distinct non-canonical token")
	}
	// Sanity check: non-strict decoder accepts it as the exact same bytes, proving Strict() is what rejects it.
	if decNonStrict, derr := base64.RawURLEncoding.DecodeString(nonCanonicalTok); derr != nil || !bytes.Equal(decNonStrict, strictRaw) {
		t.Fatalf("expected non-strict decoder to accept %q as same bytes, got err=%v", nonCanonicalTok, derr)
	}
	if _, ok := newSrv.permHooks.verifyLaunchToken(nonCanonicalTok); ok {
		t.Fatalf("verifyLaunchToken accepted non-canonical base64 encoding %q", nonCanonicalTok)
	}
	if _, ok := newSrv.permHooks.lookupLaunch(nonCanonicalTok); ok {
		t.Fatalf("lookupLaunch accepted non-canonical base64 encoding %q", nonCanonicalTok)
	}
	newSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-bad-non-canonical-b64",
		LaunchToken: nonCanonicalTok,
		SessionID:   "44444444-4444-4444-4444-444444444444",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	if _, found := newSrv.permHooks.lookup(10, 100, "req-bad-non-canonical-b64"); found {
		t.Fatal("non-canonical base64 token was accepted instead of ignored")
	}

	// 4. Tampered payload, tampered MAC, unknown version (even with valid MAC), and wrong secret are all ignored.
	rawBytes, err := base64.RawURLEncoding.DecodeString(tmuxIDTok)
	if err != nil {
		t.Fatal(err)
	}
	tamperPayload := append([]byte(nil), rawBytes...)
	tamperPayload[3] ^= 0x01
	tamperPayloadTok := base64.RawURLEncoding.EncodeToString(tamperPayload)

	tamperMAC := append([]byte(nil), rawBytes...)
	tamperMAC[len(tamperMAC)-1] ^= 0x80
	tamperMACTok := base64.RawURLEncoding.EncodeToString(tamperMAC)

	// Unknown version with a valid MAC under v1 must still fail closed.
	unknownVerBody := append([]byte{99}, rawBytes[1:len(rawBytes)-32]...)
	unknownVerTag, err := v1.SignMAC(permLaunchTokenPurpose, unknownVerBody)
	if err != nil {
		t.Fatal(err)
	}
	unknownVerTok := base64.RawURLEncoding.EncodeToString(append(unknownVerBody, unknownVerTag...))

	// Token minted under a different gateway secret must fail closed on newSrv.
	otherSecretSrv := &Server{permHooks: permHookStore{signer: vOther}}
	wrongSecretTok, err := otherSecretSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       10,
		HostID:        100,
		TmuxSocket:    "/tmp/tmux-1000/default",
		TmuxSessionID: "$17",
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, badTok := range map[string]string{
		"tampered-payload": tamperPayloadTok,
		"tampered-mac":     tamperMACTok,
		"unknown-version":  unknownVerTok,
		"wrong-secret":     wrongSecretTok,
	} {
		reqID := "req-bad-" + name
		newSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
			ID:          reqID,
			LaunchToken: badTok,
			SessionID:   "44444444-4444-4444-4444-444444444444",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"evil"}`),
			CreatedAtMs: time.Now().UnixMilli(),
			ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
		})
		if _, found := newSrv.permHooks.lookup(10, 100, reqID); found {
			t.Fatalf("%s token was accepted instead of ignored", name)
		}
	}

	// 5. Valid token for another owner or host is ignored when delivered on refs for (10, 100).
	otherOwnerTok, _ := oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID: 99, HostID: 100, TmuxSessionID: "$17", TmuxSocket: "/tmp/tmux-1000/default",
	})
	otherHostTok, _ := oldSrv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID: 10, HostID: 999, TmuxSessionID: "$17", TmuxSocket: "/tmp/tmux-1000/default",
	})
	for name, foreignTok := range map[string]string{"other-owner": otherOwnerTok, "other-host": otherHostTok} {
		reqID := "req-foreign-" + name
		newSrv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
			ID:          reqID,
			LaunchToken: foreignTok,
			SessionID:   "55555555-5555-5555-5555-555555555555",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls"}`),
			CreatedAtMs: time.Now().UnixMilli(),
			ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
		})
		if _, found := newSrv.permHooks.lookup(10, 100, reqID); found {
			t.Fatalf("%s token leaked into (10, 100)", name)
		}
		if _, found := newSrv.permHooks.lookup(99, 100, reqID); found {
			t.Fatalf("%s token stored for unattached ref (99, 100)", name)
		}
		if _, found := newSrv.permHooks.lookup(10, 999, reqID); found {
			t.Fatalf("%s token stored for unattached ref (10, 999)", name)
		}
	}
}

func TestPermissionHerdrTokenSurvivesGatewayRestore(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	const herdrSock = "/tmp/herdr-restore-default.sock"
	const herdrDir = "/tmp/herdr-restore-default"
	list := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"` + herdrSock + `","session_dir":"` + herdrDir + `"}]}`
	_, rawHostID := pickerHost(t, h, admin, false, "password", list)
	hostID := int64(rawHostID)

	openResp := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr", "name": ""},
	})
	mustStatus(t, openResp, 201, "open herdr session")
	oldSessID := openResp.json()["id"].(string)
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Mint the signed Herdr launch token before gateway restart (bound to herdr socket + workspace + pane).
	launchTok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:        adminID,
		HostID:         hostID,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p2",
	})
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}

	// Wait for watchHerdr to discover and persist the remote herdr identity on open_tabs
	// before simulating a gateway restart (matching normal runtime after initial attach).
	initDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(initDeadline) {
		tabs := h.tabs()
		if len(tabs) == 1 && tabs[0].RemoteID == herdrDir && tabs[0].RemoteServer == herdrSock {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Simulate full gateway restart + tab restoration: restored Herdr tab keeps its pre-restart Corral web session ID.
	h.restart()
	h.restoreNow(h.kept())
	if got := h.restored()["default"]; got != "restored" {
		t.Fatalf("herdr restore outcome = %q, want restored", got)
	}
	tabs := h.tabs()
	if len(tabs) != 1 {
		t.Fatalf("expected 1 restored tab, got %+v", tabs)
	}
	restoredID := tabs[0].SessionID
	if restoredID != oldSessID {
		t.Fatalf("expected restored herdr tab to keep web session id, old=%q restored=%q", oldSessID, restoredID)
	}
	restoredSess, err := h.srv.terms.Get(adminID, restoredID)
	if err != nil {
		t.Fatalf("terms.Get restored session %q: %v", restoredID, err)
	}
	// Wait for watchHerdr to bind the restored session's herdr identity (socket_path) from discovery.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sock, _ := restoredSess.CurrentHerdrIdentity()
		if sock == herdrSock || h.srv.herdrSocks.get(restoredID) == herdrSock {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sock, _ := restoredSess.CurrentHerdrIdentity(); sock != herdrSock && h.srv.herdrSocks.get(restoredID) != herdrSock {
		t.Fatalf("restored herdr session did not bind socket %q (identity=%q, herdrSocks=%q)", herdrSock, sock, h.srv.herdrSocks.get(restoredID))
	}

	// Deliver a PermissionRequest carrying the pre-restart token on the NEW gateway instance (empty launches cache).
	refs := []gw.HostUserRef{{UserID: adminID, HostID: hostID}}
	req := proto.PermissionRequestInfo{
		ID:          "req-herdr-restored-1",
		LaunchToken: launchTok,
		SessionID:   "66666666-6666-6666-6666-666666666666",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo restored"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	h.srv.onCorraldPermissionRequest(refs, req)

	// Card MUST route to the restored tab (under restoredID == oldSessID) for pane w1:p2, and NOT for wrong pane w1:p3.
	var ans convoAnswer
	h.srv.attachConversationPermission(restoredSess, "w1:p2", &convoState{agent: "claude"}, &ans)
	if ans.PermissionRequest == nil || ans.PermissionRequest.ID != "req-herdr-restored-1" {
		t.Fatalf("restored herdr tab (%s) did not receive card: %+v", restoredID, ans.PermissionRequest)
	}
	var ansWrongPane convoAnswer
	h.srv.attachConversationPermission(restoredSess, "w1:p3", &convoState{agent: "claude"}, &ansWrongPane)
	if ansWrongPane.PermissionRequest != nil {
		t.Fatalf("restored herdr tab leaked card to wrong pane w1:p3: %+v", ansWrongPane.PermissionRequest)
	}

	// Authorization check via HTTP endpoint on restoredID passes (returns 409 hook_unavailable since test harness
	// has no corrald attached, proving authorization succeeded instead of 404 not_found).
	resp := admin.do("POST", "/api/sessions/"+restoredID+"/conversation/permission", map[string]any{
		"request_id": "req-herdr-restored-1",
		"pane":       "w1:p2",
		"behavior":   "allow",
	})
	mustStatus(t, resp, http.StatusConflict, "restored herdr tab authorized to answer")
	if gotErr := resp.json()["error"]; gotErr != "hook_unavailable" {
		t.Fatalf("expected hook_unavailable after authorization on restored tab, got %v", resp.json())
	}
	// Wrong pane on the restored tab still fails closed with 404.
	respWrong := admin.do("POST", "/api/sessions/"+restoredID+"/conversation/permission", map[string]any{
		"request_id": "req-herdr-restored-1",
		"pane":       "w1:p3",
		"behavior":   "allow",
	})
	mustStatus(t, respWrong, http.StatusNotFound, "wrong pane on restored herdr tab refused")
}

// Covers the path where the Corral web session ID genuinely must change across
// a gateway restart (e.g. a browser reopens the Herdr session before restore
// runs, taking over the persisted open_tabs record and receiving a new random
// web session ID): pre-restart Herdr permission launch tokens still route and
// authorize against the new session ID.
func TestPermissionHerdrTokenSurvivesGatewayRestoreWithNewWebSessionID(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	const herdrSock = "/tmp/herdr-restore-takeover.sock"
	const herdrDir = "/tmp/herdr-restore-takeover"
	list := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"` + herdrSock + `","session_dir":"` + herdrDir + `"}]}`
	_, rawHostID := pickerHost(t, h, admin, false, "password", list)
	hostID := int64(rawHostID)

	openResp := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr", "name": ""},
	})
	mustStatus(t, openResp, 201, "open herdr session")
	oldSessID := openResp.json()["id"].(string)
	adminID := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	launchTok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:        adminID,
		HostID:         hostID,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p2",
	})
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}

	// Simulate gateway restart where the persisted open_tabs record was cleared
	// (e.g. stale/expired or explicit close) so reopening the Herdr session
	// genuinely mints a brand-new web session ID.
	h.restart()
	if err := h.store.ClearTabs(context.Background()); err != nil {
		t.Fatalf("ClearTabs: %v", err)
	}
	reopenResp := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr", "name": ""},
	})
	mustStatus(t, reopenResp, 201, "reopen herdr session with new id")
	newSessID := reopenResp.json()["id"].(string)
	if newSessID == "" || newSessID == oldSessID {
		t.Fatalf("expected reopen after cleared open_tabs to mint a new web session id, old=%q new=%q", oldSessID, newSessID)
	}
	reopenedSess, err := h.srv.terms.Get(adminID, newSessID)
	if err != nil {
		t.Fatalf("terms.Get reopened session %q: %v", newSessID, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sock, _ := reopenedSess.CurrentHerdrIdentity()
		if sock == herdrSock || h.srv.herdrSocks.get(newSessID) == herdrSock {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sock, _ := reopenedSess.CurrentHerdrIdentity(); sock != herdrSock && h.srv.herdrSocks.get(newSessID) != herdrSock {
		t.Fatalf("reopened herdr session did not bind socket %q (identity=%q, herdrSocks=%q)", herdrSock, sock, h.srv.herdrSocks.get(newSessID))
	}

	refs := []gw.HostUserRef{{UserID: adminID, HostID: hostID}}
	req := proto.PermissionRequestInfo{
		ID:          "req-herdr-takeover-1",
		LaunchToken: launchTok,
		SessionID:   "77777777-7777-7777-7777-777777777777",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo takeover"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	}
	h.srv.onCorraldPermissionRequest(refs, req)

	var ans convoAnswer
	h.srv.attachConversationPermission(reopenedSess, "w1:p2", &convoState{agent: "claude"}, &ans)
	if ans.PermissionRequest == nil || ans.PermissionRequest.ID != "req-herdr-takeover-1" {
		t.Fatalf("reopened herdr tab (%s) did not receive card: %+v", newSessID, ans.PermissionRequest)
	}
	resp := admin.do("POST", "/api/sessions/"+newSessID+"/conversation/permission", map[string]any{
		"request_id": "req-herdr-takeover-1",
		"pane":       "w1:p2",
		"behavior":   "allow",
	})
	mustStatus(t, resp, http.StatusConflict, "reopened herdr tab authorized to answer")
	if gotErr := resp.json()["error"]; gotErr != "hook_unavailable" {
		t.Fatalf("expected hook_unavailable after authorization on reopened tab, got %v", resp.json())
	}
}

func TestPermissionHookSubagentSettingsAndLaunchFlag(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Default value is 30 seconds before any setting is saved.
	if got := h.srv.subagentPermHoldSeconds(context.Background(), uid); got != 30 {
		t.Fatalf("default subagentPermHoldSeconds = %d, want 30", got)
	}

	patch := func(seq int, val any) resp {
		return admin.do("PATCH", "/api/me/settings", map[string]any{
			"user":   uid,
			"writer": "subperm-test",
			"seq":    seq,
			"set":    map[string]any{"subagentPermHold": val},
		})
	}

	// All allowed choices round-trip cleanly through PATCH + GET + server reader.
	seq := 1
	for _, want := range []int{0, 15, 30, 60, 120, 300, 600} {
		mustStatus(t, patch(seq, want), http.StatusOK, "valid subagentPermHold")
		seq++
		gotJSON := admin.do("GET", "/api/me/settings", nil).json()
		if gotJSON["subagentPermHold"] != float64(want) {
			t.Fatalf("GET /api/me/settings subagentPermHold = %v, want %d", gotJSON["subagentPermHold"], want)
		}
		if got := h.srv.subagentPermHoldSeconds(context.Background(), uid); got != want {
			t.Fatalf("subagentPermHoldSeconds = %d, want %d", got, want)
		}
	}

	// Invalid values are rejected with 400.
	for _, bad := range []any{-1, 10, 45, 900, "30", true} {
		if r := patch(seq, bad); r.Status != http.StatusBadRequest {
			t.Fatalf("subagentPermHold=%v status=%d, want 400", bad, r.Status)
		}
		seq++
	}

	// Gateway passes --subagent-hold ONLY when corrald advertises permission_hook_subagent.
	tok := "abcdefghijklmnopqrstuvwxyz012345"
	withoutCap := agentArgs("claude", agentStart{
		claudeVersion:        "2.1.334",
		permHookBin:          "/home/u/.local/lib/corral/corrald",
		permHookSocket:       "/run/user/1000/corrald.sock",
		permHookLaunch:       tok,
		permHookSubagent:     false,
		permHookSubagentHold: 60,
	})
	joinedWithout := strings.Join(withoutCap, " ")
	if strings.Contains(joinedWithout, "--subagent-hold") {
		t.Fatalf("agentArgs passed --subagent-hold without permission_hook_subagent capability: %s", joinedWithout)
	}
	if !strings.Contains(joinedWithout, "hook permission-request") {
		t.Fatalf("agentArgs missing base hook command: %s", joinedWithout)
	}

	withCap := agentArgs("claude", agentStart{
		claudeVersion:        "2.1.334",
		permHookBin:          "/home/u/.local/lib/corral/corrald",
		permHookSocket:       "/run/user/1000/corrald.sock",
		permHookLaunch:       tok,
		permHookSubagent:     true,
		permHookSubagentHold: 120,
	})
	joinedWith := strings.Join(withCap, " ")
	if !strings.Contains(joinedWith, "--subagent-hold 120") {
		t.Fatalf("agentArgs missing --subagent-hold 120 when capability advertised: %s", joinedWith)
	}

	withZero := agentArgs("claude", agentStart{
		claudeVersion:        "2.1.334",
		permHookBin:          "/home/u/.local/lib/corral/corrald",
		permHookSocket:       "/run/user/1000/corrald.sock",
		permHookLaunch:       tok,
		permHookSubagent:     true,
		permHookSubagentHold: 0,
	})
	joinedZero := strings.Join(withZero, " ")
	if !strings.Contains(joinedZero, "--subagent-hold 0") {
		t.Fatalf("agentArgs missing --subagent-hold 0 when hold is 0: %s", joinedZero)
	}
}

func TestPermissionHookSubagentMultiCardAndSubThread(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var storeObj permHookStore
	storeObj.signer = testPermVault(t, 0x33)
	storeObj.nowFn = func() time.Time { return now }

	tgt := permLaunchTarget{
		OwnerID:        1,
		HostID:         2,
		HerdrSocket:    "/tmp/h-sub.sock",
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
		CreatedAt:      now,
	}
	tok, err := storeObj.mintLaunchToken(tgt)
	if err != nil {
		t.Fatal(err)
	}

	// Register two concurrent subagent requests out of ID order (arrival order: req-b then req-a).
	storeObj.upsertRequest(1, 2, proto.PermissionRequestInfo{
		ID:          "req-b",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		AgentID:     "sub-111",
		AgentType:   "Explore",
		CreatedAtMs: now.UnixMilli(),
		ExpiresAtMs: now.Add(30 * time.Second).UnixMilli(),
	}, tgt)
	now = now.Add(2 * time.Second)
	storeObj.upsertRequest(1, 2, proto.PermissionRequestInfo{
		ID:          "req-a",
		LaunchToken: tok,
		ToolName:    "AskUserQuestion",
		ToolInput:   json.RawMessage(`{"questions":[{"question":"Proceed?"}]}`),
		AgentID:     "sub-222",
		AgentType:   "general-purpose",
		CreatedAtMs: now.UnixMilli(),
		ExpiresAtMs: now.Add(30 * time.Second).UnixMilli(),
	}, tgt)

	ctx := herdrPermCtx(1, 2, "sess-1", "/tmp/h-sub.sock", "w1", "w1:p1")

	// Parent conversation sees both cards ordered by arrival (req-b first, req-a second).
	parentReqs, _ := storeObj.matchAllForConversation(ctx, "claude", "")
	if len(parentReqs) != 2 || parentReqs[0].ID != "req-b" || parentReqs[1].ID != "req-a" {
		t.Fatalf("parentReqs = %+v, want [req-b, req-a]", parentReqs)
	}
	if parentReqs[0].AgentType != "Explore" || parentReqs[0].RemainingMs == nil || *parentReqs[0].RemainingMs != 28000 {
		t.Fatalf("req-b metadata/remaining = %+v", parentReqs[0])
	}

	// Subagent sub-222 thread sees ONLY its own card (req-a).
	subReqs, _ := storeObj.matchAllForConversation(ctx, "claude", "sub-222")
	if len(subReqs) != 1 || subReqs[0].ID != "req-a" || subReqs[0].AgentID != "sub-222" {
		t.Fatalf("sub-222 reqs = %+v, want [req-a]", subReqs)
	}
	// Unrelated subagent thread sees none.
	otherReqs, _ := storeObj.matchAllForConversation(ctx, "claude", "sub-999")
	if len(otherReqs) != 0 {
		t.Fatalf("sub-999 reqs = %+v, want empty", otherReqs)
	}
}

func TestPermissionHookSubagentNotificationOnRegistration(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "subnotify-host", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, hr, 201, "create host")
	hostID := int64(hr.json()["id"].(float64))

	var (
		mu    sync.Mutex
		notes []notify.Note
		gotCh = make(chan notify.Note, 8)
	)
	setSendAlertHook(t, func(userID int64, note notify.Note) bool {
		if userID != uid {
			return false
		}
		mu.Lock()
		notes = append(notes, note)
		mu.Unlock()
		gotCh <- note
		return true
	})

	tgt := permLaunchTarget{
		OwnerID:        uid,
		HostID:         hostID,
		HerdrSocket:    "/tmp/h-notify.sock",
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
		CreatedAt:      time.Now(),
	}
	tok, err := h.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatal(err)
	}
	refs := []gw.HostUserRef{{UserID: uid, HostID: hostID}}

	// 1. Main-agent request does NOT fire the subagent registration notification.
	h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-main-no-notify",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(10 * time.Minute).UnixMilli(),
	})
	select {
	case n := <-gotCh:
		t.Fatalf("unexpected notification for main-agent request: %+v", n)
	case <-time.After(120 * time.Millisecond):
	}

	// 2. Subagent tool approval fires notification with quick-reply actions (1=Allow, 2=Deny).
	subReq := proto.PermissionRequestInfo{
		ID:          "req-sub-notify-1",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"git status"}`),
		AgentID:     "sub-abc",
		AgentType:   "Explore",
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(30 * time.Second).UnixMilli(),
	}
	h.srv.onCorraldPermissionRequest(refs, subReq)
	var n1 notify.Note
	select {
	case n1 = <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subagent registration notification")
	}
	if !n1.Subagent || n1.Kind != "needs" || n1.SummaryKind != notify.SummaryNeeds {
		t.Fatalf("unexpected subagent note metadata: %+v", n1)
	}
	if !strings.Contains(n1.Title, "Explore") || !strings.Contains(n1.Body, "git status") {
		t.Fatalf("subagent note missing agent_type or command: title=%q body=%q", n1.Title, n1.Body)
	}
	if len(n1.Actions) != 0 || n1.Answer != "" {
		t.Fatalf("subagent Bash approval must not carry quick-reply buttons or answer token, got actions=%+v answer=%q", n1.Actions, n1.Answer)
	}

	// Duplicate event for the same req ID must NOT re-notify.
	h.srv.onCorraldPermissionRequest(refs, subReq)
	select {
	case dup := <-gotCh:
		t.Fatalf("duplicate notification sent on replay: %+v", dup)
	case <-time.After(120 * time.Millisecond):
	}

	// 3. Subagent AskUserQuestion fires notification WITHOUT quick-reply actions (tapping opens conversation).
	h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-sub-notify-q",
		LaunchToken: tok,
		ToolName:    "AskUserQuestion",
		ToolInput:   json.RawMessage(`{"questions":[{"question":"Which database engine?"}]}`),
		AgentID:     "sub-def",
		AgentType:   "Plan",
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(30 * time.Second).UnixMilli(),
	})
	var n2 notify.Note
	select {
	case n2 = <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subagent question notification")
	}
	if len(n2.Actions) != 0 || n2.Answer != "" {
		t.Fatalf("AskUserQuestion notification should not carry quick-reply buttons: actions=%+v answer=%q", n2.Actions, n2.Answer)
	}
	if !strings.Contains(n2.Body, "Which database engine?") {
		t.Fatalf("question text missing from body: %q", n2.Body)
	}

	// 4. Respects user notification settings: notifySubagents="off" suppresses notification.
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user":   uid,
		"writer": "subnotify-test",
		"seq":    1,
		"set":    map[string]any{"notifySubagents": "off"},
	}), http.StatusOK, "disable subagent notifications")
	h.srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "req-sub-notify-off",
		LaunchToken: tok,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"ls"}`),
		AgentID:     "sub-ghi",
		AgentType:   "Explore",
		CreatedAtMs: time.Now().UnixMilli(),
		ExpiresAtMs: time.Now().Add(30 * time.Second).UnixMilli(),
	})
	select {
	case sup := <-gotCh:
		t.Fatalf("notification sent despite notifySubagents=off: %+v", sup)
	case <-time.After(150 * time.Millisecond):
	}
}

func makeSubagentTestScreen(cmd, agentType string) string {
	head := " Bash command"
	if agentType != "" {
		head = " Bash command · from the " + agentType + " agent"
	}
	return strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		head,
		" Tip: auto mode handles these prompts for you",
		" Sub marker",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" " + cmd,
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
}

func TestPermHookStoreReleasedSubagentLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	st := &permHookStore{
		signer: testPermVault(t, 0x77),
		nowFn:  func() time.Time { return now },
	}
	tgtA := permLaunchTarget{
		OwnerID:        1,
		HostID:         10,
		HerdrSocket:    "/run/user/1000/herdr.sock",
		HerdrWorkspace: "w1",
		Pane:           "p1",
	}
	tokA, err := st.mintLaunchToken(tgtA)
	if err != nil {
		t.Fatal(err)
	}
	tgtB := permLaunchTarget{
		OwnerID:        1,
		HostID:         10,
		HerdrSocket:    "/run/user/1000/herdr.sock",
		HerdrWorkspace: "w1",
		Pane:           "p2",
	}
	tokB, err := st.mintLaunchToken(tgtB)
	if err != nil {
		t.Fatal(err)
	}
	ctxA := herdrPermCtx(1, 10, "web-a", tgtA.HerdrSocket, tgtA.HerdrWorkspace, tgtA.Pane)
	ctxB := herdrPermCtx(1, 10, "web-b", tgtB.HerdrSocket, tgtB.HerdrWorkspace, tgtB.Pane)

	cmd := "touch /home/alice/ccprobe/sub-approved"
	semSub, ok := convo.ParseClaudePromptSemantic(makeSubagentTestScreen(cmd, "general-purpose"))
	if !ok {
		t.Fatal("failed to parse subagent screen")
	}
	semMain, ok := convo.ParseClaudePromptSemantic(makeSubagentTestScreen(cmd, ""))
	if !ok {
		t.Fatal("failed to parse main screen")
	}

	// 1. Release via to_terminal -> matches uniquely on pane A, NOT pane B, NOT main-agent dialog.
	st.upsertRequest(1, 10, proto.PermissionRequestInfo{
		ID:          "rel-1",
		LaunchToken: tokA,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":%q}`, cmd)),
		AgentID:     "sub-1",
		AgentType:   "general-purpose",
	}, tgtA)
	st.markResolved(1, 10, proto.PermissionResolvedEventData{
		ID:          "rel-1",
		LaunchToken: tokA,
		ToolName:    "Bash",
		AgentID:     "sub-1",
		AgentType:   "general-purpose",
		Reason:      proto.PermissionReasonToTerminal,
	}, tgtA)

	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceOK || m.ID != "subperm:rel-1" {
		t.Fatalf("match on pane A = %+v, want OK/subperm:rel-1", m)
	}
	if m := st.matchReleasedSubagent(ctxB, semSub); m.Status != convo.InstanceNotFound {
		t.Fatalf("match on other pane B must fail closed, got %+v", m)
	}
	if m := st.matchReleasedSubagent(ctxA, semMain); m.Status != convo.InstanceNotFound {
		t.Fatalf("main-agent dialog must not match released subagent record, got %+v", m)
	}

	// 2. Consuming once blocks reuse AND a late duplicate to_terminal event must not resurrect it.
	if !st.consumeReleasedSubagent(1, 10, "rel-1") {
		t.Fatal("expected consumeReleasedSubagent to return true")
	}
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceNotFound {
		t.Fatalf("consumed record must not match, got %+v", m)
	}
	st.markResolved(1, 10, proto.PermissionResolvedEventData{
		ID:          "rel-1",
		LaunchToken: tokA,
		ToolName:    "Bash",
		AgentID:     "sub-1",
		AgentType:   "general-purpose",
		Reason:      proto.PermissionReasonToTerminal,
	}, tgtA)
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceNotFound {
		t.Fatalf("late duplicate resolved event resurrected consumed record: %+v", m)
	}

	// 3. Release via timeout -> accepted; non-release end reason (closed/corral) drops it.
	st.upsertRequest(1, 10, proto.PermissionRequestInfo{
		ID:          "rel-timeout",
		LaunchToken: tokA,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":%q}`, cmd)),
		AgentID:     "sub-2",
		AgentType:   "general-purpose",
	}, tgtA)
	st.markResolved(1, 10, proto.PermissionResolvedEventData{
		ID:          "rel-timeout",
		LaunchToken: tokA,
		Reason:      proto.PermissionReasonTimeout,
	}, tgtA)
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceOK || m.ID != "subperm:rel-timeout" {
		t.Fatalf("timeout release match = %+v, want OK/subperm:rel-timeout", m)
	}
	st.markResolved(1, 10, proto.PermissionResolvedEventData{
		ID:          "rel-timeout",
		LaunchToken: tokA,
		Reason:      proto.PermissionReasonClosed,
	}, tgtA)
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceNotFound {
		t.Fatalf("ended request must be dropped, got %+v", m)
	}

	// 4. Two released requests with the same command -> refused as ambiguous.
	for _, id := range []string{"dup-1", "dup-2"} {
		st.upsertRequest(1, 10, proto.PermissionRequestInfo{
			ID:          id,
			LaunchToken: tokA,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":%q}`, cmd)),
			AgentID:     "sub-" + id,
			AgentType:   "general-purpose",
		}, tgtA)
		st.markResolved(1, 10, proto.PermissionResolvedEventData{
			ID:          id,
			LaunchToken: tokA,
			Reason:      proto.PermissionReasonTimeout,
		}, tgtA)
	}
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceAmbiguous || len(m.Candidates) != 2 {
		t.Fatalf("two identical released requests must be ambiguous, got %+v", m)
	}

	// 5. Expiry (> 15 minutes) -> refused.
	now = now.Add(16 * time.Minute)
	if m := st.matchReleasedSubagent(ctxA, semSub); m.Status != convo.InstanceNotFound {
		t.Fatalf("expired records must not match, got %+v", m)
	}

	// 6. Per-agent 32-record cap evicts oldest for pane A without evicting pane B's record.
	st.upsertRequest(1, 10, proto.PermissionRequestInfo{
		ID:          "pane-b-keep",
		LaunchToken: tokB,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo keep-b"}`),
		AgentID:     "sub-b",
		AgentType:   "general-purpose",
	}, tgtB)
	st.markResolved(1, 10, proto.PermissionResolvedEventData{
		ID:          "pane-b-keep",
		LaunchToken: tokB,
		Reason:      proto.PermissionReasonToTerminal,
	}, tgtB)
	for i := 0; i < maxReleasedSubagentPerAgent+5; i++ {
		now = now.Add(time.Second)
		id := fmt.Sprintf("cap-%02d", i)
		st.upsertRequest(1, 10, proto.PermissionRequestInfo{
			ID:          id,
			LaunchToken: tokA,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":"echo cap-%02d"}`, i)),
			AgentID:     "sub-cap",
			AgentType:   "general-purpose",
		}, tgtA)
		st.markResolved(1, 10, proto.PermissionResolvedEventData{
			ID:          id,
			LaunchToken: tokA,
			Reason:      proto.PermissionReasonTimeout,
		}, tgtA)
	}
	semOldest, _ := convo.ParseClaudePromptSemantic(makeSubagentTestScreen("echo cap-00", "general-purpose"))
	semNewest, _ := convo.ParseClaudePromptSemantic(makeSubagentTestScreen(fmt.Sprintf("echo cap-%02d", maxReleasedSubagentPerAgent+4), "general-purpose"))
	semKeepB, _ := convo.ParseClaudePromptSemantic(makeSubagentTestScreen("echo keep-b", "general-purpose"))
	if m := st.matchReleasedSubagent(ctxA, semOldest); m.Status != convo.InstanceNotFound {
		t.Fatalf("oldest over-cap record should be evicted, got %+v", m)
	}
	if m := st.matchReleasedSubagent(ctxA, semNewest); m.Status != convo.InstanceOK {
		t.Fatalf("newest record should remain active, got %+v", m)
	}
	if m := st.matchReleasedSubagent(ctxB, semKeepB); m.Status != convo.InstanceOK || m.ID != "subperm:pane-b-keep" {
		t.Fatalf("pane A cap must not evict pane B record, got %+v", m)
	}
}

func TestReleasedSubagentScreenReplyHTTP(t *testing.T) {
	sid := "11111111-1111-4111-8111-111111111111"
	subCmd := "touch /home/alice/ccprobe/sub-approved"
	var (
		paneSendCalls atomic.Int32
		lastGateMu    sync.Mutex
		lastGate      string
		mainLogMu     sync.Mutex
		mainLogBytes  []byte
	)
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			out := "tmux=%0 99 /dev/pts/1\x00" +
				"panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=/tmp/fake-main.jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(out)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			var p proto.PaneSendParams
			_ = json.Unmarshal(req.Params, &p)
			lastGateMu.Lock()
			lastGate = p.Gate
			lastGateMu.Unlock()
			paneSendCalls.Add(1)
			resBytes, _ := json.Marshal(proto.PaneSendResult{
				Exit:          0,
				KeysSent:      len(p.Keys),
				ParserVersion: convo.PromptSemanticVersion,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "tail -c") {
				mainLogMu.Lock()
				data := append([]byte(nil), mainLogBytes...)
				mainLogMu.Unlock()
				if len(data) > 0 {
					_, _ = ch.Write(data)
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	sess := env.sess
	sess.Persistence = "tmux"
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{
		signer: testPermVault(t, 0x88),
		nowFn:  nowFn,
	}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
		t.Fatal(err)
	}

	tgt := permLaunchTarget{
		OwnerID:       env.userID,
		HostID:        env.hostID,
		TmuxSessionID: "$0",
		TmuxPane:      "%0",
	}
	tok, err := env.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatal(err)
	}

	releaseSub := func(id, cmd, agentType, reason string) {
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID:          id,
			LaunchToken: tok,
			SessionID:   sid,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":%q}`, cmd)),
			AgentID:     "sub-" + id,
			AgentType:   agentType,
		}, tgt)
		env.srv.permHooks.markResolved(env.userID, env.hostID, proto.PermissionResolvedEventData{
			ID:          id,
			LaunchToken: tok,
			SessionID:   sid,
			ToolName:    "Bash",
			AgentID:     "sub-" + id,
			AgentType:   agentType,
			Reason:      reason,
		}, tgt)
	}

	user := &store.User{ID: env.userID, Username: "alice", Role: "admin"}
	rememberScreen := func(rawScreen string) (string, convo.ClaudeInstanceMatch) {
		t.Helper()
		_, dig, _ := screenOf([]byte(rawScreen))
		sem, ok := convo.ParseClaudePromptSemantic(rawScreen)
		if !ok {
			t.Fatalf("screen failed to parse:\n%s", rawScreen)
		}
		match, relID := env.srv.resolveClaudeScreenInstance(context.Background(), sess, "%0", "/tmp/fake-main.jsonl", sem)
		env.srv.semScreens.remember(semScreenKey(sess.ID, "%0", dig), semScreenEntry{
			sem:                sem,
			instanceID:         match.ID,
			instanceStatus:     match.Status,
			releasedSubagentID: relID,
			logPath:            "/tmp/fake-main.jsonl",
		})
		return dig, match
	}

	postReply := func(dig, instID string) (int, map[string]any) {
		t.Helper()
		payload := map[string]any{
			"pane":    "%0",
			"pid":     100,
			"start":   200,
			"session": sid,
			"digest":  dig,
			"keys":    []string{"enter"},
			"choice":  "1. Yes",
		}
		if instID != "" {
			payload["instance_id"] = instID
		}
		body, _ := json.Marshal(payload)
		r := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/reply", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("id", sess.ID)
		ctx := context.WithValue(context.WithValue(r.Context(), userKey, user), loginKey, loginHash)
		r = r.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, r, "reply")
		time.Sleep(30 * time.Millisecond) // let async answer-turn release complete
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 1. Release -> screen reply accepted (200 ok) and sends sem: gate with subperm:<id>.
	releaseSub("req-sub-1", subCmd, "general-purpose", proto.PermissionReasonToTerminal)
	subScreen := makeSubagentTestScreen(subCmd, "general-purpose")
	dig1, m1 := rememberScreen(subScreen)
	if m1.Status != convo.InstanceOK || m1.ID != "subperm:req-sub-1" {
		t.Fatalf("screen resolve after release = %+v, want OK/subperm:req-sub-1", m1)
	}
	code, resp := postReply(dig1, m1.ID)
	if code != http.StatusOK {
		t.Fatalf("released subagent screen reply status=%d body=%+v, want 200", code, resp)
	}
	if paneSendCalls.Load() != 1 {
		t.Fatalf("paneSendCalls = %d, want 1", paneSendCalls.Load())
	}
	lastGateMu.Lock()
	gotGate := lastGate
	lastGateMu.Unlock()
	if !strings.Contains(gotGate, ":"+hex.EncodeToString([]byte("subperm:req-sub-1"))+":") {
		t.Fatalf("expected sem gate to carry subperm:req-sub-1, got %q", gotGate)
	}

	// 2. Consumed record -> subsequent reply refused with 409 cannot_verify (instance_not_found).
	// Use a freshly ticked screen digest so dedup doesn't mask the instance check.
	subScreen2 := subScreen + "\n  Opus 5.5·H | Ctx 148.0K | $3.55 (35m)"
	dig2, m2 := rememberScreen(subScreen2)
	if m2.Status != convo.InstanceNotFound {
		t.Fatalf("consumed record must yield InstanceNotFound on screen read, got %+v", m2)
	}
	code, resp = postReply(dig2, "")
	extra, _ := resp["extra"].(map[string]any)
	if code != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "instance_not_found" {
		t.Fatalf("consumed record reply = (%d, %+v), want 409 cannot_verify/instance_not_found", code, resp)
	}
	if paneSendCalls.Load() != 1 {
		t.Fatalf("consumed record must not send keys: paneSendCalls=%d", paneSendCalls.Load())
	}

	// 3. Two released requests with the same command -> refused with 409 cannot_verify (multiple_candidates).
	releaseSub("req-dup-a", subCmd, "general-purpose", proto.PermissionReasonTimeout)
	releaseSub("req-dup-b", subCmd, "general-purpose", proto.PermissionReasonTimeout)
	subScreen3 := subScreen + "\n  Opus 5.5·H | Ctx 148.0K | $3.55 (36m)"
	dig3, m3 := rememberScreen(subScreen3)
	if m3.Status != convo.InstanceAmbiguous {
		t.Fatalf("duplicate released requests must yield InstanceAmbiguous, got %+v", m3)
	}
	code, resp = postReply(dig3, "")
	extra, _ = resp["extra"].(map[string]any)
	if code != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "multiple_candidates" {
		t.Fatalf("duplicate released requests reply = (%d, %+v), want 409 cannot_verify/multiple_candidates", code, resp)
	}
	if paneSendCalls.Load() != 1 {
		t.Fatalf("ambiguous released requests must not send keys: paneSendCalls=%d", paneSendCalls.Load())
	}

	// 4. Expired record (> 15 min) -> refused with 409 cannot_verify (instance_not_found).
	advance(16 * time.Minute)
	releaseSub("req-exp-1", subCmd, "general-purpose", proto.PermissionReasonToTerminal)
	// Screen read happens while record is still valid, then record expires before reply!
	subScreen4 := subScreen + "\n  Opus 5.5·H | Ctx 148.0K | $3.55 (37m)"
	dig4, m4 := rememberScreen(subScreen4)
	if m4.Status != convo.InstanceOK || m4.ID != "subperm:req-exp-1" {
		t.Fatalf("screen resolve before expiry = %+v, want OK", m4)
	}
	advance(16 * time.Minute)
	code, resp = postReply(dig4, m4.ID)
	extra, _ = resp["extra"].(map[string]any)
	if code != http.StatusConflict || resp["error"] != "cannot_verify" || extra["detail"] != "instance_not_found" {
		t.Fatalf("expired record reply = (%d, %+v), want 409 cannot_verify/instance_not_found", code, resp)
	}
	if paneSendCalls.Load() != 1 {
		t.Fatalf("expired record must not send keys: paneSendCalls=%d", paneSendCalls.Load())
	}

	// 5. Main-agent behaviour unchanged:
	// Even when a released subagent record exists for the same command, a main-agent
	// dialog (no "· from the ... agent") refuses when the main log has no pending
	// tool_use, and succeeds with the main log's tool_use ID when one is present.
	releaseSub("req-sub-active", subCmd, "general-purpose", proto.PermissionReasonToTerminal)
	mainScreen := makeSubagentTestScreen(subCmd, "")
	digMain1, mMain1 := rememberScreen(mainScreen)
	if mMain1.Status != convo.InstanceLogUnreadable && mMain1.Status != convo.InstanceNotFound {
		t.Fatalf("main-agent dialog with empty main log must not match subagent release, got %+v", mMain1)
	}
	code, resp = postReply(digMain1, "")
	if code != http.StatusConflict || resp["error"] != "cannot_verify" {
		t.Fatalf("main-agent without pending tool_use = (%d, %+v), want 409 cannot_verify", code, resp)
	}
	if paneSendCalls.Load() != 1 {
		t.Fatalf("main-agent without pending tool_use must not send keys: paneSendCalls=%d", paneSendCalls.Load())
	}

	// Now populate main JSONL log with a pending main-agent Bash tool_use -> accepted!
	mainLogMu.Lock()
	mainLogBytes = []byte(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_main_1","name":"Bash","input":{"command":%q}}]}}`+"\n", subCmd))
	mainLogMu.Unlock()
	mainScreen2 := mainScreen + "\n  Opus 5.5·H | Ctx 148.0K | $3.55 (38m)"
	digMain2, mMain2 := rememberScreen(mainScreen2)
	if mMain2.Status != convo.InstanceOK || mMain2.ID != "toolu_main_1" {
		t.Fatalf("main-agent screen resolve with pending log call = %+v, want OK/toolu_main_1", mMain2)
	}
	code, resp = postReply(digMain2, mMain2.ID)
	if code != http.StatusOK {
		t.Fatalf("main-agent screen reply = (%d, %+v), want 200", code, resp)
	}
	if paneSendCalls.Load() != 2 {
		t.Fatalf("expected main-agent reply to send keys: paneSendCalls=%d, want 2", paneSendCalls.Load())
	}
	lastGateMu.Lock()
	gotGate = lastGate
	lastGateMu.Unlock()
	if !strings.Contains(gotGate, ":"+hex.EncodeToString([]byte("toolu_main_1"))+":") {
		t.Fatalf("expected main-agent sem gate to carry toolu_main_1, got %q", gotGate)
	}
}
