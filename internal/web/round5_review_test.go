package web

import (
	"bytes"
	"context"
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

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestRound5Item2_ClaudeHerdrEscUsesLiveProbeSessionNotStaleCache verifies B14:
// when v2 switches are enabled and Claude switches from session A to session B
// while Herdr cache still says A, an Esc cancellation on session B (with or
// without instance_id) must NOT be blocked by A's 10-second dedup lock.
func TestRound5Item2_ClaudeHerdrEscUsesLiveProbeSessionNotStaleCache(t *testing.T) {
	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa52"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb52"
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r5_esc","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	runCase := func(t *testing.T, probeSessionB string, passInstanceID bool) {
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
			if sid == "" {
				return herdrClaudeProbeResult{probed: true, scanAt: time.Now()}, true
			}
			lp := "/home/dev/.claude/projects/-home-dev-sample-project/" + sid + ".jsonl"
			return herdrClaudeProbeResult{
				probed:           true,
				scanAt:           time.Now(),
				bootID:           "11111111-1111-4111-8111-111111111111",
				btime:            1700000000,
				hz:               100,
				fgClaude:         &convoProc{pid: 702, start: 4002, fg: true, sid: sid, log: lp, agent: "claude"},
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

		// 1. Session A answers prompt with digest dig -> 200 OK.
		rrA := admin.do("POST", base+"reply", map[string]any{
			"digest": dig, "instance_id": "toolu_r5_esc", "keys": []string{"1"}, "choice": "Yes",
		})
		mustStatus(t, rrA, http.StatusOK, "reply session A")

		// 2. Switch live Claude session to B (or unknown live session) while herdr cache stays A.
		mu.Lock()
		liveSID = probeSessionB
		mu.Unlock()

		escBody := map[string]any{
			"digest": dig,
			"keys":   []string{"esc"},
		}
		if passInstanceID {
			escBody["instance_id"] = "toolu_r5_esc"
		}
		rrEsc := admin.do("POST", base+"reply", escBody)
		if probeSessionB == "" || !passInstanceID {
			// Under Phase 6 V2, Esc without a bound instance_id or without a
			// verified live foreground session fails closed (409 approval_terminal_only).
			mustStatus(t, rrEsc, http.StatusConflict, "unverified Esc fails closed in Phase 6 V2")
			if rrEsc.code() != errCodeApprovalTerminalOnly {
				t.Fatalf("unverified Esc error = %q, want %s", rrEsc.code(), errCodeApprovalTerminalOnly)
			}
			h.srv.receiptVerifyWg.Wait()
			return
		}
		mustStatus(t, rrEsc, http.StatusOK, "Esc in session B must NOT be blocked by session A's 10s dedup")

		// 3. When live session B is known, a second duplicate Esc in session B within 10s IS deduped.
		rrEscDup := admin.do("POST", base+"reply", escBody)
		mustStatus(t, rrEscDup, http.StatusConflict, "duplicate Esc in same session B must be deduped")
		if code, _ := rrEscDup.json()["error"].(string); code != "already_answered" {
			t.Fatalf("duplicate Esc in session B error = %q, want already_answered", code)
		}
		h.srv.receiptVerifyWg.Wait()
	}

	t.Run("esc_without_instance_id_uses_live_session_B", func(t *testing.T) {
		runCase(t, sidB, false)
	})
	t.Run("esc_with_instance_id_uses_live_session_B", func(t *testing.T) {
		runCase(t, sidB, true)
	})
	t.Run("esc_unknown_live_session_does_not_fallback_to_stale_cache_A", func(t *testing.T) {
		runCase(t, "", false)
	})
}

// TestRound5Item3_ClaudeRPCTmuxPaneMustMatchLiveClaudeSession verifies B18:
// when a Claude launch token binds only TmuxSession (no TmuxPane), stale
// s.convos cache + existing tmux pane %1 running another process MUST NOT
// allow writing a receipt to %1 (RPC decision still succeeds); only when live
// pane inspection confirms foreground Claude session A on the target pane is a
// receipt written.
func TestRound5Item3_ClaudeRPCTmuxPaneMustMatchLiveClaudeSession(t *testing.T) {
	const (
		sidA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa53"
		sidB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbb53"
	)

	makeLocateOutput := func(pane, paneTTY, liveSID string, fg bool) string {
		var b strings.Builder
		b.WriteString("tmux=" + pane + " 99 " + paneTTY + " ✳ devbox\x00")
		b.WriteString("panetty=" + paneTTY + "\x00")
		if liveSID != "" {
			fgStr := "0"
			if fg {
				fgStr = "1"
			}
			b.WriteString(fmt.Sprintf(
				"pid=401\nstart=9001\nprocstart=9001\nfg=%s\nagent=claude\nsid=%s\nlog=/home/dev/.claude/projects/-home-dev-sample-project/%s.jsonl\nTMUX=/tmp/tmux-1000/default,99,0\nTMUX_PANE=%s\ntty=%s\x00",
				fgStr, liveSID, liveSID, pane, paneTTY,
			))
		}
		return b.String()
	}

	setup := func(t *testing.T, targetPane, locateOut string) (*fakeGatedEnv, *atomic.Int32) {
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
		env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x53)}
		env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

		// Seed STALE s.convos cache claiming targetPane still runs Claude sidA!
		st := env.srv.convos.get(convoStateKey(env.sess, targetPane))
		st.mu.Lock()
		st.agent = proto.PermissionAgentClaude
		st.sid = sidA
		st.bind = &convoBind{Agent: proto.PermissionAgentClaude, Session: sidA, Pane: targetPane}
		st.reason = ""
		st.mu.Unlock()

		return env, &execCalls
	}

	t.Run("stale_pane_running_other_session_skips_receipt_but_keeps_decision", func(t *testing.T) {
		// %1 exists in tmux session and s.convos cache says sidA,
		// but live /proc on %1 shows Claude sidB (session A moved to %2).
		env, execCalls := setup(t, "%1", makeLocateOutput("%1", "/dev/pts/1", sidB, true))
		tgt := permLaunchTarget{OwnerID: env.userID, HostID: env.hostID, TmuxSession: "corral-test"}
		tok, err := env.srv.permHooks.mintLaunchToken(tgt)
		if err != nil {
			t.Fatalf("mintLaunchToken: %v", err)
		}
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID: "req_b18_stale", LaunchToken: tok, SessionID: sidA, ToolName: "Bash",
			ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
		}, tgt)

		raw, _ := json.Marshal(map[string]any{
			"request_id": "req_b18_stale",
			"behavior":   "allow",
			"pane":       "%1",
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
		if execCalls.Load() == 0 {
			t.Fatal("expected live tmux Claude session verification over SSH")
		}
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if okVal, _ := resp["ok"].(bool); !okVal {
			t.Fatalf("expected ok=true, got %+v", resp)
		}
		if _, hasReceipt := resp["receipt"]; hasReceipt {
			t.Fatalf("stale pane %%1 running sidB must NOT return a receipt for sidA, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "%1", sidA, 30)
		if err != nil || len(list) != 0 {
			t.Fatalf("stale pane %%1 must NOT persist any receipt for sidA, got (%+v, %v)", list, err)
		}
	})

	t.Run("live_pane_running_matching_claude_session_writes_receipt", func(t *testing.T) {
		env, execCalls := setup(t, "%2", makeLocateOutput("%2", "/dev/pts/2", sidA, true))
		tgt := permLaunchTarget{OwnerID: env.userID, HostID: env.hostID, TmuxSession: "corral-test"}
		tok, err := env.srv.permHooks.mintLaunchToken(tgt)
		if err != nil {
			t.Fatalf("mintLaunchToken: %v", err)
		}
		env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
			ID: "req_b18_live", LaunchToken: tok, SessionID: sidA, ToolName: "Bash",
			ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
		}, tgt)

		raw, _ := json.Marshal(map[string]any{
			"request_id": "req_b18_live",
			"behavior":   "allow",
			"pane":       "%2",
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
		if execCalls.Load() == 0 {
			t.Fatal("expected live tmux Claude session verification over SSH")
		}
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if _, hasReceipt := resp["receipt"]; !hasReceipt {
			t.Fatalf("live verified pane %%2 running sidA must return receipt, got %+v", resp)
		}
		list, err := env.srv.store.ListApprovalReceipts(context.Background(), env.sess.ID, "%2", sidA, 30)
		if err != nil || len(list) != 1 {
			t.Fatalf("live verified pane %%2 must persist 1 receipt for sidA, got (%+v, %v)", list, err)
		}
	})
}

// TestRound5Item4_DefaultOffHerdrClaudeDoesNotRecordSemanticHashAcrossEndpoints
// verifies review-p2-3 Section 4 #2: when both switches are OFF, Herdr's Claude
// reply must NOT record verifiedClaude.sem.FullHash in the 10-second dedup lock,
// matching b2267e81 so a subsequent conversation/reply with a different screen
// digest d2 != d1 is NOT blocked at dedup by semantic FullHash alone.
func TestRound5Item4_DefaultOffHerdrClaudeDoesNotRecordSemanticHashAcrossEndpoints(t *testing.T) {
	const sid = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa54"
	screen1 := strings.Join([]string{
		"status line before: 12s",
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
	screen2 := strings.Join([]string{
		"status line after: 18s (different outside prompt)",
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
	logPending := `{"type":"assistant","cwd":"/home/dev/sample-project","message":{"content":[{"type":"tool_use","id":"toolu_r5_4","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"

	sem1, ok1 := convo.ParseClaudePromptSemantic(screen1)
	sem2, ok2 := convo.ParseClaudePromptSemantic(screen2)
	if !ok1 || !ok2 || sem1.FullHash == "" || sem1.FullHash != sem2.FullHash {
		t.Fatalf("test fixture must produce identical non-empty FullHash across screen1/screen2: ok=(%v,%v) h=(%q,%q)", ok1, ok2, sem1.FullHash, sem2.FullHash)
	}

	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		lp := "/home/dev/.claude/projects/-home-dev-sample-project/" + sid + ".jsonl"
		return herdrClaudeProbeResult{
			probed:           true,
			scanAt:           time.Now(),
			bootID:           "11111111-1111-4111-8111-111111111111",
			btime:            1700000000,
			hz:               100,
			fgClaude:         &convoProc{pid: 704, start: 4004, fg: true, sid: sid, log: lp, agent: "claude"},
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
		notifyTimingMu.Unlock()
	})

	hDefault := newHarness(t)
	if !hDefault.srv.approvalReceiptsEnabled || !hDefault.srv.screenMatchV2Enabled {
		t.Fatal("expected both switches default ON in Phase 6")
	}

	h := newHarness(t, func(c *config.Config) {
		c.ApprovalReceipts = false
		c.ScreenMatchV2 = false
	})
	if h.srv.approvalReceiptsEnabled || h.srv.screenMatchV2Enabled {
		t.Fatal("expected explicit opt-out to set both switches OFF")
	}
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked",
		"agent_session": map[string]any{"source": "herdr:claude", "agent": "claude", "value": sid},
	}}
	hd.setScreen(screen1)
	base, sessID := herdrReplyEnv(t, h, admin, hd)

	sr1 := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr1, http.StatusOK, "herdr screen1")
	dig1 := sr1.json()["digest"].(string)

	// 1. With ScreenMatchV2 explicitly OFF, Herdr reply fails closed (409 approval_terminal_only, 0 keys)
	//    and does NOT record any semantic FullHash in the dedup lock.
	rr1 := admin.do("POST", base+"reply", map[string]any{
		"digest": dig1, "instance_id": "toolu_r5_4", "keys": []string{"1"}, "choice": "Yes",
	})
	mustStatus(t, rr1, http.StatusConflict, "herdr reply1 fails closed when ScreenMatchV2=off")
	if rr1.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
		t.Fatalf("herdr reply1 = (%q, typed=%v), want %s and 0 keys", rr1.code(), hd.typed(), errCodeApprovalTerminalOnly)
	}

	// 2. Screen outside prompt changes to screen2 (digest d2 != d1, same FullHash).
	hd.setScreen(screen2)
	sr2 := admin.do("GET", base+"screen", nil)
	mustStatus(t, sr2, http.StatusOK, "herdr screen2")
	dig2 := sr2.json()["digest"].(string)
	if dig2 == dig1 {
		t.Fatalf("expected different digest for screen2, both = %q", dig1)
	}

	// Verify directly on the shared physical-pane replyLock that Herdr did NOT
	// record Claude's FullHash when both switches are OFF.
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sessObj, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get(%q): %v", sessID, err)
	}
	lock, err := h.srv.replies.lock(context.Background(), h.srv.convoReplyKey(sessObj, "w1:p1"))
	if err != nil {
		t.Fatalf("replies.lock: %v", err)
	}
	repeated := lock.repeats(dig2, "", "toolu_r5_4", sem2.FullHash)
	recordedHash := lock.stateHash
	h.srv.replies.unlock(lock)
	if recordedHash != "" {
		t.Fatalf("opt-out herdr Claude reply must NOT record semantic FullHash in dedup lock, got %q", recordedHash)
	}
	if repeated {
		t.Fatalf("opt-out cross-endpoint dedup must NOT match d2 != d1 via Claude semantic FullHash (stateHash=%q)", recordedHash)
	}
}

// TestRound5Item6_DefaultOffClaudeRPCSkipsRemoteTmuxPaneVerification verifies
// review-p2-3 Section 4 #4: when approvalReceiptsEnabled is OFF, Claude RPC
// success must NOT run any remote tmux pane verification over SSH.
func TestRound5Item6_DefaultOffClaudeRPCSkipsRemoteTmuxPaneVerification(t *testing.T) {
	const sid = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaa56"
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
	var sshExecCount atomic.Int32
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			sshExecCount.Add(1)
			_, _ = ch.Write([]byte("panetty=/dev/pts/1\x00"))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	// Switches explicitly OFF (default)!
	env.srv.approvalReceiptsEnabled = false
	env.srv.screenMatchV2Enabled = false
	env.sess.SetPersistence(store.PersistTmux)
	env.sess.TmuxSession = "corral-test"
	env.sess.SetTmuxIdentity("$1", "99", "/tmp/tmux-1000/default")
	env.srv.cfg = &config.Config{}
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x56)}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	// Seed s.convos cache so the old Round 4 code path enters verifyTmuxPaneAccessLive!
	st := env.srv.convos.get(convoStateKey(env.sess, "%1"))
	st.mu.Lock()
	st.agent = proto.PermissionAgentClaude
	st.sid = sid
	st.bind = &convoBind{Agent: proto.PermissionAgentClaude, Session: sid, Pane: "%1"}
	st.reason = ""
	st.mu.Unlock()

	tgt := permLaunchTarget{OwnerID: env.userID, HostID: env.hostID, TmuxSession: "corral-test"}
	tok, err := env.srv.permHooks.mintLaunchToken(tgt)
	if err != nil {
		t.Fatalf("mintLaunchToken: %v", err)
	}
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID: "req_r5_6_off", LaunchToken: tok, SessionID: sid, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"pwd"}`), CreatedAtMs: time.Now().UnixMilli(),
	}, tgt)

	raw, _ := json.Marshal(map[string]any{
		"request_id": "req_r5_6_off",
		"behavior":   "allow",
		"pane":       "%1",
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
	if got := sshExecCount.Load(); got != 0 {
		t.Fatalf("default-off Claude RPC must NOT run any remote tmux pane check over SSH, got %d SSH exec calls", got)
	}
}
