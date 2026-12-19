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
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

func TestScreenMatchPhase4ConvoGatedScriptSizeBudget(t *testing.T) {
	cmd := convoGatedWithTmuxAndInstance(
		"creply:"+strings.Repeat("a", 64),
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
	const budget = 116 * 1024
	if len(cmd) >= budget {
		t.Fatalf("convoGatedWithTmuxAndInstance length = %d bytes, want strictly < %d (116 KiB)", len(cmd), budget)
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
		f.env.srv.corrald = nil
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
	sess.Persistence = "tmux"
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
	if fOff.env.srv.screenMatchV2On() {
		t.Fatal("screenMatchV2On must default to false")
	}
	st, resp := fOff.call("screen", fOff.basePayload())
	if st != http.StatusOK {
		t.Fatalf("baseline screen = (%d, %+v)", st, resp)
	}
	if resp["content_mismatch"] != true {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must preserve baseline content_mismatch=true on elided command preview, got %+v", resp)
	}
	if ro, _ := resp["approval_readonly"].(bool); ro {
		t.Fatalf("CORRAL_SCREEN_MATCH_V2=off must not activate v2 approval_readonly, got %+v", resp)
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

	// (b1) 2 distinct parallel tool_use calls -> disambiguated uniquely by screen command.
	distinctLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_par_pwd","name":"Bash","input":{"command":"pwd"}},{"type":"tool_use","id":"toolu_par_ls","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n"
	fDist := newPhase4ReplyFixture(t, "claude", "55555555-5555-4555-8555-555555555510", false, nil, pwdScreen, distinctLog)
	fDist.env.srv.screenMatchV2Enabled = true
	st, scr := fDist.call("screen", fDist.basePayload())
	if st != http.StatusOK || scr["instance_id"] != "toolu_par_pwd" {
		t.Fatalf("distinct parallel screen should disambiguate to toolu_par_pwd, got (%d, %+v)", st, scr)
	}
	p := fDist.basePayload()
	p["digest"] = scr["digest"]
	p["instance_id"] = "toolu_par_pwd"
	p["keys"] = []string{"1"}
	p["choice"] = "Yes"
	st, rep := fDist.call("reply", p)
	if st != http.StatusOK || rep["ok"] != true || fDist.sshSendCalls.Load() != 1 {
		t.Fatalf("disambiguated parallel reply should succeed, got (%d, %+v, ssh=%d)", st, rep, fDist.sshSendCalls.Load())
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
	env.sess.Persistence = "tmux"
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
}
