package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestScreenMatchPhase4ConvoGatedScriptSizeBudget(t *testing.T) {
	const budget = 116 * 1024
	hex64 := strings.Repeat("a", 64)
	hex16 := "0123456789abcdef"
	gates := []string{
		"creply:" + hex64,
		"afree:" + hex64,
		"abox:" + hex64,
		"amode:" + hex64,
		"asurvey:" + hex16,
		"atrust:" + hex16 + ":trust",
		"aescp:" + hex16,
		"astop",
		"look:" + hex64,
	}
	for _, g := range gates {
		cmd := convoGatedWithTmuxAndInstance(
			g,
			"tmux",
			"main-session",
			"%3",
			"",
			12345,
			67890,
			"11111111-2222-4333-8444-555555555501",
			"keys",
			[]string{"Enter"},
			0,
			tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"},
			claudeHostInstance{ID: "call_budget_check_1", LogPath: "/home/u/.codex/sessions/2026/12/19/rollout-11111111-2222-4333-8444-555555555501.jsonl"},
		)
		if len(cmd) >= budget {
			t.Fatalf("convoGatedWithTmuxAndInstance(gate=%q) length = %d bytes, want strictly < %d (116 KiB)", g, len(cmd), budget)
		}
	}
}

type phase4ReplyFixture struct {
	env           *fakeGatedEnv
	agent         string
	sid           string
	logPath       string
	loginHash     string
	paneSendCalls atomic.Int32
	sshSendCalls  atomic.Int32

	mu           sync.Mutex
	lastPaneSend proto.PaneSendParams
	paneSendRes  proto.PaneSendResult
	logFn        func() string
	screenFn     func() string
	liveScreenFn func() string
}

func newPhase4ReplyFixture(
	t *testing.T,
	agent string,
	sid string,
	withCorrald bool,
	features []string,
	initialScreen string,
	initialLog string,
) *phase4ReplyFixture {
	t.Helper()
	logPath := ""
	if sid != "" && sid != convoNoSession {
		if agent == "codex" {
			logPath = "/home/u/.codex/sessions/2026/12/19/rollout-2026-12-19T12-00-00-" + sid + ".jsonl"
		} else {
			logPath = "/home/u/.claude/projects/-repo/" + sid + ".jsonl"
		}
	}
	locateOut := "tmux=%0 99 /dev/pts/1\x00" +
		"panetty=/dev/pts/1\x00" +
		"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=" + agent + "\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

	f := &phase4ReplyFixture{
		agent:        agent,
		sid:          sid,
		logPath:      logPath,
		paneSendRes:  proto.PaneSendResult{Exit: 0, KeysSent: 1, ParserVersion: convo.PromptSemanticVersion},
		logFn:        func() string { return initialLog },
		screenFn:     func() string { return initialScreen },
		liveScreenFn: func() string { return initialScreen },
	}
	f.env = newFakeGatedEnvWithFeatures(t, features, func(conn net.Conn, req proto.Request) {
		switch req.Method {
		case proto.MethodAgentLocate:
			resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		case proto.MethodPaneSend:
			var p proto.PaneSendParams
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.lastPaneSend = p
			res := f.paneSendRes
			f.mu.Unlock()
			f.paneSendCalls.Add(1)
			resBytes, _ := json.Marshal(res)
			_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
		}
	})
	if !withCorrald {
		f.env.srv.setCorraldManager(nil)
	}
	f.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "corral-send-"):
				_, _ = io.Copy(io.Discard, ch)
				f.sshSendCalls.Add(1)
			case logPath != "" && strings.Contains(cmd, logPath):
				f.mu.Lock()
				fn := f.logFn
				f.mu.Unlock()
				_, _ = ch.Write([]byte(fn()))
			case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
				f.mu.Lock()
				fn := f.screenFn
				f.mu.Unlock()
				scr := fn()
				_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(scr), scr, scr)))
			case strings.Contains(cmd, "capture-pane"):
				f.mu.Lock()
				fn := f.liveScreenFn
				f.mu.Unlock()
				_, _ = ch.Write([]byte(fn()))
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := f.env.sess
	sess.SetPersistence("tmux")
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "")
	f.env.srv.cfg = &config.Config{}
	f.env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	f.env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	f.env.srv.auth = auth.NewService(f.env.srv.store, time.Hour, 24*time.Hour)
	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.env.srv.store.CreateLoginSession(context.Background(), loginHash, f.env.userID, "", ""); err != nil {
		t.Fatal(err)
	}
	f.loginHash = loginHash
	return f
}

func (f *phase4ReplyFixture) basePayload() map[string]any {
	return map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": f.sid,
	}
}

func (f *phase4ReplyFixture) call(what string, payload map[string]any) (int, map[string]any) {
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+f.env.sess.ID+"/conversation/"+what, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", f.env.sess.ID)
	ctx := context.WithValue(req.Context(), userKey, &store.User{ID: f.env.userID, Username: "alice", Role: "user"})
	ctx = context.WithValue(ctx, loginKey, f.loginHash)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	if what == "screen" {
		f.env.srv.apiConversationScreen(rec, req)
	} else {
		f.env.srv.apiConversationReply(rec, req)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestScreenMatchPhase4BaselineOffUnchanged(t *testing.T) {
	elidedClaudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   python3 scripts/very_long_pipel…",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
	claudeLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_off_base","name":"Bash","input":{"command":"python3 scripts/very_long_pipeline.py --a 1 --b 2 --c 3"}}]}}` + "\n"

	fOff := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555501", true, proto.DefaultFeatures(), elidedClaudeScreen, claudeLog)
	if !fOff.env.srv.screenMatchV2On() {
		t.Fatal("screenMatchV2On must default to true in Phase 6")
	}
	fOff.env.srv.screenMatchV2Enabled = false
	st, resp := fOff.call("screen", fOff.basePayload())
	if st != http.StatusOK {
		t.Fatalf("kill-switch screen = (%d, %+v)", st, resp)
	}
	if ro, _ := resp["approval_readonly"].(bool); !ro || resp["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must fail closed to approval_readonly=true screen_match_v2_disabled, got %+v", resp)
	}
	if _, hasInst := resp["instance_id"]; hasInst {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must not attach instance_id, got %+v", resp)
	}
	pOff := fOff.basePayload()
	pOff["digest"] = resp["digest"]
	pOff["instance_id"] = "toolu_off_base"
	pOff["keys"] = []string{"enter"}
	pOff["choice"] = "Yes"
	stRep, repOff := fOff.call("reply", pOff)
	if stRep != http.StatusConflict || repOff["error"] != errCodeApprovalTerminalOnly {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off reply must fail closed 409 approval_terminal_only, got (%d, %+v)", stRep, repOff)
	}
	if fOff.paneSendCalls.Load() != 0 || fOff.sshSendCalls.Load() != 0 {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must send 0 keys, got paneSend=%d sshSend=%d", fOff.paneSendCalls.Load(), fOff.sshSendCalls.Load())
	}
}

func TestScreenMatchPhase4ClaudeAndCodexUniquePendingCutover(t *testing.T) {
	// (a1) Claude unique pending tool_use with elided command preview binds
	// directly without content_mismatch, sends via call:claude:... with corrald,
	// and sends cleanly via SSH fallback without corrald.
	elidedClaudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   python3 scripts/very_long_pipel…",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
	claudeLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_v2_elided","name":"Bash","input":{"command":"python3 scripts/very_long_pipeline.py --a 1 --b 2 --c 3"}}]}}` + "\n"

	fClaudeCorrald := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555502", true, proto.DefaultFeatures(), elidedClaudeScreen, claudeLog)
	fClaudeCorrald.env.srv.screenMatchV2Enabled = true
	st, scr := fClaudeCorrald.call("screen", fClaudeCorrald.basePayload())
	if st != http.StatusOK {
		t.Fatalf("v2 claude screen = (%d, %+v)", st, scr)
	}
	if scr["instance_id"] != "toolu_v2_elided" || scr["content_mismatch"] != nil || scr["approval_readonly"] != nil {
		t.Fatalf("v2 claude unique elided screen must bind directly with no content_mismatch, got %+v", scr)
	}
	p := fClaudeCorrald.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_v2_elided"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes"
	st, rep := fClaudeCorrald.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("v2 claude corrald call: reply = (%d, %+v), want 200 ok", st, rep)
	}
	if fClaudeCorrald.paneSendCalls.Load() != 1 || !strings.HasPrefix(fClaudeCorrald.lastPaneSend.Gate, "call:claude:") {
		t.Fatalf("expected 1 corrald call:claude: gate send, got calls=%d gate=%q", fClaudeCorrald.paneSendCalls.Load(), fClaudeCorrald.lastPaneSend.Gate)
	}

	// Same Claude unique elided prompt over SSH fallback (no corrald).
	fClaudeSSH := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555503", false, nil, elidedClaudeScreen, claudeLog)
	fClaudeSSH.env.srv.screenMatchV2Enabled = true
	st, scr = fClaudeSSH.call("screen", fClaudeSSH.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "toolu_v2_elided" {
		t.Fatalf("v2 claude SSH screen = (%d, %+v)", st, scr)
	}
	p = fClaudeSSH.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_v2_elided"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes"
	st, rep = fClaudeSSH.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true || fClaudeSSH.sshSendCalls.Load() != 1 {
		t.Fatalf("v2 claude SSH fallback reply = (%d, %+v, sshCalls=%d), want 200 ok with 1 SSH send", st, rep, fClaudeSSH.sshSendCalls.Load())
	}

	// (a2) Codex unique pending exec_command whose heredoc preview contains
	// "Questions 9/9" binds directly and routes over call:codex:... gate.
	ts := time.Now().UTC().Format(time.RFC3339)
	codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_cx_q99","name":"exec_command","arguments":"{\"cmd\":\"cat <<'EOF'\\nQuestions 9/9\\necho ok\\nEOF\"}"}}`+"\n", ts)
	codexScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ cat <<'EOF'",
		"Questions 9/9",
		"… +2 lines",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	fCodex := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666601", true, proto.DefaultFeatures(), codexScreen, codexLog)
	fCodex.env.srv.screenMatchV2Enabled = true
	st, scr = fCodex.call("screen", fCodex.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "call_cx_q99" || scr["approval_readonly"] != nil {
		t.Fatalf("v2 codex unique heredoc screen = (%d, %+v)", st, scr)
	}
	p = fCodex.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_cx_q99"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes, proceed (y)"
	st, rep = fCodex.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("v2 codex call: reply = (%d, %+v)", st, rep)
	}
	if fCodex.paneSendCalls.Load() != 1 || !strings.HasPrefix(fCodex.lastPaneSend.Gate, "call:codex:") {
		t.Fatalf("expected 1 corrald call:codex: send, got calls=%d gate=%q", fCodex.paneSendCalls.Load(), fCodex.lastPaneSend.Gate)
	}
}

func TestScreenMatchPhase4ParallelDisambiguationAndAmbiguousReadonly(t *testing.T) {
	pwdScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   pwd",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")

	// (b1) Phase 6 §2.3 Rule 3: 2 concurrent pending tool_use calls (even with
	// distinct commands) MUST fail closed to approval_readonly=true
	// (ambiguous_call_id) without legacy screen-wrap disambiguation.
	distinctLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_par_pwd","name":"Bash","input":{"command":"pwd"}},{"type":"tool_use","id":"toolu_par_ls","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n"
	fDist := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555510", false, nil, pwdScreen, distinctLog)
	fDist.env.srv.screenMatchV2Enabled = true
	st, scr := fDist.call("screen", fDist.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "ambiguous_call_id" {
		t.Fatalf("parallel pending calls must fail closed to approval_readonly=true ambiguous_call_id, got (%d, %+v)", st, scr)
	}
	if _, hasID := scr["instance_id"]; hasID {
		t.Fatalf("parallel pending screen must not attach instance_id, got %+v", scr)
	}
	p := fDist.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_par_pwd"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, rep := fDist.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fDist.sshSendCalls.Load() != 0 {
		t.Fatalf("parallel pending reply must fail closed 409 approval_terminal_only with 0 keys, got (%d, %+v, ssh=%d)", st, rep, fDist.sshSendCalls.Load())
	}

	// (b2) 2 identical ambiguous parallel tool_use calls -> approval_readonly=true
	// (ambiguous_call_id) + POST /reply returns 409 approval_terminal_only with 0 keys.
	ambigLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_amb_1","name":"Bash","input":{"command":"pwd"}},{"type":"tool_use","id":"toolu_amb_2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	fAmb := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555511", false, nil, pwdScreen, ambigLog)
	fAmb.env.srv.screenMatchV2Enabled = true
	st, scr = fAmb.call("screen", fAmb.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "ambiguous_call_id" {
		t.Fatalf("ambiguous parallel screen must degrade to approval_readonly=true ambiguous_call_id, got (%d, %+v)", st, scr)
	}
	if _, hasID := scr["instance_id"]; hasID {
		t.Fatalf("ambiguous screen must not attach instance_id, got %+v", scr)
	}
	p = fAmb.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_amb_1"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, rep = fAmb.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly {
		t.Fatalf("ambiguous parallel reply must return 409 approval_terminal_only, got (%d, %+v)", st, rep)
	}
	if fAmb.sshSendCalls.Load() != 0 || fAmb.paneSendCalls.Load() != 0 {
		t.Fatalf("ambiguous parallel reply must send 0 keys, got ssh=%d corrald=%d", fAmb.sshSendCalls.Load(), fAmb.paneSendCalls.Load())
	}
}

func TestScreenMatchPhase4ZeroPendingSubagentAndEmptySIDReadonly(t *testing.T) {
	// (c1) Startup Trust folder (0 pending calls) -> missing_call_id + 409 approval_terminal_only.
	trustScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Do you trust the files in this folder?",
		"",
		"  /home/dev/secret-project-token-xyz",
		"",
		"❯ 1. Yes, proceed",
		"  2. No, exit",
		"Enter to confirm · Esc to cancel",
	}, "\n")
	fTrust := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555520", false, nil, trustScreen, `{"type":"user","message":{"content":"hi"}}`+"\n")
	fTrust.env.srv.screenMatchV2Enabled = true
	st, scr := fTrust.call("screen", fTrust.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "missing_call_id" {
		t.Fatalf("trust folder screen must degrade to missing_call_id, got (%d, %+v)", st, scr)
	}
	// Verify redacted screen_fallbacks diagnostic was recorded and does NOT contain raw screen text.
	fTrust.env.srv.screenFallbacks.mu.Lock()
	fbCount := len(fTrust.env.srv.screenFallbacks.pending)
	var fbShapes string
	for _, p := range fTrust.env.srv.screenFallbacks.pending {
		fbShapes += strings.Join(p.shapes, "\n")
	}
	fTrust.env.srv.screenFallbacks.mu.Unlock()
	if fbCount == 0 {
		t.Fatal("expected redacted screen_fallbacks diagnostic to be enqueued on missing_call_id")
	}
	if strings.Contains(fbShapes, "secret-project-token-xyz") {
		t.Fatalf("raw screen text leaked into screen_fallbacks shapes: %q", fbShapes)
	}
	p := fTrust.basePayload()
	p["digest"] = scr["digest"]
	p["keys"] = []string{"1"}
	st, rep := fTrust.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fTrust.sshSendCalls.Load() != 0 {
		t.Fatalf("trust folder reply with no call_id must return 409 approval_terminal_only and 0 keys, got (%d, %+v, ssh=%d)", st, rep, fTrust.sshSendCalls.Load())
	}

	// (c2) Old Claude <2.1.316 AskUserQuestion without tool_use in log -> missing_call_id.
	askScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Mode  ✔ Submit  →",
		"Which mode?",
		"❯ 1. Fast",
		"  2. Safe",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	fOldAsk := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555521", false, nil, askScreen, `{"type":"user","message":{"content":"help"}}`+"\n")
	fOldAsk.env.srv.screenMatchV2Enabled = true
	st, scr = fOldAsk.call("screen", fOldAsk.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "missing_call_id" {
		t.Fatalf("old Claude AskUserQuestion without tool_use must degrade to missing_call_id, got (%d, %+v)", st, scr)
	}

	// (c3) Released subagent dialog must NEVER bind to a main-session pending tool_use.
	subScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command · from the Explore agent",
		"   ls /tmp",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
	mainPendingLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_main_only","name":"Bash","input":{"command":"ls /tmp"}}]}}` + "\n"
	fSub := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555522", false, nil, subScreen, mainPendingLog)
	fSub.env.srv.screenMatchV2Enabled = true
	st, scr = fSub.call("screen", fSub.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "missing_call_id" || scr["instance_id"] != nil {
		t.Fatalf("subagent dialog must never bind to main-session tool_use, got (%d, %+v)", st, scr)
	}

	// (c4) Empty agent_session (sid == "") -> missing_call_id + 409 approval_terminal_only.
	codexNoSIDScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	fEmptySID := newPhase4ReplyFixture(t, "codex", convoNoSession, false, nil, codexNoSIDScreen, "")
	fEmptySID.env.srv.screenMatchV2Enabled = true
	// Direct convoScreen check with empty sid (e.g. session not yet bound):
	// must degrade fail-closed to approval_readonly=true (missing_call_id).
	var outOutcome, outReason string
	emptyRec := httptest.NewRecorder()
	fEmptySID.env.srv.convoScreen(emptyRec, context.Background(), fEmptySID.env.sess, "%0", "", "codex", "", "", "", 100, 200, &outOutcome, &outReason, nil)
	var emptyScr map[string]any
	_ = json.Unmarshal(emptyRec.Body.Bytes(), &emptyScr)
	if emptyRec.Code != http.StatusOK || emptyScr["approval_readonly"] != true || emptyScr["approval_readonly_reason"] != "missing_call_id" {
		t.Fatalf("empty sid convoScreen must degrade to missing_call_id, got (%d, %+v)", emptyRec.Code, emptyScr)
	}
	// Reply with empty instance_id (e.g. client trying to submit without a bound call_id)
	// must fail closed with 409 approval_terminal_only and 0 keys sent.
	fNoInst := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666609", false, nil, codexNoSIDScreen, "")
	fNoInst.env.srv.screenMatchV2Enabled = true
	p = fNoInst.basePayload()
	p["digest"] = emptyScr["digest"]
	p["keys"] = []string{"enter"}
	st, rep = fNoInst.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fNoInst.sshSendCalls.Load() != 0 {
		t.Fatalf("reply without bound call_id must return 409 approval_terminal_only and 0 keys, got (%d, %+v, ssh=%d)", st, rep, fNoInst.sshSendCalls.Load())
	}
}

func TestScreenMatchPhase4IncompleteScreenRefusedZeroKeys(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_cx_incomp","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts)
	incompleteCodex := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
	}, "\n")
	f := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666602", false, nil, incompleteCodex, codexLog)
	f.env.srv.screenMatchV2Enabled = true

	st, scr := f.call("screen", f.basePayload())
	if st != http.StatusOK || scr["screen_not_ready"] != true || scr["instance_id"] != nil {
		t.Fatalf("incomplete screen must set screen_not_ready=true with no instance_id, got (%d, %+v)", st, scr)
	}
	p := f.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_cx_incomp"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes, proceed (y)"
	st, rep := f.call("reply", p)
	if st != http.StatusConflict || rep["error"] != "screen_not_ready" || f.sshSendCalls.Load() != 0 {
		t.Fatalf("incomplete screen reply must return 409 screen_not_ready with 0 keys sent, got (%d, %+v, ssh=%d)", st, rep, f.sshSendCalls.Load())
	}
}

func TestScreenMatchPhase4LogCursorReceiptsAndExternalAttribution(t *testing.T) {
	receiptConfirmMu.Lock()
	origDelays := receiptConfirmDelays
	origLogHook := receiptLogConfirmHook
	origProcHook := receiptLiveProcCheckHook
	receiptConfirmDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
	receiptLogConfirmHook = nil
	receiptLiveProcCheckHook = func(context.Context, logReceiptConfirmReq) bool { return true }
	receiptConfirmMu.Unlock()
	t.Cleanup(func() {
		receiptConfirmMu.Lock()
		receiptConfirmDelays = origDelays
		receiptLogConfirmHook = origLogHook
		receiptLiveProcCheckHook = origProcHook
		receiptConfirmMu.Unlock()
	})

	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339)

	// (e1) Codex via corrald call: gate + host-snapshotted LogCursor:
	// pre-cursor line + "Script running with cell ID" are ignored; post-cursor
	// terminal wait output records verdict=allowed, actor_source=web_key.
	codexPre := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_cx_rec_1","name":"exec","input":"echo ok"}}`+"\n", ts) +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_cx_rec_1","output":"Script running with cell ID g4:1"}}`+"\n", ts)
	codexPostYield := codexPre +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_wait_1","name":"wait","arguments":"{\"cell_id\":\"g4:1\"}"}}`+"\n", ts) +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_1","output":"Script running with cell ID g4:1"}}`+"\n", ts)
	codexPostDone := codexPostYield +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_wait_2","name":"wait","arguments":"{\"cell_id\":\"g4:1\"}"}}`+"\n", ts) +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call_output","call_id":"call_wait_2","output":"Script completed\nok"}}`+"\n", ts)

	codexScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo ok",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")

	fCx := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666610", true, proto.DefaultFeatures(), codexScreen, codexPre)
	fCx.env.srv.screenMatchV2Enabled = true
	fCx.env.srv.approvalReceiptsEnabled = true
	// Simulate host-snapshotted pre-send LogCursor from corrald (mockMode via empty dev/inode with exact PrefixSeed).
	fCx.paneSendRes = proto.PaneSendResult{
		Exit:          0,
		KeysSent:      1,
		ParserVersion: convo.PromptSemanticVersion,
		LogCursor: &proto.PaneSendLogCursor{
			Offset:      int64(len(codexPre)),
			AtLineStart: true,
			InitialCell: "g4:1",
			ToolName:    "exec",
			PrefixSeed:  []byte(codexPre),
		},
	}
	var pollStep atomic.Int32
	fCx.logFn = func() string {
		if fCx.paneSendCalls.Load() == 0 {
			return codexPre
		}
		if pollStep.Add(1) == 1 {
			return codexPostYield
		}
		return codexPostDone
	}

	st, scr := fCx.call("screen", fCx.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "call_cx_rec_1" {
		t.Fatalf("codex receipt screen = (%d, %+v)", st, scr)
	}
	p := fCx.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_cx_rec_1"
	p["keys"] = []string{"enter"}
	p["choice"] = "Yes, proceed (y)"
	st, rep := fCx.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("codex receipt reply = (%d, %+v)", st, rep)
	}
	fCx.env.srv.receiptVerifyWg.Wait()

	recs, err := fCx.env.srv.store.ListApprovalReceipts(ctx, fCx.env.sess.ID, "%0", fCx.sid, 30)
	if err != nil || len(recs) != 1 {
		t.Fatalf("expected 1 Codex log_result receipt, got (%+v, %v)", recs, err)
	}
	if recs[0].InstanceID != "call_cx_rec_1" || recs[0].Verdict != store.ReceiptVerdictAllowed || recs[0].EvidenceSource != store.ReceiptEvidenceLogResult || recs[0].ActorSource != store.ReceiptActorWebKey || recs[0].UserID != fCx.env.userID {
		t.Fatalf("unexpected Codex allowed receipt: %+v", recs[0])
	}

	// (e2) Claude verdict disagreement: web intended "Yes" (allowed), but
	// terminal rejected before web key landed -> verdict=denied, actor_source=external, user_id=0, username="".
	claudePre := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_ext_deny","name":"Bash","input":{"command":"rm -rf /tmp/x"}}]}}` + "\n"
	claudePostDenied := claudePre + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ext_deny","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]}}` + "\n"
	claudeScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   rm -rf /tmp/x",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
	fExt := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555530", true, proto.DefaultFeatures(), claudeScreen, claudePre)
	fExt.env.srv.screenMatchV2Enabled = true
	fExt.env.srv.approvalReceiptsEnabled = true
	fExt.paneSendRes = proto.PaneSendResult{
		Exit:          0,
		KeysSent:      1,
		ParserVersion: convo.PromptSemanticVersion,
		LogCursor: &proto.PaneSendLogCursor{
			Offset:      int64(len(claudePre)),
			AtLineStart: true,
			ToolName:    "Bash",
			PrefixSeed:  []byte(claudePre),
		},
	}
	fExt.logFn = func() string {
		if fExt.paneSendCalls.Load() == 0 {
			return claudePre
		}
		return claudePostDenied
	}

	st, scr = fExt.call("screen", fExt.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "toolu_ext_deny" {
		t.Fatalf("claude external deny screen = (%d, %+v)", st, scr)
	}
	p = fExt.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_ext_deny"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, rep = fExt.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("claude external deny reply = (%d, %+v)", st, rep)
	}
	fExt.env.srv.receiptVerifyWg.Wait()

	extRecs, err := fExt.env.srv.store.ListApprovalReceipts(ctx, fExt.env.sess.ID, "%0", fExt.sid, 30)
	if err != nil || len(extRecs) != 1 {
		t.Fatalf("expected 1 external-attributed receipt, got (%+v, %v)", extRecs, err)
	}
	if extRecs[0].Verdict != store.ReceiptVerdictDenied || extRecs[0].ActorSource != store.ReceiptActorExternal || extRecs[0].UserID != 0 || extRecs[0].Username != "" {
		t.Fatalf("disagreeing verdict must attribute external with user_id=0 and username=\"\", got %+v", extRecs[0])
	}

	// (e3) Claude AskUserQuestion answered verdict via post-cursor toolUseResult.answers.
	askPre := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_ask_ans","name":"AskUserQuestion","input":{"questions":[{"header":"Mode","question":"Which mode?","options":[{"label":"Fast"},{"label":"Safe"}]}]}}]}}` + "\n"
	askPost := askPre + `{"type":"user","toolUseResult":{"answers":{"Which mode?":"Fast"}},"message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask_ans","content":"User has answered"}]}}` + "\n"
	askScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Mode  ✔ Submit  →",
		"Which mode?",
		"❯ 1. Fast",
		"  2. Safe",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	fAsk := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555531", true, proto.DefaultFeatures(), askScreen, askPre)
	fAsk.env.srv.screenMatchV2Enabled = true
	fAsk.env.srv.approvalReceiptsEnabled = true
	fAsk.paneSendRes = proto.PaneSendResult{
		Exit:          0,
		KeysSent:      1,
		ParserVersion: convo.PromptSemanticVersion,
		LogCursor: &proto.PaneSendLogCursor{
			Offset:      int64(len(askPre)),
			AtLineStart: true,
			ToolName:    "AskUserQuestion",
			PrefixSeed:  []byte(askPre),
		},
	}
	fAsk.logFn = func() string {
		if fAsk.paneSendCalls.Load() == 0 {
			return askPre
		}
		return askPost
	}
	st, scr = fAsk.call("screen", fAsk.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "toolu_ask_ans" {
		t.Fatalf("ask screen = (%d, %+v)", st, scr)
	}
	p = fAsk.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_ask_ans"
	p["keys"] = []string{"1"}
	p["choice"] = "Fast"
	st, rep = fAsk.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("ask reply = (%d, %+v)", st, rep)
	}
	fAsk.env.srv.receiptVerifyWg.Wait()

	askRecs, err := fAsk.env.srv.store.ListApprovalReceipts(ctx, fAsk.env.sess.ID, "%0", fAsk.sid, 30)
	if err != nil || len(askRecs) != 1 || askRecs[0].Verdict != store.ReceiptVerdictAnswered || askRecs[0].ActorSource != store.ReceiptActorWebKey {
		t.Fatalf("expected 1 answered web_key receipt, got (%+v, %v)", askRecs, err)
	}
}

func TestScreenMatchPhase4StructuredRPCToolUseIDPassthrough(t *testing.T) {
	ctx := context.Background()
	sid := "77777777-7777-4777-8777-777777777777"
	env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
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
	env.sess.SetPersistence("tmux")
	env.sess.TmuxSession = "s1"
	env.sess.SetTmuxIdentity("$0", "99", "")
	env.srv.cfg = &config.Config{}
	env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x74)}
	env.srv.screenMatchV2Enabled = true
	env.srv.approvalReceiptsEnabled = true

	locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=/home/u/.claude/projects/-repo/" + sid + ".jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = ch.Write([]byte(locateOut))
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	permTarget := permLaunchTarget{
		OwnerID: env.userID, HostID: env.hostID, TmuxSession: "s1", TmuxPane: "%0",
	}
	launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
	if err != nil {
		t.Fatal(err)
	}

	// Claude PermissionRequest with verbatim ToolUseID.
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID:          "perm-rpc-1",
		LaunchToken: launchTok,
		SessionID:   sid,
		ToolUseID:   "toolu_rpc_verbatim_1",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"pwd"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}, permTarget)
	rawBody, _ := json.Marshal(map[string]any{
		"request_id": "perm-rpc-1",
		"pane":       "%0",
		"behavior":   "allow",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec := httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Claude RPC decide = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	recs, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", sid, 30)
	if err != nil || len(recs) != 1 || recs[0].InstanceID != "toolu_rpc_verbatim_1" || recs[0].EvidenceSource != store.ReceiptEvidenceRPC || recs[0].ActorSource != store.ReceiptActorRPC {
		t.Fatalf("Claude RPC receipt must preserve verbatim ToolUseID with evidence=rpc actor=rpc, got (%+v, %v)", recs, err)
	}

	// CodexBridge structured RPC with verbatim ItemID passed through ToolUseID.
	codexSID := "88888888-8888-4888-8888-888888888888"
	cxSt := env.srv.convos.get(convoStateKey(env.sess, "%0"))
	cxSt.mu.Lock()
	cxSt.agent = proto.PermissionAgentCodex
	cxSt.sid = codexSID
	cxSt.bind = &convoBind{Agent: proto.PermissionAgentCodex, Pane: "%0", Session: codexSID}
	cxSt.mu.Unlock()
	codexTarget := permLaunchTarget{
		OwnerID:       env.userID,
		HostID:        env.hostID,
		WebSessionID:  env.sess.ID,
		TmuxSession:   "s1",
		TmuxSessionID: "$0",
		TmuxPane:      "%0",
	}
	codexTok, err := env.srv.permHooks.mintLaunchToken(codexTarget)
	if err != nil {
		t.Fatal(err)
	}
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID:          "perm-cx-1",
		AgentKind:   proto.PermissionAgentCodex,
		LaunchToken: codexTok,
		SessionID:   codexSID,
		ToolUseID:   "item_cx_call_99",
		ToolName:    proto.CodexToolCommand,
		ToolInput:   json.RawMessage(`{"command":"echo hi","available_decisions":["accept","decline"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}, codexTarget)
	rawBody, _ = json.Marshal(map[string]any{
		"request_id": "perm-cx-1",
		"pane":       "%0",
		"behavior":   "allow",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec = httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Codex RPC decide = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	cxRecs, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", codexSID, 30)
	if err != nil || len(cxRecs) != 1 || cxRecs[0].InstanceID != "item_cx_call_99" || cxRecs[0].EvidenceSource != store.ReceiptEvidenceRPC || cxRecs[0].ActorSource != store.ReceiptActorRPC {
		t.Fatalf("Codex RPC receipt must preserve verbatim itemId in InstanceID, got (%+v, %v)", cxRecs, err)
	}

	// Phase 6: Structured RPC hooks continue working normally even when
	// CORRAL_SCREEN_MATCH_V2=off (the screen-approval kill-switch), preserving
	// verbatim ToolUseID in approval receipts.
	env.srv.screenMatchV2Enabled = false
	cxSt.mu.Lock()
	cxSt.agent = "claude"
	cxSt.sid = sid
	cxSt.bind = &convoBind{Agent: "claude", Pane: "%0", Session: sid}
	cxSt.mu.Unlock()
	env.srv.permHooks.upsertRequest(env.userID, env.hostID, proto.PermissionRequestInfo{
		ID:          "perm-rpc-v2off",
		LaunchToken: launchTok,
		SessionID:   sid,
		ToolUseID:   "toolu_kept_when_v2_off",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"pwd"}`),
		CreatedAtMs: time.Now().UnixMilli(),
	}, permTarget)
	rawBody, _ = json.Marshal(map[string]any{
		"request_id": "perm-rpc-v2off",
		"pane":       "%0",
		"behavior":   "allow",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", env.sess.ID)
	req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
	rec = httptest.NewRecorder()
	env.srv.apiConversationPermission(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("V2=off Claude RPC decide = (%d, %s), want 200", rec.Code, rec.Body.String())
	}
	offRecs, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", sid, 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts failed: %v", err)
	}
	foundToolUseID := false
	for _, r := range offRecs {
		if r.InstanceID == "toolu_kept_when_v2_off" {
			foundToolUseID = true
		}
	}
	if !foundToolUseID {
		t.Fatalf("V2=off structured RPC receipt must still record ToolUseID, got %+v", offRecs)
	}
}

func TestRound2ScreenDigestSandwichMutatedChoiceRefusalAndMultiQuestionNoReceipt(t *testing.T) {
	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339)

	// 1. P0-1: Screen1 -> Log -> Screen2 digest mismatch in convoScreen must
	// NOT attach instance_id and must set screen_not_ready=true, screen_changed.
	codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_sandwich_1","name":"exec_command","arguments":"{\"cmd\":\"echo one\"}"}}`+"\n", ts)
	scr1 := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo one",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	scr2 := strings.Replace(scr1, "$ echo one", "$ echo two", 1)
	fSand := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666601", true, proto.DefaultFeatures(), scr1, codexLog)
	fSand.env.srv.screenMatchV2Enabled = true
	convoScreenReReadMu.Lock()
	convoScreenReReadHook = func(context.Context, *term.Session, string, string) ([]byte, error) {
		return []byte(scr2), nil
	}
	convoScreenReReadMu.Unlock()
	t.Cleanup(func() {
		convoScreenReReadMu.Lock()
		convoScreenReReadHook = nil
		convoScreenReReadMu.Unlock()
	})
	st, scr := fSand.call("screen", fSand.basePayload())
	if st != http.StatusOK {
		t.Fatalf("screen sandwich = (%d, %+v)", st, scr)
	}
	if _, hasID := scr["instance_id"]; hasID {
		t.Fatalf("screen digest sandwich mismatch must NOT attach instance_id, got %+v", scr)
	}
	if scr["screen_not_ready"] != true || scr["screen_not_ready_reason"] != "screen_changed" {
		t.Fatalf("expected screen_not_ready=true screen_changed, got %+v", scr)
	}
	convoScreenReReadMu.Lock()
	convoScreenReReadHook = nil
	convoScreenReReadMu.Unlock()

	// 2. P0-8: Empty choice + stale digest (cache miss, live digest differs)
	// MUST fail closed with 409 screen_changed and 0 keys sent.
	fEmpty := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666602", true, proto.DefaultFeatures(), scr1, codexLog)
	fEmpty.env.srv.screenMatchV2Enabled = true
	p := fEmpty.basePayload()
	p["digest"] = strings.Repeat("0", 64) // stale digest not in cache and != live digest
	p["instance_id"] = "call_sandwich_1"
	p["keys"] = []string{"enter"}
	p["choice"] = ""
	st, rep := fEmpty.call("reply", p)
	if st != http.StatusConflict || rep["error"] != "screen_changed" || fEmpty.paneSendCalls.Load() != 0 {
		t.Fatalf("empty choice with stale digest must fail closed with 409 screen_changed 0 sends, got (%d, %+v) sends=%d", st, rep, fEmpty.paneSendCalls.Load())
	}

	// 3. P1-12: Multi-question Codex Q1/2 reply succeeds with 200 OK and does
	// NOT spawn receipt polling (0 receipts recorded).
	qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_q12_only","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"First?\"},{\"question\":\"Second?\"}]}"}}`+"\n", ts)
	qPost := qLog + fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call_output","call_id":"call_q12_only","output":"{\"answers\":{\"First?\":\"Yes\"}}"}}`+"\n", ts)
	q1Screen := strings.Join([]string{
		"Questions 1/2 (2 unanswered)",
		"First?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	fQ := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666603", true, proto.DefaultFeatures(), q1Screen, qLog)
	fQ.env.srv.screenMatchV2Enabled = true
	fQ.env.srv.approvalReceiptsEnabled = true
	fQ.paneSendRes = proto.PaneSendResult{
		Exit:          0,
		KeysSent:      1,
		ParserVersion: convo.PromptSemanticVersion,
		LogCursor: &proto.PaneSendLogCursor{
			Offset:      int64(len(qLog)),
			AtLineStart: true,
			ToolName:    "request_user_input",
			PrefixSeed:  []byte(qLog),
		},
	}
	fQ.logFn = func() string {
		if fQ.paneSendCalls.Load() == 0 {
			return qLog
		}
		return qPost
	}
	st, scr = fQ.call("screen", fQ.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "call_q12_only" {
		t.Fatalf("Q1/2 screen = (%d, %+v)", st, scr)
	}
	p = fQ.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_q12_only"
	p["keys"] = []string{"enter"}
	p["choice"] = "1. Yes"
	st, rep = fQ.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true {
		t.Fatalf("Q1/2 reply = (%d, %+v)", st, rep)
	}
	fQ.env.srv.receiptVerifyWg.Wait()
	qRecs, err := fQ.env.srv.store.ListApprovalReceipts(ctx, fQ.env.sess.ID, "%0", fQ.sid, 30)
	if err != nil || len(qRecs) != 0 {
		t.Fatalf("intermediate Q1/2 step must NOT record approval receipt, got (%+v, %v)", qRecs, err)
	}

	// 4. P2-16: Exit 11 with reason="instance_not_found" on tmux V2 reply maps
	// to 409 approval_terminal_only (matching herdr_v2_reply.go).
	fNotFound := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666604", true, proto.DefaultFeatures(), scr1, codexLog)
	fNotFound.env.srv.screenMatchV2Enabled = true
	fNotFound.paneSendRes = proto.PaneSendResult{
		Exit:   11,
		Reason: "instance_not_found",
	}
	st, scr = fNotFound.call("screen", fNotFound.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "call_sandwich_1" {
		t.Fatalf("notfound screen = (%d, %+v)", st, scr)
	}
	p = fNotFound.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "call_sandwich_1"
	p["keys"] = []string{"enter"}
	p["choice"] = "1. Yes, proceed (y)"
	st, rep = fNotFound.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly {
		t.Fatalf("V2 exit=11 instance_not_found must map to 409 approval_terminal_only, got (%d, %+v)", st, rep)
	}
}

func TestRound2SSHInvalidInstIDAndV2HostScriptIsolation(t *testing.T) {
	// P1-10: SSH fallback with V2=on and shell-unsafe call_id must fail closed
	// with 409 approval_terminal_only instead of silently dropping instid.
	ts := time.Now().UTC().Format(time.RFC3339)
	unsafeID := "call;rm -rf /"
	codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":%q,"name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts, unsafeID)
	scr1 := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	fSSH := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666605", false, nil, scr1, codexLog)
	fSSH.env.srv.screenMatchV2Enabled = true
	st, scr := fSSH.call("screen", fSSH.basePayload())
	if st != http.StatusOK || scr["instance_id"] != unsafeID {
		t.Fatalf("ssh invalid instid screen = (%d, %+v)", st, scr)
	}
	p := fSSH.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = unsafeID
	p["keys"] = []string{"enter"}
	p["choice"] = "1. Yes, proceed (y)"
	st, rep := fSSH.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly {
		t.Fatalf("SSH fallback with invalid host instid must refuse with 409 approval_terminal_only, got (%d, %+v)", st, rep)
	}

	// P1-14: convoGatedWithTmuxAndInstance sets v2=1 only when V2=true and
	// keeps server_tool_use gated behind v2=="1".
	cmdOff := convoGatedWithTmuxAndInstance("reply:abc", "tmux", "s1", "%0", "", 100, 200, "sid", "keys", []string{"Enter"}, 0, tmuxTargetID{SessionID: "$0"}, claudeHostInstance{ID: "toolu_1", LogPath: "/tmp/a.jsonl", V2: false})
	cmdOn := convoGatedWithTmuxAndInstance("reply:abc", "tmux", "s1", "%0", "", 100, 200, "sid", "keys", []string{"Enter"}, 0, tmuxTargetID{SessionID: "$0"}, claudeHostInstance{ID: "toolu_1", LogPath: "/tmp/a.jsonl", V2: true})
	if !strings.Contains(cmdOff, " v2=\n") || !strings.Contains(cmdOn, " v2=1\n") {
		t.Fatalf("expected v2 flag toggled strictly by claudeHostInstance.V2")
	}
	if len(cmdOn) >= 116<<10 {
		t.Fatalf("convoGatedWithTmuxAndInstance size %d must stay strictly < 116 KiB", len(cmdOn))
	}
}

func TestRound2HerdrUnlabeledPaneLiveProcAndPartialSent(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)

	// 1. P0-6: Unlabeled herdr pane (agent=="") with no live Claude/Codex proc
	// under V2=on MUST fail closed with 409 approval_terminal_only (0 keys sent).
	{
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		hd.setScreen("Some unknown terminal prompt\n› 1. Continue\n  2. Abort\n")

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{}, true
		}
		notifyTimingMu.Unlock()
		codexInstanceLogMu.Lock()
		prevFront := codexFrontHook
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc { return nil }
		codexInstanceLogMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
			codexInstanceLogMu.Lock()
			codexFrontHook = prevFront
			codexInstanceLogMu.Unlock()
		})

		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "get unlabeled screen")
		dig, _ := r.json()["digest"].(string)
		rep := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"enter"}})
		mustStatus(t, rep, 409, "unlabeled herdr pane under V2 must refuse")
		if rep.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("unlabeled herdr pane = (%q, typed=%v), want %s with 0 keys", rep.code(), hd.typed(), errCodeApprovalTerminalOnly)
		}
	}

	// 2. P0-7 (Claude noProc) & P0-7 (Codex non-fg) + P2-16 (Herdr partial_sent when keysSent > 0).
	{
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		claudeScr := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"Bash command",
			"",
			"  pwd",
			"",
			"Do you want to proceed?",
			"❯ 1. Yes",
			"  2. No",
			"Esc to cancel · Tab to amend",
		}, "\n")
		hd.setScreen(claudeScr)
		claudeLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_noproc_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{
				noProc:    true,
				noProcSID: "77777777-7777-4777-8777-777777777701",
				noProcLog: "/home/dev/.claude/projects/p/77777777-7777-4777-8777-777777777701.jsonl",
				logBytes:  []byte(claudeLog),
				logOK:     true,
				logSize:   int64(len(claudeLog)),
			}, true
		}
		notifyTimingMu.Unlock()
		defer func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		}()
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "claude noProc screen")
		if r.json()["approval_readonly"] != true {
			t.Fatalf("claude noProc must degrade to approval_readonly=true, got %+v", r.json())
		}
		dig, _ := r.json()["digest"].(string)
		rep := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_noproc_1", "keys": []string{"1"}, "choice": "Yes"})
		mustStatus(t, rep, 409, "claude noProc reply refused")
		if rep.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
			t.Fatalf("claude noProc reply = (%q, typed=%v), want %s with 0 keys", rep.code(), hd.typed(), errCodeApprovalTerminalOnly)
		}
	}

	{
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		codexScr := strings.Join([]string{
			"Would you like to run the following command?",
			"",
			"$ echo hi",
			"",
			"› 1. Yes, proceed (y)",
			"  2. No, and tell Codex what to do differently (esc)",
			"",
			"Press enter to confirm or esc to cancel",
		}, "\n")
		hd.setScreen(codexScr)
		codexLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_herdr_ps","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts)
		codexSID := "77777777-7777-4777-8777-777777777702"
		fgFlag := false
		codexInstanceLogMu.Lock()
		prevLog := codexInstanceLogHook
		prevFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			return []byte(codexLog), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			return &convoProc{
				agent: "codex",
				pid:   5001,
				start: 99001,
				fg:    fgFlag,
				sid:   codexSID,
				log:   "/home/dev/.codex/sessions/2026/12/19/rollout-" + codexSID + ".jsonl",
			}
		}
		codexInstanceLogMu.Unlock()
		defer func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = prevLog
			codexFrontHook = prevFront
			codexInstanceLogMu.Unlock()
		}()

		// Backgrounded Codex (fg=false) degrades to approval_readonly=true.
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "backgrounded codex screen")
		if r.json()["approval_readonly"] != true {
			t.Fatalf("backgrounded codex (fg=false) must degrade to approval_readonly=true, got %+v", r.json())
		}

		// Foreground Codex (fg=true): bind cleanly, then send ["down", "enter"]
		// while screen stays on option 1 (cursor fails to move) -> MUST return
		// 409 partial_sent (keys_sent=1), NOT menu_changed, without sending Enter!
		fgFlag = true
		r = admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "foreground codex screen")
		if r.json()["instance_id"] != "call_herdr_ps" {
			t.Fatalf("expected instance_id=call_herdr_ps, got %+v", r.json())
		}
		dig, _ := r.json()["digest"].(string)
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": "call_herdr_ps",
			"keys":        []string{"down", "enter"},
			"choice":      "2. No, and tell Codex what to do differently (esc)",
		})
		mustStatus(t, rep, 409, "unmoved cursor after down must return 409 partial_sent")
		if rep.code() != "partial_sent" {
			t.Fatalf("expected error=partial_sent after down was sent, got (%q, %+v)", rep.code(), rep.json())
		}
		if typed := hd.typed(); len(typed) != 1 || fmt.Sprint(typed[0]["keys"]) != "[down]" {
			t.Fatalf("expected only [down] sent and NO enter, got %v", typed)
		}
	}
}

func TestRound3UnconditionalDigestGuardV2OffSpaceHerdrTwoStepAndPermissionRegistryE2E(t *testing.T) {
	ctx := context.Background()
	ts := time.Now().UTC().Format(time.RFC3339)

	// 1. P0-A: Cache-miss + mutated live digest MUST refuse with 409 screen_changed
	// EVEN WHEN choice != "" ("1. Yes").
	qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_q_miss","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Q1?\"},{\"question\":\"Q2?\"}]}"}}`+"\n", ts)
	q2Screen := strings.Join([]string{
		"Questions 2/2 (1 unanswered)",
		"Q2?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	fMiss := newPhase4ReplyFixture(t, "codex", "66666666-6666-4666-8666-666666666611", true, proto.DefaultFeatures(), q2Screen, qLog)
	fMiss.env.srv.screenMatchV2Enabled = true
	p := fMiss.basePayload()
	p["digest"] = strings.Repeat("f", 64) // Q1 digest not in cache and != Q2 live digest
	p["instance_id"] = "call_q_miss"
	p["keys"] = []string{"enter"}
	p["choice"] = "1. Yes" // non-empty choice MUST still refuse!
	st, rep := fMiss.call("reply", p)
	if st != http.StatusConflict || rep["error"] != "screen_changed" || fMiss.paneSendCalls.Load() != 0 {
		t.Fatalf("cache-miss mutated digest with non-empty choice must fail closed with 409 screen_changed 0 sends, got (%d, %+v) sends=%d", st, rep, fMiss.paneSendCalls.Load())
	}

	// 2. P1-3: convoGatedWithTmuxAndInstance uses 4 MiB host tail when V2=true and 512 KiB when V2=false.
	cmdOff := convoGatedWithTmuxAndInstance("reply:abc", "tmux", "s1", "%0", "", 100, 200, "sid", "keys", []string{"Enter"}, 0, tmuxTargetID{SessionID: "$0"}, claudeHostInstance{ID: "toolu_1", LogPath: "/home/dev/a.jsonl", V2: false})
	cmdOn := convoGatedWithTmuxAndInstance("reply:abc", "tmux", "s1", "%0", "", 100, 200, "sid", "keys", []string{"Enter"}, 0, tmuxTargetID{SessionID: "$0"}, claudeHostInstance{ID: "toolu_1", LogPath: "/home/dev/a.jsonl", V2: true})
	if !strings.Contains(cmdOn, "4194304") || !strings.Contains(cmdOff, "524288") {
		t.Fatalf("expected V2=true 4 MiB and V2=false 512 KiB host tail window")
	}
	if len(cmdOn) >= 116<<10 {
		t.Fatalf("convoGatedWithTmuxAndInstance size %d must stay strictly < 116 KiB", len(cmdOn))
	}

	// 3. Phase 6: CORRAL_SCREEN_MATCH_V2=off kill-switch fails closed on Space
	//    replies (409 approval_terminal_only, 0 SSH sends).
	multiScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Features  ✔ Submit  →",
		"Pick features:",
		"❯ 1. [ ] Alpha",
		"  2. [ ] Beta",
		"  Submit",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	multiLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_space_v1","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Pick features:","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"
	fSpaceOff := newPhase4ReplyFixture(t, "claude", "66666666-6666-4666-8666-666666666612", false, nil, multiScreen, multiLog)
	fSpaceOff.env.srv.screenMatchV2Enabled = false
	st, scr := fSpaceOff.call("screen", fSpaceOff.basePayload())
	if st != http.StatusOK || scr["approval_readonly"] != true || scr["approval_readonly_reason"] != "screen_match_v2_disabled" {
		t.Fatalf("v2=off space screen = (%d, %+v), want approval_readonly=true screen_match_v2_disabled", st, scr)
	}
	p = fSpaceOff.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_space_v1"
	p["keys"] = []string{"space"}
	st, rep = fSpaceOff.call("reply", p)
	if st != http.StatusConflict || rep["error"] != errCodeApprovalTerminalOnly || fSpaceOff.sshSendCalls.Load() != 0 {
		t.Fatalf("v2=off SSH Space must fail closed 409 approval_terminal_only with 0 sends, got (%d, %+v) sends=%d", st, rep, fSpaceOff.sshSendCalls.Load())
	}

	// 4. P0-G & P1-1: Herdr direct two-step text uses fresh single-request client for Enter
	//    AND navigation pre-verifies before sending leading arrow key (0 keys if already changed).
	{
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		qScreen := strings.Join([]string{
			"Questions 1/1 (1 unanswered)",
			"Which env?",
			"",
			"  1. Staging",
			"› 2. None of the above",
			"",
			"tab to add notes | enter to submit answer | esc to interrupt",
		}, "\n")
		hd.setScreen(qScreen)
		q1Log := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_herdr_txt","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Which env?\"}]}"}}`+"\n", ts)
		codexSID := "77777777-7777-4777-8777-777777777713"
		curPID := int64(6001)
		codexInstanceLogMu.Lock()
		prevLog := codexInstanceLogHook
		prevFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			return []byte(q1Log), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			return &convoProc{
				agent: "codex",
				pid:   curPID,
				start: 88001,
				fg:    true,
				sid:   codexSID,
				log:   "/home/dev/.codex/sessions/2026/12/19/rollout-" + codexSID + ".jsonl",
			}
		}
		codexInstanceLogMu.Unlock()
		defer func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = prevLog
			codexFrontHook = prevFront
			codexInstanceLogMu.Unlock()
		}()

		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "codex text screen")
		dig, _ := r.json()["digest"].(string)
		// Send free-text custom answer: must succeed across TWO separate single-request herdr connections!
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": "call_herdr_txt",
			"text":        "custom-env",
		})
		mustStatus(t, rep, 200, "herdr two-step free-text with fresh enterTyper dial must succeed")
		typed := hd.typed()
		if len(typed) != 2 || typed[0]["text"] != "custom-env" || fmt.Sprint(typed[1]["keys"]) != "[enter]" {
			t.Fatalf("expected 2 separate herdr sends (text then enter), got %v", typed)
		}
	}

	// 5. P1-6: End-to-end agent.NewPermissionRegistry -> Register(ToolUseID) ->
	//    apiConversationPermission -> SQLite ApprovalReceipt (V2=on vs V2=off).
	{
		reg := agent.NewPermissionRegistry(agent.PermissionRegistryOptions{
			HoldTimeout: 5 * time.Second,
		})
		e2eSID := "aaaa1111-2222-4333-8444-555555555501"
		env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPermissionDecide {
				var dp proto.PermissionDecideParams
				_ = json.Unmarshal(req.Params, &dp)
				res, rpcErr := reg.Decide(dp)
				if rpcErr != nil {
					_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Error: rpcErr})
					return
				}
				resBytes, _ := json.Marshal(res)
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		env.sess.SetPersistence("tmux")
		env.sess.TmuxSession = "s1"
		env.srv.cfg = &config.Config{}
		env.srv.approvalReceiptsEnabled = true
		env.srv.permHooks = permHookStore{signer: testPermVault(t, 0x42)}
		locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + e2eSID + "\nlog=/home/dev/.claude/projects/-repo/" + e2eSID + ".jsonl\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				_, _ = ch.Write([]byte(locateOut))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		permTarget := permLaunchTarget{OwnerID: env.userID, HostID: env.hostID, TmuxSession: "s1", TmuxPane: "%0"}
		launchTok, err := env.srv.permHooks.mintLaunchToken(permTarget)
		if err != nil {
			t.Fatal(err)
		}

		runCase := func(v2On bool, toolUseID string) string {
			env.srv.screenMatchV2Enabled = v2On
			regCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			regDone := make(chan proto.PermissionRegisterResult, 1)
			go func() {
				res, _ := reg.Register(regCtx, nil, proto.PermissionRegisterParams{
					SessionID: e2eSID,
					CWD:       "/work/proj",
					ToolUseID: toolUseID,
					ToolName:  "Bash",
					ToolInput: json.RawMessage(`{"command":"pwd"}`),
				})
				regDone <- res
			}()
			var info proto.PermissionRequestInfo
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if list := reg.List(); len(list) == 1 {
					info = list[0]
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if info.ID == "" {
				t.Fatalf("timed out waiting for PermissionRegistry.Register (v2=%v)", v2On)
			}
			info.LaunchToken = launchTok
			env.srv.permHooks.upsertRequest(env.userID, env.hostID, info, permTarget)

			rawBody, _ := json.Marshal(map[string]any{
				"request_id": info.ID,
				"pane":       "%0",
				"behavior":   "allow",
			})
			req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/permission", bytes.NewReader(rawBody))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("id", env.sess.ID)
			req = req.WithContext(context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice", Role: "user"}))
			rec := httptest.NewRecorder()
			env.srv.apiConversationPermission(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("E2E permission decide (v2=%v) = (%d, %s), want 200", v2On, rec.Code, rec.Body.String())
			}
			select {
			case <-regDone:
			case <-time.After(3 * time.Second):
				t.Fatalf("PermissionRegistry.Register did not unblock after Decide (v2=%v)", v2On)
			}
			return info.ID
		}

		// V2=on: SQLite receipt InstanceID == verbatim ToolUseID ("toolu_e2e_hook_1").
		_ = runCase(true, "toolu_e2e_hook_1")
		recsOn, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", e2eSID, 30)
		if err != nil || len(recsOn) != 1 || recsOn[0].InstanceID != "toolu_e2e_hook_1" {
			t.Fatalf("E2E V2=on receipt must persist verbatim ToolUseID, got (%+v, %v)", recsOn, err)
		}

		// Phase 6: Structured RPC hooks continue working normally even when
		// CORRAL_SCREEN_MATCH_V2=off and still persist verbatim ToolUseID.
		_ = runCase(false, "toolu_e2e_kept_off")
		recsAll, err := env.srv.store.ListApprovalReceipts(ctx, env.sess.ID, "%0", e2eSID, 30)
		if err != nil {
			t.Fatalf("ListApprovalReceipts failed: %v", err)
		}
		foundOff := false
		for _, r := range recsAll {
			if r.InstanceID == "toolu_e2e_kept_off" {
				foundOff = true
			}
		}
		if !foundOff {
			t.Fatalf("E2E V2=off structured RPC receipt must persist ToolUseID (toolu_e2e_kept_off), got %+v", recsAll)
		}
	}
}

func TestRound4SurgicalFixes(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)

	// 1. Item 2: Unready screen is NOT cached in s.countdowns under V2=on, and
	//    even if an unready cached screen exists in s.countdowns while the
	//    terminal moved to a ready Q2 (same call_id), BOTH tmux SSH fallback
	//    and Herdr replyToPaneV2 MUST refuse 409 screen_not_ready with 0 sends.
	t.Run("Item2_UnreadyCachedClickedScreenRefuses", func(t *testing.T) {
		unreadyQ1 := "Questions 1/2 (2 unanswered)\nPick one?\n" // no options -> !CheckDialogReady.Ready
		readyQ2 := strings.Join([]string{
			"Questions 2/2 (1 unanswered)",
			"Pick two?",
			"",
			"› 1. Yes",
			"  2. No",
			"",
			"tab to add notes | enter to submit answer",
		}, "\n")
		qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_r4_unready","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Pick one?\"},{\"question\":\"Pick two?\"}]}"}}`+"\n", ts)

		// 2a + 2b: tmux convoScreen + SSH fallback reply
		f := newPhase4ReplyFixture(t, "codex", "99999999-1111-4111-8111-111111111101", false, nil, unreadyQ1, qLog)
		f.env.srv.screenMatchV2Enabled = true
		st, scr := f.call("screen", f.basePayload())
		if st != http.StatusOK || scr["screen_not_ready"] != true {
			t.Fatalf("unready tmux screen expected 200 screen_not_ready=true, got (%d, %+v)", st, scr)
		}
		digQ1, _ := scr["digest"].(string)
		if _, remembered := f.env.srv.countdowns.screenForDigest(digQ1); remembered {
			t.Fatalf("V2=on convoScreen must NOT cache unready screen in s.countdowns")
		}
		// Force an unready frame into s.countdowns while live screen advances to ready Q2.
		f.env.srv.countdowns.remember(digQ1, []byte(unreadyQ1))
		f.mu.Lock()
		f.screenFn = func() string { return readyQ2 }
		f.liveScreenFn = func() string { return readyQ2 }
		f.mu.Unlock()
		p := f.basePayload()
		p["digest"] = digQ1
		p["instance_id"] = "call_r4_unready"
		p["keys"] = []string{"enter"}
		p["choice"] = "1. Yes"
		st, rep := f.call("reply", p)
		if st != http.StatusConflict || rep["error"] != "screen_not_ready" || f.sshSendCalls.Load() != 0 {
			t.Fatalf("tmux SSH fallback with unready cached clicked screen must refuse 409 screen_not_ready (0 sends), got (%d, %+v) sends=%d", st, rep, f.sshSendCalls.Load())
		}

		// 2c: Herdr apiHerdrScreen + replyToPaneV2
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		hd.setScreen(unreadyQ1)
		codexSID := "99999999-1111-4111-8111-111111111102"
		codexInstanceLogMu.Lock()
		prevLog := codexInstanceLogHook
		prevFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			return []byte(qLog), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			return &convoProc{
				agent: "codex",
				pid:   7101,
				start: 91001,
				fg:    true,
				sid:   codexSID,
				log:   "/home/dev/.codex/sessions/2026/12/19/rollout-" + codexSID + ".jsonl",
			}
		}
		codexInstanceLogMu.Unlock()
		defer func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = prevLog
			codexFrontHook = prevFront
			codexInstanceLogMu.Unlock()
		}()

		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "herdr unready screen")
		if r.json()["screen_not_ready"] != true {
			t.Fatalf("expected screen_not_ready=true on herdr unready screen, got %+v", r.json())
		}
		hDig, _ := r.json()["digest"].(string)
		if _, remembered := h.srv.countdowns.screenForDigest(hDig); remembered {
			t.Fatalf("V2=on apiHerdrScreen must NOT cache unready screen in s.countdowns")
		}
		h.srv.countdowns.remember(hDig, []byte(unreadyQ1))
		hd.setScreen(readyQ2)
		rep2 := admin.do("POST", base+"reply", map[string]any{
			"digest":      hDig,
			"instance_id": "call_r4_unready",
			"keys":        []string{"enter"},
			"choice":      "1. Yes",
		})
		mustStatus(t, rep2, 409, "herdr unready cached screen must refuse 409")
		if rep2.code() != "screen_not_ready" || len(hd.typed()) != 0 {
			t.Fatalf("herdr replyToPaneV2 with unready cached screen must refuse screen_not_ready (0 typed), got (%q, %+v) typed=%v", rep2.code(), rep2.json(), hd.typed())
		}
	})

	// 2. Item 3: Herdr direct fallback checks initial cursor focus BEFORE
	//    sending navigation keys ("down") for BOTH Enter and Space sequences.
	t.Run("Item3_HerdrDirectPreNavInitialFocusEnter", func(t *testing.T) {
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "codex", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		focus1 := strings.Join([]string{
			"Would you like to run the following command?",
			"",
			"$ echo hi",
			"",
			"› 1. Yes, proceed (y)",
			"  2. Yes, and don't ask again",
			"  3. No, and tell Codex what to do differently (esc)",
			"",
			"Press enter to confirm or esc to cancel",
		}, "\n")
		focus2 := strings.Replace(strings.Replace(focus1, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1), "  2. Yes, and don't ask again", "› 2. Yes, and don't ask again", 1)
		execLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_r4_nav","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts)
		codexSID := "99999999-1111-4111-8111-111111111103"
		codexInstanceLogMu.Lock()
		prevLog := codexInstanceLogHook
		prevFront := codexFrontHook
		codexInstanceLogHook = func(context.Context, *term.Session, string, string) ([]byte, bool) {
			return []byte(execLog), true
		}
		codexFrontHook = func(context.Context, *term.Session, string, string) *convoProc {
			return &convoProc{
				agent: "codex",
				pid:   7201,
				start: 92001,
				fg:    true,
				sid:   codexSID,
				log:   "/home/dev/.codex/sessions/2026/12/19/rollout-" + codexSID + ".jsonl",
			}
		}
		codexInstanceLogMu.Unlock()
		defer func() {
			codexInstanceLogMu.Lock()
			codexInstanceLogHook = prevLog
			codexFrontHook = prevFront
			codexInstanceLogMu.Unlock()
		}()

		hd.setScreen(focus1)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "codex focus1 screen")
		dig, _ := r.json()["digest"].(string)

		// Terminal cursor already moved to option 2 BEFORE reply runs.
		hd.setScreen(focus2)
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": "call_r4_nav",
			"keys":        []string{"down", "enter"},
			"choice":      "2. Yes, and don't ask again",
		})
		mustStatus(t, rep, 409, "shifted initial focus before down+enter must refuse 409")
		if rep.code() != "menu_changed" || len(hd.typed()) != 0 {
			t.Fatalf("expected 409 menu_changed with 0 keys sent before down, got (%q, %+v) typed=%v", rep.code(), rep.json(), hd.typed())
		}
	})

	// 2b. Item 3 (Space branch): Claude multi-select ["down", "space"] refuses
	//     with 409 menu_changed and 0 keys sent when focus already shifted.
	t.Run("Item3_HerdrDirectPreNavInitialFocusSpace", func(t *testing.T) {
		h := newHarness(t)
		h.srv.screenMatchV2Enabled = true
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "agent_status": "blocked"}},
			[]any{map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "agent": "claude", "status": "blocked"}},
		)
		base, _ := herdrReplyEnv(t, h, admin, hd)
		multi1 := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"←  ☐ Features  ✔ Submit  →",
			"Pick features:",
			"❯ 1. [ ] Alpha",
			"  2. [ ] Beta",
			"  3. [ ] Gamma",
			"  Submit",
			"Space to toggle · Enter to select · Esc to cancel",
		}, "\n")
		multi2 := strings.Replace(strings.Replace(multi1, "❯ 1. [ ] Alpha", "  1. [ ] Alpha", 1), "  2. [ ] Beta", "❯ 2. [ ] Beta", 1)
		multiLog := `{"type":"assistant","cwd":"/work/repo","message":{"content":[{"type":"tool_use","id":"toolu_r4_space_nav","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Pick features:","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"},{"label":"Gamma"}]}]}}]}}` + "\n"
		claudeSID := "99999999-1111-4111-8111-111111111104"

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{
				fgClaude: &convoProc{
					agent: "claude",
					pid:   7301,
					start: 93001,
					fg:    true,
					sid:   claudeSID,
					log:   "/home/dev/.claude/projects/-repo/" + claudeSID + ".jsonl",
				},
				logBytes: []byte(multiLog),
				logOK:    true,
				logSize:  int64(len(multiLog)),
			}, true
		}
		notifyTimingMu.Unlock()
		defer func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		}()

		hd.setScreen(multi1)
		r := admin.do("GET", base+"screen", nil)
		mustStatus(t, r, 200, "claude multi1 screen")
		dig, _ := r.json()["digest"].(string)

		hd.setScreen(multi2)
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      dig,
			"instance_id": "toolu_r4_space_nav",
			"keys":        []string{"down", "space"},
			"choice":      "2. [ ] Beta",
		})
		mustStatus(t, rep, 409, "shifted initial focus before down+space must refuse 409")
		if rep.code() != "menu_changed" || len(hd.typed()) != 0 {
			t.Fatalf("expected 409 menu_changed with 0 keys sent before down+space, got (%q, %+v) typed=%v", rep.code(), rep.json(), hd.typed())
		}
	})

	// 3. Item 5: SSH fallback step-2 non-ExitError transport failure preserves
	//    409 partial_sent (keys_sent=1) for BOTH free-text and down+space.
	t.Run("Item5_SSHStep2NonExitErrorPreservesPartialSent", func(t *testing.T) {
		// 5a: Free-text two-step send (paste -> Enter fails with non-ExitError)
		qScreen := strings.Join([]string{
			"Questions 1/1 (1 unanswered)",
			"Which env?",
			"",
			"  1. Staging",
			"› 2. None of the above",
			"",
			"tab to add notes | enter to submit answer | esc to interrupt",
		}, "\n")
		qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_r4_step2","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Which env?\"}]}"}}`+"\n", ts)
		f := newPhase4ReplyFixture(t, "codex", "99999999-1111-4111-8111-111111111105", false, nil, qScreen, qLog)
		f.env.srv.screenMatchV2Enabled = true

		st, scr := f.call("screen", f.basePayload())
		if st != http.StatusOK {
			t.Fatalf("screen = (%d, %+v)", st, scr)
		}

		var sendStep atomic.Int32
		f.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				switch {
				case strings.Contains(cmd, "corral-send-"):
					_, _ = io.Copy(io.Discard, ch)
					n := sendStep.Add(1)
					if n == 2 {
						// Close channel without sending exit-status -> non-*sshx.ExitError.
						return
					}
				case strings.Contains(cmd, "CORRAL_LOGSNAP"):
					_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t42\t100\t1\n"))
				case strings.Contains(cmd, f.logPath):
					_, _ = ch.Write([]byte(qLog))
				case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
					_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(qScreen), qScreen, qScreen)))
				case strings.Contains(cmd, "capture-pane"):
					_, _ = ch.Write([]byte(qScreen))
				default:
					_, _ = ch.Write([]byte("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + f.sid + "\nlog=" + f.logPath + "\nagent=codex\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})

		p := f.basePayload()
		p["digest"] = scr["digest"]
		p["instance_id"] = "call_r4_step2"
		p["text"] = "custom"
		st, rep := f.call("reply", p)
		if st != http.StatusConflict || rep["error"] != "partial_sent" {
			t.Fatalf("step-2 non-ExitError on SSH free-text must return 409 partial_sent, got (%d, %+v)", st, rep)
		}
		extra, _ := rep["extra"].(map[string]any)
		if gotKS, _ := extra["keys_sent"].(float64); int(gotKS) != 1 {
			t.Fatalf("expected extra.keys_sent=1 on partial_sent, got %+v", rep)
		}

		// 5b: Space two-step send (down -> space fails with non-ExitError)
		multi1 := strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			"←  ☐ Features  ✔ Submit  →",
			"Pick features:",
			"❯ 1. [ ] Alpha",
			"  2. [ ] Beta",
			"  Submit",
			"Space to toggle · Enter to select · Esc to cancel",
		}, "\n")
		multi2 := strings.Replace(strings.Replace(multi1, "❯ 1. [ ] Alpha", "  1. [ ] Alpha", 1), "  2. [ ] Beta", "❯ 2. [ ] Beta", 1)
		multiLog := `{"type":"assistant","cwd":"/work/repo","message":{"content":[{"type":"tool_use","id":"toolu_r4_step2_space","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Pick features:","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"
		fSp := newPhase4ReplyFixture(t, "claude", "99999999-1111-4111-8111-111111111107", false, nil, multi1, multiLog)
		fSp.env.srv.screenMatchV2Enabled = true
		st, scrSp := fSp.call("screen", fSp.basePayload())
		if st != http.StatusOK {
			t.Fatalf("space screen = (%d, %+v)", st, scrSp)
		}
		var spStep atomic.Int32
		fSp.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				switch {
				case strings.Contains(cmd, "corral-send-"):
					_, _ = io.Copy(io.Discard, ch)
					if spStep.Add(1) == 2 {
						return
					}
				case strings.Contains(cmd, "CORRAL_LOGSNAP"):
					_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t42\t100\t1\n"))
				case strings.Contains(cmd, fSp.logPath):
					_, _ = ch.Write([]byte(multiLog))
				case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
					_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(multi1), multi1, multi1)))
				case strings.Contains(cmd, "capture-pane"):
					if spStep.Load() >= 1 {
						_, _ = ch.Write([]byte(multi2))
					} else {
						_, _ = ch.Write([]byte(multi1))
					}
				default:
					_, _ = ch.Write([]byte("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + fSp.sid + "\nlog=" + fSp.logPath + "\nagent=claude\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		pSp := fSp.basePayload()
		pSp["digest"] = scrSp["digest"]
		pSp["instance_id"] = "toolu_r4_step2_space"
		pSp["keys"] = []string{"down", "space"}
		pSp["choice"] = "2. [ ] Beta"
		st, repSp := fSp.call("reply", pSp)
		if st != http.StatusConflict || repSp["error"] != "partial_sent" {
			t.Fatalf("step-2 non-ExitError on SSH down+space must return 409 partial_sent, got (%d, %+v)", st, repSp)
		}
		extraSp, _ := repSp["extra"].(map[string]any)
		if gotKS, _ := extraSp["keys_sent"].(float64); int(gotKS) != 1 {
			t.Fatalf("expected extra.keys_sent=1 on space partial_sent, got %+v", repSp)
		}
	})

	// 4. Item 6: SSH VerifyFinalScreenWithReader genuinely re-reads the screen
	//    on attempt 2 when attempt 1 observes log growth, and builds finalGate
	//    from attempt 2's fresh screen digest.
	t.Run("Item6_SSHVerifyFinalReReadsScreenOnAttempt2", func(t *testing.T) {
		screenA := strings.Join([]string{
			"• Working (1s)",
			"",
			"Would you like to run the following command?",
			"",
			"$ echo version-A",
			"",
			"› 1. Yes, proceed (y)",
			"  2. No, and tell Codex what to do differently (esc)",
			"",
			"Press enter to confirm or esc to cancel",
		}, "\n")
		screenB := strings.Join([]string{
			"• Working (2s)",
			"",
			"Would you like to run the following command?",
			"",
			"$ echo version-A",
			"",
			"› 1. Yes, proceed (y)",
			"  2. No, and tell Codex what to do differently (esc)",
			"",
			"Press enter to confirm or esc to cancel",
		}, "\n")
		_, digA, _ := screenOf([]byte(screenA))
		_, digB, _ := screenOf([]byte(screenB))
		if digA == digB {
			t.Fatal("test screens must have distinct digests")
		}
		execLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_r4_retry","name":"exec_command","arguments":"{\"cmd\":\"echo version-A\"}"}}`+"\n", ts)
		f := newPhase4ReplyFixture(t, "codex", "99999999-1111-4111-8111-111111111106", false, nil, screenA, execLog)
		f.env.srv.screenMatchV2Enabled = true

		st, scr := f.call("screen", f.basePayload())
		if st != http.StatusOK {
			t.Fatalf("screen = (%d, %+v)", st, scr)
		}

		var snapCalls atomic.Int32
		var liveCaptures atomic.Int32
		var sendMu sync.Mutex
		var lastSendCmd string
		f.env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				switch {
				case strings.Contains(cmd, "corral-send-"):
					_, _ = io.Copy(io.Discard, ch)
					sendMu.Lock()
					lastSendCmd = cmd
					sendMu.Unlock()
					f.sshSendCalls.Add(1)
				case strings.Contains(cmd, "CORRAL_LOGSNAP"):
					// Calls 1-2: initial atomicOK (100, 100).
					// Call 3: VerifyFinal attempt 1 curBefore (100).
					// Call 4: VerifyFinal attempt 1 curAfter (120 -> triggers retry!).
					// Calls 5-6: VerifyFinal attempt 2 curBefore & curAfter (120, 120 -> passes!).
					n := snapCalls.Add(1)
					off := 100
					if n >= 4 {
						off = 120
					}
					_, _ = ch.Write([]byte(fmt.Sprintf("CORRAL_LOGSNAP\t1\t42\t%d\t1\n", off)))
				case strings.Contains(cmd, f.logPath):
					_, _ = ch.Write([]byte(execLog))
				case strings.Contains(cmd, "capture-pane") && strings.Contains(cmd, "-J"):
					_, _ = ch.Write([]byte(fmt.Sprintf("%d\n%s%s", len(screenA), screenA, screenA)))
				case strings.Contains(cmd, "capture-pane"):
					// Capture 1: initial atomicOK -> screenA.
					// Capture 2: VerifyFinal attempt 1 -> screenA.
					// Capture 3: VerifyFinal attempt 2 -> screenB!
					c := liveCaptures.Add(1)
					if c >= 3 {
						_, _ = ch.Write([]byte(screenB))
					} else {
						_, _ = ch.Write([]byte(screenA))
					}
				default:
					_, _ = ch.Write([]byte("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + f.sid + "\nlog=" + f.logPath + "\nagent=codex\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})

		p := f.basePayload()
		p["digest"] = scr["digest"]
		p["instance_id"] = "call_r4_retry"
		p["keys"] = []string{"enter"}
		p["choice"] = "1. Yes, proceed (y)"
		st, rep := f.call("reply", p)
		if st != http.StatusOK || f.sshSendCalls.Load() != 1 {
			t.Fatalf("attempt 2 retry with fresh screen should succeed, got (%d, %+v) sends=%d", st, rep, f.sshSendCalls.Load())
		}
		if liveCaptures.Load() < 3 {
			t.Fatalf("expected live screen re-captured on attempt 2 (>=3 captures total), got %d", liveCaptures.Load())
		}
		sendMu.Lock()
		gotCmd := lastSendCmd
		sendMu.Unlock()
		if !strings.Contains(gotCmd, digB) || strings.Contains(gotCmd, digA) {
			t.Fatalf("finalGate must use attempt 2 fresh digest (%s), not stale digest (%s)", digB, digA)
		}
	})
}
