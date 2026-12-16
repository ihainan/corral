//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestParseGateSemantic(t *testing.T) {
	cHash := strings.Repeat("a", 64)
	sHash := strings.Repeat("b", 64)
	instHex := hex.EncodeToString([]byte("toolu_01ABC"))
	tgtHex := hex.EncodeToString([]byte("2. Yes, always"))

	g1 := parseGate("sem:" + cHash + ":" + sHash + ":" + instHex)
	if g1.semBad || g1.menuWantBad || !g1.sem || g1.semContent != cHash || g1.semState != sHash || g1.semInstanceID != "toolu_01ABC" || g1.menuWant != "" {
		t.Fatalf("parseGate sem without target = %+v", g1)
	}
	if ActionCapForGate("sem:"+cHash+":"+sHash+":"+instHex) != proto.ActionAnswerCard {
		t.Fatal("sem gate must map to ActionAnswerCard")
	}

	g2 := parseGate("sem:" + cHash + ":" + sHash + ":" + instHex + ":" + tgtHex)
	if g2.semBad || g2.menuWantBad || !g2.sem || g2.menuWant != "2. Yes, always" {
		t.Fatalf("parseGate sem with target = %+v", g2)
	}

	for _, bad := range []string{
		"sem:short:" + sHash + ":" + instHex,
		"sem:" + cHash + ":short:" + instHex,
		"sem:" + cHash + ":" + sHash,
		"sem:" + cHash + ":" + sHash + ":not-hex",
	} {
		if g := parseGate(bad); !g.semBad {
			t.Errorf("parseGate(%q) expected semBad=true, got %+v", bad, g)
		}
	}
	if g := parseGate("sem:" + cHash + ":" + sHash + ":" + instHex + ":zz"); !g.menuWantBad {
		t.Errorf("invalid hex target must set menuWantBad: %+v", g)
	}
}

type semTestEnv struct {
	ps      *PaneSender
	sock    string
	pid     int64
	start   int64
	sid     string
	logPath string
	mu      *sync.Mutex
	sent    *[]string
}

func newSemTestEnv(t *testing.T, logContent string, readFn func(readIdx int, sent []string) string) *semTestEnv {
	t.Helper()
	origPause := convo.MenuEnterRepaintPause
	origSched := convo.SemanticStepPollSchedule
	origRetry := semRetryPause
	convo.MenuEnterRepaintPause = 0
	convo.SemanticStepPollSchedule = []time.Duration{0, 0}
	semRetryPause = 0
	t.Cleanup(func() {
		convo.MenuEnterRepaintPause = origPause
		convo.SemanticStepPollSchedule = origSched
		semRetryPause = origRetry
	})

	home := t.TempDir()
	uid := uint32(os.Geteuid())
	sid := "22222222-2222-4222-8222-222222222222"
	procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
	sessJSON := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":"waiting","waitingFor":"permission prompt"}`, pid, sid)
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(sessJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(home, ".claude", "projects", "demo")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, sid+".jsonl")
	if logContent != "" {
		if err := os.WriteFile(logPath, []byte(logContent), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	var mu sync.Mutex
	readIdx := 0
	var sent []string
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "pane.read":
			txt := readFn(readIdx, append([]string(nil), sent...))
			readIdx++
			return map[string]any{"read": map[string]any{"text": txt}}, nil
		case "pane.send_keys":
			if ks, ok := params["keys"].([]any); ok {
				for _, k := range ks {
					sent = append(sent, fmt.Sprint(k))
				}
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	return &semTestEnv{
		ps:      ps,
		sock:    sock,
		pid:     pid,
		start:   start,
		sid:     sid,
		logPath: logPath,
		mu:      &mu,
		sent:    &sent,
	}
}

func makePermScreen(cmd string, sel int, tick int) string {
	o1, o2, o3 := "   1. Yes", "   2. Yes, and always allow access to /work/proj from this project", "   3. No"
	switch sel {
	case 1:
		o1 = " ❯ 1. Yes"
	case 2:
		o2 = " ❯ 2. Yes, and always allow access to /work/proj from this project"
	case 3:
		o3 = " ❯ 3. No"
	}
	return strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   " + cmd,
		" Do you want to proceed?",
		o1,
		o2,
		o3,
		" Esc to cancel · Tab to amend",
		"────────────────────────────────────────────────────────────",
		fmt.Sprintf("  Opus 5.5·H │ Ctx %d.0K │ $3.%02d (12m %02ds)", 140+tick, tick, tick),
		fmt.Sprintf("  ⏵⏵ auto mode on · %d shells · unknown_counter=%d", 1+(tick%3), tick*17),
	}, "\n")
}

func makeSemGate(sem *convo.PromptSemantic, instID, wantTarget string) string {
	g := "sem:" + sem.ContentHash + ":" + sem.StateHash + ":" + hex.EncodeToString([]byte(instID))
	if wantTarget != "" {
		g += ":" + hex.EncodeToString([]byte(wantTarget))
	}
	return g
}

func TestPaneSendSemFooterChangesEveryReadSucceeds(t *testing.T) {
	baseScreen := makePermScreen("npm test", 1, 0)
	sem0, ok := convo.ParseClaudePromptSemantic(baseScreen)
	if !ok {
		t.Fatal("expected baseScreen to parse")
	}
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"

	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		sel := 1
		for _, k := range sent {
			if k == "down" {
				sel++
			}
		}
		// Every single read has a different status bar / timer / unknown footer line!
		return makePermScreen("npm test", sel, readIdx+1)
	})

	gate := makeSemGate(sem0, "toolu_bash_1", "2. Yes, and always allow access to /work/proj from this project")
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"down", "enter"},
		Gate:       gate,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if res.Exit != 0 {
		t.Fatalf("expected exit 0 when only footer changes, got %+v", res)
	}
	if res.KeysSent != 2 {
		t.Fatalf("KeysSent = %d, want 2", res.KeysSent)
	}
	env.mu.Lock()
	gotSent := append([]string(nil), (*env.sent)...)
	env.mu.Unlock()
	if strings.Join(gotSent, ",") != "down,enter" {
		t.Fatalf("sent keys = %v, want [down enter]", gotSent)
	}
}

func TestPaneSendSemPromptChangesMidKeyStopsWithPartialSent(t *testing.T) {
	baseScreen := makePermScreen("npm test", 1, 0)
	sem0, _ := convo.ParseClaudePromptSemantic(baseScreen)
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"

	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		if len(sent) == 0 {
			return makePermScreen("npm test", 1, readIdx)
		}
		// After "down" is sent, prompt swaps to a DIFFERENT Bash command (even with cursor on option 2!).
		return makePermScreen("rm -rf /important", 2, readIdx)
	})

	gate := makeSemGate(sem0, "toolu_bash_1", "2. Yes, and always allow access to /work/proj from this project")
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"down", "enter"},
		Gate:       gate,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if res.Exit != exitPartialSent {
		t.Fatalf("expected exitPartialSent (%d), got %+v", exitPartialSent, res)
	}
	if res.KeysSent != 1 {
		t.Fatalf("KeysSent = %d, want 1", res.KeysSent)
	}
	if res.Reason != "prompt_changed" {
		t.Fatalf("Reason = %q, want prompt_changed", res.Reason)
	}
	if !strings.Contains(res.PromptRegion, "rm -rf /important") || strings.Contains(res.PromptRegion, "Opus 5.5") {
		t.Fatalf("PromptRegion should contain only prompt region, got:\n%s", res.PromptRegion)
	}
	if !strings.Contains(res.ScreenText, "rm -rf /important") {
		t.Fatalf("ScreenText should carry the live refusal-time screen, got:\n%s", res.ScreenText)
	}
	if res.LogExpected == nil || res.LogExpected.InstanceID != "toolu_bash_1" || res.LogExpected.Tool != "Bash" {
		t.Fatalf("LogExpected should carry verified tool_use metadata, got: %+v", res.LogExpected)
	}
	env.mu.Lock()
	gotSent := append([]string(nil), (*env.sent)...)
	env.mu.Unlock()
	if strings.Join(gotSent, ",") != "down" {
		t.Fatalf("Enter MUST NOT be sent after mid-sequence prompt swap; sent=%v", gotSent)
	}
}

func TestPaneSendSemZeroKeyTransientRefusalRetriesOnceAndSucceeds(t *testing.T) {
	baseScreen := makePermScreen("npm test", 1, 0)
	sem0, _ := convo.ParseClaudePromptSemantic(baseScreen)
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"

	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		if readIdx == 0 {
			// Transient mid-repaint / unreadable frame on first read (0 keys sent).
			return "   ... redrawing ...\n"
		}
		return makePermScreen("npm test", 1, readIdx)
	})

	gate := makeSemGate(sem0, "toolu_bash_1", "1. Yes")
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gate,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if res.Exit != 0 || !res.Retried || res.KeysSent != 1 {
		t.Fatalf("expected 0-key single retry to succeed: got %+v", res)
	}
}

func TestPaneSendSemInstanceChecksRefuseWithoutSending(t *testing.T) {
	baseScreen := makePermScreen("npm test", 1, 0)
	sem0, _ := convo.ParseClaudePromptSemantic(baseScreen)

	cases := []struct {
		name       string
		logContent string
		wantExit   int
		wantReason string
	}{
		{
			name: "tool_result already present",
			logContent: `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"npm test"}}]}}` + "\n" +
				`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_bash_1","content":"ok"}]}}` + "\n",
			wantExit:   10,
			wantReason: "already_answered",
		},
		{
			name:       "different tool_use id (same command)",
			logContent: `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_NEW","name":"Bash","input":{"command":"npm test"}}]}}` + "\n",
			wantExit:   10,
			wantReason: "instance_changed",
		},
		{
			name:       "multiple pending candidates",
			logContent: `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"npm test"}},{"type":"tool_use","id":"toolu_bash_2","name":"Bash","input":{"command":"echo hi"}}]}}` + "\n",
			wantExit:   11,
			wantReason: "multiple_candidates",
		},
		{
			name:       "log missing / unreadable",
			logContent: "",
			wantExit:   11,
			wantReason: "log_unreadable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSemTestEnv(t, tc.logContent, func(readIdx int, sent []string) string {
				return makePermScreen("npm test", 1, readIdx)
			})
			gate := makeSemGate(sem0, "toolu_bash_1", "1. Yes")
			res := env.ps.Send(context.Background(), proto.PaneSendParams{
				OpID:       proto.NewOpID(time.Now()),
				Mode:       "herdr",
				Socket:     env.sock,
				Pane:       "w1:p1",
				PID:        env.pid,
				Start:      env.start,
				SID:        env.sid,
				LenSpec:    "keys",
				Keys:       []string{"enter"},
				Gate:       gate,
				LogPath:    env.logPath,
				PromptKind: string(sem0.Kind),
				PromptTool: sem0.ToolName,
			})
			if res.Exit != tc.wantExit || res.Reason != tc.wantReason || res.KeysSent != 0 {
				t.Fatalf("got %+v, want exit=%d reason=%q keysSent=0", res, tc.wantExit, tc.wantReason)
			}
			env.mu.Lock()
			sentN := len(*env.sent)
			env.mu.Unlock()
			if sentN != 0 {
				t.Fatalf("expected 0 keys sent, got %d", sentN)
			}
		})
	}
}

func makeSubagentPermScreen(cmd, agentType string, cursor, tick int) string {
	mark := func(n int) string {
		if n == cursor {
			return "❯"
		}
		return " "
	}
	return strings.Join([]string{
		"────────────────────────────────────────────────────────",
		" Bash command · from the " + agentType + " agent",
		" Tip: auto mode handles these prompts for you",
		" Sub marker",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" " + cmd,
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" Do you want to proceed?",
		fmt.Sprintf(" %s 1. Yes", mark(1)),
		fmt.Sprintf(" %s 2. No", mark(2)),
		" Esc to cancel · Tab to amend",
		fmt.Sprintf("  Opus 5.5·H | Ctx 148.0K | $3.55 (%dm)", 30+tick),
	}, "\n")
}

func TestPaneSendSemReleasedSubagentLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 7, 8, 30, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	subCmd := "touch /home/alice/ccprobe/sub-approved"
	screen := makeSubagentPermScreen(subCmd, "general-purpose", 1, 0)
	sem0, ok := convo.ParseClaudePromptSemantic(screen)
	if !ok {
		t.Fatal("failed to parse subagent screen")
	}

	// Main session JSONL log intentionally has NO pending tool_use (subagent calls live in sidechain logs).
	env := newSemTestEnv(t, "", func(readIdx int, sent []string) string {
		return makeSubagentPermScreen(subCmd, "general-purpose", 1, readIdx)
	})
	perms := NewPermissionRegistry(PermissionRegistryOptions{
		NowFn:               nowFn,
		SubagentHoldTimeout: 5 * time.Second,
	})
	defer perms.Close()
	env.ps.SetPermissions(perms)

	registerAndRelease := func(cmd, agentID, agentType string) string {
		t.Helper()
		regDone := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := perms.Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken: "launch-tok-subperm-1234567890",
				SessionID:   env.sid,
				ToolName:    "Bash",
				ToolInput:   json.RawMessage(fmt.Sprintf(`{"command":%q}`, cmd)),
				AgentID:     agentID,
				AgentType:   agentType,
			})
			regDone <- res
		}()
		var reqID string
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			list := perms.List()
			for _, item := range list {
				if item.AgentID == agentID {
					reqID = item.ID
					break
				}
			}
			if reqID != "" {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if reqID == "" {
			t.Fatal("timed out waiting for subagent registration")
		}
		if _, rpcErr := perms.Release(proto.PermissionReleaseParams{ID: reqID}); rpcErr != nil {
			t.Fatalf("Release(%s): %+v", reqID, rpcErr)
		}
		<-regDone
		return reqID
	}

	// 1. Release -> screen reply accepted and consumes the record.
	reqID1 := registerAndRelease(subCmd, "sub-a1", "general-purpose")
	gate1 := makeSemGate(sem0, convo.FormatReleasedSubagentInstanceID(reqID1), "1. Yes")
	res1 := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(nowFn()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gate1,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if res1.Exit != 0 || res1.KeysSent != 1 {
		t.Fatalf("released subagent reply = %+v, want exit=0 keysSent=1", res1)
	}

	// 2. Consumed record -> second reply refused (exit 11 instance_not_found).
	resConsumed := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(nowFn().Add(time.Second)),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gate1,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if resConsumed.Exit != 11 || resConsumed.Reason != "instance_not_found" || resConsumed.KeysSent != 0 {
		t.Fatalf("consumed record reply = %+v, want exit=11 instance_not_found", resConsumed)
	}

	// 3. Two released requests with the same command -> refused (exit 11 multiple_candidates).
	reqDupA := registerAndRelease(subCmd, "sub-dup-a", "general-purpose")
	_ = registerAndRelease(subCmd, "sub-dup-b", "general-purpose")
	gateDup := makeSemGate(sem0, convo.FormatReleasedSubagentInstanceID(reqDupA), "1. Yes")
	resDup := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(nowFn().Add(2 * time.Second)),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gateDup,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if resDup.Exit != 11 || resDup.Reason != "multiple_candidates" || resDup.KeysSent != 0 {
		t.Fatalf("duplicate released requests = %+v, want exit=11 multiple_candidates", resDup)
	}

	// 4. Expired record (> 15 minutes) -> refused (exit 11 instance_not_found).
	advance(16 * time.Minute)
	reqExp := registerAndRelease(subCmd, "sub-exp", "general-purpose")
	advance(16 * time.Minute)
	gateExp := makeSemGate(sem0, convo.FormatReleasedSubagentInstanceID(reqExp), "1. Yes")
	resExp := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(nowFn().Add(3 * time.Second)),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gateExp,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if resExp.Exit != 11 || resExp.Reason != "instance_not_found" || resExp.KeysSent != 0 {
		t.Fatalf("expired record reply = %+v, want exit=11 instance_not_found", resExp)
	}
}

func TestPaneSendSemRefusesScreenLogCommandMismatch(t *testing.T) {
	// Screen displays benign command X while the actual pending tool_use in
	// Claude's JSONL log is dangerous command Y.
	spoofScreen := makePermScreen("echo harmless", 1, 0)
	sem0, ok := convo.ParseClaudePromptSemantic(spoofScreen)
	if !ok {
		t.Fatal("expected spoofScreen to parse")
	}
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_real","name":"Bash","input":{"command":"rm -rf /tmp/prod"}}]}}` + "\n"

	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		return makePermScreen("echo harmless", 1, readIdx+1)
	})

	gate := makeSemGate(sem0, "toolu_bash_real", "1. Yes")
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       gate,
		LogPath:    env.logPath,
		PromptKind: string(sem0.Kind),
		PromptTool: sem0.ToolName,
	})
	if res.Exit != 10 || res.Reason != "prompt_content_mismatch" || res.KeysSent != 0 {
		t.Fatalf("expected prompt_content_mismatch refusal with 0 keys sent, got %+v", res)
	}
	env.mu.Lock()
	gotSent := append([]string(nil), (*env.sent)...)
	env.mu.Unlock()
	if len(gotSent) != 0 {
		t.Fatalf("expected 0 keys sent to pane, got %v", gotSent)
	}
}

func TestPaneSendSemAsk21341CompactReview(t *testing.T) {
	validScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────────",
		"  Ask  平台数据 ✔   收藏   Submit",
		"",
		"  平台数据:  用到第 4 级",
		"  收藏:      Not answered",
		"",
		"  ❯ 1. Submit answers",
		"    2. Cancel",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
	}, "\n")
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_ask_341","name":"AskUserQuestion","input":{"questions":[{"header":"平台数据","question":"推荐系统用到哪一级？","multiSelect":false,"options":[{"label":"用第 2、3 级","description":"推荐"},{"label":"用到第 4 级","description":"全部"}]},{"header":"收藏","question":"要不要新增收藏？","multiSelect":false,"options":[{"label":"不加，有「有用」就够","description":"保持现状"},{"label":"加收藏","description":"新增按钮"}]}]}}]}}` + "\n"

	semValid, ok := convo.ParseClaudePromptSemantic(validScreen)
	if !ok || semValid.Kind != convo.PromptKindClaudeReview {
		t.Fatalf("expected validScreen to parse as claude_review, got ok=%v sem=%+v", ok, semValid)
	}
	envValid := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		return validScreen
	})
	resValid := envValid.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     envValid.sock,
		Pane:       "w1:p1",
		PID:        envValid.pid,
		Start:      envValid.start,
		SID:        envValid.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       makeSemGate(semValid, "toolu_ask_341", "1. Submit answers"),
		LogPath:    envValid.logPath,
		PromptKind: string(semValid.Kind),
	})
	if resValid.Exit != 0 || resValid.KeysSent != 1 {
		t.Fatalf("valid 2.1.341 compact review reply = %+v, want exit=0 keysSent=1", resValid)
	}

	// Tampered compact review answer (not one of the question's option labels) must be refused.
	tamperedScreen := strings.Replace(validScreen, "平台数据:  用到第 4 级", "伪造标题:  用到第 4 级", 1) // a header not in tool_use
	semTampered, ok := convo.ParseClaudePromptSemantic(tamperedScreen)
	if !ok || semTampered.Kind != convo.PromptKindClaudeReview {
		t.Fatalf("expected tamperedScreen to parse for mismatch test, got ok=%v", ok)
	}
	envTampered := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		return tamperedScreen
	})
	resTampered := envTampered.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now().Add(time.Second)),
		Mode:       "herdr",
		Socket:     envTampered.sock,
		Pane:       "w1:p1",
		PID:        envTampered.pid,
		Start:      envTampered.start,
		SID:        envTampered.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       makeSemGate(semTampered, "toolu_ask_341", "1. Submit answers"),
		LogPath:    envTampered.logPath,
		PromptKind: string(semTampered.Kind),
	})
	if resTampered.Exit != 10 || resTampered.Reason != "prompt_content_mismatch" || resTampered.KeysSent != 0 {
		t.Fatalf("tampered 2.1.341 compact review = %+v, want exit=10 prompt_content_mismatch keysSent=0", resTampered)
	}
}

// Regression for review #1: if the live screen changes an intra-line space in
// the question (e.g. "Use a part?" -> "Use  a part?") between the initial gate
// check and PressMenuEnterSemantic's final read before Enter, ContentHash must
// differ and corrald must refuse with prompt_changed without sending Enter.
func TestSemGateRejectsIntraLineSpaceChangeBeforeEnter(t *testing.T) {
	makeScreen := func(q string) string {
		return strings.Join([]string{
			"────────────────────────────────────────────────",
			"  Ask · First",
			"",
			"  " + q,
			"  ❯ 1. Alpha",
			"       First choice",
			"    2. Beta",
			"       Second choice",
			"    3. Type something else",
			"",
			"  enter to select · esc to cancel",
		}, "\n")
	}
	screen1 := makeScreen("Use a part?")
	screen2 := makeScreen("Use  a part?")
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_space_1","name":"AskUserQuestion","input":{"questions":[{"header":"First","question":"Use a part?","multiSelect":false,"options":[{"label":"Alpha","description":"First choice"},{"label":"Beta","description":"Second choice"}]}]}}]}}` + "\n"

	sem1, ok := convo.ParseClaudePromptSemantic(screen1)
	if !ok {
		t.Fatal("failed to parse screen1")
	}
	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		// readIdx 1 is initial gate; subsequent reads are PressMenuEnterSemantic before Enter.
		if readIdx == 1 {
			return screen1
		}
		return screen2
	})
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       makeSemGate(sem1, "toolu_space_1", "1. Alpha"),
		LogPath:    env.logPath,
		PromptKind: string(sem1.Kind),
	})
	if res.Exit != 10 || res.Reason != "prompt_changed" || res.KeysSent != 0 {
		t.Fatalf("intra-line space change before Enter = %+v, want exit=10 prompt_changed keysSent=0", res)
	}
}

func TestPaneSendSemanticDialogScopeChatHistoryAndFakeMenu(t *testing.T) {
	// Production-structure regression (neutral text): multi-question tab bar,
	// wrapped Chinese descriptions, and a numbered-list user message echoed with
	// "❯ 1. ...\n  2. ..." in chat history above the dialog's horizontal rule.
	makeAskScreen := func(sel int) string {
		opt1 := "  1. 方案甲 — 初始每项目配额设为 16GB (Recommended)"
		opt2 := "  2. 方案乙 — 初始每项目配额设为 32GB"
		if sel == 1 {
			opt1 = "❯ 1. 方案甲 — 初始每项目配额设为 16GB (Recommended)"
		} else if sel == 2 {
			opt2 = "❯ 2. 方案乙 — 初始每项目配额设为 32GB"
		}
		return strings.Join([]string{
			"❯ 1. 我觉得默认配额初始值设得偏大，是否应该调低一点。",
			"  2. 个人测试空间默认保留 30 天比较合适。",
			"",
			"  ⎿  5 skills available",
			"",
			"  Ran 6 shell commands (ctrl+o to expand)",
			"  ⎿  Invalid tool parameters",
			"",
			strings.Repeat("─", 66),
			"  Ask  默认配额   保留周期   Submit",
			"",
			"  │ 项目的默认存储上限应该设为多少？当前模板默认是 128GB，如果",
			"  │ 要把初始值调小并配合按需申请扩容，你更倾向于下面哪一个档位？",
			"",
			opt1,
			"     适合大多数轻量研发与原型验证任务，需要更多空间时再提交配额",
			"     调整单。",
			opt2,
			"     比当前模板缩减四分之三，但比 16GB 留有更多本地构建缓存余量。",
			"  3. 方案丙 — 初始每项目配额设为 64GB",
			"     折中减半方案，仍保留较大的临时数据存放空间。",
			"  4. Type something else",
			"",
			"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		}, "\n")
	}

	screenSel1 := makeAskScreen(1)
	screenSel2 := makeAskScreen(2)
	logJSONL := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_ask_scope_1","name":"AskUserQuestion","input":{"questions":[{"header":"默认配额","question":"项目的默认存储上限应该设为多少？当前模板默认是 128GB，如果要把初始值调小并配合按需申请扩容，你更倾向于下面哪一个档位？","multiSelect":false,"options":[{"label":"方案甲 — 初始每项目配额设为 16GB (Recommended)","description":"适合大多数轻量研发与原型验证任务，需要更多空间时再提交配额调整单。"},{"label":"方案乙 — 初始每项目配额设为 32GB","description":"比当前模板缩减四分之三，但比 16GB 留有更多本地构建缓存余量。"},{"label":"方案丙 — 初始每项目配额设为 64GB","description":"折中减半方案，仍保留较大的临时数据存放空间。"}]},{"header":"保留周期","question":"个人测试空间默认保留几天？","multiSelect":false,"options":[{"label":"30 天","description":"一个月"},{"label":"90 天","description":"一个季度"}]}]}}]}}` + "\n"

	sem1, ok := convo.ParseClaudePromptSemanticWithJoined(screenSel1, screenSel1)
	if !ok {
		t.Fatal("ParseClaudePromptSemanticWithJoined failed on multi-tab ask screen with numbered-list chat history")
	}
	if len(sem1.Options) != 4 || sem1.SelectedIndex != 0 {
		t.Fatalf("parsed options=%d selected=%d, want 4 and 0", len(sem1.Options), sem1.SelectedIndex)
	}

	env := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		for _, k := range sent {
			if k == "Down" || k == "down" {
				return screenSel2
			}
		}
		return screenSel1
	})
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now()),
		Mode:       "herdr",
		Socket:     env.sock,
		Pane:       "w1:p1",
		PID:        env.pid,
		Start:      env.start,
		SID:        env.sid,
		LenSpec:    "keys",
		Keys:       []string{"down", "enter"},
		Gate:       makeSemGate(sem1, "toolu_ask_scope_1", "2. 方案乙 — 初始每项目配额设为 32GB"),
		LogPath:    env.logPath,
		PromptKind: string(sem1.Kind),
	})
	if res.Exit != 0 || res.KeysSent != 2 {
		t.Fatalf("sem gate with numbered-list chat history refused unexpectedly: %+v", res)
	}

	// Reverse safety test: chat history contains a fake menu while the active
	// bottom dialog has no cursor (unreadable). Semantic gate MUST refuse with
	// menu_unreadable (exit 21) and send 0 keys, never adopting the fake menu.
	fakeOnly := strings.Join([]string{
		strings.Repeat("─", 60),
		"Bash command",
		"  echo fake",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	semFake, ok := convo.ParseClaudePromptSemantic(fakeOnly)
	if !ok {
		t.Fatal("failed to parse standalone fake prompt for reverse test")
	}
	unreadableBottom := fakeOnly + "\n\n" + strings.Join([]string{
		strings.Repeat("─", 60),
		"Bash command",
		"  rm -rf /work/important",
		"Do you want to proceed?",
		"  1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	permLog := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_perm_fake_1","name":"Bash","input":{"command":"echo fake"}}]}}` + "\n"
	envFail := newSemTestEnv(t, permLog, func(readIdx int, sent []string) string {
		return unreadableBottom
	})
	resFail := envFail.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now().Add(time.Second)),
		Mode:       "herdr",
		Socket:     envFail.sock,
		Pane:       "w1:p1",
		PID:        envFail.pid,
		Start:      envFail.start,
		SID:        envFail.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       makeSemGate(semFake, "toolu_perm_fake_1", "1. Yes"),
		LogPath:    envFail.logPath,
		PromptKind: string(semFake.Kind),
	})
	if resFail.Exit != 21 || resFail.Reason != "menu_unreadable" || resFail.KeysSent != 0 {
		t.Fatalf("unreadable bottom dialog with fake history menu = %+v, want exit=21 menu_unreadable keysSent=0", resFail)
	}

	// Item 3 safety test: a finished AskUserQuestion followed by "● Done." (with
	// no input box yet) MUST be refused as menu_unreadable, never returning the
	// old question to pane_send.
	finishedAsk := screenSel1 + "\n● Done."
	envFinished := newSemTestEnv(t, logJSONL, func(readIdx int, sent []string) string {
		return finishedAsk
	})
	resFinished := envFinished.ps.Send(context.Background(), proto.PaneSendParams{
		OpID:       proto.NewOpID(time.Now().Add(2 * time.Second)),
		Mode:       "herdr",
		Socket:     envFinished.sock,
		Pane:       "w1:p1",
		PID:        envFinished.pid,
		Start:      envFinished.start,
		SID:        envFinished.sid,
		LenSpec:    "keys",
		Keys:       []string{"enter"},
		Gate:       makeSemGate(sem1, "toolu_ask_scope_1", "1. 方案甲 — 初始每项目配额设为 16GB (Recommended)"),
		LogPath:    envFinished.logPath,
		PromptKind: string(sem1.Kind),
	})
	if resFinished.Exit != 21 || resFinished.Reason != "menu_unreadable" || resFinished.KeysSent != 0 {
		t.Fatalf("finished ask followed by assistant reply = %+v, want exit=21 menu_unreadable keysSent=0", resFinished)
	}
}

func TestPaneSendReplyGateCtrlUVerifiesCursorOnOwnRow(t *testing.T) {
	onDraft := strings.Join([]string{
		strings.Repeat("─", 80),
		" ☐ Members",
		"",
		"│ Once enabled, how far may ordinary members go?",
		"",
		"  1. none (Recommended)",
		"     Only the owner can create scheduled tasks.",
		"  2. propose",
		"     Members may propose; the owner confirms with a code.",
		"❯ 3. draft text",
		strings.Repeat("─", 80),
		"  4. Chat about this",
		"",
		"Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel",
	}, "\n")
	offDraft := strings.Join([]string{
		strings.Repeat("─", 80),
		" ☐ Members",
		"",
		"│ Once enabled, how far may ordinary members go?",
		"",
		"❯ 1. none (Recommended)",
		"     Only the owner can create scheduled tasks.",
		"  2. propose",
		"     Members may propose; the owner confirms with a code.",
		"  3. draft text",
		strings.Repeat("─", 80),
		"  4. Chat about this",
		"",
		"Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel",
	}, "\n")

	t.Run("reply_gate_refuses_ctrl_u_when_cursor_not_on_own_row", func(t *testing.T) {
		env := newSemTestEnv(t, "", func(readIdx int, sent []string) string {
			return offDraft
		})
		res := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  env.sock,
			Pane:    "w1:p1",
			PID:     env.pid,
			Start:   env.start,
			SID:     env.sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+u"},
			Gate:    "reply:" + steadyDigest([]byte(offDraft)),
		})
		if res.Exit == 0 || res.KeysSent != 0 {
			t.Fatalf("reply: ctrl+u off own row = %+v, want nonzero exit and keysSent=0", res)
		}
		env.mu.Lock()
		gotSent := append([]string(nil), (*env.sent)...)
		env.mu.Unlock()
		if len(gotSent) != 0 {
			t.Fatalf("reply: ctrl+u off own row sent keys = %v, want none", gotSent)
		}
	})

	t.Run("reply_gate_allows_ctrl_u_when_cursor_on_own_row", func(t *testing.T) {
		env := newSemTestEnv(t, "", func(readIdx int, sent []string) string {
			return onDraft
		})
		res := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now().Add(time.Second)),
			Mode:    "herdr",
			Socket:  env.sock,
			Pane:    "w1:p1",
			PID:     env.pid,
			Start:   env.start,
			SID:     env.sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+u"},
			Gate:    "reply:" + steadyDigest([]byte(onDraft)),
		})
		if res.Exit != 0 || res.KeysSent != 1 {
			t.Fatalf("reply: ctrl+u on own row = %+v, want exit=0 keysSent=1", res)
		}
		env.mu.Lock()
		gotSent := append([]string(nil), (*env.sent)...)
		env.mu.Unlock()
		if len(gotSent) != 1 || gotSent[0] != "ctrl+u" {
			t.Fatalf("reply: ctrl+u on own row sent keys = %v, want [ctrl+u]", gotSent)
		}
	})

	t.Run("reply_gate_refuses_standalone_ctrl_e_with_zero_sends", func(t *testing.T) {
		env := newSemTestEnv(t, "", func(readIdx int, sent []string) string {
			return onDraft
		})
		res := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now().Add(2 * time.Second)),
			Mode:    "herdr",
			Socket:  env.sock,
			Pane:    "w1:p1",
			PID:     env.pid,
			Start:   env.start,
			SID:     env.sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+e"},
			Gate:    "reply:" + steadyDigest([]byte(onDraft)),
		})
		if res.Exit == 0 || res.KeysSent != 0 {
			t.Fatalf("reply: standalone ctrl+e = %+v, want nonzero exit and keysSent=0", res)
		}
		env.mu.Lock()
		gotSent := append([]string(nil), (*env.sent)...)
		env.mu.Unlock()
		if len(gotSent) != 0 {
			t.Fatalf("reply: standalone ctrl+e sent keys = %v, want none", gotSent)
		}
	})

	t.Run("sem_gate_ctrl_e_and_multi_ctrl_u_clears_3_line_wrapped_draft", func(t *testing.T) {
		mk3 := func(lines []string) string {
			out := []string{
				strings.Repeat("─", 60),
				"Ask · Members",
				"",
				"│ Once enabled, how far may ordinary members go?",
				"",
				"  1. none (Recommended)",
				"     Only the owner can create scheduled tasks.",
				"  2. propose",
				"     Members may propose; the owner confirms with a code.",
			}
			if len(lines) == 0 {
				out = append(out, "❯ 3. Type something else")
			} else {
				out = append(out, "❯ 3. "+lines[0])
				for _, l := range lines[1:] {
					out = append(out, "     "+l)
				}
			}
			out = append(out, "", "Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel")
			return strings.Join(out, "\n")
		}
		s3 := mk3([]string{"first line of wrapped draft", "second line of wrapped draft", "third line of wrapped draft"})
		s2 := mk3([]string{"first line of wrapped draft", "second line of wrapped draft"})
		s1 := mk3([]string{"first line of wrapped draft"})
		s0 := mk3(nil)
		sem3, ok := convo.ParseClaudePromptSemantic(s3)
		if !ok {
			t.Fatal("parse s3 failed")
		}
		askLog := `{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":"toolu_r3_sem_clear","name":"AskUserQuestion","input":{"questions":[{"header":"Members","question":"Once enabled, how far may ordinary members go?","multiSelect":false,"options":[{"label":"none (Recommended)","description":"Only the owner can create scheduled tasks."},{"label":"propose","description":"Members may propose; the owner confirms with a code."}]}]}}]}}` + "\n"
		env := newSemTestEnv(t, askLog, func(readIdx int, sent []string) string {
			ctrlUs := 0
			for _, k := range sent {
				if k == "ctrl+u" {
					ctrlUs++
				}
			}
			switch ctrlUs {
			case 0:
				return s3
			case 1:
				return s2
			case 2:
				return s1
			default:
				return s0
			}
		})
		res := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:       proto.NewOpID(time.Now().Add(3 * time.Second)),
			Mode:       "herdr",
			Socket:     env.sock,
			Pane:       "w1:p1",
			PID:        env.pid,
			Start:      env.start,
			SID:        env.sid,
			LenSpec:    "keys",
			Keys:       []string{"ctrl+e", "ctrl+u"},
			Gate:       makeSemGate(sem3, "toolu_r3_sem_clear", ""),
			LogPath:    env.logPath,
			PromptKind: string(sem3.Kind),
		})
		if res.Exit != 0 || res.KeysSent != 2 {
			t.Fatalf("sem: [ctrl+e, ctrl+u] = %+v, want exit=0 keysSent=2", res)
		}
		env.mu.Lock()
		gotSent := append([]string(nil), (*env.sent)...)
		env.mu.Unlock()
		if strings.Join(gotSent, ",") != "ctrl+e,ctrl+u" {
			t.Fatalf("sent keys = %v, want [ctrl+e ctrl+u]", gotSent)
		}

		// Multi-ctrl+u batch MUST be rejected before sending any key (using sem2 matching current live screen).
		sem2, ok := convo.ParseClaudePromptSemantic(s2)
		if !ok {
			t.Fatal("parse s2 failed")
		}
		resBad := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:       proto.NewOpID(time.Now().Add(3 * time.Second)),
			Mode:       "herdr",
			Socket:     env.sock,
			Pane:       "w1:p1",
			PID:        env.pid,
			Start:      env.start,
			SID:        env.sid,
			LenSpec:    "keys",
			Keys:       []string{"ctrl+e", "ctrl+u", "ctrl+u"},
			Gate:       makeSemGate(sem2, "toolu_r3_sem_clear", ""),
			LogPath:    env.logPath,
			PromptKind: string(sem2.Kind),
		})
		if resBad.Exit != 21 || resBad.KeysSent != 0 {
			t.Fatalf("sem: multi-ctrl+u batch = %+v, want exit=21 keysSent=0", resBad)
		}
		_ = s1
		_ = s0
	})

	t.Run("non_sem_reply_gate_ctrl_e_then_ctrl_u_stops_if_draft_mutates_in_between", func(t *testing.T) {
		scr1 := onDraft
		scrMutated := strings.Replace(scr1, "draft text", "draft text extra", 1)
		if scrMutated == scr1 {
			t.Fatal("failed to mutate onDraft")
		}
		env := newSemTestEnv(t, "", func(readIdx int, sent []string) string {
			if len(sent) >= 1 {
				return scrMutated
			}
			return scr1
		})
		res := env.ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now().Add(4 * time.Second)),
			Mode:    "herdr",
			Socket:  env.sock,
			Pane:    "w1:p1",
			PID:     env.pid,
			Start:   env.start,
			SID:     env.sid,
			LenSpec: "keys",
			Keys:    []string{"ctrl+e", "ctrl+u"},
			Gate:    "reply:" + steadyDigest([]byte(scr1)),
		})
		if res.Exit != exitPartialSent || res.Reason != "menu_changed" || res.KeysSent != 1 {
			t.Fatalf("non-sem ctrl+e->mutated->ctrl+u = %+v, want exit=%d reason=menu_changed keysSent=1", res, exitPartialSent)
		}
		env.mu.Lock()
		gotSent := append([]string(nil), (*env.sent)...)
		env.mu.Unlock()
		if strings.Join(gotSent, ",") != "ctrl+e" {
			t.Fatalf("sent keys = %v, want only [ctrl+e] (must not send ctrl+u after draft mutated)", gotSent)
		}
	})
}
