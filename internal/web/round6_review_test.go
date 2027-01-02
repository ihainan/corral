package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestRound6Item4_NoProcEscDoesNotUseStaleCachedSession verifies review-p2-4
// Section 3.4: on a no-/proc host (macOS/BSD) where the probe echoes the stale
// cached session ID as noProcSID after finding A's old log on disk, an Esc
// cancellation for the newly switched session B (same digest d, no instance_id)
// must NOT be blocked by A's 10-second dedup lock.
func TestRound6Item4_NoProcEscDoesNotUseStaleCachedSession(t *testing.T) {
	const sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa64"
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r6_noproc","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	var mu sync.Mutex
	inNoProcMode := false

	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	origDelays := receiptConfirmDelays
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, herdrSID string, _ int) (herdrClaudeProbeResult, bool) {
		mu.Lock()
		np := inNoProcMode
		mu.Unlock()
		lp := "/home/dev/.claude/projects/-home-dev-sample-project/" + sidA + ".jsonl"
		if np {
			// Simulate macOS/BSD host without /proc: probe cannot inspect live
			// foreground process, so it finds A's old log via cached herdrSID
			// and returns noProc=true, noProcSID=sidA.
			return herdrClaudeProbeResult{
				probed:    true,
				noProc:    true,
				noProcSID: herdrSID,
				noProcLog: lp,
				logSize:   int64(len(logPending)),
				logBytes:  []byte(logPending),
				logOK:     true,
				scanAt:    time.Now(),
			}, true
		}
		return herdrClaudeProbeResult{
			probed:           true,
			scanAt:           time.Now(),
			bootID:           "11111111-1111-4111-8111-111111111111",
			btime:            1700000000,
			hz:               100,
			fgClaude:         &convoProc{pid: 706, start: 4006, fg: true, sid: sidA, log: lp, agent: "claude"},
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
	// Stale herdr cache remains sidA throughout!
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:claude", "agent": "claude", "value": sidA},
	}}
	hd.setScreen(pwdScreen)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	eventually(t, "herdr pane cache carries stale sidA", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(sessID, "w1:p1")
		return ok && agentSession(hp) == sidA
	})

	sr := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr, http.StatusOK, "screen")
	dig := sr.json()["digest"].(string)

	// 1. Session A answers digest dig -> recorded in 10s dedup lock under sidA.
	rrA := admin.do("POST", base+"reply", map[string]any{
		"digest": dig, "instance_id": "toolu_r6_noproc", "keys": []string{"1"}, "choice": "Yes",
	})
	mustStatus(t, rrA, http.StatusOK, "reply session A")

	// 2. Switch probe to no-/proc mode returning stale noProcSID=sidA (cannot
	// verify live foreground session). Under Phase 6 V2, unverified no-/proc
	// Esc fails closed (409 approval_terminal_only, 0 extra keys) rather than
	// relying on stale cached sidA.
	mu.Lock()
	inNoProcMode = true
	mu.Unlock()
	typedBefore := len(hd.typed())
	rrEsc := admin.do("POST", base+"reply", map[string]any{
		"digest": dig,
		"keys":   []string{"esc"},
	})
	mustStatus(t, rrEsc, http.StatusConflict, "no-/proc Esc fails closed in Phase 6 V2")
	if rrEsc.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != typedBefore {
		t.Fatalf("no-/proc Esc = (%q, typed=%d->%d), want %s with 0 extra keys", rrEsc.code(), typedBefore, len(hd.typed()), errCodeApprovalTerminalOnly)
	}
	h.srv.receiptVerifyWg.Wait()
}

// TestRound6Item5_ClaudeRPCBoundPaneMustMatchLiveClaudeSession verifies
// review-p2-4 Section 3.5: even when the Claude launch token explicitly binds
// TmuxPane (e.g. "%1") or Herdr Pane (e.g. "w1:p1"), the server MUST confirm
// live that the bound pane's foreground Claude process is running the request's
// SessionID before writing or broadcasting a receipt. When mismatched or
// unverifiable, the RPC decision still returns 200 OK while skipping receipts.
func TestRound6Item5_ClaudeRPCBoundPaneMustMatchLiveClaudeSession(t *testing.T) {
	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa65"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb65"
	)

	makeTmuxLocateOut := func(pane, paneTTY, liveSID string, fg bool) string {
		var b strings.Builder
		b.WriteString("tmux=" + pane + " 99 " + paneTTY + " ✳ devbox\x00")
		b.WriteString("panetty=" + paneTTY + "\x00")
		if liveSID != "" {
			fgStr := "0"
			if fg {
				fgStr = "1"
			}
			b.WriteString(fmt.Sprintf(
				"pid=405\nstart=9005\nprocstart=9005\nfg=%s\nagent=claude\nsid=%s\nlog=/home/dev/.claude/projects/-home-dev-sample-project/%s.jsonl\nTMUX=/tmp/tmux-1000/default,99,0\nTMUX_PANE=%s\ntty=%s\x00",
				fgStr, liveSID, liveSID, pane, paneTTY,
			))
		}
		return b.String()
	}

	setupTmux := func(t *testing.T, locateOut string) (*fakeGatedEnv, *atomic.Int32) {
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
		var execCalls atomic.Int32
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				execCalls.Add(1)
				_, _ = ch.Write([]byte(locateOut))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		env.srv.approvalReceiptsEnabled = true
		env.sess.SetPersistence(store.PersistTmux)
		env.sess.TmuxSession = "corral-test"
		env.sess.SetTmuxIdentity("$1", "99", "/tmp/tmux-1000/default")
		env.srv.cfg = &config.Config{}
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x65)}
		env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
		return env, &execCalls
	}

	postDecision := func(t *testing.T, env *fakeGatedEnv, reqID, reqSID string, tgt permLaunchTarget, bodyPane string) (int, map[string]any) {
		tok, err := env.srv.permHooks.mintLaunchToken(tgt)
		if err != nil {
			t.Fatalf("mintLaunchToken: %v", err)
		}
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID: reqID, LaunchToken: tok, SessionID: reqSID, ToolName: "Bash",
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

	t.Run("tmux_bound_pane_running_other_session_skips_receipt", func(t *testing.T) {
		env, execCalls := setupTmux(t, makeTmuxLocateOut("%1", "/dev/pts/1", sidB, true))
		tgt := permLaunchTarget{
			OwnerID: env.userID, HostID: env.hostID,
			TmuxSession: "corral-test", TmuxPane: "%1",
		}
		code, resp := postDecision(t, env, "req_r6_tmux_stale", sidA, tgt, "%1")
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("RPC decide = (%d, %+v), want 200 ok", code, resp)
		}
		if execCalls.Load() == 0 {
			t.Fatal("expected live tmux Claude session verification for bound TmuxPane %1")
		}
		if _, hasReceipt := resp["receipt"]; hasReceipt {
			t.Fatalf("bound TmuxPane %%1 running sidB must NOT return receipt for sidA, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "%1", sidA, 30)
		if err != nil || len(list) != 0 {
			t.Fatalf("bound TmuxPane %%1 running sidB must NOT persist receipt for sidA, got (%+v, %v)", list, err)
		}
	})

	t.Run("tmux_bound_pane_running_matching_session_writes_receipt", func(t *testing.T) {
		env, execCalls := setupTmux(t, makeTmuxLocateOut("%1", "/dev/pts/1", sidA, true))
		tgt := permLaunchTarget{
			OwnerID: env.userID, HostID: env.hostID,
			TmuxSession: "corral-test", TmuxPane: "%1",
		}
		code, resp := postDecision(t, env, "req_r6_tmux_live", sidA, tgt, "%1")
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("RPC decide = (%d, %+v), want 200 ok", code, resp)
		}
		if execCalls.Load() == 0 {
			t.Fatal("expected live tmux Claude session verification for bound TmuxPane %1")
		}
		if _, hasReceipt := resp["receipt"]; !hasReceipt {
			t.Fatalf("bound TmuxPane %%1 running matching sidA must return receipt, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "%1", sidA, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("bound TmuxPane %%1 running matching sidA must persist 1 receipt, got (%+v, %v)", list, err)
		}
	})

	setupHerdr := func(t *testing.T, probeRes herdrClaudeProbeResult) (*fakeGatedEnv, permLaunchTarget, *atomic.Int32) {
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
		env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x66)}
		env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
		herdrDir := t.TempDir()
		herdrSock := filepath.Join(herdrDir, "herdr.sock")
		env.sess.SetHerdrIdentity(herdrSock, herdrDir)
		env.srv.herdrSocks.set(env.sess.ID, herdrSock)

		var probeCalls atomic.Int32
		notifyTimingMu.Lock()
		origProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			probeCalls.Add(1)
			return probeRes, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = origProbe
			notifyTimingMu.Unlock()
		})

		tgt := permLaunchTarget{
			OwnerID:        env.userID,
			HostID:         env.hostID,
			HerdrSocket:    herdrSock,
			HerdrWorkspace: "w1",
			Pane:           "w1:p1",
		}
		return env, tgt, &probeCalls
	}

	t.Run("herdr_bound_pane_running_other_session_skips_receipt", func(t *testing.T) {
		env, tgt, probeCalls := setupHerdr(t, herdrClaudeProbeResult{
			probed:   true,
			fgClaude: &convoProc{pid: 801, start: 5001, fg: true, sid: sidB, agent: "claude"},
		})
		code, resp := postDecision(t, env, "req_r6_herdr_stale", sidA, tgt, "w1:p1")
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("RPC decide = (%d, %+v), want 200 ok", code, resp)
		}
		if probeCalls.Load() == 0 {
			t.Fatal("expected live herdr Claude session probe for bound Pane w1:p1")
		}
		if _, hasReceipt := resp["receipt"]; hasReceipt {
			t.Fatalf("bound Herdr pane w1:p1 running sidB must NOT return receipt for sidA, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "w1:p1", sidA, 30)
		if err != nil || len(list) != 0 {
			t.Fatalf("bound Herdr pane w1:p1 running sidB must NOT persist receipt for sidA, got (%+v, %v)", list, err)
		}
	})

	t.Run("herdr_bound_pane_noproc_unverifiable_skips_receipt", func(t *testing.T) {
		env, tgt, probeCalls := setupHerdr(t, herdrClaudeProbeResult{
			probed:    true,
			noProc:    true,
			noProcSID: sidA,
		})
		code, resp := postDecision(t, env, "req_r6_herdr_noproc", sidA, tgt, "w1:p1")
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("RPC decide = (%d, %+v), want 200 ok", code, resp)
		}
		if probeCalls.Load() == 0 {
			t.Fatal("expected live herdr Claude session probe for bound Pane w1:p1")
		}
		if _, hasReceipt := resp["receipt"]; hasReceipt {
			t.Fatalf("unverifiable noProc Herdr pane must NOT return receipt for sidA, got %+v", resp)
		}
	})

	t.Run("herdr_bound_pane_running_matching_session_writes_receipt", func(t *testing.T) {
		env, tgt, probeCalls := setupHerdr(t, herdrClaudeProbeResult{
			probed:   true,
			fgClaude: &convoProc{pid: 802, start: 5002, fg: true, sid: sidA, agent: "claude"},
		})
		code, resp := postDecision(t, env, "req_r6_herdr_live", sidA, tgt, "w1:p1")
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("RPC decide = (%d, %+v), want 200 ok", code, resp)
		}
		if probeCalls.Load() == 0 {
			t.Fatal("expected live herdr Claude session probe for bound Pane w1:p1")
		}
		if _, hasReceipt := resp["receipt"]; !hasReceipt {
			t.Fatalf("bound Herdr pane w1:p1 running matching sidA must return receipt, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "w1:p1", sidA, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("bound Herdr pane w1:p1 running matching sidA must persist 1 receipt, got (%+v, %v)", list, err)
		}
	})
}
