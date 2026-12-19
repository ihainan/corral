//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestCallGateClaudeParallelDisambiguationAndAmbiguousRefusal(t *testing.T) {
	// 1. Two distinct parallel Bash calls: screen clearly shows `pwd` -> uniquely
	// disambiguated to toolu_p1 and allowed.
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
	if res1.Exit != 0 || res1.KeysSent != 1 {
		t.Fatalf("uniquely disambiguated parallel call should succeed, got %+v", res1)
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
