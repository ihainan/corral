package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestPhase2BothSwitchesDefaultOffMatchesMain verifies Phase 6 default-ON
// switches (approvalReceiptsEnabled and screenMatchV2Enabled) and explicit
// opt-out behavior: when disabled, no cursor reads occur, no receipts are
// written or listed, and screen-parsed terminal-key replies fail closed to
// 409 approval_terminal_only with 0 keys sent.
func TestPhase2BothSwitchesDefaultOffMatchesMain(t *testing.T) {
	ctx := context.Background()
	hDefault := newHarness(t)
	if !hDefault.srv.approvalReceiptsEnabled || !hDefault.srv.approvalReceiptsOn() {
		t.Fatal("approvalReceiptsEnabled must default to true in Phase 6")
	}
	if !hDefault.srv.screenMatchV2Enabled || !hDefault.srv.screenMatchV2On() {
		t.Fatal("screenMatchV2Enabled must default to true in Phase 6")
	}

	h := newHarness(t, func(c *config.Config) {
		c.ApprovalReceipts = false
		c.ScreenMatchV2 = false
	})
	if h.srv.approvalReceiptsEnabled || h.srv.approvalReceiptsOn() {
		t.Fatal("approvalReceiptsEnabled must respect explicit false opt-out")
	}
	if h.srv.screenMatchV2Enabled || h.srv.screenMatchV2On() {
		t.Fatal("screenMatchV2Enabled must respect explicit false opt-out")
	}

	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create devbox")
	hostID := int64(hr.json()["id"].(float64))
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sess, err := h.srv.terms.Get(uid, sr.json()["id"].(string))
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	var codexReads atomic.Int32
	codexInstanceLogMu.Lock()
	origCodexHook := codexInstanceLogHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		codexReads.Add(1)
		return []byte(`{"type":"response_item"}` + "\n"), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexHook
		codexInstanceLogMu.Unlock()
	})

	// captureLogReceiptCursor must perform ZERO reads when disabled.
	cur := h.srv.captureLogReceiptCursor(ctx, sess, "", "w1:p1", "codex", "/home/dev/sample-project/rollout.jsonl", false)
	if cur.captured || codexReads.Load() != 0 {
		t.Fatalf("captureLogReceiptCursor must be a no-op when disabled, got captured=%v reads=%d", cur.captured, codexReads.Load())
	}

	// GET /approval-receipts returns [] even if a v2 receipt row exists in DB.
	if _, _, err := h.store.CreateApprovalReceipt(ctx, store.ApprovalReceipt{
		SessionID: sess.ID, OwnerID: uid, HostID: hostID, Pane: "w1:p1",
		AgentSession: "agent-sid-off", InstanceID: "toolu_off_db",
		ChoiceLabel: "Allowed", UserID: uid, Username: "admin",
		CreatedAt: time.Now().UnixMilli(), EvidenceSource: store.ReceiptEvidenceLogResult,
		Verdict: store.ReceiptVerdictAllowed, ActorSource: store.ReceiptActorWebKey,
	}); err != nil {
		t.Fatalf("seed v2 receipt: %v", err)
	}
	res := admin.do("GET", "/api/sessions/"+sess.ID+"/approval-receipts?pane=w1:p1&agent_session=agent-sid-off", nil)
	mustStatus(t, res, http.StatusOK, "GET approval-receipts while disabled")
	if arr, ok := res.json()["receipts"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("GET /approval-receipts while disabled = %v, want []", res.json())
	}

	// Real /screen + /reply path with BOTH switches explicitly OFF:
	//   - fails closed to 409 approval_terminal_only with 0 keys sent;
	//   - performs ZERO cursor/log-poll reads and writes ZERO receipts.
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_off_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	fOff := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
	fOff.env.srv.approvalReceiptsEnabled = false
	fOff.env.srv.screenMatchV2Enabled = false
	var logReadsAfterScreen atomic.Int32
	dig, _, _ := fOff.readScreen(t)
	fOff.mu.Lock()
	fOff.logFn = func() string {
		logReadsAfterScreen.Add(1)
		return logPending
	}
	fOff.mu.Unlock()

	p := fOff.basePayload()
	p["digest"] = dig
	p["instance_id"] = "toolu_off_1"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fOff.call("reply", p)
	if st != http.StatusConflict || resp["error"] != errCodeApprovalTerminalOnly {
		t.Fatalf("screenMatchV2=off reply = (%d, %+v), want 409 %s", st, resp, errCodeApprovalTerminalOnly)
	}
	if fOff.paneSendCalls.Load() != 0 || fOff.sshSendCalls.Load() != 0 {
		t.Fatalf("screenMatchV2=off must send 0 keys, got pane=%d ssh=%d", fOff.paneSendCalls.Load(), fOff.sshSendCalls.Load())
	}
	fOff.env.srv.receiptVerifyWg.Wait()
	if got := logReadsAfterScreen.Load(); got != 0 {
		t.Fatalf("disabled reply must perform 0 extra remote log reads, got %d", got)
	}
	gotReceipts, err := fOff.env.srv.store.ListApprovalReceipts(ctx, fOff.env.sess.ID, "%0", fOff.sid, 30)
	if err != nil || len(gotReceipts) != 0 {
		t.Fatalf("disabled reply must write 0 receipts, got (%+v, %v)", gotReceipts, err)
	}
}

// TestPhase2PreSubmitCursorAndCodexYieldChain verifies:
//   - a result already present before the pre-submit logCursor NEVER confirms;
//   - Codex "Script running with cell ID ..." before or after cursor NEVER confirms;
//   - chained `wait` terminal output after cursor confirms with log-derived verdict.
func TestPhase2PreSubmitCursorAndCodexYieldChain(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origHook
		receiptConfirmMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create devbox")
	hostID := int64(hr.json()["id"].(float64))
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sess, err := h.srv.terms.Get(uid, sr.json()["id"].(string))
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	var logMu sync.Mutex
	var codexLog []byte
	codexInstanceLogMu.Lock()
	origCodexHook := codexInstanceLogHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		logMu.Lock()
		defer logMu.Unlock()
		return append([]byte(nil), codexLog...), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexHook
		codexInstanceLogMu.Unlock()
	})

	// 1. Pre-submit terminal output already in log -> must NOT confirm.
	preDone := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_pre_done","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_pre_done","output":"Process exited with code 0\nOutput:\n/home/dev/sample-project"}}` + "\n"
	logMu.Lock()
	codexLog = []byte(preDone)
	logMu.Unlock()
	curPre := h.srv.captureLogReceiptCursor(context.Background(), sess, "", "w1:p1", "codex", "/home/dev/sample-project/r1.jsonl", false)
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-sid-1",
		origInstID: "call_pre_done", toolName: "exec_command", command: "pwd",
		choiceKey: "1", choiceLabel: "Yes, proceed (y)", cursor: curPre,
		actorID: uid, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()
	list, err := h.store.ListApprovalReceipts(context.Background(), sess.ID, "w1:p1", "codex-sid-1", 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("pre-cursor terminal output must not create receipt, got (%+v, %v)", list, err)
	}

	// 2. Pre-submit Script running with cell ID cell_55 -> must NOT confirm until
	//    post-submit wait(cell_55) returns terminal Script completed.
	execPending := `{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call_yield_55","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_yield_55","output":[{"type":"input_text","text":"Script running with cell ID cell_55\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n"
	logMu.Lock()
	codexLog = []byte(execPending)
	logMu.Unlock()
	curYield := h.srv.captureLogReceiptCursor(context.Background(), sess, "", "w1:p1", "codex", "/home/dev/sample-project/r1.jsonl", false)

	// Poll 1 without terminal output -> still no receipt.
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-sid-1",
		origInstID: "call_yield_55", toolName: "exec", command: "ls /home/dev/sample-project",
		choiceKey: "1", choiceLabel: "Yes, proceed (y)", cursor: curYield,
		actorID: uid, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()
	list, _ = h.store.ListApprovalReceipts(context.Background(), sess.ID, "w1:p1", "codex-sid-1", 30)
	if len(list) != 0 {
		t.Fatalf("Script running without terminal wait output must not create receipt, got %+v", list)
	}

	// Append post-submit terminal wait(cell_55) -> confirms as Allowed with web_key attribution!
	waitDone := `{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"call_wait_55","arguments":"{\"cell_id\":\"cell_55\"}"}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_55","output":[{"type":"input_text","text":"Script completed\nWall time 1.2 seconds\nOutput:\n"}]}}` + "\n"
	logMu.Lock()
	codexLog = []byte(execPending + waitDone)
	logMu.Unlock()
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-sid-1",
		origInstID: "call_yield_55", toolName: "exec", command: "ls /home/dev/sample-project",
		choiceKey: "1", choiceLabel: "Yes, proceed (y)", cursor: curYield,
		actorID: uid, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()
	list, err = h.store.ListApprovalReceipts(context.Background(), sess.ID, "w1:p1", "codex-sid-1", 30)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 receipt after terminal wait output, got (%+v, %v)", list, err)
	}
	if list[0].Verdict != store.ReceiptVerdictAllowed || list[0].ChoiceLabel != "Allowed" || list[0].EvidenceSource != store.ReceiptEvidenceLogResult || list[0].ActorSource != store.ReceiptActorWebKey || list[0].Username != "admin" {
		t.Fatalf("unexpected v2 receipt fields: %+v", list[0])
	}
}

// TestPhase2TerminalRaceVerdictFromLogNoWebActor verifies that when the web
// user clicked Yes (intended=allowed) but the terminal user rejected first
// (log tool_result says rejected -> verdict=denied), the receipt records
// Denied from the log with actor_source=external and NO web user attribution
// or approval.confirmed audit attribution.
func TestPhase2TerminalRaceVerdictFromLogNoWebActor(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origHook
		receiptConfirmMu.Unlock()
	})

	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command",
		"",
		"  pwd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_race_deny","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logTerminalDenied := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_race_deny","content":"The user doesn't want to proceed with this tool use.","is_error":true}]}}` + "\n"

	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
	fSem.env.srv.approvalReceiptsEnabled = true
	dig, instID, _ := fSem.readScreen(t)
	if instID != "toolu_race_deny" {
		t.Fatalf("instance_id = %q, want toolu_race_deny", instID)
	}
	fSem.mu.Lock()
	fSem.logFn = func() string {
		if fSem.paneSendCalls.Load() > 0 {
			return logTerminalDenied
		}
		return logPending
	}
	fSem.mu.Unlock()

	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("semantic reply = (%d, %+v), want 200", st, resp)
	}
	fSem.env.srv.receiptVerifyWg.Wait()

	list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 receipt from log verdict, got (%+v, %v)", list, err)
	}
	r := list[0]
	if r.Verdict != store.ReceiptVerdictDenied || r.ChoiceLabel != "Denied" || r.EvidenceSource != store.ReceiptEvidenceLogResult {
		t.Fatalf("receipt must reflect actual log denial, got %+v", r)
	}
	if r.ActorSource != store.ReceiptActorExternal || r.UserID != 0 || r.Username != "" {
		t.Fatalf("terminal-override denial must clear web actor attribution, got actor_source=%q user_id=%d username=%q", r.ActorSource, r.UserID, r.Username)
	}

	audits, err := fSem.env.srv.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			t.Fatalf("disagreed terminal override must NOT write web approval.confirmed audit: %+v", a)
		}
	}
}

// TestPhase2TurnAbortAndProcessExitWriteNoReceipt exercises the real
// checkLogCallOutcome cursor path (not a fake Aborted hook) for:
//  1. a post-submit Codex turn_aborted event stopping polling on the first tick
//     with 0 receipts written;
//  2. a real session close racing during log read before a terminal result
//     returns, writing 0 receipts.
func TestPhase2TurnAbortAndProcessExitWriteNoReceipt(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origHook
		receiptConfirmMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(t.TempDir())
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create devbox")
	hostID := int64(hr.json()["id"].(float64))
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sess, err := h.srv.terms.Get(uid, sr.json()["id"].(string))
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}

	var logMu sync.Mutex
	var codexLog []byte
	var readCalls atomic.Int32
	var closeOnRead atomic.Bool
	codexInstanceLogMu.Lock()
	origCodexHook := codexInstanceLogHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		readCalls.Add(1)
		if closeOnRead.Load() {
			sess.Close("exit")
		}
		logMu.Lock()
		defer logMu.Unlock()
		return append([]byte(nil), codexLog...), true
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexHook
		codexInstanceLogMu.Unlock()
	})

	// 1. Real turn_aborted parsed through checkLogCallOutcome stops after 1 poll.
	pending := `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_abort_1","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	logMu.Lock()
	codexLog = []byte(pending)
	logMu.Unlock()
	curAbort := h.srv.captureLogReceiptCursor(context.Background(), sess, "", "w1:p1", "codex", "/home/dev/sample-project/r-abort.jsonl", false)
	readCalls.Store(0)

	logMu.Lock()
	codexLog = []byte(pending + `{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}` + "\n")
	logMu.Unlock()
	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-abort-1",
		origInstID: "call_abort_1", choiceKey: "1", choiceLabel: "Yes", cursor: curAbort,
		actorID: uid, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()

	if readCalls.Load() != 1 {
		t.Fatalf("real turn_aborted must stop polling immediately on first tick, got %d log reads", readCalls.Load())
	}
	list, err := h.store.ListApprovalReceipts(context.Background(), sess.ID, "w1:p1", "codex-abort-1", 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("turn abort must write 0 receipts, got (%+v, %v)", list, err)
	}

	// 2. Session exits while log read is in flight (even though log returns a terminal result) -> 0 receipts!
	pending2 := `{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_exit_1","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	logMu.Lock()
	codexLog = []byte(pending2)
	logMu.Unlock()
	curExit := h.srv.captureLogReceiptCursor(context.Background(), sess, "", "w1:p1", "codex", "/home/dev/sample-project/r-exit.jsonl", false)
	logMu.Lock()
	codexLog = []byte(pending2 + `{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_exit_1","output":"ok"}}` + "\n")
	logMu.Unlock()
	closeOnRead.Store(true)

	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "w1:p1", agentKind: "codex", agentSession: "codex-exit-1",
		origInstID: "call_exit_1", choiceKey: "1", choiceLabel: "Yes", cursor: curExit,
		actorID: uid, actorUsername: "admin",
	})
	h.srv.receiptVerifyWg.Wait()

	listExit, err := h.store.ListApprovalReceipts(context.Background(), sess.ID, "w1:p1", "codex-exit-1", 30)
	if err != nil || len(listExit) != 0 {
		t.Fatalf("session exit during log read must write 0 receipts, got (%+v, %v)", listExit, err)
	}
}

// TestPhase2StructuredRPCAgentSessionIsolation verifies that structured
// PermissionDecide RPC receipts require non-empty agent_session, record
// evidence_source="rpc" + actor_source="rpc" + canonical verdict, and isolate
// strictly by agent_session.
func TestPhase2StructuredRPCAgentSessionIsolation(t *testing.T) {
	ctx := context.Background()
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
		if req.Method == proto.MethodPermissionDecide {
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
	env.srv.approvalReceiptsEnabled = true
	env.sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x72)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
	herdrDir := t.TempDir()
	herdrSock := filepath.Join(herdrDir, "herdr.sock")
	env.sess.SetHerdrIdentity(herdrSock, herdrDir)
	env.srv.herdrSocks.set(env.sess.ID, herdrSock)

	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, wantSID string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:   true,
			fgClaude: &convoProc{pid: 511, start: 1511, fg: true, sid: wantSID, agent: "claude"},
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = origProbe
		notifyTimingMu.Unlock()
	})

	permTarget := permLaunchTarget{
		OwnerID:        env.userID,
		HostID:         env.hostID,
		HerdrSocket:    herdrSock,
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	}
	launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}

	decide := func(reqID, agentSID, behavior string) (int, map[string]any) {
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID:          reqID,
			LaunchToken: launchTok,
			SessionID:   agentSID,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls /home/dev/sample-project"}`),
			CreatedAtMs: time.Now().UnixMilli(),
		}, permTarget)
		rawBody, _ := json.Marshal(map[string]any{
			"request_id": reqID,
			"pane":       "w1:p1",
			"behavior":   behavior,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", env.sess.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
		rec := httptest.NewRecorder()
		env.srv.apiConversationPermission(rec, req)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec.Code, resp
	}

	// 1. Empty SessionID on RPC request -> decision succeeds, but NO receipt written or returned.
	st, resp := decide("perm-no-sid", "", "allow")
	if st != http.StatusOK || resp["ok"] != true {
		t.Fatalf("RPC decide without agent_session = (%d, %+v), want 200 ok", st, resp)
	}
	if _, hasReceipt := resp["receipt"]; hasReceipt {
		t.Fatalf("RPC decide with empty agent_session must omit receipt, got %+v", resp)
	}

	// 2. Non-empty SessionID -> receipt written with evidence_source=rpc, actor_source=rpc, verdict=allowed.
	st, resp = decide("perm-sid-alpha", "11111111-1111-4111-8111-111111111111", "allow")
	if st != http.StatusOK || resp["ok"] != true {
		t.Fatalf("RPC decide alpha = (%d, %+v), want 200 ok", st, resp)
	}
	recMap, ok := resp["receipt"].(map[string]any)
	if !ok || recMap["agent_session"] != "11111111-1111-4111-8111-111111111111" || recMap["evidence_source"] != store.ReceiptEvidenceRPC || recMap["verdict"] != store.ReceiptVerdictAllowed || recMap["actor_source"] != store.ReceiptActorRPC {
		t.Fatalf("unexpected RPC receipt payload: %+v", resp)
	}

	// 3. Another agent_session on the SAME pane does NOT see alpha's receipt.
	otherList, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "w1:p1", "22222222-2222-4222-8222-222222222222", 30)
	if err != nil || len(otherList) != 0 {
		t.Fatalf("other agent_session must see 0 RPC receipts, got (%+v, %v)", otherList, err)
	}
	alphaList, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "w1:p1", "11111111-1111-4111-8111-111111111111", 30)
	if err != nil || len(alphaList) != 1 || alphaList[0].InstanceID != "perm-sid-alpha" {
		t.Fatalf("alpha agent_session must see its 1 RPC receipt, got (%+v, %v)", alphaList, err)
	}
}
