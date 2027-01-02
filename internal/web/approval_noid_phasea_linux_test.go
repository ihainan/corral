//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// TestNoIDPhaseAFourCombosReplyRefusedAndChatModeAllowed verifies the full 4-way
// production matrix (corrald vs SSH fallback x tmux vs herdr):
//   - agy, devin, and OpenCode 2.0-2.4 standalone approval replies via
//     /conversation/reply and Server.runGated are refused with HTTP 409
//     approval_terminal_only / exit 28 and send zero keys;
//   - normal chat (afree/dfree/ofree) and mode switching (amode/mode) still
//     succeed across all 4 combinations.
func TestNoIDPhaseAFourCombosReplyRefusedAndChatModeAllowed(t *testing.T) {
	combos := []struct {
		name        string
		useCorrald  bool
		persistence string
		pane        string
	}{
		{"corrald_tmux", true, store.PersistTmux, "%0"},
		{"corrald_herdr", true, store.PersistHerdr, "w1:p1"},
		{"ssh_tmux", false, store.PersistTmux, "%0"},
		{"ssh_herdr", false, store.PersistHerdr, "w1:p1"},
	}

	agents := []struct {
		name string
		sid  string
		log  string
	}{
		{"agy", "11111111-1111-1111-1111-111111111111", "/tmp/agy.jsonl"},
		{"devin", "brave-otter", "/tmp/sessions.db"},
		{"opencode", "ses_noid2024test", "/home/alice/.local/share/opencode/opencode.db"},
	}

	for _, combo := range combos {
		t.Run(combo.name, func(t *testing.T) {
			for _, ag := range agents {
				t.Run("convo_reply_refused_"+ag.name, func(t *testing.T) {
					var paneSendCalls atomic.Int32
					locateSID := ag.sid
					if ag.name == "opencode" {
						locateSID = convoNoSession
					}
					locateOut := func() string {
						if combo.persistence == store.PersistHerdr {
							return "panetty=/dev/pts/1\x00" +
								"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + locateSID + "\nlog=" + ag.log + "\ncwd=/repo\nagent=" + ag.name + "\nanc=50:herdr\nHERDR_PANE_ID=" + combo.pane + "\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
						}
						return "tmux=" + combo.pane + " 99 /dev/pts/1\x00" +
							"panetty=/dev/pts/1\x00" +
							"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + locateSID + "\nlog=" + ag.log + "\ncwd=/repo\nagent=" + ag.name + "\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=" + combo.pane + "\ntty=/dev/pts/1\x00"
					}
					env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
						switch req.Method {
						case proto.MethodAgentLocate:
							resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut())})
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						case proto.MethodPaneSend:
							paneSendCalls.Add(1)
							resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0})
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						}
					})
					env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
						return func(ch ssh.Channel) {
							defer ch.Close()
							switch {
							case strings.Contains(cmd, "corral-send-"):
								_, _ = io.Copy(io.Discard, ch)
								env.sshCount.Add(1)
							case strings.Contains(cmd, "session_v2") && strings.Contains(cmd, "opencode"):
								_, _ = ch.Write([]byte(`{"k":"sid","id":"` + ag.sid + `","now":1700000000000}` + "\n"))
							default:
								// Locate script via SSH fallback.
								_, _ = ch.Write([]byte(locateOut()))
							}
							_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
						}
					})
					sess := env.sess
					sess.SetPersistence(combo.persistence)
					if combo.persistence == store.PersistTmux {
						sess.TmuxSession = "s1"
						sess.SetTmuxIdentity("$0", "99", "/tmp/tmux")
					}
					env.srv.cfg = &config.Config{}
					env.srv.pending = map[int64]map[*liveSocket]struct{}{}
					env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}
					env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
					if !combo.useCorrald {
						env.srv.setCorraldManager(nil)
					}
					if ag.name == "opencode" {
						st := env.srv.convos.get(convoStateKey(sess, combo.pane))
						st.mu.Lock()
						st.agent = "opencode"
						st.sid = ag.sid
						oc := convo.NewOpenCode()
						oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v20_24"}` + "\n"))
						st.parser = oc
						st.mu.Unlock()
					}
					_, loginHash, err := auth.NewToken()
					if err != nil {
						t.Fatal(err)
					}
					if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
						t.Fatal(err)
					}
					u := &store.User{ID: env.userID, Username: "alice", Role: "admin"}
					body, _ := json.Marshal(map[string]any{
						"pane":    combo.pane,
						"pid":     100,
						"start":   200,
						"session": ag.sid,
						"digest":  strings.Repeat("a", 64),
						"keys":    []string{"enter"},
					})
					req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/reply", bytes.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					req.SetPathValue("id", sess.ID)
					req = req.WithContext(context.WithValue(context.WithValue(req.Context(), userKey, u), loginKey, loginHash))
					rec := httptest.NewRecorder()
					env.srv.convoPress(rec, req, "reply")

					if rec.Code != http.StatusConflict {
						t.Fatalf("%s/%s status = %d body=%s, want 409", combo.name, ag.name, rec.Code, rec.Body.String())
					}
					var resp map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
						t.Fatalf("unmarshal response %q: %v", rec.Body.String(), err)
					}
					if resp["error"] != errCodeApprovalTerminalOnly {
						t.Fatalf("%s/%s error = %v, want %q", combo.name, ag.name, resp["error"], errCodeApprovalTerminalOnly)
					}
					extra, _ := resp["extra"].(map[string]any)
					if extra["message_zh"] != msgApprovalTerminalOnlyZh {
						t.Fatalf("%s/%s extra.message_zh = %v, want %q (body=%s)", combo.name, ag.name, extra["message_zh"], msgApprovalTerminalOnlyZh, rec.Body.String())
					}
					if paneSendCalls.Load() != 0 || env.sshCount.Load() != 0 {
						t.Fatalf("%s/%s sent keys despite refusal: paneSend=%d sshSend=%d", combo.name, ag.name, paneSendCalls.Load(), env.sshCount.Load())
					}
				})
			}

			t.Run("runGated_refuses_approval_and_allows_chat_and_mode", func(t *testing.T) {
				var paneSendCalls atomic.Int32
				var lastGate atomic.Value
				env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
					if req.Method == proto.MethodPaneSend {
						var p proto.PaneSendParams
						_ = json.Unmarshal(req.Params, &p)
						lastGate.Store(p.Gate)
						paneSendCalls.Add(1)
						resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, Out: []byte("corrald-ok\n")})
						_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
					}
				})
				sess := env.sess
				sess.SetPersistence(combo.persistence)
				if combo.persistence == store.PersistTmux {
					sess.TmuxSession = "s1"
					sess.SetTmuxIdentity("$0", "99", "")
				}
				if !combo.useCorrald {
					env.srv.setCorraldManager(nil)
				}
				dig := strings.Repeat("b", 64)
				wantHex := hex.EncodeToString([]byte("Allow"))

				// 1. Approval replay gates must be refused immediately with exit 28 and 0 RPC/SSH calls.
				for _, gate := range []string{"areply:" + dig, "dreply:" + dig + ":" + wantHex} {
					var refusal *gatedRefusalMeta
					_, err := env.srv.runGated(context.Background(), sess, gatedReq{
						Gate:       gate,
						Mode:       combo.persistence,
						Session:    "s1",
						Pane:       combo.pane,
						Socket:     "/tmp/herdr.sock",
						PID:        100,
						Start:      200,
						SID:        "sess-1",
						Keys:       []string{"1"},
						What:       "reply",
						RefusalOut: &refusal,
					})
					var exitErr *sshx.ExitError
					if !errors.As(err, &exitErr) || exitErr.Status != exitApprovalTerminalOnly {
						t.Fatalf("%s gate %q err = %v, want exit %d", combo.name, gate, err, exitApprovalTerminalOnly)
					}
					if refusal == nil || refusal.Reason != errCodeApprovalTerminalOnly {
						t.Fatalf("%s gate %q refusal = %+v, want reason %q", combo.name, gate, refusal, errCodeApprovalTerminalOnly)
					}
				}
				if paneSendCalls.Load() != 0 || env.sshCount.Load() != 0 {
					t.Fatalf("%s approval gates triggered backend sends: paneSend=%d ssh=%d", combo.name, paneSendCalls.Load(), env.sshCount.Load())
				}

				// 2. Normal chat and mode switch gates must proceed over corrald (or SSH fallback).
				allowedGates := []struct {
					name string
					gate string
					what string
					keys []string
					text string
				}{
					{"agy_chat", "afree:100", "send", nil, "hello agy"},
					{"agy_mode", "amode:" + strings.Repeat("a", 64), "mode", []string{"BTab"}, ""},
					{"devin_chat", "dfree:100", "send", nil, "hello devin"},
					{"opencode_chat", "ofree:100", "send", nil, "hello opencode"},
				}
				for i, tc := range allowedGates {
					_, err := env.srv.runGated(context.Background(), sess, gatedReq{
						Gate:    tc.gate,
						Mode:    combo.persistence,
						Session: "s1",
						Pane:    combo.pane,
						Socket:  "/tmp/herdr.sock",
						PID:     100,
						Start:   200,
						SID:     "sess-1",
						Keys:    tc.keys,
						Text:    tc.text,
						What:    tc.what,
					})
					if err != nil {
						t.Fatalf("%s %s (%s) failed: err=%v", combo.name, tc.name, tc.gate, err)
					}
					if combo.useCorrald {
						if int(paneSendCalls.Load()) != i+1 || env.sshCount.Load() != 0 {
							t.Fatalf("%s %s expected corrald call #%d (ssh=0), got paneSend=%d ssh=%d", combo.name, tc.name, i+1, paneSendCalls.Load(), env.sshCount.Load())
						}
						if got, _ := lastGate.Load().(string); got != tc.gate {
							t.Fatalf("%s %s corrald gate = %q, want %q", combo.name, tc.name, got, tc.gate)
						}
					} else {
						if int(env.sshCount.Load()) != i+1 || paneSendCalls.Load() != 0 {
							t.Fatalf("%s %s expected ssh fallback call #%d (corrald=0), got ssh=%d paneSend=%d", combo.name, tc.name, i+1, env.sshCount.Load(), paneSendCalls.Load())
						}
					}
				}
			})
		})
	}
}

// TestNoIDPhaseARound2SameProcessSIDConflictReturnsTerminalOnly verifies P2-8:
// when /conversation/reply targets the same live PID+Start of agy, devin, or
// opencode, a session ID mismatch or missing/conflicting OpenCode session MUST
// return 409 approval_terminal_only (message_zh="请在终端处理") instead of 409 agent_changed.
func TestNoIDPhaseARound2SameProcessSIDConflictReturnsTerminalOnly(t *testing.T) {
	for _, tc := range []struct {
		name     string
		agent    string
		liveSID  string
		reqSID   string
		logPath  string
		ocNoFind bool
	}{
		{"agy_sid_mismatch", "agy", "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "/tmp/agy.jsonl", false},
		{"devin_sid_mismatch", "devin", "brave-otter", "cuddly-dime", "/tmp/sessions.db", false},
		{"opencode_contested_empty_sid", "opencode", convoNoSession, "ses_oldopencode1", "/home/alice/.local/share/opencode/opencode.db", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paneSendCalls atomic.Int32
			locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00" +
				"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + tc.liveSID + "\nlog=" + tc.logPath + "\ncwd=/repo\nagent=" + tc.agent + "\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
			env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {
				switch req.Method {
				case proto.MethodAgentLocate:
					resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
				case proto.MethodPaneSend:
					paneSendCalls.Add(1)
				}
			})
			env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
				return func(ch ssh.Channel) {
					defer ch.Close()
					switch {
					case strings.Contains(cmd, "corral-send-"):
						_, _ = io.Copy(io.Discard, ch)
						env.sshCount.Add(1)
					case strings.Contains(cmd, "session_v2") && strings.Contains(cmd, "opencode"):
						if tc.ocNoFind {
							_, _ = ch.Write([]byte(`{"k":"sid","id":"","now":1700000000000}` + "\n"))
						}
					default:
						_, _ = ch.Write([]byte(locateOut))
					}
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
				}
			})
			sess := env.sess
			sess.SetPersistence(store.PersistTmux)
			sess.TmuxSession = "s1"
			sess.SetTmuxIdentity("$0", "99", "/tmp/tmux")
			env.srv.cfg = &config.Config{}
			env.srv.pending = map[int64]map[*liveSocket]struct{}{}
			env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
			env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
			_, loginHash, err := auth.NewToken()
			if err != nil {
				t.Fatal(err)
			}
			if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
				t.Fatal(err)
			}
			u := &store.User{ID: env.userID, Username: "alice", Role: "admin"}
			body, _ := json.Marshal(map[string]any{
				"pane":    "%0",
				"pid":     100,
				"start":   200,
				"session": tc.reqSID,
				"digest":  strings.Repeat("a", 64),
				"keys":    []string{"enter"},
			})
			req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/reply", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("id", sess.ID)
			req = req.WithContext(context.WithValue(context.WithValue(req.Context(), userKey, u), loginKey, loginHash))
			rec := httptest.NewRecorder()
			env.srv.convoPress(rec, req, "reply")

			if rec.Code != http.StatusConflict {
				t.Fatalf("%s status = %d body=%s, want 409", tc.name, rec.Code, rec.Body.String())
			}
			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
			}
			if resp["error"] != errCodeApprovalTerminalOnly {
				t.Fatalf("%s error = %v, want %q (body=%s)", tc.name, resp["error"], errCodeApprovalTerminalOnly, rec.Body.String())
			}
			extra, _ := resp["extra"].(map[string]any)
			if extra["message_zh"] != msgApprovalTerminalOnlyZh {
				t.Fatalf("%s extra.message_zh = %v, want %q", tc.name, extra["message_zh"], msgApprovalTerminalOnlyZh)
			}
			if paneSendCalls.Load() != 0 || env.sshCount.Load() != 0 {
				t.Fatalf("%s sent keys: paneSend=%d ssh=%d", tc.name, paneSendCalls.Load(), env.sshCount.Load())
			}
		})
	}
}

// TestNoIDPhaseARound2SummaryCrossSessionBlockedOverSSH verifies P2-5:
// readAgyReadonlySummary and readDevinReadonlySummary MUST NOT execute SSH or
// reuse stale st.log/cwd when session IDs or TerminalIDs disagree.
func TestNoIDPhaseARound2SummaryCrossSessionBlockedOverSSH(t *testing.T) {
	var sshExecs atomic.Int32
	env := newFakeGatedEnv(t, func(conn net.Conn, req proto.Request) {})
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			sshExecs.Add(1)
			_, _ = ch.Write([]byte(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"rm -rf /stale","Cwd":"/stale"}}]}` + "\n"))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sess := env.sess
	sess.SetPersistence(store.PersistHerdr)

	// 1. Agy: st has old session A log, current caller/herdr has session B -> MUST NOT read old log.
	stAgy := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
	stAgy.mu.Lock()
	stAgy.agent = "agy"
	stAgy.sid = "11111111-1111-1111-1111-111111111111"
	stAgy.log = "/home/alice/.gemini/antigravity-cli/brain/11111111-1111-1111-1111-111111111111/.system_generated/logs/transcript_full.jsonl"
	stAgy.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-1", PID: 100, Start: 200, Session: stAgy.sid, Agent: "agy", cwd: "/old"}
	stAgy.mu.Unlock()
	gotAgy := env.srv.readAgyReadonlySummary(context.Background(), sess, "w1:p1", "", "22222222-2222-2222-2222-222222222222", "/new", "term-1")
	if gotAgy.Complete || sshExecs.Load() != 0 {
		t.Fatalf("agy cross-session summary = %+v sshExecs=%d, want complete=false and 0 SSH execs", gotAgy, sshExecs.Load())
	}

	// 2. Devin: caller passes herdr SID "cuddly-dime", st holds lock SID "brave-otter" -> MUST NOT read DB.
	stDv := env.srv.convos.get(convoStateKey(sess, "w1:p2"))
	stDv.mu.Lock()
	stDv.agent = "devin"
	stDv.sid = "brave-otter"
	stDv.log = "/home/alice/.local/share/devin/cli/sessions.db"
	stDv.bind = &convoBind{Pane: "w1:p2", TerminalID: "term-2", PID: 101, Start: 201, Session: "brave-otter", Agent: "devin", cwd: "/old"}
	stDv.mu.Unlock()
	gotDv := env.srv.readDevinReadonlySummary(context.Background(), sess, "w1:p2", "", "cuddly-dime", "/new", "term-2")
	if gotDv.Complete || sshExecs.Load() != 0 {
		t.Fatalf("devin cross-session summary = %+v sshExecs=%d, want complete=false and 0 SSH execs", gotDv, sshExecs.Load())
	}

	// 3. Round 3 Item 4a: Agy mismatch with NON-EMPTY caller logPath MUST still short-circuit (0 SSH).
	gotAgyNonEmpty := env.srv.readAgyReadonlySummary(context.Background(), sess, "w1:p1", stAgy.log, "22222222-2222-2222-2222-222222222222", "/new", "term-1")
	if gotAgyNonEmpty.Complete || sshExecs.Load() != 0 {
		t.Fatalf("agy mismatch with explicit logPath = %+v sshExecs=%d, want complete=false and 0 SSH execs", gotAgyNonEmpty, sshExecs.Load())
	}

	// 4. Round 3 Item 4b: Agy and Devin with conflicting locatedProc loc.sid MUST short-circuit (0 SSH).
	env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/h.sock"}}
	env.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "agy", "33333333-3333-3333-3333-333333333333", "", "term-1", time.Now())
	gotAgyLoc := env.srv.readAgyReadonlySummary(context.Background(), sess, "w1:p1", stAgy.log, stAgy.sid, "/old", "term-1")
	if gotAgyLoc.Complete || sshExecs.Load() != 0 {
		t.Fatalf("agy conflicting loc.sid = %+v sshExecs=%d, want complete=false and 0 SSH execs", gotAgyLoc, sshExecs.Load())
	}

	env.srv.herdrSocks.setLocatedProc(sess.ID, "w1:p2", 101, 201, "devin", "other-session", "", "term-2", time.Now())
	gotDvLoc := env.srv.readDevinReadonlySummary(context.Background(), sess, "w1:p2", stDv.log, "brave-otter", "/old", "term-2")
	if gotDvLoc.Complete || sshExecs.Load() != 0 {
		t.Fatalf("devin conflicting loc.sid = %+v sshExecs=%d, want complete=false and 0 SSH execs", gotDvLoc, sshExecs.Load())
	}
}
