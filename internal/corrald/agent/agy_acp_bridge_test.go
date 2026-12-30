//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func buildCorraldForAgentTest(t *testing.T) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(t.TempDir(), "corrald")
	cmd := exec.Command("go", "build", "-trimpath", "-o", outPath, "./cmd/corrald")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build corrald: %v\n%s", err, out)
	}
	return outPath
}

func writeFakeAgyForBridgeTest(t *testing.T, dir string) string {
	t.Helper()
	script := `#!/usr/bin/env python3
import json, os, sys

sid_val = os.environ.get("FAKE_AGY_SID", "aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb")
auth_expired = os.environ.get("FAKE_AGY_MID_AUTH", "") == "1"

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

active_prompt_id = None
pending_id = None

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    if "id" in msg and "method" not in msg:
        if pending_id is not None and msg["id"] == pending_id:
            pending_id = None
            if active_prompt_id is not None:
                send({"jsonrpc": "2.0", "id": active_prompt_id, "result": {"stopReason": "end_turn"}})
                active_prompt_id = None
        continue

    method = msg.get("method", "")
    req_id = msg.get("id")
    params = msg.get("params") or {}

    if method == "initialize":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"protocolVersion": 1}})
    elif method == "session/new":
        send({
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "sessionId": sid_val,
                "models": {"currentModelId": "m1", "availableModels": [{"modelId": "m1", "name": "M1"}, {"modelId": "m2", "name": "M2"}]},
                "modes": {"currentModeId": "default", "availableModes": [{"id": "default", "name": "Default"}, {"id": "plan", "name": "Plan"}]},
                "configOptions": [{"id": "thought_level", "currentValue": "Medium", "options": [{"value": "Low", "name": "Low"}, {"value": "Medium", "name": "Medium"}, {"value": "High", "name": "High"}]}],
            },
        })
    elif method == "session/resume":
        auth_expired = False
        send({"jsonrpc": "2.0", "id": req_id, "result": {"sessionId": sid_val}})
    elif method == "session/set_model":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"currentModelId": params.get("modelId")}})
    elif method == "session/set_mode":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"currentModeId": params.get("modeId")}})
    elif method == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"configOptions": [{"id": "thought_level", "currentValue": params.get("value")}]}})
    elif method == "session/prompt":
        if auth_expired:
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32000, "message": "Token expired"}})
            continue
        txt = (params.get("prompt") or [{}])[0].get("text", "")
        if txt == "ask_perm":
            active_prompt_id = req_id
            pending_id = 701
            send({
                "jsonrpc": "2.0",
                "id": pending_id,
                "method": "session/request_permission",
                "params": {
                    "sessionId": sid_val,
                    "toolCall": {"toolCallId": "call-701", "name": "Bash", "title": "Run ls", "kind": "execute", "rawInput": {"command": "ls"}},
                    "options": [
                        {"optionId": "allow_once", "name": "Allow Once", "kind": "allow_once"},
                        {"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
                    ],
                },
            })
            continue
        if txt == "ask_form":
            active_prompt_id = req_id
            pending_id = 702
            send({
                "jsonrpc": "2.0",
                "id": pending_id,
                "method": "elicitation/create",
                "params": {
                    "elicitationId": "el-702",
                    "toolCallId": "call-702",
                    "message": "Confirm deployment",
                    "mode": "form",
                    "requestedSchema": {"type": "object", "properties": {"ok": {"type": "boolean"}}},
                },
            })
            continue
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
    elif method == "session/close":
        send({"jsonrpc": "2.0", "id": req_id, "result": {}})
        break
`
	p := filepath.Join(dir, "fake-agy")
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgyACPBridgePermissionRulesAndHandoffSurvival(t *testing.T) {
	corraldBin := buildCorraldForAgentTest(t)
	base := t.TempDir()
	home := filepath.Join(base, "home")
	cwd := filepath.Join(base, "work")
	stateDir := filepath.Join(base, "state")
	sockDir := filepath.Join(base, "sock")
	for _, d := range []string{home, cwd, stateDir, sockDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fakeAgy := writeFakeAgyForBridgeTest(t, base)
	const sid = "aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb"

	// Launch detached ACP worker.
	cmd := exec.Command(corraldBin,
		"agy-acp-worker",
		"--detach",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
	)
	cmd.Env = append(os.Environ(), "FAKE_AGY_SID="+sid)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("launch detached worker: %v\n%s", err, out)
	}

	var eventsMu sync.Mutex
	var events []proto.Event
	emit := func(name string, data any) (proto.Event, error) {
		raw, _ := json.Marshal(data)
		ev := proto.Event{Event: name, Data: raw}
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
		return ev, nil
	}

	// PermissionRegistry with tiny HoldTimeout (50ms) and MaxPending: 1 to verify
	// agy_acp requests NEVER auto-expire and NEVER overflow-evict!
	perms1 := NewPermissionRegistry(PermissionRegistryOptions{
		Emit:        emit,
		MaxPending:  1,
		HoldTimeout: 50 * time.Millisecond,
	})
	defer perms1.Close()

	// Pre-fill the 1 normal slot with a fake Codex external request so len(pending) == MaxPending (1).
	_, ok := perms1.RegisterExternal(proto.PermissionRequestInfo{
		AgentKind: proto.PermissionAgentCodex,
		SessionID: "codex-other",
		ToolName:  proto.CodexToolCommand,
	}, "codex:fill:1", nil, func(proto.PermissionDecideParams) error { return nil })
	if !ok {
		t.Fatal("failed to register filler external request")
	}

	bridge1 := NewAgyACPBridge(AgyACPBridgeOptions{
		StateDir:     stateDir,
		UID:          uint32(os.Geteuid()),
		CheckUID:     true,
		Emit:         emit,
		Perms:        perms1,
		PollInterval: 100 * time.Millisecond,
	})

	ctx := context.Background()
	sessions := bridge1.List(ctx)
	if len(sessions) != 1 || sessions[0].SID != sid {
		t.Fatalf("expected 1 discovered session %s, got %+v", sid, sessions)
	}

	// Trigger permission request on worker.
	if res, rpcErr := bridge1.Prompt(ctx, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-p1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "ask_perm"}},
	}); rpcErr != nil || !res.OK {
		t.Fatalf("prompt ask_perm: %+v %v", res, rpcErr)
	}

	var projected proto.PermissionRequestInfo
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, req := range perms1.List() {
			if req.AgentKind == proto.PermissionAgentAgyACP {
				projected = req
				break
			}
		}
		if projected.ID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if projected.ID == "" || !strings.HasPrefix(projected.ID, "acpperm-") {
		t.Fatalf("expected agy_acp permission projected despite MaxPending=1, got %+v", perms1.List())
	}
	if projected.ExpiresAtMs != 0 {
		t.Fatalf("expected ExpiresAtMs=0 (never expires), got %d", projected.ExpiresAtMs)
	}

	// Sleep past HoldTimeout (50ms) and verify it did NOT auto-expire!
	time.Sleep(120 * time.Millisecond)
	stillThere := false
	for _, req := range perms1.List() {
		if req.ID == projected.ID {
			stillThere = true
		}
	}
	if !stillThere {
		t.Fatalf("agy_acp permission must NEVER auto-expire")
	}

	// Verify permission.release is rejected with ErrNotSupported!
	if _, rpcErr := perms1.Release(proto.PermissionReleaseParams{ID: projected.ID}); rpcErr == nil || rpcErr.Code != proto.ErrNotSupported {
		t.Fatalf("expected ErrNotSupported on permission.release for agy_acp, got %v", rpcErr)
	}

	// Simulate daemon.handoff: stop bridge1 (worker MUST survive!), start bridge2 + perms2, reconcile!
	bridge1.Stop()

	perms2 := NewPermissionRegistry(PermissionRegistryOptions{Emit: emit})
	defer perms2.Close()
	bridge2 := NewAgyACPBridge(AgyACPBridgeOptions{
		StateDir:     stateDir,
		UID:          uint32(os.Geteuid()),
		CheckUID:     true,
		Emit:         emit,
		Perms:        perms2,
		PollInterval: 100 * time.Millisecond,
	})
	defer bridge2.Stop()

	if err := bridge2.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile bridge2: %v", err)
	}

	var reprojected proto.PermissionRequestInfo
	for _, req := range perms2.List() {
		if req.AgentKind == proto.PermissionAgentAgyACP {
			reprojected = req
			break
		}
	}
	if reprojected.ID != projected.ID {
		t.Fatalf("expected deterministic request_id %q preserved across handoff, got %q", projected.ID, reprojected.ID)
	}

	// Decide re-projected permission on bridge2 with select_option!
	decRes, rpcErr := perms2.Decide(proto.PermissionDecideParams{
		ID:       reprojected.ID,
		Behavior: proto.PermissionBehaviorSelectOption,
		OptionID: "allow_once",
	})
	if rpcErr != nil || !decRes.OK {
		t.Fatalf("decide re-projected permission: %+v %v", decRes, rpcErr)
	}

	// Wait for idle, then test elicitation (decline).
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := bridge2.Get(ctx, sid)
		if err == nil && snap.Phase == proto.AgyACPPhaseIdle {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	if res, rpcErr := bridge2.Prompt(ctx, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-f1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "ask_form"}},
	}); rpcErr != nil || !res.OK {
		t.Fatalf("prompt ask_form: %+v %v", res, rpcErr)
	}

	var formReq proto.PermissionRequestInfo
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, req := range perms2.List() {
			if req.AgentKind == proto.PermissionAgentAgyACP && req.Kind == proto.PermissionKindForm {
				formReq = req
				break
			}
		}
		if formReq.ID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if formReq.ID == "" {
		t.Fatal("expected elicitation form projected")
	}
	if decRes, rpcErr := perms2.Decide(proto.PermissionDecideParams{
		ID:       formReq.ID,
		Behavior: proto.PermissionBehaviorDecline,
	}); rpcErr != nil || !decRes.OK {
		t.Fatalf("decide form decline: %+v %v", decRes, rpcErr)
	}

	// Verify model/mode/effort setters.
	if r, err := bridge2.SetModel(ctx, proto.AgyACPSetModelParams{SID: sid, ModelID: "m2"}); err != nil || r.CurrentModelID != "m2" {
		t.Fatalf("set_model: %+v %v", r, err)
	}
	if r, err := bridge2.SetMode(ctx, proto.AgyACPSetModeParams{SID: sid, ModeID: "plan"}); err != nil || r.CurrentModeID != "plan" {
		t.Fatalf("set_mode: %+v %v", r, err)
	}
	if r, err := bridge2.SetEffort(ctx, proto.AgyACPSetEffortParams{SID: sid, Effort: "high"}); err != nil || r.ThoughtLevel != "High" {
		t.Fatalf("set_effort: %+v %v", r, err)
	}

	// Close session via bridge2 and verify worker exits & disappears from List.
	if cRes, rpcErr := bridge2.CloseSession(ctx, proto.AgyACPCloseParams{SID: sid, ForceCancel: true}); rpcErr != nil || !cRes.OK {
		t.Fatalf("close session: %+v %v", cRes, rpcErr)
	}
	if left := bridge2.List(ctx); len(left) != 0 {
		t.Fatalf("expected 0 sessions after close, got %+v", left)
	}
}

func TestPermissionRegistryAgyACPMidSubmitFailureDoesNotMarkResolved(t *testing.T) {
	var resolvedEvents int
	perms := NewPermissionRegistry(PermissionRegistryOptions{
		Emit: func(name string, data any) (proto.Event, error) {
			if name == proto.EventPermissionResolved {
				resolvedEvents++
			}
			return proto.Event{Event: name}, nil
		},
	})
	defer perms.Close()

	var attempts int
	id, ok := perms.RegisterExternal(proto.PermissionRequestInfo{
		ID:        "acpperm-0123456789abcdef01234567",
		AgentKind: proto.PermissionAgentAgyACP,
		Kind:      proto.PermissionKindPermission,
		SessionID: "sid-fail",
		ToolName:  "Bash",
	}, "acp:sid-fail:inst1:acpperm-0123456789abcdef01234567",
		func(dp proto.PermissionDecideParams) error {
			if dp.Behavior != proto.PermissionBehaviorSelectOption || dp.OptionID != "allow_once" {
				return errors.New("bad option")
			}
			return nil
		},
		func(dp proto.PermissionDecideParams) error {
			attempts++
			if attempts == 1 {
				return fmt.Errorf("worker socket broken pipe")
			}
			return nil
		},
	)
	if !ok || id != "acpperm-0123456789abcdef01234567" {
		t.Fatalf("register failed: id=%q ok=%v", id, ok)
	}

	// First attempt fails mid-submit -> MUST return retryable error and keep request pending!
	res, rpcErr := perms.Decide(proto.PermissionDecideParams{
		ID:       id,
		Behavior: proto.PermissionBehaviorSelectOption,
		OptionID: "allow_once",
	})
	if rpcErr == nil || !rpcErr.Retryable || res != nil {
		t.Fatalf("expected retryable RPC error on mid-submit failure, got res=%+v err=%v", res, rpcErr)
	}
	if resolvedEvents != 0 {
		t.Fatalf("must not emit permission.resolved on failed mid-submit, got %d", resolvedEvents)
	}
	if len(perms.List()) != 1 {
		t.Fatalf("permission must remain pending after unconfirmed failure, got %d", len(perms.List()))
	}

	// Second attempt succeeds -> now marked resolved!
	res2, rpcErr2 := perms.Decide(proto.PermissionDecideParams{
		ID:       id,
		Behavior: proto.PermissionBehaviorSelectOption,
		OptionID: "allow_once",
	})
	if rpcErr2 != nil || !res2.OK {
		t.Fatalf("second decide failed: %+v %v", res2, rpcErr2)
	}
	if resolvedEvents != 1 || len(perms.List()) != 0 {
		t.Fatalf("expected 1 resolved event and 0 pending, got events=%d pending=%d", resolvedEvents, len(perms.List()))
	}
	// Avoid unused import warning for daemon package if any.
	_ = daemon.ErrLocked
}
