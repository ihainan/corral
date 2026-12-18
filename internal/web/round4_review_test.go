package web

import (
	"bytes"
	"context"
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

// TestRound4N1_FillDraftDoesNotStartReceiptOrAudit verifies that submitting
// fill:true on a Claude AskUserQuestion prompt (draft fill without Enter)
// NEVER captures a receipt cursor, NEVER starts log polling, NEVER writes a
// receipt, and NEVER writes an approval.confirmed audit when the terminal user
// subsequently submits an answer.
func TestRound4N1_FillDraftDoesNotStartReceiptOrAudit(t *testing.T) {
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

	scr := makeClaudeAskDraftScreen(true, "Type something.")
	logPending := makeClaudeAskLogEntry("toolu_fill_n1")
	logTerminalAnswered := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_fill_n1","content":"ok"}]},"toolUseResult":{"answers":{"Once enabled, how far may ordinary members go?":"red"}}}` + "\n"

	f := newSSHFallbackReplyFixture(t, false, scr, logPending)
	f.env.srv.approvalReceiptsEnabled = true
	dig, instID, _ := f.readScreen(t)
	if instID != "toolu_fill_n1" {
		t.Fatalf("screen instance_id = %q, want toolu_fill_n1", instID)
	}
	f.mu.Lock()
	f.logFn = func() string {
		if f.sshSendCalls.Load() > 0 {
			return logTerminalAnswered
		}
		return logPending
	}
	f.mu.Unlock()

	p := f.basePayload()
	p["digest"] = dig
	p["instance_id"] = instID
	p["fill"] = true
	p["text"] = "blue"
	st, resp := f.call("reply", p)
	if st != http.StatusOK {
		t.Fatalf("fill reply = (%d, %+v), want 200", st, resp)
	}
	f.env.srv.receiptVerifyWg.Wait()

	list, err := f.env.srv.store.ListApprovalReceipts(context.Background(), f.env.sess.ID, "%0", f.sid, 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("fill:true draft must NOT create any receipt, got (%+v, %v)", list, err)
	}
	audits, err := f.env.srv.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, a := range audits {
		if a.Action == "approval.confirmed" {
			t.Fatalf("fill:true draft must NOT write approval.confirmed audit: %+v", a)
		}
	}
}

// TestRound4N2_WebAskUserQuestionErrorStaysAllowedNotAnswered verifies end-to-end
// through the real semantic /reply + checkLogCallOutcome path that:
//   - AskUserQuestion with non-rejection error (is_error=true, "internal error")
//     keeps verdict="allowed" (NOT rewritten to "answered" by toolName) and clears
//     web actor attribution (external, no approval.confirmed audit).
//   - Bash whose output starts with "User has answered your questions: demo"
//     without toolUseResult.answers keeps verdict="allowed" with web_key actor.
func TestRound4N2_WebAskUserQuestionErrorStaysAllowedNotAnswered(t *testing.T) {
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

	t.Run("ask_user_question_internal_error_not_answered", func(t *testing.T) {
		askScreen := strings.Join([]string{
			"☐ Deploy",
			"Deploy to staging now?",
			"❯ 1. Yes",
			"  2. No",
			"  3. Type something.",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_n2_err","name":"AskUserQuestion","input":{"questions":[{"question":"Deploy to staging now?","header":"Deploy","options":[{"label":"Yes","description":""},{"label":"No","description":""}]}]}}]}}` + "\n"
		logErr := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_n2_err","is_error":true,"content":"internal error"}]}}` + "\n"

		fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), askScreen, logPending)
		fSem.env.srv.approvalReceiptsEnabled = true
		dig, instID, _ := fSem.readScreen(t)
		fSem.mu.Lock()
		fSem.logFn = func() string {
			if fSem.paneSendCalls.Load() > 0 {
				return logErr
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
			t.Fatalf("reply = (%d, %+v), want 200", st, resp)
		}
		fSem.env.srv.receiptVerifyWg.Wait()

		list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("expected 1 receipt, got (%+v, %v)", list, err)
		}
		r := list[0]
		if r.Verdict != store.ReceiptVerdictAllowed || r.ActorSource != store.ReceiptActorExternal || r.Username != "" {
			t.Fatalf("AskUserQuestion internal error must stay verdict=allowed actor_source=external, got %+v", r)
		}
		audits, _ := fSem.env.srv.store.ListAudit(context.Background(), store.AuditQuery{Limit: 50})
		for _, a := range audits {
			if a.Action == "approval.confirmed" {
				t.Fatalf("AskUserQuestion internal error must NOT write approval.confirmed audit: %+v", a)
			}
		}
	})

	t.Run("bash_output_prefix_stays_allowed_with_web_key", func(t *testing.T) {
		pwdScreen := "────────────────────────────────────────────────────────────\nBash command\n\n  pwd\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel\n"
		logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_n2_bash","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
		logOut := logPending + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_n2_bash","content":"User has answered your questions: demo"}]}}` + "\n"

		fSem := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), pwdScreen, logPending)
		fSem.env.srv.approvalReceiptsEnabled = true
		dig, instID, _ := fSem.readScreen(t)
		fSem.mu.Lock()
		fSem.logFn = func() string {
			if fSem.paneSendCalls.Load() > 0 {
				return logOut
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
			t.Fatalf("reply = (%d, %+v), want 200", st, resp)
		}
		fSem.env.srv.receiptVerifyWg.Wait()

		list, err := fSem.env.srv.store.ListApprovalReceipts(context.Background(), fSem.env.sess.ID, "%0", fSem.sid, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("expected 1 receipt, got (%+v, %v)", list, err)
		}
		if list[0].Verdict != store.ReceiptVerdictAllowed || list[0].ActorSource != store.ReceiptActorWebKey {
			t.Fatalf("Bash output starting with answered text must stay verdict=allowed actor_source=web_key, got %+v", list[0])
		}
	})
}

// TestRound4N4_DefaultOffDedupMatchesBaselineWhileEnabledIsolatesBySession
// proves that when both switches are OFF, the 10-second dedup preserves
// b2267e81 behavior (409 already_answered for same digest+call_id across
// sessions), while when enabled it isolates by agent_session.
func TestRound4N4_DefaultOffDedupMatchesBaselineWhileEnabledIsolatesBySession(t *testing.T) {
	const (
		sidA = "11111111-1111-4111-8111-111111111111"
		sidB = "22222222-2222-4222-8222-222222222222"
	)
	screen := "Would you like to run the following command?\n\n  $ pwd\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\nPress enter to confirm or esc to cancel\n"
	pending := `{"timestamp":"2026-12-15T01:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_n4","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"

	runMode := func(t *testing.T, enabled bool) {
		receiptConfirmMu.Lock()
		origDelays := receiptConfirmDelays
		receiptConfirmDelays = []time.Duration{5 * time.Millisecond}
		receiptConfirmMu.Unlock()
		t.Cleanup(func() {
			receiptConfirmMu.Lock()
			receiptConfirmDelays = origDelays
			receiptConfirmMu.Unlock()
		})

		var mu sync.Mutex
		activeSID := sidA
		codexInstanceLogMu.Lock()
		origLog := codexInstanceLogHook
		origFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			return []byte(pending), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			mu.Lock()
			sid := activeSID
			mu.Unlock()
			return &convoProc{pid: 410, start: 1001, fg: true, sid: sid, log: "/home/dev/sample-project/rollout-2026-12-15T01-00-00-" + sid + ".jsonl", agent: "codex"}
		}
		codexInstanceLogMu.Unlock()
		t.Cleanup(func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = origLog
			codexFrontHook = origFront
			codexInstanceLogMu.Unlock()
		})

		h := newHarness(t)
		h.srv.approvalReceiptsEnabled = enabled
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{
			"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
			"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": sidA},
		}}
		hd.setScreen(screen)
		base, _ := herdrReplyEnv(t, h, admin, hd)

		sr1 := admin.do("GET", base+"screen", nil)
		mustStatus(t, sr1, http.StatusOK, "screen A")
		dig := sr1.json()["digest"].(string)
		rr1 := admin.do("POST", base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_n4", "keys": []string{"enter"}, "choice": "Yes, proceed (y)",
		})
		mustStatus(t, rr1, http.StatusOK, "reply A")

		// Immediately switch pane to session B with same digest & call_id.
		mu.Lock()
		activeSID = sidB
		mu.Unlock()
		hd.agents = []any{map[string]any{
			"pane_id": "w1:p1", "agent": "codex", "agent_status": "blocked",
			"agent_session": map[string]any{"source": "herdr:codex", "agent": "codex", "value": sidB},
		}}
		rr2 := admin.do("POST", base+"reply", map[string]any{
			"digest": dig, "instance_id": "call_n4", "keys": []string{"enter"}, "choice": "Yes, proceed (y)",
		})
		if !enabled {
			mustStatus(t, rr2, http.StatusConflict, "default-off dedup must preserve b2267e81 409 already_answered")
			if code, _ := rr2.json()["error"].(string); code != "already_answered" {
				t.Fatalf("default-off error = %q, want already_answered", code)
			}
		} else {
			mustStatus(t, rr2, http.StatusOK, "enabled dedup must isolate session B from session A")
		}
		h.srv.receiptVerifyWg.Wait()
	}

	t.Run("default_off_matches_b2267e81", func(t *testing.T) { runMode(t, false) })
	t.Run("enabled_isolates_by_session", func(t *testing.T) { runMode(t, true) })
}

// TestRound4N5_CodexRealSnapshotPreservesCellAcross65KiBNoise runs real POSIX
// stat+tail snapshot and delta commands against a real temp rollout file with
// 65,536 bytes of event_msg noise between `Script running with cell ID cell_7`
// and the submit cursor, verifying that post-submit wait(cell_7) still confirms
// as Allowed.
func TestRound4N5_CodexRealSnapshotPreservesCellAcross65KiBNoise(t *testing.T) {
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

	const sid = "77777777-7777-4777-8777-777777777771"
	logFile := filepath.Join(t.TempDir(), "rollout-2026-12-15T05-00-00-"+sid+".jsonl")
	pre := `{"timestamp":"2026-12-15T05:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"x","input":"await tools.exec_command({cmd:'ls /home/dev/sample-project'})"}}` + "\n" +
		`{"timestamp":"2026-12-15T05:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"Script running with cell ID cell_7\nWall time 10.0 seconds\nOutput:\n"}]}}` + "\n" +
		`{"timestamp":"2026-12-15T05:00:03Z","type":"event_msg","payload":{"type":"agent_reasoning","text":"` + strings.Repeat("a", 65536) + `"}}` + "\n"
	if err := os.WriteFile(logFile, []byte(pre), 0o600); err != nil {
		t.Fatal(err)
	}

	cur := h.srv.captureLogReceiptCursor(ctx, sess, "", "%0", "codex", logFile, false)
	if !cur.captured || cur.mockMode || !cur.atLineStart {
		t.Fatalf("unexpected real codex snapshot cursor: %+v", cur)
	}

	post := `{"timestamp":"2026-12-15T05:00:04Z","type":"response_item","payload":{"type":"function_call","name":"wait","call_id":"w","arguments":"{\"cell_id\":\"cell_7\"}"}}` + "\n" +
		`{"timestamp":"2026-12-15T05:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"w","output":"Script completed"}}` + "\n"
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(post); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	req := logReceiptConfirmReq{
		sess: sess, pane: "%0", agentKind: "codex", agentSession: sid,
		logPath: logFile, origInstID: "x", toolName: "exec", cursor: cur,
	}
	out := h.srv.checkLogCallOutcome(ctx, req)
	if !out.Resolved || out.Verdict != convo.ReceiptVerdictAllowed {
		t.Fatalf("Codex real snapshot across 65KiB noise must resolve wait(cell_7) as allowed, got %+v", out)
	}
}

// TestRound4Item1_CursorFailureTerminatesPollingPermanently verifies that once
// CORRAL_LOGDELTA_FAIL is observed (e.g. file truncated to 0), polling
// permanently terminates on tick 1 and NEVER retries even if the same inode is
// later rewritten with an equal-length prefix plus a terminal result.
func TestRound4Item1_CursorFailureTerminatesPollingPermanently(t *testing.T) {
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

	ctx := context.Background()
	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	const sid = "88888888-8888-4888-8888-888888888881"
	logFile := filepath.Join(t.TempDir(), "rollout-2026-12-15T06-00-00-"+sid+".jsonl")
	px := `{"timestamp":"2026-12-15T06:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	py := `{"timestamp":"2026-12-15T06:00:01Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"y","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
	fx := `{"timestamp":"2026-12-15T06:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"x","output":"ok"}}` + "\n"
	if len(px) != len(py) {
		t.Fatalf("test invariant: len(px)=%d != len(py)=%d", len(px), len(py))
	}
	if err := os.WriteFile(logFile, []byte(px), 0o600); err != nil {
		t.Fatal(err)
	}

	var deltaCalls atomic.Int32
	sshSrv := h.sshServer(t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "CORRAL_LOGSNAP") && !strings.Contains(cmd, "CORRAL_LOGDELTA") {
			return nil
		}
		return func(ch ssh.Channel) {
			isDelta := strings.Contains(cmd, "CORRAL_LOGDELTA")
			if isDelta {
				deltaCalls.Add(1)
			}
			out, err := exec.Command("sh", "-c", cmd).Output()
			if isDelta && deltaCalls.Load() == 1 {
				// Immediately after tick 1 observes truncation (CORRAL_LOGDELTA_FAIL),
				// rewrite SAME INODE with equal-length P(y) + F(x).
				f, oerr := os.OpenFile(logFile, os.O_WRONLY|os.O_TRUNC, 0o600)
				if oerr == nil {
					_, _ = f.WriteString(py + fx)
					_ = f.Close()
				}
			}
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

	cur := h.srv.captureLogReceiptCursor(ctx, sess, "", "%0", "codex", logFile, false)
	if !cur.captured || cur.mockMode {
		t.Fatalf("expected real stat cursor, got %+v", cur)
	}
	// Truncate file to 0 before tick 1 so tick 1 gets CORRAL_LOGDELTA_FAIL.
	if err := os.Truncate(logFile, 0); err != nil {
		t.Fatal(err)
	}

	h.srv.startLogApprovalConfirm(logReceiptConfirmReq{
		sess: sess, pane: "%0", agentKind: "codex", agentSession: sid,
		logPath: logFile, origInstID: "x", toolName: "exec_command",
		choiceKey: "1", choiceLabel: "Yes, proceed (y)", cursor: cur,
		actorID: uid, actorUsername: "root",
	})
	h.srv.receiptVerifyWg.Wait()

	if got := deltaCalls.Load(); got != 1 {
		t.Fatalf("CORRAL_LOGDELTA_FAIL must terminate polling permanently on tick 1, got %d delta polls", got)
	}
	list, err := h.store.ListApprovalReceipts(ctx, sess.ID, "%0", sid, 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("rewritten file after CORRAL_LOGDELTA_FAIL must write 0 receipts, got (%+v, %v)", list, err)
	}
}

// TestRound4Item10_NonForegroundProcAndPIDReuseAbortReceiptWrite covers BOTH:
//   - Item 10: after terminal log read returns, PID/start/sid unchanged but fg
//     changes from true to false -> MUST abort receipt write.
//   - N7: after terminal log read returns, PID=501 and fg=true unchanged, only
//     start changes from 7001 to 7002 (PID reuse) -> MUST abort receipt write.
//
// Both subtests assert that both the terminal log read AND post-read live proc
// re-check actually executed.
func TestRound4Item10_NonForegroundProcAndPIDReuseAbortReceiptWrite(t *testing.T) {
	runSub := func(t *testing.T, nextProc func(sid, logPath string) *convoProc) {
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

		const codexSID = "33333333-3333-4333-8333-333333333310"
		logPath := "/home/dev/sample-project/rollout-2026-12-15T02-00-00-" + codexSID + ".jsonl"
		screen := "Would you like to run the following command?\n\n  $ pwd\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\nPress enter to confirm or esc to cancel\n"
		pending := `{"timestamp":"2026-12-15T02:00:00Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call_proc_r4","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n"
		done := pending + `{"timestamp":"2026-12-15T02:00:01Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_proc_r4","output":"ok"}}` + "\n"

		var mu sync.Mutex
		curLog := pending
		curProc := &convoProc{pid: 501, start: 7001, fg: true, sid: codexSID, log: logPath, agent: "codex"}
		var terminalReads atomic.Int32
		var postReadFrontChecks atomic.Int32

		codexInstanceLogMu.Lock()
		origCodexLog := codexInstanceLogHook
		origCodexFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			mu.Lock()
			defer mu.Unlock()
			out := []byte(curLog)
			if curLog == done {
				terminalReads.Add(1)
				curProc = nextProc(codexSID, logPath)
			}
			return out, true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			if terminalReads.Load() > 0 {
				postReadFrontChecks.Add(1)
			}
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

		if terminalReads.Load() == 0 {
			t.Fatal("expected terminal log read to occur during confirmation poll")
		}
		if postReadFrontChecks.Load() == 0 {
			t.Fatal("expected post-read foreground process verification to occur")
		}
		list, err := h.store.ListApprovalReceipts(context.Background(), sessID, "w1:p1", codexSID, 30)
		if err != nil || len(list) != 0 {
			t.Fatalf("expected 0 receipts when live process verification fails, got (%+v, %v)", list, err)
		}
	}

	t.Run("fg_becomes_false_same_pid_and_start", func(t *testing.T) {
		runSub(t, func(sid, logPath string) *convoProc {
			return &convoProc{pid: 501, start: 7001, fg: false, sid: sid, log: logPath, agent: "codex"}
		})
	})

	t.Run("same_pid_different_start_pid_reuse", func(t *testing.T) {
		runSub(t, func(sid, logPath string) *convoProc {
			return &convoProc{pid: 501, start: 7002, fg: true, sid: sid, log: logPath, agent: "codex"}
		})
	})
}

// TestRound4Item14_ClaudeHerdrDedupUsesLiveProbeSessionNotStaleCache verifies
// that on the Claude Herdr reply path (with v2 switch enabled), 10-second dedup
// runs against the authoritative live-probed Claude session ID, NOT the stale
// herdr pane cache.
func TestRound4Item14_ClaudeHerdrDedupUsesLiveProbeSessionNotStaleCache(t *testing.T) {
	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa14"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb14"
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_c14","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	var mu sync.Mutex
	liveSID := sidA

	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	origDelays := receiptConfirmDelays
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		mu.Lock()
		sid := liveSID
		mu.Unlock()
		lp := "/home/dev/.claude/projects/-home-dev-sample-project/" + sid + ".jsonl"
		return herdrClaudeProbeResult{
			probed:           true,
			scanAt:           time.Now(),
			bootID:           "11111111-1111-4111-8111-111111111111",
			btime:            1700000000,
			hz:               100,
			fgClaude:         &convoProc{pid: 701, start: 4001, fg: true, sid: sid, log: lp, agent: "claude"},
			fgClaudeCount:    1,
			paneClaudeCount:  1,
			totalClaudeCount: 1,
			herdrLogOK:       true,
			herdrLogMtimeRaw: "1700000100",
			logSize:          int64(len(logPending)),
			logBytes:         []byte(logPending),
			logOK:            true,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = origProbe
		receiptConfirmDelays = origDelays
		notifyTimingMu.Unlock()
	})

	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	hd := newFakeHerdr(t)
	// Stale herdr cache remains sidA for BOTH replies!
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:claude", "agent": "claude", "value": sidA},
	}}
	hd.setScreen(pwdScreen)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	// Confirm cached herdr pane really carries stale sidA (after watcher snapshot lands).
	eventually(t, "herdr pane cache carries stale sidA", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && agentSession(hp) == sidA
	})

	sr := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr, http.StatusOK, "screen")
	dig := sr.json()["digest"].(string)

	// 1. Reply in live session A -> 200 OK.
	rr1 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": "toolu_c14", "keys": []string{"1"}, "choice": "Yes",
	})
	mustStatus(t, rr1, http.StatusOK, "reply session A")

	// 2. Duplicate replay in SAME live session A within 10s -> 409 already_answered.
	rrDup := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": "toolu_c14", "keys": []string{"1"}, "choice": "Yes",
	})
	mustStatus(t, rrDup, http.StatusConflict, "duplicate in same session A must be blocked")
	if code, _ := rrDup.json()["error"].(string); code != "already_answered" {
		t.Fatalf("duplicate in same session A error = %q, want already_answered", code)
	}

	// 3. Switch live foreground Claude to session B while herdr cache STILL says A!
	mu.Lock()
	liveSID = sidB
	mu.Unlock()
	rrB := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": "toolu_c14", "keys": []string{"1"}, "choice": "Yes",
	})
	mustStatus(t, rrB, http.StatusOK, "reply in live session B must NOT be blocked by stale herdr cache A")
	h.srv.receiptVerifyWg.Wait()
}

// TestRound4Item15_AlertWaitingUsesAuthoritativeLogSIDOverStaleHerdrCache
// reproduces the same-process session switch where herdr still reports stale
// session A while resolveClaudeLogForPane resolves authoritative session B's
// log. Production alertWaiting MUST bind al.agentSession to B (same source as
// al.instanceID), so A's late receipt cannot retract B's notification.
func TestRound4Item15_AlertWaitingUsesAuthoritativeLogSIDOverStaleHerdrCache(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	h := newHarness(t)
	h.srv.approvalReceiptsEnabled = true
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa15"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb15"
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_x15","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	logPathB := "/home/dev/.claude/projects/-home-dev-sample-project/" + sidB + ".jsonl"

	hd := newFakeHerdr(t)
	// Stale herdr cache reports sidA!
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:claude", "agent": "claude", "value": sidA},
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
		if strings.Contains(cmd, sidB+".jsonl") || strings.Contains(cmd, "non-uuid-log.jsonl") {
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

	// Record authoritative lineage: same process switched from prior session A to live session B.
	logPathA := "/home/dev/.claude/projects/-home-dev-sample-project/" + sidA + ".jsonl"
	h.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 900, 12345, "claude", sidA, logPathA, "term-1", time.Now().Add(-2*time.Second))
	h.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 900, 12345, "claude", sidB, logPathB, "term-1", time.Now())
	h.srv.convos.mu.Lock()
	if h.srv.convos.m == nil {
		h.srv.convos.m = map[string]*convoState{}
	}
	h.srv.convos.m[sess.ID+"\x00w1:p1"] = &convoState{agent: "claude", sid: sidB, log: logPathB}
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
			AgentSession: &herdr.AgentSessionInfo{Source: "herdr:claude", Agent: "claude", Value: sidA},
		},
	}
	h.srv.alertWaiting(sess, hostRec, tr, wait, tag)
	_ = waitForNotes(t, notes, mu, 1, time.Second)

	al := getAlert(tag)
	if al == nil || al.instanceID != "toolu_x15" {
		t.Fatalf("expected waitAlert with instanceID=toolu_x15, got %+v", al)
	}
	if al.agentSession != sidB {
		t.Fatalf("alertWaiting must bind agentSession to authoritative log session B (%q), NOT stale herdr cache A (%q); got %q", sidB, sidA, al.agentSession)
	}

	// Late receipt for session A + toolu_x15 MUST NOT retract B's alert!
	h.srv.retractPaneWaitAlertForInstance(sess, "w1:p1", sidA, "toolu_x15")
	if getAlert(tag) == nil {
		t.Fatal("late receipt for stale session A must NOT retract session B's alert")
	}
	// Exact receipt for session B + toolu_x15 retracts cleanly.
	h.srv.retractPaneWaitAlertForInstance(sess, "w1:p1", sidB, "toolu_x15")
	if getAlert(tag) != nil {
		t.Fatal("matching receipt for session B must retract alert")
	}
}

// TestRound4Item18_ClaudeRPCRejectsUnboundClientPaneForReceipt verifies that
// when a Claude launch token binds only TmuxSession (no TmuxPane) and the
// client supplies an unverified pane "%99", the RPC succeeds without writing or
// returning a receipt for "%99".
func TestRound4Item18_ClaudeRPCRejectsUnboundClientPaneForReceipt(t *testing.T) {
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
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x76)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	const sid = "99999999-9999-4999-8999-999999999918"
	tgt := permLaunchTarget{
		OwnerID:     env.userID,
		HostID:      env.hostID,
		TmuxSession: "corral-test",
		// Intentionally NO TmuxPane bound!
	}
	tok, err := env.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID: "req_unbound_18", LaunchToken: tok, SessionID: sid, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
	}, tgt)

	raw, _ := json.Marshal(map[string]any{
		"request_id": "req_unbound_18",
		"behavior":   "allow",
		"pane":       "%99", // client-supplied, syntactically valid, NOT bound or verified
	})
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
	if _, hasReceipt := resp["receipt"]; hasReceipt {
		t.Fatalf("unbound client-supplied pane %%99 must NOT return a receipt, got %+v", resp)
	}
	list, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%99", sid, 30)
	if err != nil || len(list) != 0 {
		t.Fatalf("unbound client-supplied pane %%99 must NOT persist any receipt, got (%+v, %v)", list, err)
	}
}
