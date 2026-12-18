package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

// TestRound3Item1_RealStatCursorDetectsRotateTruncateAndMidLine executes the
// actual POSIX logFileSnapshotCommand / logFileReadSinceCommand over SSH
// against a real temporary log file to verify fail-closed behavior on append,
// truncation, inode rotation, and mid-line snapshots.
func TestRound3Item1_RealStatCursorDetectsRotateTruncateAndMidLine(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sshSrv := h.sshServer(t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "CORRAL_LOGSNAP") && !strings.Contains(cmd, "CORRAL_LOGDELTA") {
			return nil
		}
		return func(ch ssh.Channel) {
			out, err := exec.Command("sh", "-c", cmd).Output()
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_ = ch.CloseWrite()
			code := uint32(0)
			if err != nil {
				code = 1
			}
			_, _ = ch.SendRequest("exit-status", false, []byte{byte(code >> 24), byte(code >> 16), byte(code >> 8), byte(code)})
		}
	})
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

	dir := t.TempDir()
	logFile := filepath.Join(dir, "11111111-1111-4111-8111-111111111111.jsonl")
	pending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_real_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	resultLine := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_real_1","content":"/home/dev/sample-project"}]}}` + "\n"

	// 1. Clean append after real stat+tail snapshot -> resolves Allowed.
	if err := os.WriteFile(logFile, []byte(pending), 0o600); err != nil {
		t.Fatal(err)
	}
	cur := h.srv.captureLogReceiptCursor(ctx, sess, "", "%0", "claude", logFile, false)
	if !cur.captured || cur.mockMode || !cur.atLineStart || cur.offset != int64(len(pending)) || cur.dev == "" || cur.inode == "" {
		t.Fatalf("unexpected real stat cursor: %+v", cur)
	}
	req := logReceiptConfirmReq{
		sess: sess, pane: "%0", agentKind: "claude",
		agentSession: "11111111-1111-4111-8111-111111111111",
		logPath:      logFile, origInstID: "toolu_real_1", cursor: cur,
	}
	if out := h.srv.checkLogCallOutcome(ctx, req); out.Resolved {
		t.Fatalf("no new bytes yet must not resolve, got %+v", out)
	}
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(resultLine); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if out := h.srv.checkLogCallOutcome(ctx, req); !out.Resolved || out.Verdict != convo.ReceiptVerdictAllowed {
		t.Fatalf("real append after stat cursor must resolve allowed, got %+v", out)
	}

	// 2. Truncate shorter than cursor offset -> fail closed even if result is written.
	if err := os.WriteFile(logFile, []byte(resultLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := h.srv.checkLogCallOutcome(ctx, req); out.Resolved {
		t.Fatalf("truncated file (< cursor offset) must fail closed, got %+v", out)
	}

	// 3. Rotate (create replacement file while original still exists so the
	//    new inode is guaranteed distinct, then atomically rename over logFile,
	//    larger than cursor offset) -> fail closed.
	rotatedTmp := logFile + ".rotated"
	if err := os.WriteFile(rotatedTmp, []byte(pending+resultLine+resultLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(rotatedTmp, logFile); err != nil {
		t.Fatal(err)
	}
	if out := h.srv.checkLogCallOutcome(ctx, req); out.Resolved {
		t.Fatalf("rotated file (new inode) must fail closed, got %+v", out)
	}

	// 4. Snapshot taken mid-line (file does not end with '\n') -> atLineStart=false -> fail closed.
	partial := pending + `{"type":"user","message":{"content":[`
	if err := os.WriteFile(logFile, []byte(partial), 0o600); err != nil {
		t.Fatal(err)
	}
	curMid := h.srv.captureLogReceiptCursor(ctx, sess, "", "%0", "claude", logFile, false)
	if !curMid.captured || curMid.atLineStart {
		t.Fatalf("mid-line snapshot must record atLineStart=false, got %+v", curMid)
	}
	f2, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.WriteString(`{"type":"tool_result","tool_use_id":"toolu_real_1","content":"ok"}]}}` + "\n" + resultLine)
	f2.Close()
	reqMid := req
	reqMid.cursor = curMid
	if out := h.srv.checkLogCallOutcome(ctx, reqMid); out.Resolved {
		t.Fatalf("mid-line snapshot must fail closed, got %+v", out)
	}
}

// TestRound3Item6And9_DefaultOffVsEnabledVerbatimEndToEndReply verifies that
// Codex call_id " x " is normalized to "x" when both switches are OFF
// (b2267e81 behavior), and preserved verbatim end-to-end when enabled.
func TestRound3Item6And9_DefaultOffVsEnabledVerbatimEndToEndReply(t *testing.T) {
	screen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"  $ pwd",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	pending := `{"timestamp":"2026-12-15T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":" x ","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	done := pending + `{"timestamp":"2026-12-15T01:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":" x ","output":"Process exited with code 0\nOutput:\n/home/dev/sample-project"}}` + "\n"

	const codexSID = "22222222-2222-4222-8222-222222222222"
	codexLogPath := "/home/dev/sample-project/rollout-2026-12-15T01-00-00-" + codexSID + ".jsonl"

	runCase := func(t *testing.T, enabled bool) {
		receiptConfirmMu.Lock()
		origDelays := receiptConfirmDelays
		origLogHook := receiptLogConfirmHook
		receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
		receiptLogConfirmHook = nil
		receiptConfirmMu.Unlock()
		t.Cleanup(func() {
			receiptConfirmMu.Lock()
			receiptConfirmDelays = origDelays
			receiptLogConfirmHook = origLogHook
			receiptConfirmMu.Unlock()
		})

		var logMu sync.Mutex
		curLog := pending
		var logReads atomic.Int32

		codexInstanceLogMu.Lock()
		origCodexLog := codexInstanceLogHook
		origCodexFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			logReads.Add(1)
			logMu.Lock()
			defer logMu.Unlock()
			return []byte(curLog), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			return &convoProc{pid: 301, start: 9001, fg: true, sid: codexSID, log: codexLogPath, agent: "codex"}
		}
		codexInstanceLogMu.Unlock()
		t.Cleanup(func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = origCodexLog
			codexFrontHook = origCodexFront
			codexInstanceLogMu.Unlock()
		})

		h := newHarness(t)
		h.srv.approvalReceiptsEnabled = enabled
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{
			"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
			"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": codexSID},
		}}
		hd.setScreen(screen)
		base, sessID := herdrReplyEnv(t, h, admin, hd)

		sr := admin.do("GET", base+"screen", nil)
		mustStatus(t, sr, http.StatusOK, "codex screen")
		dig, _ := sr.json()["digest"].(string)
		inst, _ := sr.json()["instance_id"].(string)

		if !enabled {
			if inst != "x" {
				t.Fatalf("default-off screen instance_id = %q, want trimmed \"x\"", inst)
			}
			readsBeforeReply := logReads.Load()
			rr := admin.do("POST", base+"reply", map[string]any{
				"digest":      dig,
				"instance_id": " x ",
				"keys":        []string{"enter"},
				"choice":      "Yes, proceed (y)",
			})
			mustStatus(t, rr, http.StatusOK, "default-off reply accepts trimmed call_id")
			readsAfterReply := logReads.Load()
			h.srv.receiptVerifyWg.Wait()
			if gotAfterWait := logReads.Load(); gotAfterWait != readsAfterReply {
				t.Fatalf("default-off reply must trigger 0 background log poll reads after HTTP return, got %d -> %d", readsAfterReply, gotAfterWait)
			}
			// Baseline b2267e81 herdr Codex reply performs 2 verifyCodexLiveCall reads
			// (initial + pre-enter final check) and 0 cursor-snapshot reads.
			if delta := readsAfterReply - readsBeforeReply; delta != 2 {
				t.Fatalf("default-off reply logReads delta = %d (want exactly 2 baseline verify reads, 0 cursor reads)", delta)
			}
			list, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", codexSID, 30)
			if err != nil || len(list) != 0 {
				t.Fatalf("default-off must write 0 receipts, got (%+v, %v)", list, err)
			}
			return
		}

		if inst != " x " {
			t.Fatalf("enabled screen instance_id = %q, want verbatim \" x \"", inst)
		}
		// Trimmed "x" MUST be rejected with 409 when verbatim mode is ON.
		rBad := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": "x",
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rBad, http.StatusConflict, "enabled reply must reject trimmed \"x\" for verbatim \" x \"")

		// Verbatim " x " succeeds and writes receipt with verbatim InstanceID == " x ".
		rOK := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": " x ",
			"keys":        []string{"enter"},
			"choice":      "Yes, proceed (y)",
		})
		mustStatus(t, rOK, http.StatusOK, "enabled reply with verbatim \" x \"")
		logMu.Lock()
		curLog = done
		logMu.Unlock()
		h.srv.receiptVerifyWg.Wait()

		list, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", codexSID, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("expected 1 receipt for verbatim call_id, got (%+v, %v)", list, err)
		}
		if list[0].InstanceID != " x " || list[0].Verdict != store.ReceiptVerdictAllowed {
			t.Fatalf("unexpected verbatim receipt: %+v", list[0])
		}
	}

	t.Run("default_off_normalizes", func(t *testing.T) { runCase(t, false) })
	t.Run("enabled_verbatim", func(t *testing.T) { runCase(t, true) })
}

// TestRound3Item7_HerdrCodexReceiptUsesLiveFrontSIDNotStalePane verifies that
// Herdr Codex receipts bind agent_session from the SAME live front check that
// supplied the rollout log path, never from stale herdr pane cache, and write
// 0 receipts if front.sid disagrees with the rollout filename UUID.
func TestRound3Item7_HerdrCodexReceiptUsesLiveFrontSIDNotStalePane(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
		receiptConfirmMu.Unlock()
	})

	const (
		staleSID = "11111111-1111-4111-8111-111111111111"
		liveSID  = "22222222-2222-4222-8222-222222222222"
	)
	screen := "Would you like to run the following command?\n\n  $ pwd\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\nPress enter to confirm or esc to cancel\n"
	pending := `{"timestamp":"2026-12-15T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_live_7","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	done := pending + `{"timestamp":"2026-12-15T01:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_live_7","output":"ok"}}` + "\n"

	var logMu sync.Mutex
	curLog := pending
	liveFront := &convoProc{
		pid: 401, start: 8001, fg: true, sid: liveSID,
		log:   "/home/dev/sample-project/rollout-2026-12-15T01-00-00-" + liveSID + ".jsonl",
		agent: "codex",
	}

	codexInstanceLogMu.Lock()
	origCodexLog := codexInstanceLogHook
	origCodexFront := codexFrontHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		logMu.Lock()
		defer logMu.Unlock()
		return []byte(curLog), true
	}
	codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
		logMu.Lock()
		defer logMu.Unlock()
		return liveFront
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexLog
		codexFrontHook = origCodexFront
		codexInstanceLogMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	hd := newFakeHerdr(t)
	// Stale herdr cache reports staleSID via real agent_session object, while live front is liveSID!
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": staleSID},
	}}
	hd.setScreen(screen)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	// N6: Wait for herdr watcher snapshot and assert cached herdr pane genuinely
	// resolves to staleSID via agentSession(hp) before submit.
	eventually(t, "herdr pane cache resolves to staleSID", func() bool {
		hpCached, okCached := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return okCached && agentSession(hpCached) == staleSID
	})

	sr := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr, http.StatusOK, "screen")
	dig, _ := sr.json()["digest"].(string)
	inst, _ := sr.json()["instance_id"].(string)

	rr := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": inst, "keys": []string{"enter"}, "choice": "Yes, proceed (y)",
	})
	mustStatus(t, rr, http.StatusOK, "reply")
	logMu.Lock()
	curLog = done
	logMu.Unlock()
	h.srv.receiptVerifyWg.Wait()

	staleList, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", staleSID, 30)
	if err != nil || len(staleList) != 0 {
		t.Fatalf("stale herdr session A must receive 0 receipts, got (%+v, %v)", staleList, err)
	}
	liveList, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", liveSID, 30)
	if err != nil || len(liveList) != 1 || liveList[0].InstanceID != "call_live_7" {
		t.Fatalf("live front session B must receive the 1 receipt, got (%+v, %v)", liveList, err)
	}

	// Now verify mismatch: front.sid != rollout path UUID -> 0 receipts written.
	pending2 := `{"timestamp":"2026-12-15T01:00:02Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_mismatch_7","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	done2 := pending2 + `{"timestamp":"2026-12-15T01:00:03Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_mismatch_7","output":"ok"}}` + "\n"
	logMu.Lock()
	curLog = pending2
	liveFront = &convoProc{
		pid: 401, start: 8001, fg: true, sid: liveSID,
		log:   "/home/dev/sample-project/rollout-2026-12-15T01-00-00-" + staleSID + ".jsonl",
		agent: "codex",
	}
	logMu.Unlock()
	sr2 := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr2, http.StatusOK, "screen 2")
	rr2 := admin.do("POST", base+"reply", map[string]any{
		"digest": sr2.json()["digest"].(string), "instance_id": sr2.json()["instance_id"].(string),
		"keys": []string{"enter"}, "choice": "Yes, proceed (y)",
	})
	mustStatus(t, rr2, http.StatusOK, "reply 2")
	logMu.Lock()
	curLog = done2
	logMu.Unlock()
	h.srv.receiptVerifyWg.Wait()

	liveList2, _ := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", liveSID, 30)
	if len(liveList2) != 1 {
		t.Fatalf("mismatched front.sid vs log path UUID must NOT write a receipt, got %+v", liveList2)
	}
}

// TestRound3Item8_NavKeysEnterUsesResolvedTargetNotInitialHighlight verifies
// that submitting ["down", "enter"] with empty b.Choice resolves intended
// verdict from option 2 ("No" -> denied), NOT the initially highlighted option 1
// ("Yes" -> allowed), so if the terminal allows it, actor_source is "external".
func TestRound3Item8_NavKeysEnterUsesResolvedTargetNotInitialHighlight(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_nav_deny","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logTerminalAllowed := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_nav_deny","content":"/home/dev/sample-project"}]}}` + "\n"

	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
	fSem.env.srv.approvalReceiptsEnabled = true
	dig, instID, _ := fSem.readScreen(t)
	fSem.mu.Lock()
	fSem.logFn = func() string {
		if fSem.paneSendCalls.Load() > 0 {
			return logTerminalAllowed
		}
		return logPending
	}
	fSem.mu.Unlock()

	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"down", "enter"}
	// Intentionally omit "choice" to reproduce Review Item 8!
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("down+enter reply = (%d, %+v), want 200", st, resp)
	}
	fSem.env.srv.receiptVerifyWg.Wait()

	list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 receipt, got (%+v, %v)", list, err)
	}
	r := list[0]
	if r.Verdict != store.ReceiptVerdictAllowed || r.ActorSource != store.ReceiptActorExternal || r.UserID != 0 || r.Username != "" {
		t.Fatalf("down+enter (target=No) vs log Allowed must record external with no web actor, got %+v", r)
	}
	audits, err := fSem.env.srv.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			t.Fatalf("external override must not write approval.confirmed audit: %+v", a)
		}
	}
}

// TestRound3Item10_ProcChangeAfterLogReadAbortsReceiptWrite verifies that if
// the foreground agent process PID/start changes between submit and after the
// log read returns, no receipt is written even when a terminal log output exists.
func TestRound3Item10_ProcChangeAfterLogReadAbortsReceiptWrite(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
		receiptConfirmMu.Unlock()
	})

	const codexSID = "33333333-3333-4333-8333-333333333333"
	logPath := "/home/dev/sample-project/rollout-2026-12-15T02-00-00-" + codexSID + ".jsonl"
	screen := "Would you like to run the following command?\n\n  $ pwd\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\nPress enter to confirm or esc to cancel\n"
	pending := `{"timestamp":"2026-12-15T02:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_proc_10","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	done := pending + `{"timestamp":"2026-12-15T02:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_proc_10","output":"ok"}}` + "\n"

	var mu sync.Mutex
	curLog := pending
	curProc := &convoProc{pid: 501, start: 7001, fg: true, sid: codexSID, log: logPath, agent: "codex"}

	codexInstanceLogMu.Lock()
	origCodexLog := codexInstanceLogHook
	origCodexFront := codexFrontHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		mu.Lock()
		defer mu.Unlock()
		out := []byte(curLog)
		if curLog == done {
			// Simulate process restart right as log read finishes!
			curProc = &convoProc{pid: 999, start: 9999, fg: true, sid: codexSID, log: logPath, agent: "codex"}
		}
		return out, true
	}
	codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
		mu.Lock()
		defer mu.Unlock()
		return curProc
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexLog
		codexFrontHook = origCodexFront
		codexInstanceLogMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": codexSID},
	}}
	hd.setScreen(screen)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	sr := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr, http.StatusOK, "screen")
	rr := admin.do("POST", base+"reply", map[string]any{
		"digest": sr.json()["digest"].(string), "instance_id": sr.json()["instance_id"].(string),
		"keys": []string{"enter"}, "choice": "Yes, proceed (y)",
	})
	mustStatus(t, rr, http.StatusOK, "reply")
	mu.Lock()
	curLog = done
	mu.Unlock()
	h.srv.receiptVerifyWg.Wait()

	list, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", codexSID, 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("PID/start change after log read must write 0 receipts, got (%+v, %v)", list, err)
	}
}

// TestRound3Item12_FreeTextQuestionAnswerCapturesCursorAndWritesAnsweredNoBody
// verifies that submitting a free-text answer to Codex request_user_input
// snapshots the cursor, confirms verdict="answered" with web_key attribution,
// and never stores the user's answer text in receipts or audits.
func TestRound3Item12_FreeTextQuestionAnswerCapturesCursorAndWritesAnsweredNoBody(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
		receiptConfirmMu.Unlock()
	})

	const (
		codexSID   = "55555555-5555-4555-8555-555555555555"
		secretWord = "secret-cobalt-blue-42"
	)
	logPath := "/home/dev/sample-project/rollout-2026-12-15T03-00-00-" + codexSID + ".jsonl"
	qScreen := strings.Join([]string{
		"Questions 1/1",
		"Pick a color?",
		"› 1. Red",
		"  2. Type your own answer",
		"  enter to submit answer | esc to cancel",
	}, "\n")
	pending := `{"timestamp":"2026-12-15T03:00:00Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input","call_id":"call_q_text_12","arguments":"{\"questions\":[{\"id\":\"color\",\"question\":\"Pick a color?\"}]}"}}` + "\n"
	answered := pending + `{"timestamp":"2026-12-15T03:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_q_text_12","output":"{\"answers\":{\"color\":{\"answers\":[\"secret-cobalt-blue-42\"]}}}"}}` + "\n"

	var mu sync.Mutex
	curLog := pending
	codexInstanceLogMu.Lock()
	origCodexLog := codexInstanceLogHook
	origCodexFront := codexFrontHook
	codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
		mu.Lock()
		defer mu.Unlock()
		return []byte(curLog), true
	}
	codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
		return &convoProc{pid: 601, start: 6001, fg: true, sid: codexSID, log: logPath, agent: "codex"}
	}
	codexInstanceLogMu.Unlock()
	t.Cleanup(func() {
		codexInstanceLogMu.Lock()
		codexInstanceLogHook = origCodexLog
		codexFrontHook = origCodexFront
		codexInstanceLogMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": codexSID},
	}}
	hd.setScreen(qScreen)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	sr := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr, http.StatusOK, "question screen")
	dig, _ := sr.json()["digest"].(string)
	inst, _ := sr.json()["instance_id"].(string)
	if inst != "call_q_text_12" {
		t.Fatalf("question screen instance_id = %q, want call_q_text_12", inst)
	}

	rr := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": inst, "text": secretWord,
	})
	mustStatus(t, rr, http.StatusOK, "free-text question reply")
	mu.Lock()
	curLog = answered
	mu.Unlock()
	h.srv.receiptVerifyWg.Wait()

	list, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", codexSID, 30)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 answered receipt for free-text question, got (%+v, %v)", list, err)
	}
	r := list[0]
	if r.Verdict != store.ReceiptVerdictAnswered || r.ChoiceLabel != "Answered" || r.ActorSource != store.ReceiptActorWebKey || r.Username == "" || r.Command != "" {
		t.Fatalf("unexpected free-text question receipt: %+v", r)
	}
	blob, _ := json.Marshal(r)
	if strings.Contains(string(blob), secretWord) {
		t.Fatalf("receipt leaked free-text answer body: %s", string(blob))
	}
	audits, _ := h.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	for _, a := range audits {
		ab, _ := json.Marshal(a)
		if strings.Contains(string(ab), secretWord) {
			t.Fatalf("audit leaked free-text answer body: %s", string(ab))
		}
	}
}

// TestRound3Item13_QuestionOptionNoHasAnsweredIntentNotDenied verifies that
// choosing option "No" on Claude AskUserQuestion sets intendedVerdict="answered"
// (not "denied"), so web actor attribution is preserved when the log records
// answered.
func TestRound3Item13_QuestionOptionNoHasAnsweredIntentNotDenied(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
		receiptConfirmMu.Unlock()
	})

	askScreen := strings.Join([]string{
		"☐ Deploy",
		"Deploy to staging now?",
		"❯ 1. Yes",
		"  2. No",
		"  3. Type something.",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_ask_no_13","name":"AskUserQuestion","input":{"questions":[{"question":"Deploy to staging now?","header":"Deploy","options":[{"label":"Yes","description":""},{"label":"No","description":""}]}]}}]}}` + "\n"
	logAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask_no_13","content":"User has answered your questions: \"Deploy to staging now?\"=\"No\""}]},"toolUseResult":{"answers":{"Deploy to staging now?":"No"}}}` + "\n"

	fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), askScreen, logPending)
	fSem.env.srv.approvalReceiptsEnabled = true
	dig, instID, _ := fSem.readScreen(t)
	if instID != "toolu_ask_no_13" {
		t.Fatalf("AskUserQuestion instance_id = %q, want toolu_ask_no_13", instID)
	}
	fSem.mu.Lock()
	fSem.logFn = func() string {
		if fSem.paneSendCalls.Load() > 0 {
			return logAnswered
		}
		return logPending
	}
	fSem.mu.Unlock()

	p := fSem.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["keys"] = []string{"2"}
	p["choice"] = "No"
	st, resp := fSem.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("AskUserQuestion reply = (%d, %+v), want 200", st, resp)
	}
	fSem.env.srv.receiptVerifyWg.Wait()

	list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 AskUserQuestion receipt, got (%+v, %v)", list, err)
	}
	r := list[0]
	if r.Verdict != store.ReceiptVerdictAnswered || r.ChoiceLabel != "Answered" || r.ActorSource != store.ReceiptActorWebKey || r.Username == "" {
		t.Fatalf("AskUserQuestion selecting \"No\" must preserve web_key actor with answered verdict, got %+v", r)
	}
}

// TestRound3Item14_TenSecondDedupIncludesAgentSession verifies that the 10s
// reply dedup key isolates different agent_sessions on the same pane.
func TestRound3Item14_TenSecondDedupIncludesAgentSession(t *testing.T) {
	pr := &paneReply{}
	now := time.Now()
	pr.record("dig-1", "dig-1", "sid-A", "call_x", "state-1", now)

	if !pr.repeats("dig-1", "sid-A", "call_x", "state-1") {
		t.Fatal("same agent_session sid-A within 10s must be blocked as repeat")
	}
	if pr.repeats("dig-1", "sid-B", "call_x", "state-1") {
		t.Fatal("different agent_session sid-B on same pane must NOT be blocked by sid-A dedup")
	}
}

// TestRound3Item15_AlertWaitingPopulatesAgentSessionAndEndIfMatchStrict calls
// the REAL Server.alertWaiting creation path (P3 #5) and proves that
// al.agentSession is populated by production code and strictly enforced by
// retractPaneWaitAlertForInstance / endIfMatch (no empty wildcard).
func TestRound3Item15_AlertWaitingPopulatesAgentSessionAndEndIfMatchStrict(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_alert_15","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logPath := "/home/dev/.claude/projects/-home-dev-sample-project/" + sidB + ".jsonl"

	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:claude", "agent": "claude", "value": sidB},
	}}
	hd.setScreen(pwdScreen)

	sshSrv := h.sshServer(t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
				_, _ = ch.Write(b)
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		if strings.Contains(cmd, sidB+".jsonl") {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(logPending))
				_ = ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	})
	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hostID := int64(hr.json()["id"].(float64))
	hostRec, err := h.store.Host(context.Background(), uid, hostID)
	if err != nil {
		t.Fatalf("store.Host: %v", err)
	}
	sr := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sess, err := h.srv.terms.Get(uid, sr.json()["id"].(string))
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	h.srv.herdrSocks.set(sess.ID, hd.path)
	// Seed convo state so resolveClaudeLogForPane resolves logPath for toolu_alert_15.
	h.srv.convos.mu.Lock()
	if h.srv.convos.m == nil {
		h.srv.convos.m = map[string]*convoState{}
	}
	h.srv.convos.m[sess.ID+"\x00w1:p1"] = &convoState{agent: "claude", sid: sidB, log: logPath}
	h.srv.convos.mu.Unlock()

	getAlert := func(tag string) *waitAlert {
		h.srv.waitAlerts.mu.Lock()
		defer h.srv.waitAlerts.mu.Unlock()
		return h.srv.waitAlerts.sent[tag]
	}

	tag := h.srv.paneAlertTag(sess, "w1:p1")
	wait := h.srv.waitAlerts.begin(tag)
	tr := herdr.Transition{
		Pane: herdr.Pane{
			ID:           "w1:p1",
			Agent:        "claude",
			AgentStatus:  "blocked",
			AgentSession: &herdr.AgentSessionInfo{Source: "herdr:claude", Agent: "claude", Value: sidB},
		},
	}
	h.srv.alertWaiting(sess, hostRec, tr, wait, tag)

	// Confirm production alertWaiting sent the alert AND populated agentSession + instanceID.
	_ = waitForNotes(t, notes, mu, 1, time.Second)
	al := getAlert(tag)
	if al == nil || al.agentSession != sidB || al.instanceID != "toolu_alert_15" {
		t.Fatalf("production alertWaiting must populate agentSession=%q and instanceID=toolu_alert_15, got %+v", sidB, al)
	}

	// Wrong agent_session sidA must NOT retract sidB's alert.
	h.srv.retractPaneWaitAlertForInstance(sess, "w1:p1", sidA, "toolu_alert_15")
	if getAlert(tag) == nil {
		t.Fatal("receipt for sidA must NOT retract sidB's waitAlert")
	}
	// Empty agent_session must NOT act as wildcard.
	h.srv.retractPaneWaitAlertForInstance(sess, "w1:p1", "", "toolu_alert_15")
	if getAlert(tag) == nil {
		t.Fatal("empty agentSession must NOT retract waitAlert")
	}
	// Exact sidB + toolu_alert_15 retracts cleanly and sends quiet handled replacement.
	h.srv.retractPaneWaitAlertForInstance(sess, "w1:p1", sidB, "toolu_alert_15")
	if getAlert(tag) != nil {
		t.Fatal("exact matching sidB + toolu_alert_15 must retract waitAlert")
	}
	gotNotes := waitForNotes(t, notes, mu, 2, time.Second)
	if gotNotes[1].Kind != "handled" || !gotNotes[1].Replace {
		t.Fatalf("expected quiet handled replacement, got %+v", gotNotes[1])
	}
}

// TestRound3Item18_RPCPaneHandlingAndNoEmptyPaneWildcard verifies that:
//   - when request omits pane but launch token binds TmuxPane="%0", RPC receipt
//     is stored under authoritative "%0" (never "");
//   - when neither request nor launch token supplies an authoritative pane,
//     RPC decision succeeds but writes NO receipt and omits "receipt".
func TestRound3Item18_RPCPaneHandlingAndNoEmptyPaneWildcard(t *testing.T) {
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
	env.sess.Persistence = store.PersistTmux
	env.sess.TmuxSession = "corral-test"
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x74)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	const sid = "66666666-6666-4666-8666-666666666666"
	env.sess.SetTmuxIdentity("$1", "99", "/tmp/tmux-1000/default")
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			out := "tmux=%0 99 /dev/pts/0 ✳ devbox\x00panetty=/dev/pts/0\x00" +
				"pid=406\nstart=9006\nprocstart=9006\nfg=1\nagent=claude\nsid=" + sid +
				"\nlog=/home/dev/.claude/projects/-home-dev-sample-project/" + sid +
				".jsonl\nTMUX=/tmp/tmux-1000/default,99,0\nTMUX_PANE=%0\ntty=/dev/pts/0\x00"
			_, _ = ch.Write([]byte(out))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	runDecide := func(reqID string, tgt permLaunchTarget, bodyPane string) (int, map[string]any) {
		tok, err := env.srv.permHooks.mintLaunchToken(tgt)
		if err != nil {
			t.Fatalf("mintLaunchToken: %v", err)
		}
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID: reqID, LaunchToken: tok, SessionID: sid, ToolName: "Bash",
			ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
		}, tgt)
		payload := map[string]any{"request_id": reqID, "behavior": "allow"}
		if bodyPane != "" {
			payload["pane"] = bodyPane
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", env.sess.ID)
		req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
		rec := httptest.NewRecorder()
		env.srv.apiConversationPermission(rec, req)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec.Code, resp
	}

	// Case A: launch token has TmuxPane="%0", request omits pane -> stored under "%0".
	st, resp := runDecide("req_tmux_bound", permLaunchTarget{
		OwnerID: env.userID, HostID: env.hostID, TmuxSession: "corral-test", TmuxPane: "%0",
	}, "")
	if st != http.StatusOK || resp["ok"] != true {
		t.Fatalf("tmux-bound decide = (%d, %+v), want 200 ok", st, resp)
	}
	recMap, ok := resp["receipt"].(map[string]any)
	if !ok || recMap["pane"] != "%0" {
		t.Fatalf("tmux-bound RPC receipt must use authoritative pane %%0, got %+v", resp)
	}
	if list, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", sid, 30); err != nil || len(list) != 1 {
		t.Fatalf("expected 1 receipt under %%0, got (%+v, %v)", list, err)
	}

	// Case B: neither request nor launch token carries a pane -> 200 ok, NO receipt written or returned.
	stB, respB := runDecide("req_no_pane", permLaunchTarget{
		OwnerID: env.userID, HostID: env.hostID, TmuxSession: "corral-test",
	}, "")
	if stB != http.StatusOK || respB["ok"] != true {
		t.Fatalf("no-pane decide = (%d, %+v), want 200 ok", stB, respB)
	}
	if _, hasReceipt := respB["receipt"]; hasReceipt {
		t.Fatalf("RPC decide without authoritative pane must omit receipt, got %+v", respB)
	}
	if emptyPaneList, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "", sid, 30); err != nil || len(emptyPaneList) != 0 {
		t.Fatalf("empty pane must have 0 receipts, got (%+v, %v)", emptyPaneList, err)
	}
}

// TestRound3Item19_RPCConflictWithLegacyRowWritesFreshV2Receipt verifies that a
// pre-existing legacy row at the same (session, pane, agent_session, instance)
// does NOT block inserting a fresh v2 RPC receipt and is NEVER returned.
func TestRound3Item19_RPCConflictWithLegacyRowWritesFreshV2Receipt(t *testing.T) {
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
	env.sess.Persistence = store.PersistHerdr
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x75)}
	dbDir := t.TempDir()
	customStore, err := store.Open(dbDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = customStore.Close() })
	u, err := customStore.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	env.srv.store = customStore
	env.userID = u.ID
	env.sess.OwnerID = u.ID
	env.srv.auth = auth.NewService(customStore, time.Hour, 24*time.Hour)
	herdrDir := t.TempDir()
	herdrSock := filepath.Join(herdrDir, "herdr.sock")
	env.sess.SetHerdrIdentity(herdrSock, herdrDir)
	env.srv.herdrSocks.set(env.sess.ID, herdrSock)

	const sid = "77777777-7777-4777-8777-777777777777"
	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:   true,
			fgClaude: &convoProc{pid: 719, start: 1719, fg: true, sid: sid, agent: "claude"},
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = origProbe
		notifyTimingMu.Unlock()
	})
	// Seed a legacy row directly in SQLite (simulating pre-0059 upgraded data).
	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(dbDir, "corral.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer rawDB.Close()
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO approval_receipts
			(session_id, owner_id, host_id, pane, agent_session, instance_id, tool_name, command, choice_key, choice_label, user_id, username, created_at, evidence_source, verdict, actor_source)
		VALUES (?, ?, ?, 'w1:p1', ?, 'req_legacy_19', 'Bash', 'pwd', 'allow', 'Allowed', ?, 'legacy-user', ?, 'legacy', 'allowed', 'unknown')
	`, env.sess.ID, env.userID, env.hostID, sid, env.userID, time.Now().UnixMilli()-5000); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	tgt := permLaunchTarget{
		OwnerID: env.userID, HostID: env.hostID, HerdrSocket: herdrSock, HerdrWorkspace: "w1", Pane: "w1:p1",
	}
	tok, err := env.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID: "req_legacy_19", LaunchToken: tok, SessionID: sid, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
	}, tgt)

	raw, _ := json.Marshal(map[string]any{"request_id": "req_legacy_19", "pane": "w1:p1", "behavior": "allow"})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec := httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("RPC decide = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	recMap, ok := resp["receipt"].(map[string]any)
	if !ok || recMap["evidence_source"] != store.ReceiptEvidenceRPC || recMap["username"] != "alice" {
		t.Fatalf("RPC decide must insert and return fresh v2 rpc receipt (never legacy), got %+v", resp)
	}
}
