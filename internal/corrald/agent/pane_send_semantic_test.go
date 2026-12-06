//go:build linux

package agent

import (
	"context"
	"encoding/hex"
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
