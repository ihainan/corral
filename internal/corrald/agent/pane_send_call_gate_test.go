//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestCallGateManifestWritesUnchangedAndFeatureAdvertised(t *testing.T) {
	mf := proto.DefaultManifest()
	if !slices.Equal(mf.Writes, []string{proto.WriteSelf}) {
		t.Fatalf("DefaultManifest().Writes must stay [%q] with zero new entries, got %v", proto.WriteSelf, mf.Writes)
	}
	if !slices.Contains(proto.DefaultFeatures(), proto.FeatureCallIDSendGate) {
		t.Fatalf("DefaultFeatures() missing %q: %v", proto.FeatureCallIDSendGate, proto.DefaultFeatures())
	}
	gate := "call:claude:" + hex.EncodeToString([]byte("11111111-2222-4333-8444-555555555501")) + ":" + hex.EncodeToString([]byte("toolu_abc"))
	if got := ActionCapForGate(gate); got != proto.ActionAnswerCard {
		t.Fatalf("ActionCapForGate(%q) = %q, want %q", gate, got, proto.ActionAnswerCard)
	}
}

func TestParseCallGate(t *testing.T) {
	sid := "11111111-2222-4333-8444-555555555501"
	callID := " toolu_verbatim:01 "
	tgt := "1. Yes"

	g1 := parseGate("call:claude:" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte(callID)))
	if g1.callBad || g1.menuWantBad || !g1.callGate || g1.callAgent != "claude" || g1.callSID != sid || g1.callID != callID || g1.menuWant != "" {
		t.Fatalf("parseGate claude without target = %+v", g1)
	}

	g2 := parseGate("call:codex:" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte("call_cx_1")) + ":" + hex.EncodeToString([]byte(tgt)))
	if g2.callBad || g2.menuWantBad || !g2.callGate || g2.callAgent != "codex" || g2.callSID != sid || g2.callID != "call_cx_1" || g2.menuWant != tgt {
		t.Fatalf("parseGate codex with target = %+v", g2)
	}

	for _, bad := range []string{
		"call:agy:" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte("x")),
		"call:claude::" + hex.EncodeToString([]byte("x")),
		"call:claude:" + hex.EncodeToString([]byte(sid)) + ":",
		"call:claude:nothex:" + hex.EncodeToString([]byte("x")),
		"call:claude:" + hex.EncodeToString([]byte(sid)),
	} {
		if g := parseGate(bad); !g.callBad {
			t.Errorf("parseGate(%q) expected callBad=true, got %+v", bad, g)
		}
	}
	if g := parseGate("call:claude:" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte("x")) + ":zz"); !g.menuWantBad {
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

func makePermScreen(cmd string, selected int, countdownSecs int) string {
	opt1, opt2, opt3 := "   1. Yes", "   2. Yes, and don't ask again", "   3. No"
	switch selected {
	case 1:
		opt1 = " ❯ 1. Yes"
	case 2:
		opt2 = " ❯ 2. Yes, and don't ask again"
	case 3:
		opt3 = " ❯ 3. No"
	}
	lines := []string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   " + cmd,
		"────────────────────────────────────────────────────────────",
	}
	if countdownSecs > 0 {
		lines = append(lines, fmt.Sprintf(" ⚠ Claude Code will automatically block this request in 0:%02d, to avoid holding up an unattended session", countdownSecs))
	}
	lines = append(lines,
		" Do you want to proceed?",
		opt1,
		opt2,
		opt3,
		" Esc to cancel · Tab to amend",
	)
	return strings.Join(lines, "\n")
}

func newSemTestEnv(t *testing.T, logContent string, readFn func(readIdx int, sent []string) string) *semTestEnv {
	t.Helper()
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	sid := "11111111-2222-4333-8444-555555555501"
	procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(fmt.Sprintf(`{"sessionId":"%s","status":"waiting","waitingFor":"permission prompt"}`, sid)), 0o600); err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(home, ".claude", "projects", "-work-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, sid+".jsonl")
	if err := os.WriteFile(logPath, []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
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

func makeFakeCodexCallEnv(t *testing.T, logContent string, readFn func(readIdx int, sent []string) string) (*semTestEnv, *[]string) {
	t.Helper()
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	sid := "33333333-4444-4555-8666-777777777777"
	procRoot := t.TempDir()
	pid := int64(6262)
	start := int64(65432)

	nowDay := time.Now().UTC().Format("2006/01/02")
	sessDir := filepath.Join(home, ".codex", "sessions", nowDay)
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(sessDir, "rollout-"+time.Now().UTC().Format("2006-01-02T15-04-05")+"-"+sid+".jsonl")
	if err := os.WriteFile(logPath, []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
	}

	pdir := filepath.Join(procRoot, "6262")
	if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "comm"), []byte("codex\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("codex\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	statRest := "S 1 6262 6262 0 6262 0 0 0 0 0 0 0 0 0 0 0 0 0 65432 0\n"
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte("6262 (codex) "+statRest), 0o644); err != nil {
		t.Fatal(err)
	}
	envData := fmt.Sprintf("HOME=%s\x00CODEX_HOME=%s\x00HERDR_PANE_ID=w1:p1\x00", home, filepath.Join(home, ".codex"))
	if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(envData), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(logPath, filepath.Join(pdir, "fd", "7")); err != nil {
		t.Fatal(err)
	}

	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	var mu sync.Mutex
	readIdx := 0
	var sent []string
	var pasted []string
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
		case "pane.send_text":
			if tx, ok := params["text"].(string); ok {
				pasted = append(pasted, tx)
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
	}, &pasted
}

func makeCallGate(agent, sid, callID, target string) string {
	g := "call:" + agent + ":" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte(callID))
	if target != "" {
		g += ":" + hex.EncodeToString([]byte(target))
	}
	return g
}

func TestCallGateClaudeUniquePendingElidedPreviewSendsAndSnapshotsCursor(t *testing.T) {
	// Log has a long command, while screen shows an elided/wrapped preview that
	// would fail full-text wrap matching — unique pending call_id MUST bind and
	// send cleanly, returning an exact pre-send LogCursor.
	logContent := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_elided_1","name":"Bash","input":{"command":"python3 scripts/very_long_pipeline.py --flag-a alpha --flag-b beta --flag-c gamma"}}]}}` + "\n"
	elidedScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   python3 scripts/very_long_pipel…",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel · Tab to amend",
	}, "\n")

	env := newSemTestEnv(t, logContent, func(int, []string) string { return elidedScreen })
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    makeCallGate("claude", env.sid, "toolu_elided_1", "Yes"),
		LogPath: env.logPath,
	})
	if res.Exit != 0 {
		t.Fatalf("call: gate Claude unique elided send failed: %+v", res)
	}
	if res.KeysSent != 1 || len(*env.sent) != 1 || (*env.sent)[0] != "enter" {
		t.Fatalf("unexpected sent keys: KeysSent=%d sent=%v", res.KeysSent, *env.sent)
	}
	if res.LogCursor == nil {
		t.Fatal("expected non-nil pre-send LogCursor in PaneSendResult")
	}
	if res.LogCursor.Offset != int64(len(logContent)) || !res.LogCursor.AtLineStart || res.LogCursor.Dev == "" || res.LogCursor.Inode == "" {
		t.Fatalf("unexpected LogCursor: %+v (want offset=%d atLineStart=true dev/inode non-empty)", res.LogCursor, len(logContent))
	}
	if res.LogCursor.ToolName != "Bash" {
		t.Fatalf("LogCursor.ToolName = %q, want Bash", res.LogCursor.ToolName)
	}
}

func TestCallGateCodexUniquePendingWithQuestionsHeredocAndYieldCell(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	// Codex code-mode exec whose heredoc contains "Questions 9/9" and has
	// yielded an active cell ID before approval completes.
	logContent := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call","call_id":"call_cx_heredoc_1","name":"exec","input":"cat <<'EOF'\nQuestions 9/9\necho hi\nEOF\n"}}`+"\n", ts) +
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_cx_heredoc_1","output":"Script running with cell ID g4:9"}}`+"\n", ts)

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

	env, _ := makeFakeCodexCallEnv(t, logContent, func(int, []string) string { return codexScreen })
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    makeCallGate("codex", env.sid, "call_cx_heredoc_1", "Yes, proceed (y)"),
		LogPath: env.logPath,
	})
	if res.Exit != 0 {
		t.Fatalf("call: gate Codex unique pending failed: %+v", res)
	}
	if res.LogCursor == nil || res.LogCursor.Offset != int64(len(logContent)) || !res.LogCursor.AtLineStart {
		t.Fatalf("unexpected Codex LogCursor: %+v", res.LogCursor)
	}
	if res.LogCursor.InitialCell != "g4:9" {
		t.Fatalf("Codex LogCursor.InitialCell = %q, want g4:9", res.LogCursor.InitialCell)
	}
}

func TestCallGateClaudeParallelCallsAlwaysFailClosedAmbiguous(t *testing.T) {
	// Per screenmatch-design-v1.md §2.3 Rule 3, any >=2 concurrent pending
	// compatible tool calls MUST fail closed as ambiguous_call_id with 0 keys
	// sent (never attempting screen-text wrap disambiguation).
	distinctLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_p1","name":"Bash","input":{"command":"pwd"}},{"type":"tool_use","id":"toolu_p2","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n"
	pwdScreen := makePermScreen("pwd", 1, 0)
	env1 := newSemTestEnv(t, distinctLog, func(int, []string) string { return pwdScreen })
	res1 := env1.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env1.sock,
		PID:     env1.pid,
		Start:   env1.start,
		SID:     env1.sid,
		LenSpec: "keys",
		Keys:    []string{"1"},
		Gate:    makeCallGate("claude", env1.sid, "toolu_p1", "Yes"),
		LogPath: env1.logPath,
	})
	if res1.Exit != 11 || res1.Reason != "ambiguous_call_id" || res1.KeysSent != 0 || len(*env1.sent) != 0 {
		t.Fatalf("distinct parallel calls must fail closed with exit=11 reason=ambiguous_call_id 0 keys, got %+v sent=%v", res1, *env1.sent)
	}

	// 2. Two identical parallel Bash calls: ambiguous -> refused with 0 keys sent!
	ambigLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_a1","name":"Bash","input":{"command":"pwd"}},{"type":"tool_use","id":"toolu_a2","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	env2 := newSemTestEnv(t, ambigLog, func(int, []string) string { return pwdScreen })
	res2 := env2.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env2.sock,
		PID:     env2.pid,
		Start:   env2.start,
		SID:     env2.sid,
		LenSpec: "keys",
		Keys:    []string{"1"},
		Gate:    makeCallGate("claude", env2.sid, "toolu_a1", "Yes"),
		LogPath: env2.logPath,
	})
	if res2.Exit != 11 || res2.Reason != "ambiguous_call_id" || res2.KeysSent != 0 || len(*env2.sent) != 0 {
		t.Fatalf("ambiguous parallel calls must refuse with exit=11 reason=ambiguous_call_id 0 keys, got %+v sent=%v", res2, *env2.sent)
	}
}

func TestCallGateIncompleteScreenRefusedZeroKeys(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	logContent := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_incomplete_1","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts)
	// Missing Codex footer -> CheckDialogReady returns Ready=false.
	incompleteScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
	}, "\n")
	env, _ := makeFakeCodexCallEnv(t, logContent, func(int, []string) string { return incompleteScreen })
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    makeCallGate("codex", env.sid, "call_incomplete_1", "Yes, proceed (y)"),
		LogPath: env.logPath,
	})
	if res.Exit != 21 || res.Reason != "screen_not_ready" || res.KeysSent != 0 || len(*env.sent) != 0 {
		t.Fatalf("incomplete screen must refuse with exit=21 reason=screen_not_ready 0 keys, got %+v sent=%v", res, *env.sent)
	}
}

func TestCallGateOwnAnswerFreeTextQuestionOnly(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_q_own_1","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Which env?\"}]}"}}`+"\n", ts)
	qScreen := strings.Join([]string{
		"Question 1/1 (1 unanswered)",
		"Which env?",
		"",
		"  1. Staging",
		"› 2. None of the above",
		"",
		"tab to add notes | enter to submit answer | esc to interrupt",
	}, "\n")
	env, pasted := makeFakeCodexCallEnv(t, qLog, func(int, []string) string { return qScreen })
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "6",
		Text:    []byte("custom"),
		Gate:    makeCallGate("codex", env.sid, "call_q_own_1", ""),
		LogPath: env.logPath,
	})
	if res.Exit != 0 || len(*pasted) != 1 || res.LogCursor == nil {
		t.Fatalf("own-answer free-text on request_user_input should succeed with LogCursor, got res=%+v pasted=%v", res, *pasted)
	}

	// Free-text + Enter on a non-question exec approval must be refused with 0 bytes pasted.
	execLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_exec_no_text","name":"exec_command","arguments":"{\"cmd\":\"echo hi\"}"}}`+"\n", ts)
	execScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"$ echo hi",
		"",
		"› 1. Yes, proceed (y)",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	env2, pasted2 := makeFakeCodexCallEnv(t, execLog, func(int, []string) string { return execScreen })
	res2 := env2.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env2.sock,
		PID:     env2.pid,
		Start:   env2.start,
		SID:     env2.sid,
		LenSpec: "6",
		Text:    []byte("custom"),
		Gate:    makeCallGate("codex", env2.sid, "call_exec_no_text", ""),
		LogPath: env2.logPath,
	})
	if res2.Exit == 0 || len(*pasted2) != 0 {
		t.Fatalf("free-text submit on non-question approval must fail closed with 0 bytes pasted, got res=%+v pasted=%v", res2, *pasted2)
	}
}

func makeCallGateWithStep(agent, sid, callID, target, step string) string {
	return "call:" + agent + ":" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte(callID)) + ":" + hex.EncodeToString([]byte(target)) + ":" + hex.EncodeToString([]byte(step))
}

func TestRound2CallGateLogScreenLogAtomicityRefusesConcurrentWrite(t *testing.T) {
	// P0-2: If the bound log advances WHILE readPlainScreen is capturing the
	// screen (on both attempts), verifyCallState MUST fail closed with
	// exit=10, reason="screen_changed", 0 keys sent.
	initLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_race_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	pwdScreen := makePermScreen("pwd", 1, 0)
	var logPath string
	env := newSemTestEnv(t, initLog, func(readIdx int, _ []string) string {
		if logPath != "" {
			f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.WriteString(fmt.Sprintf(`{"type":"system","subtype":"progress","n":%d}`+"\n", readIdx))
				_ = f.Close()
			}
		}
		return pwdScreen
	})
	logPath = env.logPath
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "keys",
		Keys:    []string{"1"},
		Gate:    makeCallGate("claude", env.sid, "toolu_race_1", "Yes"),
		LogPath: env.logPath,
	})
	if res.Exit != 10 || res.Reason != "screen_changed" || res.KeysSent != 0 || len(*env.sent) != 0 {
		t.Fatalf("concurrent log write during screen read must refuse with exit=10 reason=screen_changed 0 keys, got %+v sent=%v", res, *env.sent)
	}
}

func TestRound2CallGateExpandsClippedTailTo4MiB(t *testing.T) {
	// P0-3:
	// (a) Single pending Bash call separated from the end of the file by >560 KiB
	// of progress lines: the initial 512 KiB tail clips off the turn start and
	// tool_use, so verifyCallState MUST expand to 4 MiB and resolve toolu_big_a.
	pad := `{"type":"system","subtype":"pad","blob":"` + strings.Repeat("x", 1024) + `"}` + "\n"
	var sbSingle strings.Builder
	sbSingle.WriteString(`{"type":"user","message":{"content":"run command"}}` + "\n")
	sbSingle.WriteString(`{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_big_a","name":"Bash","input":{"command":"pwd"}}]}}` + "\n")
	for i := 0; i < 600; i++ {
		sbSingle.WriteString(pad)
	}
	pwdScreen := makePermScreen("pwd", 1, 0)
	envSingle := newSemTestEnv(t, sbSingle.String(), func(int, []string) string { return pwdScreen })
	resSingle := envSingle.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  envSingle.sock,
		PID:     envSingle.pid,
		Start:   envSingle.start,
		SID:     envSingle.sid,
		LenSpec: "keys",
		Keys:    []string{"1"},
		Gate:    makeCallGate("claude", envSingle.sid, "toolu_big_a", "Yes"),
		LogPath: envSingle.logPath,
	})
	if resSingle.Exit != 0 || resSingle.KeysSent != 1 {
		t.Fatalf("4 MiB clipped-tail expansion must resolve unique toolu_big_a, got %+v", resSingle)
	}

	// (b) Two parallel Bash calls separated by >560 KiB: initial 512 KiB tail
	// only sees toolu_big_b with !turnComplete, expands to 4 MiB, sees BOTH
	// pending calls, and fails closed with ambiguous_call_id (0 keys sent).
	var sbDual strings.Builder
	sbDual.WriteString(`{"type":"user","message":{"content":"run both commands"}}` + "\n")
	sbDual.WriteString(`{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_big_a","name":"Bash","input":{"command":"pwd"}}]}}` + "\n")
	for i := 0; i < 600; i++ {
		sbDual.WriteString(pad)
	}
	sbDual.WriteString(`{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_big_b","name":"Bash","input":{"command":"ls -la"}}]}}` + "\n")
	envDual := newSemTestEnv(t, sbDual.String(), func(int, []string) string { return pwdScreen })
	resDual := envDual.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  envDual.sock,
		PID:     envDual.pid,
		Start:   envDual.start,
		SID:     envDual.sid,
		LenSpec: "keys",
		Keys:    []string{"1"},
		Gate:    makeCallGate("claude", envDual.sid, "toolu_big_b", "Yes"),
		LogPath: envDual.logPath,
	})
	if resDual.Exit != 11 || resDual.Reason != "ambiguous_call_id" || resDual.KeysSent != 0 || len(*envDual.sent) != 0 {
		t.Fatalf("4 MiB expansion uncovering 2 parallel calls must refuse ambiguous_call_id, got %+v sent=%v", resDual, *envDual.sent)
	}
}

func TestRound2CallGateStepMismatchSpaceToggleAndPostPasteRefusal(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339)
	qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_q_steps","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Q1?\"},{\"question\":\"Q2?\"}]}"}}`+"\n", ts)
	q1Screen := strings.Join([]string{
		"Questions 1/2 (2 unanswered)",
		"Q1?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	q2Screen := strings.Join([]string{
		"Questions 2/2 (1 unanswered)",
		"Q2?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"tab to add notes | enter to submit answer",
	}, "\n")
	step1 := convo.DialogStepKey("codex", convo.CheckDialogReady("codex", q1Screen))
	if step1 == "" {
		t.Fatal("expected non-empty DialogStepKey for Codex Q1")
	}

	// P0-8: 5-part call: gate bound to step1 must refuse when live screen already advanced to Q2.
	envStep, _ := makeFakeCodexCallEnv(t, qLog, func(int, []string) string { return q2Screen })
	resStep := envStep.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  envStep.sock,
		PID:     envStep.pid,
		Start:   envStep.start,
		SID:     envStep.sid,
		LenSpec: "keys",
		Keys:    []string{"enter"},
		Gate:    makeCallGateWithStep("codex", envStep.sid, "call_q_steps", "1. Yes", step1),
		LogPath: envStep.logPath,
	})
	if resStep.Exit != 20 || resStep.Reason != "menu_changed" || resStep.KeysSent != 0 {
		t.Fatalf("step mismatch must refuse with exit=20 menu_changed 0 keys, got %+v", resStep)
	}

	// P1-9: Post-paste screen transition from Q1 -> Q2 right before Enter must
	// return exitPartialSent (23) and NEVER press Enter.
	var pastedPtr *[]string
	envPaste, pasted := makeFakeCodexCallEnv(t, qLog, func(_ int, _ []string) string {
		if pastedPtr != nil && len(*pastedPtr) > 0 {
			return q2Screen
		}
		return q1Screen
	})
	pastedPtr = pasted
	resPaste := envPaste.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  envPaste.sock,
		PID:     envPaste.pid,
		Start:   envPaste.start,
		SID:     envPaste.sid,
		LenSpec: "5",
		Text:    []byte("hello"),
		Gate:    makeCallGateWithStep("codex", envPaste.sid, "call_q_steps", "", step1),
		LogPath: envPaste.logPath,
	})
	if resPaste.Exit != exitPartialSent || len(*pasted) != 1 || len(*envPaste.sent) != 0 {
		t.Fatalf("post-paste step change must return exitPartialSent (23) without pressing Enter, got res=%+v pasted=%v sent=%v", resPaste, *pasted, *envPaste.sent)
	}

	// P0-8 Space toggle target verification: ["Down", "Space"] bound to Beta
	// refuses with exitPartialSent if cursor failed to land on Beta.
	multiLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_multi_1","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Pick features:","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"
	multiScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Features  ✔ Submit  →",
		"Pick features:",
		"❯ 1. [ ] Alpha",
		"  2. [ ] Beta",
		"  Submit",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	envSpace := newSemTestEnv(t, multiLog, func(int, []string) string { return multiScreen })
	resSpace := envSpace.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  envSpace.sock,
		PID:     envSpace.pid,
		Start:   envSpace.start,
		SID:     envSpace.sid,
		LenSpec: "keys",
		Keys:    []string{"Down", "Space"},
		Gate:    makeCallGate("claude", envSpace.sid, "toolu_multi_1", "2. Beta"),
		LogPath: envSpace.logPath,
	})
	if resSpace.Exit != exitPartialSent || resSpace.KeysSent != 1 || len(*envSpace.sent) != 1 || (*envSpace.sent)[0] != "Down" {
		t.Fatalf("Space toggle with unmoved focus must stop before Space with exitPartialSent, got res=%+v sent=%v", resSpace, *envSpace.sent)
	}
}

func TestRound2CallGateMidSendLogRotationAbortsBeforeEnter(t *testing.T) {
	// P1-11: Replacing the log file with a new inode after Down is sent must
	// abort with exitPartialSent reason="log_rotated" before pressing Enter.
	initLog := `{"type":"assistant","cwd":"/work/proj","message":{"content":[{"type":"tool_use","id":"toolu_rot_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	scr1 := makePermScreen("pwd", 1, 0)
	scr2 := makePermScreen("pwd", 3, 0)
	var logPath string
	rotated := false
	env := newSemTestEnv(t, initLog, func(_ int, sent []string) string {
		if len(sent) > 0 {
			if !rotated && logPath != "" {
				rotated = true
				tmp := logPath + ".new"
				_ = os.WriteFile(tmp, []byte(initLog), 0o600)
				_ = os.Rename(tmp, logPath)
			}
			return scr2
		}
		return scr1
	})
	logPath = env.logPath
	res := env.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env.sock,
		PID:     env.pid,
		Start:   env.start,
		SID:     env.sid,
		LenSpec: "keys",
		Keys:    []string{"Down", "Enter"},
		Gate:    makeCallGate("claude", env.sid, "toolu_rot_1", "No"),
		LogPath: env.logPath,
	})
	if res.Exit != exitPartialSent || res.Reason != "log_rotated" || res.KeysSent != 1 || len(*env.sent) != 1 {
		t.Fatalf("mid-send log rotation must abort before Enter with exitPartialSent log_rotated, got res=%+v sent=%v", res, *env.sent)
	}
}

func TestRound2PermissionRegistryRegisterPreservesVerbatimToolUseID(t *testing.T) {
	// P1-13: PermissionRegistry.Register must populate info.ToolUseID verbatim
	// so gateway receives it on permission.pending / Decide -> receipt.
	reg := NewPermissionRegistry(PermissionRegistryOptions{
		HoldTimeout: 5 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := reg.Register(ctx, nil, proto.PermissionRegisterParams{
			SessionID: "11111111-2222-4333-8444-555555555501",
			CWD:       "/work/proj",
			ToolUseID: "toolu_real_hook_123",
			ToolName:  "Bash",
			ToolInput: json.RawMessage(`{"command":"pwd"}`),
		})
		resCh <- res
	}()

	var got proto.PermissionRequestInfo
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list := reg.List()
		if len(list) == 1 {
			got = list[0]
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.ID == "" {
		t.Fatal("timed out waiting for pending permission request")
	}
	if got.ToolUseID != "toolu_real_hook_123" {
		t.Fatalf("PermissionRequestInfo.ToolUseID = %q, want %q", got.ToolUseID, "toolu_real_hook_123")
	}
	if _, rpcErr := reg.Decide(proto.PermissionDecideParams{
		ID:       got.ID,
		Behavior: proto.PermissionBehaviorAllow,
	}); rpcErr != nil {
		t.Fatalf("Decide failed: %v", rpcErr)
	}
	select {
	case <-resCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Register to unblock")
	}
}

func TestRound3CodexCustomTextBindsFocusedOptionPrePasteAndPreEnter(t *testing.T) {
	// P0-B: Codex request_user_input custom text is bound to the focused option
	// ("2. None of the above"). If focus moves to "1. Staging" before paste ->
	// refused with exit=20 (0 bytes pasted). If focus moves between paste and
	// Enter -> refused with exitPartialSent (23) and 0 Enter pressed.
	ts := time.Now().UTC().Format(time.RFC3339)
	qLog := fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"function_call","call_id":"call_q_focus","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Which env?\"}]}"}}`+"\n", ts)
	focusOpt2 := strings.Join([]string{
		"Questions 1/1 (1 unanswered)",
		"Which env?",
		"",
		"  1. Staging",
		"› 2. None of the above",
		"",
		"tab to add notes | enter to submit answer | esc to interrupt",
	}, "\n")
	focusOpt1 := strings.Replace(strings.Replace(focusOpt2, "  1. Staging", "› 1. Staging", 1), "› 2. None of the above", "  2. None of the above", 1)
	stepKey := convo.DialogStepKey("codex", convo.CheckDialogReady("codex", focusOpt2))
	gate := makeCallGateWithStep("codex", "33333333-4444-4555-8666-777777777777", "call_q_focus", "2. None of the above", stepKey)

	// 1. Focus moved to option 1 BEFORE paste -> exit=20 menu_changed, 0 bytes pasted.
	env1, pasted1 := makeFakeCodexCallEnv(t, qLog, func(int, []string) string { return focusOpt1 })
	res1 := env1.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env1.sock,
		PID:     env1.pid,
		Start:   env1.start,
		SID:     env1.sid,
		LenSpec: "6",
		Text:    []byte("custom"),
		Gate:    gate,
		LogPath: env1.logPath,
	})
	if res1.Exit != 20 || len(*pasted1) != 0 || len(*env1.sent) != 0 {
		t.Fatalf("pre-paste focus shift must refuse with exit=20 and 0 bytes pasted, got res=%+v pasted=%v sent=%v", res1, *pasted1, *env1.sent)
	}

	// 2. Focus moves from option 2 -> option 1 BETWEEN paste and Enter -> exitPartialSent (23), 0 Enter pressed.
	var pastedPtr *[]string
	env2, pasted2 := makeFakeCodexCallEnv(t, qLog, func(int, []string) string {
		if pastedPtr != nil && len(*pastedPtr) > 0 {
			return focusOpt1
		}
		return focusOpt2
	})
	pastedPtr = pasted2
	res2 := env2.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:    "herdr",
		Pane:    "w1:p1",
		Socket:  env2.sock,
		PID:     env2.pid,
		Start:   env2.start,
		SID:     env2.sid,
		LenSpec: "6",
		Text:    []byte("custom"),
		Gate:    gate,
		LogPath: env2.logPath,
	})
	if res2.Exit != exitPartialSent || len(*pasted2) != 1 || len(*env2.sent) != 0 {
		t.Fatalf("post-paste focus shift must return exitPartialSent (23) without Enter, got res=%+v pasted=%v sent=%v", res2, *pasted2, *env2.sent)
	}
}

func TestRound4TmuxPostPasteOwnershipFailureReturnsPartialSent(t *testing.T) {
	sid := "88888888-4444-4555-8666-777777777704"
	h := newFakeTerminalHarness(t, sid)

	projDir := filepath.Join(h.home, ".claude", "projects", "-repo")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, sid+".jsonl")
	askLog := `{"type":"assistant","cwd":"/work/repo","message":{"content":[{"type":"tool_use","id":"toolu_tmux_postpaste","name":"AskUserQuestion","input":{"questions":[{"header":"Note","question":"Add a note?","options":[{"label":"Yes"},{"label":"No"}]}]}}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(askLog), 0o600); err != nil {
		t.Fatal(err)
	}

	ownScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"←  ☐ Note  ✔ Submit  →",
		"Add a note?",
		"  1. Yes",
		"  2. No",
		"❯ 3. Type something.",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	h.reset(sid, "waiting", "user_input", ownScreen)
	h.enableInProcess()
	stepKey := convo.DialogStepKey("claude", convo.CheckDialogReady("claude", ownScreen))
	gate := makeCallGateWithStep("claude", sid, "toolu_tmux_postpaste", "", stepKey)

	var postPasteSeenCapture bool
	h.onAfterPaste = func(string) {
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if kind == "capture_pane" {
				postPasteSeenCapture = true
				return nil
			}
			// Once post-paste gateEnter's capture_pane has succeeded, make the
			// final verifyTmuxOwnership pane_identity report pane moved to $99.
			if postPasteSeenCapture && kind == "pane_identity" {
				return &fakeTmuxResp{
					Exit: 0,
					Out:  []byte("505 $99 %1\n"),
				}
			}
			return nil
		})
	}

	res := h.ps.Send(context.Background(), proto.PaneSendParams{
		Mode:      "tmux",
		Session:   "$1",
		ServerPID: "505",
		Pane:      "%1",
		PID:       h.pid,
		Start:     h.start,
		SID:       sid,
		LenSpec:   "5",
		Text:      []byte("hello"),
		Gate:      gate,
		LogPath:   logPath,
	})
	if res.Exit != exitPartialSent || res.KeysSent != 1 {
		t.Fatalf("post-paste tmux ownership failure must return exitPartialSent (23) with KeysSent=1, got %+v", res)
	}
	if !postPasteSeenCapture {
		t.Fatal("test setup did not reach post-paste capture-pane before ownership failure")
	}
	h.mu.Lock()
	pastedCount := len(h.pasted)
	keysCount := len(h.keys)
	h.mu.Unlock()
	if pastedCount != 1 || keysCount != 0 {
		t.Fatalf("expected 1 paste and 0 Enter keys sent, got pasted=%d keys=%d", pastedCount, keysCount)
	}
}
