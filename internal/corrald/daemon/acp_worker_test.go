//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// writeFakeAgyScript creates an executable fake `agy` script speaking ACP
// JSON-RPC 2.0 over stdio and logging every received request/response into
// logPath for deterministic test assertions.
func writeFakeAgyScript(t *testing.T, dir, logPath string) string {
	t.Helper()
	script := `#!/usr/bin/env python3
import json, os, sys, time

log_path = ` + fmt.Sprintf("%q", logPath) + `
mode = os.environ.get("FAKE_AGY_MODE", "normal")
sid_val = os.environ.get("FAKE_AGY_SID", "11111111-2222-3333-4444-555555555555")

def log(obj):
    with open(log_path, "a", encoding="utf-8") as f:
        f.write(json.dumps(obj) + "\n")

log({"event": "argv", "argv": sys.argv})

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

prompt_count = 0
auth_expired = (mode == "mid_auth_expire")
auth_failed_once = False
active_prompt_id = None
pending_server_req_id = None
pending_server_req_kind = None

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    log({"event": "recv", "msg": msg})

    # Response to a server->client request (permission or elicitation)
    if "id" in msg and "method" not in msg:
        if pending_server_req_id is not None and msg["id"] == pending_server_req_id:
            log({"event": "server_req_reply", "kind": pending_server_req_kind, "result": msg.get("result")})
            pending_server_req_id = None
            pending_server_req_kind = None
            if active_prompt_id is not None:
                send({
                    "jsonrpc": "2.0",
                    "method": "session/update",
                    "params": {
                        "sessionId": sid_val,
                        "update": {
                            "sessionUpdate": "tool_call_update",
                            "toolCallId": "tc-1",
                            "status": "completed",
                        },
                    },
                })
                send({
                    "jsonrpc": "2.0",
                    "id": active_prompt_id,
                    "result": {"stopReason": "end_turn"},
                })
                active_prompt_id = None
        continue

    method = msg.get("method", "")
    req_id = msg.get("id")
    params = msg.get("params") or {}

    if method == "initialize":
        send({
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "protocolVersion": 1,
                "agentInfo": {"name": "fake-agy", "version": "1.0.0"},
            },
        })
    elif method == "session/new":
        if mode == "auth_required":
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32000, "message": "Authentication required"}})
            continue
        send({
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "sessionId": sid_val,
                "models": {
                    "currentModelId": "model-default",
                    "availableModels": [
                        {"modelId": "model-default", "name": "Default"},
                        {"modelId": "model-pro", "name": "Pro"},
                    ],
                },
                "modes": {
                    "currentModeId": "default",
                    "availableModes": [
                        {"id": "default", "name": "Default"},
                        {"id": "accept-edits", "name": "Accept Edits"},
                    ],
                },
                "configOptions": [
                    {
                        "id": "thought_level",
                        "currentValue": "Medium",
                        "options": [
                            {"value": "None", "name": "None"},
                            {"value": "Low", "name": "Low"},
                            {"value": "Medium", "name": "Medium"},
                            {"value": "High", "name": "High"},
                            {"value": "Extra", "name": "Extra"},
                            {"value": "Max", "name": "Max"},
                        ],
                    }
                ],
            },
        })
    elif method == "session/resume":
        if mode == "not_found":
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32002, "message": "Session not found"}})
            continue
        if mode == "auth_required":
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32000, "message": "Authentication required"}})
            continue
        if auth_expired and os.environ.get("FAKE_AGY_RETRY_AUTH_FAIL") == "1":
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32000, "message": "Still unauthorized"}})
            continue
        if auth_failed_once:
            auth_expired = False
        send({
            "jsonrpc": "2.0",
            "id": req_id,
            "result": {
                "sessionId": params.get("sessionId", sid_val),
                "models": {"currentModelId": "model-default", "availableModels": [{"modelId": "model-default", "name": "Default"}]},
                "modes": {"currentModeId": "default", "availableModes": [{"id": "default", "name": "Default"}, {"id": "accept-edits", "name": "Accept Edits"}]},
                "configOptions": [{"id": "thought_level", "currentValue": "High", "options": [{"value": "High", "name": "High"}, {"value": "Extra", "name": "Extra"}]}],
            },
        })
    elif method == "session/set_model":
        if mode == "reject_unavailable_model" and params.get("modelId") not in ("model-default",):
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32602, "message": "Model not available for current account"}})
            continue
        send({"jsonrpc": "2.0", "id": req_id, "result": {"currentModelId": params.get("modelId", "")}})
    elif method == "session/set_mode":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"currentModeId": params.get("modeId", "")}})
    elif method == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": req_id, "result": {"configOptions": [{"id": "thought_level", "currentValue": params.get("value", "")}]}})
    elif method == "session/prompt":
        prompt_count += 1
        blocks = params.get("prompt") or []
        txt = blocks[0].get("text", "") if blocks else ""
        if auth_expired:
            auth_failed_once = True
            send({"jsonrpc": "2.0", "id": req_id, "error": {"code": -32000, "message": "Token expired"}})
            continue
        if txt == "trigger_permission":
            active_prompt_id = req_id
            pending_server_req_id = 9001
            pending_server_req_kind = "permission"
            send({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {
                    "sessionId": sid_val,
                    "update": {
                        "sessionUpdate": "tool_call",
                        "toolCallId": "tc-1",
                        "name": "run_command",
                        "title": "Run shell command",
                        "kind": "execute",
                        "status": "pending",
                        "locations": [{"path": "/tmp/foo.go", "line": 42}],
                    },
                },
            })
            send({
                "jsonrpc": "2.0",
                "id": pending_server_req_id,
                "method": "session/request_permission",
                "params": {
                    "sessionId": sid_val,
                    "toolCall": {
                        "toolCallId": "tc-1",
                        "name": "run_command",
                        "title": "Run shell command",
                        "kind": "execute",
                        "rawInput": {"command": "echo hi", "big_id": 9007199254740993},
                        "locations": [{"path": "/tmp/foo.go", "line": 42}],
                    },
                    "options": [
                        {"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
                        {"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
                    ],
                },
            })
            continue
        if txt == "trigger_elicitation":
            active_prompt_id = req_id
            pending_server_req_id = 9002
            pending_server_req_kind = "elicitation"
            send({
                "jsonrpc": "2.0",
                "id": pending_server_req_id,
                "method": "elicitation/create",
                "params": {
                    "elicitationId": "el-1",
                    "toolCallId": "tc-2",
                    "mode": "form",
                    "message": "Choose target environment",
                    "requestedSchema": {
                        "type": "object",
                        "properties": {"env": {"type": "string"}},
                        "required": ["env"],
                    },
                },
            })
            continue
        if txt == "trigger_stream_and_wait_cancel":
            active_prompt_id = req_id
            send({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid_val, "update": {"sessionUpdate": "session_info_update", "title": "Streaming Title"}},
            })
            send({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid_val, "update": {"sessionUpdate": "agent_thought_chunk", "content": {"type": "text", "text": "thinking..."}}},
            })
            send({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid_val, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "hello world"}}},
            })
            continue
        if txt == "steer_me" and active_prompt_id is not None:
            send({
                "jsonrpc": "2.0",
                "method": "session/update",
                "params": {"sessionId": sid_val, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": " [steered]"}}},
            })
            send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
            continue
        # Normal quick turn
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {"sessionId": sid_val, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "reply:" + txt}}},
        })
        send({"jsonrpc": "2.0", "id": req_id, "result": {"stopReason": "end_turn"}})
    elif method == "session/cancel":
        if active_prompt_id is not None:
            send({"jsonrpc": "2.0", "id": active_prompt_id, "result": {"stopReason": "cancelled"}})
            active_prompt_id = None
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

func dialWorkerForTest(t *testing.T, sockPath string) *net.UnixConn {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("dial worker %s: %v", sockPath, err)
	}
	return conn
}

func workerCallForTest(t *testing.T, conn *net.UnixConn, id uint64, method string, params any, dst any) *proto.RPCError {
	t.Helper()
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		rawParams = b
	}
	if err := proto.WriteJSON(conn, proto.Request{ID: id, Method: method, Params: rawParams}); err != nil {
		t.Fatalf("write worker req %s: %v", method, err)
	}
	for {
		var env proto.Envelope
		if err := proto.ReadJSON(conn, &env); err != nil {
			t.Fatalf("read worker resp %s: %v", method, err)
		}
		if env.IsEvent() {
			continue
		}
		resp := env.AsResponse()
		if resp.ID != id {
			continue
		}
		if resp.Error != nil {
			return resp.Error
		}
		if dst != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, dst); err != nil {
				t.Fatalf("unmarshal %s result: %v", method, err)
			}
		}
		return nil
	}
}

func parseKVOutput(s string) map[string]string {
	m := make(map[string]string)
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

func TestAgyACPWorkerStartupErrorsAndLockContention(t *testing.T) {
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
	logPath := filepath.Join(base, "agy.log")
	fakeAgy := writeFakeAgyScript(t, base, logPath)

	// 1. -32000 Authentication required on session/new -> error=auth_required, no orphan session file.
	t.Run("auth_required", func(t *testing.T) {
		t.Setenv("FAKE_AGY_MODE", "auth_required")
		var out bytes.Buffer
		code := Main([]string{
			"agy-acp-worker",
			"--agy-bin", fakeAgy,
			"--home", home,
			"--cwd", cwd,
			"--state-dir", stateDir,
			"--sock-dir", sockDir,
		}, proto.BuildInfo{Version: "test"}, &out, &out)
		if code == 0 {
			t.Fatalf("expected non-zero exit for auth_required, got 0 (%s)", out.String())
		}
		kv := parseKVOutput(out.String())
		if kv["error"] != "auth_required" {
			t.Fatalf("error=%q, want auth_required (full: %s)", kv["error"], out.String())
		}
		entries, _ := os.ReadDir(filepath.Join(stateDir, "acp", "sessions"))
		if len(entries) != 0 {
			t.Fatalf("expected no orphan session files, found %d", len(entries))
		}
	})

	// 2. -32002 Session not found on session/resume -> error=session_not_found.
	t.Run("session_not_found", func(t *testing.T) {
		t.Setenv("FAKE_AGY_MODE", "not_found")
		var out bytes.Buffer
		code := Main([]string{
			"agy-acp-worker",
			"--agy-bin", fakeAgy,
			"--home", home,
			"--cwd", cwd,
			"--state-dir", stateDir,
			"--sock-dir", sockDir,
			"--resume", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		}, proto.BuildInfo{Version: "test"}, &out, &out)
		if code == 0 {
			t.Fatalf("expected non-zero exit for session_not_found")
		}
		kv := parseKVOutput(out.String())
		if kv["error"] != "session_not_found" {
			t.Fatalf("error=%q, want session_not_found (full: %s)", kv["error"], out.String())
		}
	})

	// 3. presence/<sid>.lock held by another process -> error=presence_locked!
	t.Run("presence_locked", func(t *testing.T) {
		t.Setenv("FAKE_AGY_MODE", "normal")
		sid := "22222222-3333-4444-5555-666666666666"
		presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
		if err := os.MkdirAll(presDir, 0o700); err != nil {
			t.Fatal(err)
		}
		presPath := filepath.Join(presDir, sid+".lock")
		f, err := os.OpenFile(presPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

		var out bytes.Buffer
		code := Main([]string{
			"agy-acp-worker",
			"--agy-bin", fakeAgy,
			"--home", home,
			"--cwd", cwd,
			"--state-dir", stateDir,
			"--sock-dir", sockDir,
			"--resume", sid,
		}, proto.BuildInfo{Version: "test"}, &out, &out)
		if code == 0 {
			t.Fatalf("expected non-zero exit when presence lock held")
		}
		kv := parseKVOutput(out.String())
		if kv["error"] != "presence_locked" {
			t.Fatalf("error=%q, want presence_locked (full: %s)", kv["error"], out.String())
		}
	})
}

func TestAgyACPWorkerDetachedFullLifecycle(t *testing.T) {
	bins := getTestBinaries(t)
	if buildErr != nil {
		t.Fatalf("build test binaries: %v", buildErr)
	}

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
	logPath := filepath.Join(base, "agy.log")
	fakeAgy := writeFakeAgyScript(t, base, logPath)
	const sid = "11111111-2222-3333-4444-555555555555"

	// Launch detached worker with --sandbox, --model, --mode acceptEdits, --effort xhigh.
	cmd := exec.Command(bins.v1,
		"agy-acp-worker",
		"--detach",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
		"--model", "model-pro",
		"--mode", "acceptEdits",
		"--effort", "xhigh",
		"--sandbox",
		"--label", "test-acp",
	)
	cmd.Env = append(os.Environ(), "FAKE_AGY_MODE=normal", "FAKE_AGY_SID="+sid)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detach worker failed: %v\n%s", err, out)
	}
	kv := parseKVOutput(string(out))
	if kv["result"] != "ok" || kv["sid"] != sid || kv["instance"] == "" || kv["sock"] == "" {
		t.Fatalf("unexpected detach output: %s", out)
	}
	sockPath := kv["sock"]
	instanceID := kv["instance"]

	// Verify socket permissions 0600 and session record permissions 0600.
	sfi, err := os.Lstat(sockPath)
	if err != nil || sfi.Mode()&os.ModeSocket == 0 || sfi.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected socket stat: %v %v", sfi, err)
	}
	recPath := filepath.Join(stateDir, "acp", "sessions", sid+".json")
	rfi, err := os.Lstat(recPath)
	if err != nil || rfi.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected session record stat: %v %v", rfi, err)
	}

	// Verify duplicate --resume fails fast with already_active while worker is live.
	dupCmd := exec.Command(bins.v1,
		"agy-acp-worker",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
		"--resume", sid,
	)
	dupOut, dupErr := dupCmd.CombinedOutput()
	if dupErr == nil {
		t.Fatalf("expected duplicate resume to fail while worker active")
	}
	if parseKVOutput(string(dupOut))["error"] != "already_active" {
		t.Fatalf("expected error=already_active, got: %s", dupOut)
	}

	// Connect to worker socket, check initial snapshot (model-pro, accept-edits, Extra, sandbox=enabled).
	conn := dialWorkerForTest(t, sockPath)
	defer conn.Close()

	var snap proto.AgyACPSessionSnap
	if rpcErr := workerCallForTest(t, conn, 1, proto.AgyACPWorkerMethodGet, nil, &snap); rpcErr != nil {
		t.Fatalf("get: %v", rpcErr)
	}
	if snap.SID != sid || snap.WorkerInstanceID != instanceID {
		t.Fatalf("snap identity mismatch: %+v", snap)
	}
	if snap.CurrentModelID != "model-pro" || snap.CurrentModeID != "accept-edits" || snap.ThoughtLevel != "Extra" || snap.Sandbox != proto.AgyACPSandboxEnabled {
		t.Fatalf("initial options not applied: model=%q mode=%q thought=%q sandbox=%q", snap.CurrentModelID, snap.CurrentModeID, snap.ThoughtLevel, snap.Sandbox)
	}

	// Verify fake agy argv had --sandbox and NEVER had --process-per-session.
	logBytes, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logBytes), `"--sandbox"`) {
		t.Fatalf("expected --sandbox in agy argv: %s", logBytes)
	}
	if strings.Contains(string(logBytes), "--process-per-session") {
		t.Fatalf("must NEVER pass --process-per-session: %s", logBytes)
	}

	// 1. Async streaming prompt + operation_id idempotency + steering + cancel.
	var pRes1 proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 2, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-stream-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_stream_and_wait_cancel"}},
	}, &pRes1); rpcErr != nil {
		t.Fatalf("prompt 1: %v", rpcErr)
	}
	if !pRes1.OK || pRes1.TurnID == "" || pRes1.Steered {
		t.Fatalf("unexpected prompt 1 result: %+v", pRes1)
	}
	// Duplicate operation_id returns identical result without double-submitting.
	var pResDup proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 3, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-stream-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_stream_and_wait_cancel"}},
	}, &pResDup); rpcErr != nil {
		t.Fatalf("prompt dup: %v", rpcErr)
	}
	if pResDup != pRes1 {
		t.Fatalf("duplicate op_id mismatch: %+v vs %+v", pResDup, pRes1)
	}

	// Wait for streaming chunks & title update.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 4, proto.AgyACPWorkerMethodGet, nil, &cur) == nil &&
			cur.Live != nil && cur.Live.Thought == "thinking..." && cur.Live.Text == "hello world" && cur.Title == "Streaming Title" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	var streamSnap proto.AgyACPSessionSnap
	_ = workerCallForTest(t, conn, 5, proto.AgyACPWorkerMethodGet, nil, &streamSnap)
	if streamSnap.Live == nil || streamSnap.Live.Thought != "thinking..." || streamSnap.Live.Text != "hello world" || streamSnap.Title != "Streaming Title" {
		t.Fatalf("missing streaming updates: %+v (live=%+v)", streamSnap, streamSnap.Live)
	}

	// Steer active turn.
	var pSteer proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 6, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-steer-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "steer_me"}},
	}, &pSteer); rpcErr != nil {
		t.Fatalf("steer prompt: %v", rpcErr)
	}
	if !pSteer.Steered || pSteer.TurnID != pRes1.TurnID {
		t.Fatalf("expected steered=true with same turn_id, got %+v", pSteer)
	}

	// Cancel active turn and verify return to idle.
	var cRes proto.AgyACPCancelResult
	if rpcErr := workerCallForTest(t, conn, 7, proto.AgyACPWorkerMethodCancel, proto.AgyACPCancelParams{SID: sid}, &cRes); rpcErr != nil || !cRes.OK {
		t.Fatalf("cancel: %+v %v", cRes, rpcErr)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 8, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && cur.Phase == proto.AgyACPPhaseIdle {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 2. Permission request: lossless >53-bit integer + concurrent single-winner submit guard!
	var pPerm proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 9, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-perm-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_permission"}},
	}, &pPerm); rpcErr != nil {
		t.Fatalf("prompt perm: %v", rpcErr)
	}
	var permReq proto.AgyACPPendingPermission
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 10, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && len(cur.PendingPermissions) == 1 {
			permReq = cur.PendingPermissions[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if permReq.RequestID == "" || !strings.HasPrefix(permReq.RequestID, "acpperm-") {
		t.Fatalf("expected acpperm- pending permission, got %+v", permReq)
	}
	if !strings.Contains(string(permReq.ToolInput), "9007199254740993") {
		t.Fatalf("expected lossless >53-bit integer in tool_input, got %s", string(permReq.ToolInput))
	}

	// Fire 5 concurrent decide_permission calls over separate connections; exactly 1 must succeed!
	var wg sync.WaitGroup
	var wins atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c := dialWorkerForTest(t, sockPath)
			defer c.Close()
			var res proto.AgyACPWorkerDecideResult
			rpcErr := workerCallForTest(t, c, uint64(100+idx), proto.AgyACPWorkerMethodDecidePermission, proto.AgyACPWorkerDecideParams{
				RequestID: permReq.RequestID,
				Behavior:  proto.PermissionBehaviorSelectOption,
				OptionID:  "allow_once",
			}, &res)
			if rpcErr == nil && res.OK {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 winning concurrent permission decide, got %d", wins.Load())
	}

	// Wait for turn to finish idle.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 11, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && cur.Phase == proto.AgyACPPhaseIdle {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 3. Elicitation request: answer form.
	var pEl proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 12, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-elicit-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_elicitation"}},
	}, &pEl); rpcErr != nil {
		t.Fatalf("prompt elicit: %v", rpcErr)
	}
	var elReq proto.AgyACPPendingPermission
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 13, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && len(cur.PendingPermissions) == 1 {
			elReq = cur.PendingPermissions[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if elReq.RequestID == "" || !strings.HasPrefix(elReq.RequestID, "acpelicit-") || elReq.Kind != proto.PermissionKindForm {
		t.Fatalf("expected acpelicit- form request, got %+v", elReq)
	}
	var decEl proto.AgyACPWorkerDecideResult
	if rpcErr := workerCallForTest(t, conn, 14, proto.AgyACPWorkerMethodDecidePermission, proto.AgyACPWorkerDecideParams{
		RequestID: elReq.RequestID,
		Behavior:  proto.PermissionBehaviorAnswer,
		Answer:    json.RawMessage(`{"env":"staging"}`),
	}, &decEl); rpcErr != nil || !decEl.OK {
		t.Fatalf("decide elicitation: %+v %v", decEl, rpcErr)
	}

	// 4. Close worker cleanly and verify session file removed + lock released (file kept, flock unlocked!).
	var closeRes proto.AgyACPCloseResult
	if rpcErr := workerCallForTest(t, conn, 15, proto.AgyACPWorkerMethodClose, proto.AgyACPCloseParams{
		SID:              sid,
		ExpectedInstance: instanceID,
		ForceCancel:      true,
	}, &closeRes); rpcErr != nil || !closeRes.OK {
		t.Fatalf("close worker: %+v %v", closeRes, rpcErr)
	}
	lockPath := filepath.Join(stateDir, "acp", "locks", sid+".lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file must never be unlinked: %v", err)
	}
	lk, err := acquirePersistentACPLock(lockPath, uint32(os.Geteuid()))
	if err != nil {
		t.Fatalf("expected session lock to be released immediately after close: %v", err)
	}
	_ = lk.Close()
	// Session record is removed by serve() right after flushing the Close RPC response.
	recDeadline := time.Now().Add(2 * time.Second)
	for {
		_, serr := os.Stat(recPath)
		if os.IsNotExist(serr) {
			break
		}
		if time.Now().After(recDeadline) {
			t.Fatalf("expected session record removed after close, stat err=%v", serr)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestAgyACPWorkerResumeCancelAndMidSessionRetryAuth(t *testing.T) {
	bins := getTestBinaries(t)
	if buildErr != nil {
		t.Fatalf("build test binaries: %v", buildErr)
	}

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
	logPath := filepath.Join(base, "agy.log")
	fakeAgy := writeFakeAgyScript(t, base, logPath)
	const sid = "33333333-4444-5555-6666-777777777777"

	// Launch with --resume and mid_auth_expire mode so first prompt gets -32000.
	cmd := exec.Command(bins.v1,
		"agy-acp-worker",
		"--detach",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
		"--resume", sid,
	)
	cmd.Env = append(os.Environ(), "FAKE_AGY_MODE=mid_auth_expire", "FAKE_AGY_SID="+sid)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detach resume worker failed: %v\n%s", err, out)
	}
	kv := parseKVOutput(string(out))
	if kv["result"] != "ok" || kv["sid"] != sid || kv["sock"] == "" {
		t.Fatalf("unexpected resume detach output: %s", out)
	}
	sockPath := kv["sock"]

	conn := dialWorkerForTest(t, sockPath)
	defer conn.Close()

	// Prompt hits -32000 mid-session -> auth_required becomes true.
	var pRes proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 1, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-auth-1",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "hello"}},
	}, &pRes); rpcErr != nil || !pRes.OK {
		t.Fatalf("prompt auth: %+v %v", pRes, rpcErr)
	}
	deadline := time.Now().Add(5 * time.Second)
	var authSnap proto.AgyACPSessionSnap
	for time.Now().Before(deadline) {
		if workerCallForTest(t, conn, 2, proto.AgyACPWorkerMethodGet, nil, &authSnap) == nil &&
			authSnap.Phase == proto.AgyACPPhaseIdle && authSnap.AuthRequired {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !authSnap.AuthRequired {
		t.Fatalf("expected AuthRequired=true after mid-session -32000, got %+v", authSnap)
	}

	// retry_auth clears AuthRequired!
	var retryRes proto.AgyACPRetryAuthResult
	if rpcErr := workerCallForTest(t, conn, 3, proto.AgyACPWorkerMethodRetryAuth, proto.AgyACPRetryAuthParams{SID: sid}, &retryRes); rpcErr != nil || !retryRes.OK || retryRes.AuthRequired {
		t.Fatalf("retry_auth: %+v %v", retryRes, rpcErr)
	}

	// Verify permission cancel and elicitation cancel paths.
	var pPerm proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 4, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-perm-cancel",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_permission"}},
	}, &pPerm); rpcErr != nil || !pPerm.OK {
		t.Fatalf("prompt perm cancel: %+v %v", pPerm, rpcErr)
	}
	var permID string
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 5, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && len(cur.PendingPermissions) == 1 {
			permID = cur.PendingPermissions[0].RequestID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("expected pending permission for cancel test")
	}
	var decRes proto.AgyACPWorkerDecideResult
	if rpcErr := workerCallForTest(t, conn, 6, proto.AgyACPWorkerMethodDecidePermission, proto.AgyACPWorkerDecideParams{
		RequestID: permID,
		Behavior:  proto.PermissionBehaviorCancel,
	}, &decRes); rpcErr != nil || !decRes.OK {
		t.Fatalf("decide permission cancel: %+v %v", decRes, rpcErr)
	}

	// Wait idle, then test elicitation cancel.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 7, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && cur.Phase == proto.AgyACPPhaseIdle {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	var pEl proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 8, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:          sid,
		OperationID:  "op-elicit-cancel",
		PromptBlocks: []proto.AgyACPPromptBlock{{Type: "text", Text: "trigger_elicitation"}},
	}, &pEl); rpcErr != nil || !pEl.OK {
		t.Fatalf("prompt elicit cancel: %+v %v", pEl, rpcErr)
	}
	var elID string
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var cur proto.AgyACPSessionSnap
		if workerCallForTest(t, conn, 9, proto.AgyACPWorkerMethodGet, nil, &cur) == nil && len(cur.PendingPermissions) == 1 {
			elID = cur.PendingPermissions[0].RequestID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if elID == "" {
		t.Fatal("expected pending elicitation for cancel test")
	}
	if rpcErr := workerCallForTest(t, conn, 10, proto.AgyACPWorkerMethodDecidePermission, proto.AgyACPWorkerDecideParams{
		RequestID: elID,
		Behavior:  proto.PermissionBehaviorCancel,
	}, &decRes); rpcErr != nil || !decRes.OK {
		t.Fatalf("decide elicitation cancel: %+v %v", decRes, rpcErr)
	}

	// Clean close.
	var closeRes proto.AgyACPCloseResult
	if rpcErr := workerCallForTest(t, conn, 11, proto.AgyACPWorkerMethodClose, proto.AgyACPCloseParams{SID: sid}, &closeRes); rpcErr != nil || !closeRes.OK {
		t.Fatalf("close: %+v %v", closeRes, rpcErr)
	}
}

func TestAgyACPWorkerCloseRequireIdleAndImagePath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}
	bins := getTestBinaries(t)
	if buildErr != nil {
		t.Fatalf("build test binaries: %v", buildErr)
	}

	root := t.TempDir()
	logPath := filepath.Join(root, "agy.log")
	fakeAgy := writeFakeAgyScript(t, root, logPath)
	home := filepath.Join(root, "home")
	cwd := filepath.Join(root, "cwd")
	stateDir := filepath.Join(root, "state")
	sockDir, err := os.MkdirTemp("/tmp", "corral-acp-p1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	for _, d := range []string{home, cwd, stateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	const sid = "77777777-8888-4999-8aaa-bbbbbbbbbb07"
	cmd := exec.Command(bins.v1, "agy-acp-worker",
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
		t.Fatalf("detach worker failed: %v\n%s", err, out)
	}
	kv := parseKVOutput(string(out))
	sockPath := kv["sock"]
	if kv["result"] != "ok" || sockPath == "" {
		t.Fatalf("unexpected detach output: %s", out)
	}

	conn := dialWorkerForTest(t, sockPath)
	defer conn.Close()

	// 1. P1-10: ImagePath resolves local file cleanly on-host, rejects missing/symlink/oversized files.
	goodImg := filepath.Join(cwd, "sample.png")
	if err := os.WriteFile(goodImg, []byte("\x89PNG\r\n\x1a\nfake-png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	symImg := filepath.Join(cwd, "sym.png")
	if err := os.Symlink(goodImg, symImg); err != nil {
		t.Fatal(err)
	}

	// Symlink must be rejected cleanly with ErrInvalidParams (worker stays alive!).
	var dummyRes proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 1, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:         sid,
		OperationID: "op-sym",
		PromptBlocks: []proto.AgyACPPromptBlock{
			{Type: "text", Text: "look"},
			{Type: "image", ImagePath: symImg, MimeType: "image/png"},
		},
	}, &dummyRes); rpcErr == nil || rpcErr.Code != proto.ErrInvalidParams {
		t.Fatalf("expected ErrInvalidParams for symlink image_path, got %+v", rpcErr)
	}

	// Valid ImagePath succeeds and starts turn.
	var pImg proto.AgyACPPromptResult
	if rpcErr := workerCallForTest(t, conn, 2, proto.AgyACPWorkerMethodPrompt, proto.AgyACPPromptParams{
		SID:         sid,
		OperationID: "op-img-ok",
		PromptBlocks: []proto.AgyACPPromptBlock{
			{Type: "text", Text: "trigger_stream_and_wait_cancel"},
			{Type: "image", ImagePath: goodImg, MimeType: "image/png"},
		},
	}, &pImg); rpcErr != nil || !pImg.OK {
		t.Fatalf("expected valid image_path prompt to succeed, got %+v %v", pImg, rpcErr)
	}

	// 2. P1-6: Close with RequireIdle=true while streaming MUST fail with ErrBusy WITHOUT killing worker!
	var closeBusy proto.AgyACPCloseResult
	if rpcErr := workerCallForTest(t, conn, 3, proto.AgyACPWorkerMethodClose, proto.AgyACPCloseParams{
		SID:         sid,
		RequireIdle: true,
	}, &closeBusy); rpcErr == nil || rpcErr.Code != proto.ErrBusy {
		t.Fatalf("expected ErrBusy for RequireIdle close while streaming, got %+v", rpcErr)
	}
	// Worker must still be alive and streaming.
	var stillAlive proto.AgyACPSessionSnap
	if rpcErr := workerCallForTest(t, conn, 4, proto.AgyACPWorkerMethodGet, nil, &stillAlive); rpcErr != nil || stillAlive.Phase != proto.AgyACPPhaseStreaming {
		t.Fatalf("worker should still be alive & streaming after rejected RequireIdle close, got %+v %v", stillAlive, rpcErr)
	}

	// 3. P1-2: Close with ForceCancel=true returns {"ok": true} reliably before socket teardown!
	var closeOK proto.AgyACPCloseResult
	if rpcErr := workerCallForTest(t, conn, 5, proto.AgyACPWorkerMethodClose, proto.AgyACPCloseParams{
		SID:         sid,
		ForceCancel: true,
	}, &closeOK); rpcErr != nil || !closeOK.OK {
		t.Fatalf("expected ForceCancel close to return ok=true cleanly, got %+v %v", closeOK, rpcErr)
	}
}

func TestUninstallAfterACPSessionRemovesOwnedACPStateAndTombstone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}
	bins := getTestBinaries(t)
	if buildErr != nil {
		t.Fatalf("build test binaries: %v", buildErr)
	}

	home := t.TempDir()
	const mid = "ddeeff445566"
	env := []string{"CORRALD_TEST_MACHINE_ID=" + mid}

	// 1. Install and start corrald cleanly.
	stage := stageBinary(t, home, mid, "840cc9f0738a7ba3", bins.v1)
	if out, code := runCLI(t, filepath.Join(stage, "corrald"), home, env,
		"install", "--stage", stage, "--op", "840cc9f0738a7ba3", "--gateway", "gw.acp", "--by", "alice"); code != 0 {
		t.Fatalf("install failed: %s", out)
	}
	installedBin := filepath.Join(home, ".local", "lib", "corral", "corrald")
	if out, code := runCLI(t, installedBin, home, env, "serve", "--gateway", "gw.acp"); code != 0 {
		t.Fatalf("serve failed: %s", out)
	}

	stateDir := filepath.Join(home, ".local", "state", "corral", "corrald", mid)
	sockDir := stateDir
	cwd := filepath.Join(home, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(home, "agy.log")
	fakeAgy := writeFakeAgyScript(t, home, logPath)
	const sid = "99999999-aaaa-4bbb-8ccc-dddddddd9999"

	// 2. Spawn a real detached agy-acp-worker AND leave a convert.lock + atomic temp file under stateDir/acp/.
	wcmd := exec.Command(installedBin, "agy-acp-worker",
		"--detach",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
	)
	wcmd.Env = append(os.Environ(), "HOME="+home, "FAKE_AGY_SID="+sid)
	wout, err := wcmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detach agy-acp-worker failed: %v\n%s", err, wout)
	}
	wkv := parseKVOutput(string(wout))
	if wkv["result"] != "ok" || wkv["sock"] == "" {
		t.Fatalf("unexpected worker output: %s", wout)
	}
	// Also simulate a leftover convert lock from an earlier conversion.
	convLock := filepath.Join(stateDir, "acp", "locks", sid+".convert.lock")
	if err := os.WriteFile(convLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Uninstall corrald: must gracefully stop the ACP worker, remove acp/ + sockets + removing tombstone!
	out, code := runCLI(t, installedBin, home, env, "uninstall", "--op", "26e01e033d43b3d5")
	if code != 0 || parseKV(out)["result"] != "removed" {
		t.Fatalf("uninstall failed: code=%d\n%s", code, out)
	}
	for _, mustBeGone := range []string{
		filepath.Join(stateDir, "removing"),
		filepath.Join(stateDir, "acp"),
		stateDir,
		wkv["sock"],
	} {
		if _, serr := os.Lstat(mustBeGone); !os.IsNotExist(serr) {
			t.Fatalf("expected %s to be completely removed after uninstall, lstat err=%v", mustBeGone, serr)
		}
	}

	// 4. Subsequent re-install and serve MUST succeed (never blocked by ErrRemoving)!
	stage2 := stageBinary(t, home, mid, "940cc9f0738a7ba4", bins.v1)
	if out2, code2 := runCLI(t, filepath.Join(stage2, "corrald"), home, env,
		"install", "--stage", stage2, "--op", "940cc9f0738a7ba4", "--gateway", "gw.acp", "--by", "alice"); code2 != 0 {
		t.Fatalf("re-install after ACP uninstall failed: %s", out2)
	}
	if out3, code3 := runCLI(t, installedBin, home, env, "serve", "--gateway", "gw.acp"); code3 != 0 {
		t.Fatalf("re-serve after ACP uninstall failed: %s", out3)
	}
	// Cleanly uninstall at end so background daemon stops before t.TempDir cleanup.
	_, _ = runCLI(t, installedBin, home, env, "uninstall", "--op", "36e01e033d43b3d6")
}

func TestAgyACPWorkerResumeFallbackWhenSetModelRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}
	bins := getTestBinaries(t)
	if buildErr != nil {
		t.Fatalf("build test binaries: %v", buildErr)
	}

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "work")
	stateDir := filepath.Join(tmp, "state")
	sockDir := filepath.Join(tmp, "sock")
	for _, d := range []string{home, cwd, stateDir, sockDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	logPath := filepath.Join(tmp, "agy-fallback.log")
	fakeAgy := writeFakeAgyScript(t, tmp, logPath)

	const sid = "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	cmd := exec.Command(bins.v1,
		"agy-acp-worker",
		"--detach",
		"--agy-bin", fakeAgy,
		"--home", home,
		"--cwd", cwd,
		"--state-dir", stateDir,
		"--sock-dir", sockDir,
		"--resume", sid,
		"--model", "gemini-4-carbon-high",
	)
	cmd.Env = append(os.Environ(), "FAKE_AGY_MODE=reject_unavailable_model", "FAKE_AGY_SID="+sid)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detach worker with unavailable model failed: %v\n%s", err, out)
	}
	kv := parseKVOutput(string(out))
	if kv["result"] != "ok" || kv["sid"] != sid || kv["sock"] == "" {
		t.Fatalf("unexpected worker output: %s", out)
	}

	conn := dialWorkerForTest(t, kv["sock"])
	defer conn.Close()

	var snap proto.AgyACPSessionSnap
	if rpcErr := workerCallForTest(t, conn, 1, proto.AgyACPWorkerMethodGet, nil, &snap); rpcErr != nil {
		t.Fatalf("get snap: %v", rpcErr)
	}
	if snap.CurrentModelID != "model-default" {
		t.Fatalf("CurrentModelID = %q, want %q (actual fallback model from session/resume, not rejected cfg.model)", snap.CurrentModelID, "model-default")
	}

	var closeRes proto.AgyACPCloseResult
	if rpcErr := workerCallForTest(t, conn, 2, proto.AgyACPWorkerMethodClose, proto.AgyACPCloseParams{SID: sid}, &closeRes); rpcErr != nil {
		t.Fatalf("close worker: %v", rpcErr)
	}
}
