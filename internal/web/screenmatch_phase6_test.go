package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

func TestScreenMatchPhase6DefaultOnCutover(t *testing.T) {
	// 1. config.Load() with env unset enables all three Phase 6 switches.
	t.Setenv("CORRAL_PUBLIC_URL", "https://ssh.example.com")
	t.Setenv("CORRAL_MASTER_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32)))
	t.Setenv("CORRAL_SCREEN_MATCH_V2", "")
	t.Setenv("CORRAL_APPROVAL_RECEIPTS", "")
	t.Setenv("CORRAL_EXITED_AGENTS", "")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() with default env: %v", err)
	}
	if !cfg.ScreenMatchV2 || !cfg.ApprovalReceipts || !cfg.ExitedAgents {
		t.Fatalf("default config flags = (ScreenMatchV2=%v, ApprovalReceipts=%v, ExitedAgents=%v), want all true",
			cfg.ScreenMatchV2, cfg.ApprovalReceipts, cfg.ExitedAgents)
	}

	// 2. Default newHarness(t) enables ScreenMatchV2, ApprovalReceipts, and ExitedAgents.
	h := newHarness(t)
	if !h.srv.screenMatchV2On() || !h.srv.approvalReceiptsOn() || !h.srv.exitedAgentsEnabled() {
		t.Fatalf("newHarness default flags = (v2=%v, receipts=%v, exited=%v), want all true",
			h.srv.screenMatchV2On(), h.srv.approvalReceiptsOn(), h.srv.exitedAgentsEnabled())
	}

	// GET /api/exited-agents returns 200 OK out of the box.
	admin := h.admin()
	exResp := admin.do("GET", "/api/exited-agents", nil)
	mustStatus(t, exResp, http.StatusOK, "GET /api/exited-agents default-on")

	// 3. Default V2 Claude approval over Herdr records a log-confirmed receipt
	// and GET /api/sessions/{id}/approval-receipts returns 200 OK with it.
	const sid = "11111111-1111-4111-8111-111111111111"
	hd := newFakeHerdr(t)
	permScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  echo phase6-default",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	hd.setScreen(permScreen)
	logPending := `{"type":"assistant","cwd":"/home/dev/work","message":{"content":[{"type":"tool_use","id":"toolu_p6_default","name":"Bash","input":{"command":"echo phase6-default"}}]}}` + "\n"
	logAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_p6_default","content":"phase6-default"}]}}` + "\n"

	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLiveHook := receiptLiveProcCheckHook
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	receiptLiveProcCheckHook = func(context.Context, logReceiptConfirmReq) bool { return true }
	receiptLogConfirmHook = func(_ context.Context, req logReceiptConfirmReq) convo.LogCallOutcome {
		if len(hd.typed()) == 0 {
			return convo.LogCallOutcome{}
		}
		return convo.CheckClaudeToolResultAfter([]byte(logAnswered), req.origInstID, 0)
	}
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLiveProcCheckHook = origLiveHook
		receiptLogConfirmHook = origLogHook
		receiptConfirmMu.Unlock()
	})

	base, sessID := herdrReplyV2ClaudeEnv(t, h, admin, hd, func() []byte {
		if len(hd.typed()) > 0 {
			return []byte(logAnswered)
		}
		return []byte(logPending)
	})

	scr := admin.do("GET", base+"screen", nil)
	mustStatus(t, scr, http.StatusOK, "default-on claude screen")
	dig, _ := scr.json()["digest"].(string)
	instID, _ := scr.json()["instance_id"].(string)
	if instID != "toolu_p6_default" {
		t.Fatalf("default-on screen instance_id = %q, want toolu_p6_default (%+v)", instID, scr.json())
	}

	rep := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig,
		"instance_id": instID,
		"keys":        []string{"1"},
		"choice":      "Yes",
	})
	mustStatus(t, rep, http.StatusOK, "default-on claude reply")
	h.srv.receiptVerifyWg.Wait()

	recResp := admin.do("GET", "/api/sessions/"+sessID+"/approval-receipts?pane=w1:p1&agent_session="+sid, nil)
	mustStatus(t, recResp, http.StatusOK, "GET /approval-receipts default-on")
	recs, _ := recResp.json()["receipts"].([]any)
	if len(recs) != 1 {
		t.Fatalf("expected 1 log-confirmed receipt, got %+v", recResp.json())
	}
	first, _ := recs[0].(map[string]any)
	if first["instance_id"] != "toolu_p6_default" || first["verdict"] != store.ReceiptVerdictAllowed || first["evidence_source"] != store.ReceiptEvidenceLogResult {
		t.Fatalf("unexpected receipt payload: %+v", first)
	}
}

func TestScreenMatchPhase6KillSwitchFailClosedAndRPCSurvives(t *testing.T) {
	ctx := context.Background()

	// 1. Claude /conversation/screen & /conversation/reply fail closed when ScreenMatchV2=false.
	claudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"  echo killswitch-claude",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	claudeLog := `{"type":"assistant","cwd":"/home/dev/work","message":{"content":[{"type":"tool_use","id":"toolu_ks_claude","name":"Bash","input":{"command":"echo killswitch-claude"}}]}}` + "\n"
	fClaude := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555601", true, proto.DefaultFeatures(), claudeScreen, claudeLog)
	fClaude.env.srv.screenMatchV2Enabled = false

	st, scr := fClaude.call("screen", fClaude.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("Claude V2=off screen = (%d, %+v), want approval_readonly=true screen_match_v2_disabled", st, scr)
	}
	p := fClaude.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_ks_claude"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes"
	st, rep := fClaude.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fClaude.paneSendCalls.Load() != 0 || fClaude.sshSendCalls.Load() != 0 {
		t.Fatalf("Claude V2=off reply = (%d, %+v, paneSend=%d, sshSend=%d), want 409 approval_terminal_only with 0 keys",
			st, rep, fClaude.paneSendCalls.Load(), fClaude.sshSendCalls.Load())
	}

	// 2. Codex /conversation/screen & /conversation/reply fail closed when ScreenMatchV2=false.
	ts := time.Now().UTC().Format(time.RFC3339)
	codexScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo killswitch-codex",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_ks_codex","name":"exec_command","arguments":"{\"cmd\":\"echo killswitch-codex\"}"}}`+"\n", ts)
	fCodex := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666601", true, proto.DefaultFeatures(), codexScreen, codexLog)
	fCodex.env.srv.screenMatchV2Enabled = false

	st, scr = fCodex.call("screen", fCodex.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("Codex V2=off screen = (%d, %+v), want approval_readonly=true screen_match_v2_disabled", st, scr)
	}
	p = fCodex.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_ks_codex"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes, proceed (y)"
	st, rep = fCodex.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fCodex.paneSendCalls.Load() != 0 || fCodex.sshSendCalls.Load() != 0 {
		t.Fatalf("Codex V2=off reply = (%d, %+v, paneSend=%d, sshSend=%d), want 409 approval_terminal_only with 0 keys",
			st, rep, fCodex.paneSendCalls.Load(), fCodex.sshSendCalls.Load())
	}

	// 3. OpenCode Herdr /screen & /reply fail closed when ScreenMatchV2=false.
	ocSID := "ses_p6killswitch01"
	ocDB := p5MakeOCV25DB(t, ocSID, []map[string]any{
		{
			"type": "tool", "id": "call_ks_oc", "name": "shell",
			"state":         map[string]any{"status": "running", "input": map[string]any{"command": "echo killswitch-oc"}},
			"_time_updated": 200,
		},
	}, "")
	ocEnv := setupP5OCHerdr(t, false, true, "v25", ocSID, ocDB, p5OCPermAnsi("Allow once"), 510, 610)
	ocScr := ocEnv.admin.do("GET", ocEnv.base+"screen", nil)
	mustStatus(t, ocScr, http.StatusOK, "OpenCode V2=off screen")
	if ocScr.json()["approval_readonly"] != true || ocScr.json()["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("OpenCode V2=off screen = %+v, want approval_readonly=true screen_match_v2_disabled", ocScr.json())
	}
	ocRep := ocEnv.admin.do("POST", ocEnv.base+"reply", map[string]any{
		"digest":      ocScr.json()["digest"],
		"instance_id": "call_ks_oc",
		"keys":        []string{"enter"},
		"choice":      "Allow once",
	})
	mustStatus(t, ocRep, http.StatusConflict, "OpenCode V2=off reply")
	if ocRep.code() != errCodeApprovalTerminalOnly || len(ocEnv.hd.typed()) != 0 {
		t.Fatalf("OpenCode V2=off reply = (%q, typed=%v), want approval_terminal_only with 0 keys", ocRep.code(), ocEnv.hd.typed())
	}

	// 4. Claude Herdr /screen & /reply also fail closed when ScreenMatchV2=false.
	hOff := newHarness(t, func(c *config.Config) {
		c.ScreenMatchV2 = false
	})
	adminOff := hOff.admin()
	hdOff := newFakeHerdr(t)
	hdOff.setScreen(claudeScreen)
	baseOff, _ := herdrReplyV2ClaudeEnv(t, hOff, adminOff, hdOff, func() []byte { return []byte(claudeLog) })
	hScr := adminOff.do("GET", baseOff+"screen", nil)
	mustStatus(t, hScr, http.StatusOK, "Herdr Claude V2=off screen")
	if hScr.json()["approval_readonly"] != true || hScr.json()["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("Herdr Claude V2=off screen = %+v, want approval_readonly=true screen_match_v2_disabled", hScr.json())
	}
	hRep := adminOff.do("POST", baseOff+"reply", map[string]any{
		"digest":      hScr.json()["digest"],
		"instance_id": "toolu_ks_claude",
		"keys":        []string{"1"},
		"choice":      "Yes",
	})
	mustStatus(t, hRep, http.StatusConflict, "Herdr Claude V2=off reply")
	if hRep.code() != errCodeApprovalTerminalOnly || len(hdOff.typed()) != 0 {
		t.Fatalf("Herdr Claude V2=off reply = (%q, typed=%v), want approval_terminal_only with 0 keys", hRep.code(), hdOff.typed())
	}

	// 5. Structured RPC approval STILL succeeds when ScreenMatchV2=false.
	var rpcCalled bool
	env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionDecide {
			rpcCalled = true
			var dp proto.PermissionDecideParams
			_ = json.Unmarshal(req.Params, &dp)
			resBytes, _ := json.Marshal(proto.PermissionDecideResult{
				OK:         true,
				ID:         dp.ID,
				ResolvedBy: proto.PermissionReasonCorral,
			})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	env.srv.screenMatchV2Enabled = false
	env.srv.approvalReceiptsEnabled = true
	env.sess.Persistence = store.PersistTmux
	env.sess.TmuxSession = "s1"
	env.sess.SetTmuxIdentity("$0", "99", "")
	env.srv.cfg = &config.Config{ScreenMatchV2: false, ApprovalReceipts: true, ExitedAgents: true}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x91)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	const rpcSID = "77777777-7777-4777-8777-777777777601"
	locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + rpcSID + "\nlog=/home/dev/.claude/projects/-work/" + rpcSID + ".jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = ch.Write([]byte(locateOut))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	permTarget := permLaunchTarget{
		OwnerID:       env.userID,
		HostID:        env.hostID,
		TmuxSession:   "s1",
		TmuxSessionID: "$0",
		TmuxPane:      "%0",
	}
	launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	stObj := env.srv.convos.get(convoStateKey(env.sess, "%0"))
	stObj.mu.Lock()
	stObj.agent = "claude"
	stObj.sid = rpcSID
	stObj.bind = &convoBind{Agent: "claude", Pane: "%0", Session: rpcSID}
	stObj.mu.Unlock()
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID:          "perm-p6-rpc",
		LaunchToken: launchTok,
		SessionID:   rpcSID,
		ToolUseID:   "toolu_p6_rpc_survives",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo rpc-ok"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}, permTarget)
	body, _ := json.Marshal(map[string]any{
		"request_id": "perm-p6-rpc",
		"pane":       "%0",
		"behavior":   "allow",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "dev", Role: "admin"}))
	rec := httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusOK || !rpcCalled {
		t.Fatalf("structured RPC with V2=off = (%d, %s, rpcCalled=%v), want 200 and rpcCalled=true", rec.Code, rec.Body.String(), rpcCalled)
	}
	recs, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", rpcSID, 10)
	if err != nil || len(recs) != 1 || recs[0].InstanceID != "toolu_p6_rpc_survives" {
		t.Fatalf("structured RPC receipt with V2=off = (%+v, %v), want 1 receipt with toolu_p6_rpc_survives", recs, err)
	}
}

func TestScreenMatchPhase6ApprovalReceiptsOffOptOut(t *testing.T) {
	ctx := context.Background()
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptConfirmMu.Unlock()
	})

	claudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"  echo receipts-off",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/home/dev/work","message":{"content":[{"type":"tool_use","id":"toolu_p6_recoff","name":"Bash","input":{"command":"echo receipts-off"}}]}}` + "\n"
	logAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_p6_recoff","content":"receipts-off"}]}}` + "\n"

	f := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555602", true, proto.DefaultFeatures(), claudeScreen, logPending)
	f.env.srv.screenMatchV2Enabled = true
	f.env.srv.approvalReceiptsEnabled = false
	f.logFn = func() string {
		if f.paneSendCalls.Load() > 0 {
			return logAnswered
		}
		return logPending
	}

	st, scr := f.call("screen", f.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "toolu_p6_recoff" {
		t.Fatalf("V2 screen with receipts=off = (%d, %+v), want toolu_p6_recoff", st, scr)
	}
	p := f.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_p6_recoff"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, rep := f.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("V2 call: reply with receipts=off = (%d, %+v), want 200 ok", st, rep)
	}
	if f.paneSendCalls.Load() != 1 || !strings.HasPrefix(f.lastPaneSend.Gate, "call:claude:") {
		t.Fatalf("expected 1 corrald call:claude: send with receipts=off, got calls=%d gate=%q", f.paneSendCalls.Load(), f.lastPaneSend.Gate)
	}
	f.env.srv.receiptVerifyWg.Wait()

	// DB stays empty and HTTP listing endpoint returns {"receipts":[]}.
	list, err := f.env.srv.store.ListApprovalReceipts(ctx, f.env.sess.ID, "%0", f.sid, 10)
	if err != nil || len(list) != 0 {
		t.Fatalf("DB receipts with receipts=off = (%+v, %v), want empty", list, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+f.env.sess.ID+"/approval-receipts?pane=%250&agent_session="+f.sid, nil)
	req.SetPathValue("id", f.env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: f.env.userID, Username: "dev", Role: "admin"}))
	rec := httptest.NewRecorder()
	f.env.srv.apiListApprovalReceipts(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /approval-receipts with receipts=off = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	var out struct {
		Receipts []any `json:"receipts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Receipts) != 0 {
		t.Fatalf("GET /approval-receipts with receipts=off body = %s, want empty receipts", rec.Body.String())
	}
}

func TestScreenMatchPhase6ParallelPendingCallsFailClosed(t *testing.T) {
	// 1. Claude >= 2 concurrent pending tool_use calls (distinct commands) ->
	//    InstanceAmbiguous -> approval_readonly=true + 409 approval_terminal_only (0 keys).
	claudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"  echo alpha",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	claudeParallelLog := `{"type":"assistant","cwd":"/home/dev/work","message":{"content":[{"type":"tool_use","id":"toolu_p6_a","name":"Bash","input":{"command":"echo alpha"}},{"type":"tool_use","id":"toolu_p6_b","name":"Bash","input":{"command":"echo beta"}}]}}` + "\n"
	fClaude := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555603", true, proto.DefaultFeatures(), claudeScreen, claudeParallelLog)

	st, scr := fClaude.call("screen", fClaude.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "ambiguous_call_id" {
		t.Fatalf("Claude parallel screen = (%d, %+v), want approval_readonly=true ambiguous_call_id", st, scr)
	}
	if _, hasID := scr["instance_id"]; hasID {
		t.Fatalf("Claude parallel screen must not attach instance_id: %+v", scr)
	}
	p := fClaude.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_p6_a"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	// Force SSH fallback to also verify gateway-side V2 refuses ambiguous call_id.
	fClaude.env.srv.corrald = nil
	st, rep := fClaude.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fClaude.sshSendCalls.Load() != 0 {
		t.Fatalf("Claude parallel reply = (%d, %+v, ssh=%d), want 409 approval_terminal_only with 0 keys", st, rep, fClaude.sshSendCalls.Load())
	}

	// 2. Codex >= 2 concurrent pending function_call calls (distinct commands) ->
	//    InstanceAmbiguous -> approval_readonly=true + 409 approval_terminal_only (0 keys).
	ts := time.Now().UTC().Format(time.RFC3339)
	codexScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo alpha",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	codexParallelLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_p6_a","name":"exec_command","arguments":"{\"cmd\":\"echo alpha\"}"}}`+"\n", ts) +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_p6_b","name":"exec_command","arguments":"{\"cmd\":\"echo beta\"}"}}`+"\n", ts)
	fCodex := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666603", false, nil, codexScreen, codexParallelLog)

	st, scr = fCodex.call("screen", fCodex.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "ambiguous_call_id" {
		t.Fatalf("Codex parallel screen = (%d, %+v), want approval_readonly=true ambiguous_call_id", st, scr)
	}
	if _, hasID := scr["instance_id"]; hasID {
		t.Fatalf("Codex parallel screen must not attach instance_id: %+v", scr)
	}
	p = fCodex.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_p6_a"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes, proceed (y)"
	st, rep = fCodex.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fCodex.sshSendCalls.Load() != 0 {
		t.Fatalf("Codex parallel reply = (%d, %+v, ssh=%d), want 409 approval_terminal_only with 0 keys", st, rep, fCodex.sshSendCalls.Load())
	}
}
