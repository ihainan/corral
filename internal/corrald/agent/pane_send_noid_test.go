//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func makeFakeAgyProcRoot(t *testing.T, home, mode, pane, sid string) (procRoot string, pid, start int64) {
	t.Helper()
	procRoot = t.TempDir()
	pid = 51001
	start = 9876543
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presDir, sid+".lock")
	if err := os.WriteFile(lockPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	pdir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
	if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pdir, "comm"), []byte("agy\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("agy\x00"), 0o644)
	statLine := fmt.Sprintf("%d (agy) S 1 %d 1 0 %d 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, pid, pid, start)
	_ = os.WriteFile(filepath.Join(pdir, "stat"), []byte(statLine), 0o644)
	envKey := "HERDR_PANE_ID"
	if mode == "tmux" {
		envKey = "TMUX_PANE"
	}
	_ = os.WriteFile(filepath.Join(pdir, "environ"), []byte(fmt.Sprintf("HOME=%s\x00%s=%s\x00", home, envKey, pane)), 0o644)
	if err := os.Symlink(lockPath, filepath.Join(pdir, "fd", "7")); err != nil {
		t.Fatal(err)
	}
	return procRoot, pid, start
}

// TestPaneSendNoIDPhaseARejectsApprovalAllowsChatAndMode verifies that corrald
// refuses approval-reply gates (areply:/dreply:) for Antigravity and Devin in
// both tmux and herdr modes without sending a single key, while preserving
// normal chat sends (afree:/dfree:) and mode switching (amode).
func TestPaneSendNoIDPhaseARejectsApprovalAllowsChatAndMode(t *testing.T) {
	agySID := "33333333-3333-4333-8333-333333333333"
	agyRule := strings.Repeat("─", 40)
	agyIdle := agyRule + "\n> Ask anything...\n" + agyRule + "\n  auto · Gemini\n"
	agyAsk := "Run this command?\n  rm -rf /tmp/demo\n> 1. Yes, run command\n  2. No, cancel\nesc to cancel\n"
	agyAskDig := steadyDigest([]byte(agyAsk))
	agyBoxDig, ok := agyBoxDigest(agyIdle)
	if !ok {
		t.Fatal("failed to compute agyBoxDigest")
	}

	dvRule := strings.Repeat("─", 80)
	dvIdle := dvRule + "\n❭ Ask Devin to build features, fix bugs, or work on your code\n" + dvRule + "\nSWE-2 High                                            Use /bug to report\n"
	dvAsk := "● Allow Write(demo.txt)?\n  ❭ Allow\n    Deny\n↑↓ select · ↵ confirm · esc cancel\n"
	dvAskDig := steadyDigest([]byte(dvAsk))
	dvBoxDig, ok := devinBoxDigest(dvIdle)
	if !ok {
		t.Fatal("failed to compute devinBoxDigest")
	}

	uid := uint32(os.Geteuid())

	t.Run("agy_areply_refused_and_afree_amode_allowed_herdr", func(t *testing.T) {
		home := t.TempDir()
		procRoot, pid, start := makeFakeAgyProcRoot(t, home, "herdr", "w1:p1", agySID)
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		curScreen := agyAsk
		var sentKeys []string
		var sentText []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						sentKeys = append(sentKeys, fmt.Sprint(k))
					}
				}
				return map[string]any{"ok": true}, nil
			case "pane.send_text":
				if s, ok := params["text"].(string); ok {
					sentText = append(sentText, s)
					if strings.HasPrefix(s, "\x1b[200~") && strings.HasSuffix(s, "\x1b[201~") {
						pasted := strings.TrimSuffix(strings.TrimPrefix(s, "\x1b[200~"), "\x1b[201~")
						curScreen = agyRule + "\n> " + pasted + "\n" + agyRule + "\n  auto · Gemini\n"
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

		// Approval reply MUST be refused with approval_terminal_only and 0 keys.
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "keys",
			Keys:    []string{"1"},
			Gate:    "areply:" + agyAskDig + ":" + hex.EncodeToString([]byte("Yes, run command")),
		})
		if res.Exit == 0 || res.Reason != "approval_terminal_only" {
			t.Fatalf("agy areply = (exit=%d, reason=%q), want non-zero & approval_terminal_only", res.Exit, res.Reason)
		}
		if len(sentKeys) != 0 || len(sentText) != 0 {
			t.Fatalf("agy areply sent input: keys=%v text=%v", sentKeys, sentText)
		}

		// Normal chat (afree:) and mode switch (amode) MUST continue to work.
		curScreen = agyIdle
		resChat := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "5",
			Text:    []byte("hello"),
			Gate:    "afree:" + agyBoxDig,
		})
		if resChat.Exit != 0 || len(sentText) != 1 || !strings.Contains(sentText[0], "hello") {
			t.Fatalf("agy afree chat = (exit=%d, text=%q), want exit 0 and hello", resChat.Exit, sentText)
		}
		// Legacy bare amode ("present" skip) MUST be rejected with exit 4 (bad_gate).
		resModeBare := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "keys",
			Keys:    []string{"shift+tab"},
			Gate:    "amode",
		})
		if resModeBare.Exit != 4 {
			t.Fatalf("legacy bare agy amode = (exit=%d, reason=%q), want exit 4", resModeBare.Exit, resModeBare.Reason)
		}
		// Stale box digest (curScreen now holds pasted "hello") MUST refuse with exit 10.
		resModeStale := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "keys",
			Keys:    []string{"shift+tab"},
			Gate:    "amode:" + agyBoxDig,
		})
		if resModeStale.Exit != 10 {
			t.Fatalf("agy amode:<stale_digest> = (exit=%d, reason=%q), want exit 10", resModeStale.Exit, resModeStale.Reason)
		}
		// New amode:<box_digest> MUST succeed when screen matches real box digest.
		curScreen = agyIdle
		resMode := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "keys",
			Keys:    []string{"shift+tab"},
			Gate:    "amode:" + agyBoxDig,
		})
		if resMode.Exit != 0 {
			t.Fatalf("agy amode:<digest> = (exit=%d, reason=%q), want exit 0", resMode.Exit, resMode.Reason)
		}
	})

	t.Run("devin_dreply_refused_and_dfree_allowed_herdr", func(t *testing.T) {
		home := t.TempDir()
		procRoot, pid, start := makeFakeDevinProcRoot(t, home, "herdr", "w1:p1", "cuddly-dime", "")
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		curScreen := dvAsk
		var sentKeys []string
		var sentText []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			switch method {
			case "pane.read":
				return map[string]any{"read": map[string]any{"text": curScreen}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						sentKeys = append(sentKeys, fmt.Sprint(k))
					}
				}
				return map[string]any{"ok": true}, nil
			case "pane.send_text":
				if s, ok := params["text"].(string); ok {
					sentText = append(sentText, s)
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

		// Approval reply MUST be refused with approval_terminal_only and 0 keys.
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "keys",
			Keys:    []string{"enter"},
			Gate:    "dreply:" + dvAskDig + ":" + hex.EncodeToString([]byte("Allow")),
		})
		if res.Exit == 0 || res.Reason != "approval_terminal_only" {
			t.Fatalf("devin dreply = (exit=%d, reason=%q), want non-zero & approval_terminal_only", res.Exit, res.Reason)
		}
		if len(sentKeys) != 0 || len(sentText) != 0 {
			t.Fatalf("devin dreply sent input: keys=%v text=%v", sentKeys, sentText)
		}

		// Normal chat (dfree:) MUST continue to work.
		curScreen = dvIdle
		resChat := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     "cuddly-dime",
			LenSpec: "5",
			Text:    []byte("hello"),
			Gate:    "dfree:" + dvBoxDig,
		})
		if resChat.Exit != 0 || len(sentText) != 1 || !strings.Contains(sentText[0], "hello") {
			t.Fatalf("devin dfree chat = (exit=%d, text=%q), want exit 0 and hello", resChat.Exit, sentText)
		}
	})

	t.Run("tmux_areply_and_dreply_refused_before_any_tmux_call", func(t *testing.T) {
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeAgyProcRoot(t, home, "tmux", "%1", agySID)
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)
		ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
		ps.SetRuntimeDirForTest(t.TempDir())

		for _, tc := range []struct {
			name string
			gate string
			sid  string
			keys []string
		}{
			{"agy_tmux_areply", "areply:" + agyAskDig, agySID, []string{"1"}},
			{"devin_tmux_dreply", "dreply:" + dvAskDig + ":" + hex.EncodeToString([]byte("Allow")), "cuddly-dime", []string{"enter"}},
		} {
			res := ps.Send(context.Background(), proto.PaneSendParams{
				OpID:      proto.NewOpID(time.Now()),
				Mode:      "tmux",
				Session:   "s1",
				SessionID: "$1",
				Pane:      "%1",
				PID:       pid,
				Start:     start,
				SID:       tc.sid,
				LenSpec:   "keys",
				Keys:      tc.keys,
				Gate:      tc.gate,
			})
			if res.Exit == 0 || res.Reason != "approval_terminal_only" {
				t.Fatalf("%s = (exit=%d, reason=%q), want non-zero & approval_terminal_only", tc.name, res.Exit, res.Reason)
			}
		}
	})
}

func TestPaneSendAgyClassfixV3GatesAndAltMFallback(t *testing.T) {
	uid := uint32(os.Getuid())
	home := t.TempDir()
	agySID := "44444444-4444-4444-8444-444444444444"
	procRoot, pid, start := makeFakeAgyProcRoot(t, home, "herdr", "w1:p1", agySID)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	rule := strings.Repeat("─", 48)
	workingScr := "⠋ Running build...\nesc to cancel   auto · Gemini Carbon · high\n"
	approvalScr := "Allow calling this tool?\n  mcp__docs\n> 1. Allow once\n  2. Deny\n"
	pickerScr := "Quota limit reached\n> 1. Switch model\n  2. Dismiss\nEsc to close\n"
	idleBoxScr := rule + "\n> \n" + rule + "\n? for shortcuts   auto · Gemini Carbon · high\n"
	bangDraftScr := rule + "\n! ls -la\n" + rule + "\nbash mode\n"
	bangDraftDig, okBang := agyBoxDigest(bangDraftScr)
	if !okBang {
		t.Fatal("failed to compute bangDraftDig")
	}
	idleBoxDig, okIdle := agyBoxDigest(idleBoxScr)
	if !okIdle {
		t.Fatal("failed to compute idleBoxDig")
	}
	pickerLookDig := lookDigest([]byte(pickerScr))

	curScreen := workingScr
	var sentKeys []string
	var sentText []string
	var sendKeyErr *struct{ Code, Message string }

	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		switch method {
		case "pane.read":
			return map[string]any{"read": map[string]any{"text": curScreen}}, nil
		case "pane.send_keys":
			if sendKeyErr != nil {
				return nil, sendKeyErr
			}
			if ks, ok := params["keys"].([]any); ok {
				for _, k := range ks {
					sentKeys = append(sentKeys, fmt.Sprint(k))
				}
			}
			return map[string]any{"ok": true}, nil
		case "pane.send_text":
			if s, ok := params["text"].(string); ok {
				sentText = append(sentText, s)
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

	send := func(gate, lenSpec string, keys []string, text string) proto.PaneSendResult {
		sentKeys = nil
		sentText = nil
		return ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: lenSpec,
			Keys:    keys,
			Text:    []byte(text),
			Gate:    gate,
		})
	}

	// 1. astop: allows working turn, refuses approval (exit 9) and picker (exit 10, dialog_open).
	curScreen = workingScr
	if res := send("astop", "keys", []string{"esc"}, ""); res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
		t.Fatalf("astop(working) = %+v keys=%v, want exit 0 + esc", res, sentKeys)
	}
	curScreen = approvalScr
	if res := send("astop", "keys", []string{"esc"}, ""); res.Exit != 9 || len(sentKeys) != 0 {
		t.Fatalf("astop(approval) = %+v keys=%v, want exit 9 + 0 keys", res, sentKeys)
	}
	curScreen = pickerScr
	if res := send("astop", "keys", []string{"esc"}, ""); res.Exit != 10 || res.Reason != "dialog_open" || len(sentKeys) != 0 {
		t.Fatalf("astop(picker) = %+v keys=%v, want exit 10 dialog_open + 0 keys", res, sentKeys)
	}

	// 2. aescp / aescp:<digest>: allows active picker, refuses working/idle/approval/digest mismatch.
	curScreen = pickerScr
	if res := send("aescp:"+pickerLookDig, "keys", []string{"esc"}, ""); res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
		t.Fatalf("aescp(picker matching digest) = %+v keys=%v, want exit 0 + esc", res, sentKeys)
	}
	if res := send("aescp:"+strings.Repeat("0", 64), "keys", []string{"esc"}, ""); res.Exit != 10 || len(sentKeys) != 0 {
		t.Fatalf("aescp(picker wrong digest) = %+v keys=%v, want exit 10 + 0 keys", res, sentKeys)
	}
	for _, tc := range []struct {
		name, scr string
		wantExit  int
	}{{"working", workingScr, 10}, {"idle_box", idleBoxScr, 10}, {"approval", approvalScr, 9}} {
		curScreen = tc.scr
		if res := send("aescp", "keys", []string{"esc"}, ""); res.Exit != tc.wantExit || len(sentKeys) != 0 {
			t.Fatalf("aescp(%s) = %+v keys=%v, want exit %d + 0 keys", tc.name, res, sentKeys, tc.wantExit)
		}
	}

	// 3. abox:<digest> Enter MUST refuse non-">" ("!" Bash mode) with exit 11 and 0 keys.
	curScreen = bangDraftScr
	if res := send("abox:"+bangDraftDig, "keys", []string{"enter"}, ""); res.Exit != 11 || len(sentKeys) != 0 {
		t.Fatalf("abox(! mode enter) = %+v keys=%v, want exit 11 + 0 keys", res, sentKeys)
	}

	// 4. alt+m fallback: ONLY falls back to "\x1bm" on explicit invalid_key; uncertain error MUST NOT resend.
	curScreen = idleBoxScr
	sendKeyErr = &struct{ Code, Message string }{Code: "invalid_key", Message: "unknown key: alt+m"}
	if res := send("afree:"+idleBoxDig, "keys", []string{"alt+m"}, ""); res.Exit != 0 || len(sentText) != 1 || sentText[0] != "\x1bm" {
		t.Fatalf("alt+m invalid_key fallback = %+v text=%q, want exit 0 + \\x1bm", res, sentText)
	}
	sendKeyErr = &struct{ Code, Message string }{Code: "internal_error", Message: "timeout"}
	if res := send("afree:"+idleBoxDig, "keys", []string{"alt+m"}, ""); res.Exit == 0 || len(sentText) != 0 {
		t.Fatalf("alt+m uncertain error MUST NOT resend \\x1bm: res=%+v text=%q", res, sentText)
	}
	sendKeyErr = nil
}

// TestPaneSendAgyRound2PostPasteClearRaceAndSendNowGates verifies P0-5, P0-8,
// and P0-9 counterexamples end-to-end against a mock herdr daemon.
func TestPaneSendAgyRound2PostPasteClearRaceAndSendNowGates(t *testing.T) {
	uid := uint32(os.Getuid())
	home := t.TempDir()
	agySID := "55555555-5555-4555-8555-555555555555"
	procRoot, pid, start := makeFakeAgyProcRoot(t, home, "herdr", "w1:p1", agySID)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	r40 := strings.Repeat("─", 40)
	idleEmpty := r40 + "\n> \n" + r40 + "\n? for shortcuts   auto · Gemini\n"
	idleDig, ok := agyBoxDigestWithCols(idleEmpty, 40)
	if !ok {
		t.Fatal("failed to compute idleDig")
	}

	var curScreen string
	curCols := 40
	var onSendText func(string)
	var onSendKeys func([]string) *struct{ Code, Message string }
	var sentKeys []string
	var sentText []string

	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		switch method {
		case "pane.get":
			return map[string]any{"pane": map[string]any{"cols": curCols, "rows": 24}}, nil
		case "pane.read":
			return map[string]any{"read": map[string]any{"text": curScreen}}, nil
		case "pane.send_keys":
			var ks []string
			if raw, ok := params["keys"].([]any); ok {
				for _, k := range raw {
					ks = append(ks, fmt.Sprint(k))
				}
			}
			if onSendKeys != nil {
				if e := onSendKeys(ks); e != nil {
					return nil, e
				}
			}
			sentKeys = append(sentKeys, ks...)
			return map[string]any{"ok": true}, nil
		case "pane.send_text":
			if s, ok := params["text"].(string); ok {
				sentText = append(sentText, s)
				if onSendText != nil {
					onSendText(s)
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

	runSend := func(gate, lenSpec string, keys []string, text string) proto.PaneSendResult {
		sentKeys = nil
		sentText = nil
		return ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: lenSpec,
			Keys:    keys,
			Text:    []byte(text),
			Gate:    gate,
		})
	}

	// --- Post-paste hard safety invariants (both normal send and immediate Alt+M send) ---
	// Hard safety violations after paste MUST fail closed with zero Enter/Alt+M sent:
	//   - ": find" (search_prompt) -> exit 27
	//   - "! rm -rf /" (shell_prompt) -> exit 27
	//   - empty box "> " (paste dropped / not ingested) -> exit 27
	//   - post-turn feedback survey "?" -> exit 27
	//   - approval prompt opened mid-paste -> exit 5
	//   - subagent view / picker opened mid-paste -> exit 27
	postPasteBad := []struct {
		name     string
		after    string
		wantExit int
	}{
		{"search_prompt", r40 + "\n: find\n" + r40 + "\nsearch mode\n", exitCheckFailedTyped},
		{"shell_prompt", r40 + "\n! rm -rf /\n" + r40 + "\nbash mode\n", exitCheckFailedTyped},
		{"empty_box_dropped", idleEmpty, exitCheckFailedTyped},
		{"survey_opened", "How was that response? (0: Skip, 1: Good, 2: Bad)\n", exitCheckFailedTyped},
		{"approval_opened", "Run this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n", 5},
		{"subagent_view_opened", "Read-only trajectory view — use /bots to return\n● Subagent output\n", exitCheckFailedTyped},
		{"picker_opened", "Quota limit reached\n> 1. Switch model\n  2. Dismiss\nEsc to close\n", exitCheckFailedTyped},
		{"model_picker_opened", "Select model...\n> 1. Gemini Carbon\n  2. Gemini Neon\n↑/↓ Navigate · Enter Select · Esc to close\n", exitCheckFailedTyped},
	}
	for _, tc := range postPasteBad {
		for _, lenSpec := range []string{"5", "5!"} {
			t.Run("PostPaste_Bad_"+tc.name+"_"+lenSpec, func(t *testing.T) {
				curScreen = idleEmpty
				onSendKeys = nil
				onSendText = func(s string) {
					if strings.HasPrefix(s, "\x1b[200~") {
						curScreen = tc.after
					}
				}
				res := runSend("afree:"+idleDig, lenSpec, nil, "hello")
				if res.Exit != tc.wantExit {
					t.Fatalf("PostPaste %s (%s): got Exit=%d (reason=%q), want Exit=%d keys=%v", tc.name, lenSpec, res.Exit, res.Reason, tc.wantExit, sentKeys)
				}
				if len(sentKeys) != 0 {
					t.Fatalf("PostPaste %s (%s): must NOT send Enter/Alt+M after bad post-paste screen, got keys=%v", tc.name, lenSpec, sentKeys)
				}
			})
		}
	}

	// All valid PromptModel renderings on col-0 ">" MUST succeed (Exit == 0, Enter or Alt+M sent),
	// without brittle reverse-rendering of wantText.
	r24 := strings.Repeat("─", 24)
	var inlineFoldLines []string
	inlineFoldLines = append(inlineFoldLines,
		"\x1b[90m"+r40,
		"\x1b[94m>\x1b[39m \x1b[90m↑ 10 more lines\x1b[39m",
	)
	for i := 0; i < 17; i++ {
		inlineFoldLines = append(inlineFoldLines, "  "+strings.Repeat("a", 37))
	}
	inlineFoldLines = append(inlineFoldLines, "\x1b[90m"+r40, "\x1b[39m                \x1b[2mGemini Hydrogen · medium")
	inlineFoldScr := strings.Join(inlineFoldLines, "\n") + "\n"

	postPasteGood := []struct {
		name  string
		cols  int
		text  string
		after string
	}{
		{"collapsed_25_lines", 40, strings.Repeat("line\n", 25), r40 + "\n> [Pasted text #1 +25 lines]\n" + r40 + "\n? for shortcuts\n"},
		{"collapsed_1001_chars", 40, strings.Repeat("汉", 1001), r40 + "\n> [Pasted text #1 1001 chars]\n" + r40 + "\n? for shortcuts\n"},
		{"future_unknown_chip", 40, strings.Repeat("line\n", 25), r40 + "\n> [25 lines pasted]\n" + r40 + "\n? for shortcuts\n"},
		{"inline_grey_fold_up", 40, strings.Repeat("a", 999), inlineFoldScr},
		{"tab_expanded_code", 40, "func f() {\n\treturn 1\n}", r40 + "\n> func f() {\n      return 1\n  }\n" + r40 + "\n? for shortcuts\n"},
		{"media_attachment_chip", 40, "/tmp/screenshot.png", r40 + "\n  ▸ 📎 1 media attached\n> \n" + r40 + "\n? for shortcuts\n"},
		{"wrapped_narrow_24col_cjk_url", 24, "查看 https://example.com/very/long/path 中文测试", r24 + "\n> 查看 https://example.c\n  om/very/long/path 中文\n  测试\n" + r24 + "\n? for shortcuts\n"},
		{"standalone_folded_lines", 40, strings.Repeat("line\n", 10), r40 + "\n  ↑ 7 more lines\n> line 08\n  line 09\n  line 10\n" + r40 + "\n? for shortcuts\n"},
	}
	for _, tc := range postPasteGood {
		for _, spec := range []struct {
			suffix  string
			wantKey string
		}{
			{"", "enter"},
			{"!", "alt+m"},
		} {
			t.Run("PostPaste_Good_"+tc.name+"_"+spec.wantKey, func(t *testing.T) {
				curCols = tc.cols
				defer func() { curCols = 40 }()
				emptyScr := idleEmpty
				dig := idleDig
				if tc.cols == 24 {
					emptyScr = r24 + "\n> \n" + r24 + "\n? for shortcuts\n"
					var ok24 bool
					dig, ok24 = agyBoxDigestWithCols(emptyScr, 24)
					if !ok24 {
						t.Fatal("failed to compute 24-col idleDig")
					}
				}
				curScreen = emptyScr
				onSendKeys = nil
				onSendText = func(s string) {
					if strings.HasPrefix(s, "\x1b[200~") {
						curScreen = tc.after
					}
				}
				lenSpec := fmt.Sprintf("%d%s", len(tc.text), spec.suffix)
				res := runSend("afree:"+dig, lenSpec, nil, tc.text)
				if res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != spec.wantKey {
					t.Fatalf("PostPaste good %s (%s) = (exit=%d, reason=%q, keys=%v), want exit 0 + %s", tc.name, spec.wantKey, res.Exit, res.Reason, sentKeys, spec.wantKey)
				}
			})
		}
	}

	// --- P0-8: Clear races (> old -> > new, > go test -> > go / > test / > go test unmarked) MUST stop after Stage 1 with Exit=11 ---
	t.Run("P0_8_clear_race_old_to_new_aborts_before_stage2", func(t *testing.T) {
		oldScr := r40 + "\n> old\n" + r40 + "\n? for shortcuts\n"
		newScr := r40 + "\n> new\n" + r40 + "\n? for shortcuts\n"
		oldDig, ok := agyBoxDigestWithCols(oldScr, 40)
		if !ok {
			t.Fatal("failed to compute oldDig")
		}
		curScreen = oldScr
		onSendKeys = nil
		stage1SawDelete := false
		onSendText = func(s string) {
			if strings.Contains(s, "\x15") && !stage1SawDelete {
				stage1SawDelete = true
				curScreen = newScr
			}
		}
		res := runSend("abox:"+oldDig, "keys", []string{"agy_clear_draft"}, "")
		if res.Exit != 11 || res.Reason != "cannot_clear" {
			t.Fatalf("P0-8 race = (exit=%d, reason=%q), want exit 11 cannot_clear", res.Exit, res.Reason)
		}
		// Only Stage 1 (\x1b> and \x15\x7f...) may be sent; NEVER a second \x1b> or ggdG!
		if len(sentText) != 2 {
			t.Fatalf("P0-8 race sent %d text chunks (%q), want only Stage 1 (2 chunks)", len(sentText), sentText)
		}
	})

	for _, tc := range []struct {
		name  string
		after string
	}{
		{"prefix_go", r40 + "\n> go\n" + r40 + "\n? for shortcuts\n"},
		{"suffix_test", r40 + "\n> test\n" + r40 + "\n? for shortcuts\n"},
		{"same_box_no_vim_marker", r40 + "\n> go test\n" + r40 + "\n? for shortcuts\n"},
	} {
		t.Run("P0_8_go_test_to_"+tc.name+"_stops_immediately", func(t *testing.T) {
			initScr := r40 + "\n> go test\n" + r40 + "\n? for shortcuts\n"
			initDig, ok := agyBoxDigestWithCols(initScr, 40)
			if !ok {
				t.Fatal("failed to compute initDig")
			}
			curScreen = initScr
			onSendKeys = nil
			stage1Saw := false
			onSendText = func(s string) {
				if strings.Contains(s, "\x15") && !stage1Saw {
					stage1Saw = true
					curScreen = tc.after
				}
			}
			res := runSend("abox:"+initDig, "keys", []string{"agy_clear_draft"}, "")
			if res.Exit != 11 || res.Reason != "cannot_clear" {
				t.Fatalf("P0-8 %s = (exit=%d, reason=%q), want exit 11 cannot_clear", tc.name, res.Exit, res.Reason)
			}
			if len(sentText) != 2 || len(sentKeys) != 0 {
				t.Fatalf("P0-8 %s sent extra Stage-2 input: text=%q keys=%v", tc.name, sentText, sentKeys)
			}
			for _, s := range sentText {
				if strings.Contains(s, "ggdG") {
					t.Fatalf("P0-8 %s must NEVER send literal ggdG without Vim marker: %q", tc.name, sentText)
				}
			}
		})
	}

	t.Run("P0_8_explicit_vim_normal_marker_clears_with_esc_ggdG", func(t *testing.T) {
		vimScr := r40 + "\n> go test\n" + r40 + "\n-- NORMAL --   auto · Gemini\n"
		vimDig, ok := agyBoxDigestWithCols(vimScr, 40)
		if !ok {
			t.Fatal("failed to compute vimDig")
		}
		curScreen = vimScr
		onSendKeys = nil
		onSendText = func(s string) {
			if s == "ggdG" {
				curScreen = idleEmpty
			}
		}
		res := runSend("abox:"+vimDig, "keys", []string{"agy_clear_draft"}, "")
		if res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
			t.Fatalf("P0-8 explicit Vim NORMAL clear = (exit=%d, keys=%v, text=%q), want exit 0 + esc + ggdG", res.Exit, sentKeys, sentText)
		}
	})

	// --- R1 P1 counterexample: literal non-grey "> ↑ 2 more lines\n  tail" digest MUST NOT match SGR-90 grey inline fold ---
	t.Run("R1_P1_literal_digest_rejected_on_grey_inline_fold", func(t *testing.T) {
		litScr := r40 + "\n\x1b[94m>\x1b[39m ↑ 2 more lines\n  tail\n" + r40 + "\n? for shortcuts\n"
		greyScr := r40 + "\n\x1b[94m>\x1b[39m \x1b[90m↑ 2 more lines\x1b[39m\n  tail\n" + r40 + "\n? for shortcuts\n"
		litDig, okLit := agyBoxDigestWithCols(litScr, 40)
		greyDig, okGrey := agyBoxDigestWithCols(greyScr, 40)
		if !okLit || !okGrey || litDig == greyDig {
			t.Fatalf("P1 digests must both succeed and differ: okLit=%v okGrey=%v lit=%s grey=%s", okLit, okGrey, litDig, greyDig)
		}
		curScreen = greyScr
		onSendKeys = nil
		onSendText = nil
		res := runSend("abox:"+litDig, "keys", []string{"agy_clear_draft"}, "")
		if res.Exit != 10 || len(sentText) != 0 || len(sentKeys) != 0 {
			t.Fatalf("R1 P1 literal digest on grey inline fold = (exit=%d, reason=%q, text=%q, keys=%v), want exit 10 + 0 delete keys", res.Exit, res.Reason, sentText, sentKeys)
		}
	})

	// --- R1 P2-1 counterexample: literal non-grey "> ↑ 2 more lines\n  tail" in Vim NORMAL mode MUST allow stage-2 clear ---
	t.Run("R1_P2_1_literal_arrow_vim_normal_clears_stage2", func(t *testing.T) {
		vimLitScr := r40 + "\n\x1b[94m>\x1b[39m ↑ 2 more lines\n  tail\n" + r40 + "\n-- NORMAL --   auto · Gemini\n"
		vimLitDig, ok := agyBoxDigestWithCols(vimLitScr, 40)
		if !ok {
			t.Fatal("failed to compute vimLitDig")
		}
		curScreen = vimLitScr
		onSendKeys = nil
		onSendText = func(s string) {
			if s == "ggdG" {
				curScreen = idleEmpty
			}
		}
		res := runSend("abox:"+vimLitDig, "keys", []string{"agy_clear_draft"}, "")
		if res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
			t.Fatalf("R1 P2-1 literal arrow Vim NORMAL clear = (exit=%d, reason=%q, keys=%v, text=%q), want exit 0 + esc + ggdG", res.Exit, res.Reason, sentKeys, sentText)
		}
	})

	// --- P0-8: Attachment-only box must NEVER trigger Vim ggdG ---
	t.Run("P0_8_attachment_box_never_sends_ggdG", func(t *testing.T) {
		attScr := r40 + "\n  ▸ 📎 1 media attached\n> \n" + r40 + "\n? for shortcuts\n"
		attDig, ok := agyBoxDigestWithCols(attScr, 40)
		if !ok {
			t.Fatal("failed to compute attDig")
		}
		curScreen = attScr
		onSendKeys = nil
		onSendText = nil
		res := runSend("abox:"+attDig, "keys", []string{"agy_clear_draft"}, "")
		if res.Exit == 0 {
			t.Fatalf("P0-8 attachment box must be refused, got Exit=0")
		}
		for _, s := range sentText {
			if strings.Contains(s, "ggdG") {
				t.Fatalf("P0-8 attachment box must NEVER send ggdG, got sentText=%q", sentText)
			}
		}
		if len(sentText) != 0 {
			t.Fatalf("P0-8 attachment box should abort before Stage 1, got sentText=%q", sentText)
		}
	})

	// --- P0-9: send_now live queue verification (vanished, paused, invalid_key -> approval) ---
	activeQueueScr := "▸ follow-up prompt (alt+m to send immediately)\n" + idleEmpty
	pausedQueueScr := "Queued messages are paused\n▸ follow-up prompt\n" + r40 + "\n> \n" + r40 + "\nPress ↑ to edit queued messages\n"
	approvalScr := "Allow calling this tool?\n  mcp__docs\n> 1. Allow once\n  2. Deny\n"
	qDig, okQ := agyActiveQueuedDigestWithCols(activeQueueScr, 40)
	if !okQ || qDig == "" {
		t.Fatal("failed to compute active queue digest")
	}
	sendNowGate := "asendnow:" + idleDig + ":" + qDig

	t.Run("P0_9_queue_vanished_refused", func(t *testing.T) {
		curScreen = idleEmpty
		onSendKeys = nil
		onSendText = nil
		res := runSend(sendNowGate, "keys", []string{"alt+m"}, "")
		if res.Exit != 10 || len(sentKeys) != 0 || len(sentText) != 0 {
			t.Fatalf("P0-9 vanished queue = %+v keys=%v text=%q, want exit 10 + 0 input", res, sentKeys, sentText)
		}
	})

	t.Run("P0_9_queue_paused_refused", func(t *testing.T) {
		curScreen = pausedQueueScr
		onSendKeys = nil
		onSendText = nil
		res := runSend(sendNowGate, "keys", []string{"alt+m"}, "")
		if res.Exit != 10 || len(sentKeys) != 0 || len(sentText) != 0 {
			t.Fatalf("P0-9 paused queue = %+v keys=%v text=%q, want exit 10 + 0 input", res, sentKeys, sentText)
		}
	})

	t.Run("P0_9_invalid_key_fallback_rechecks_and_refuses_approval", func(t *testing.T) {
		curScreen = activeQueueScr
		onSendText = nil
		onSendKeys = func(ks []string) *struct{ Code, Message string } {
			// Screen flips to an approval modal right as herdr rejects alt+m!
			curScreen = approvalScr
			return &struct{ Code, Message string }{Code: "invalid_key", Message: "unknown key: alt+m"}
		}
		res := runSend(sendNowGate, "keys", []string{"alt+m"}, "")
		if res.Exit != 9 || len(sentText) != 0 {
			t.Fatalf("P0-9 invalid_key->approval must refuse without \\x1bm: res=%+v text=%q", res, sentText)
		}
	})

	t.Run("P0_9_active_queue_ok_and_fallback_ok_when_still_active", func(t *testing.T) {
		curScreen = activeQueueScr
		onSendText = nil
		onSendKeys = func(ks []string) *struct{ Code, Message string } {
			return &struct{ Code, Message string }{Code: "invalid_key", Message: "unknown key: alt+m"}
		}
		res := runSend(sendNowGate, "keys", []string{"alt+m"}, "")
		if res.Exit != 0 || len(sentText) != 1 || sentText[0] != "\x1bm" {
			t.Fatalf("P0-9 active queue invalid_key fallback = %+v text=%q, want exit 0 + \\x1bm", res, sentText)
		}
	})

	// P0-9 Round 2 counterexample 1: second ▸ message containing "Press ↑ to edit queued messages" changes digest!
	t.Run("P0_9_bullet_containing_hint_phrase_changes_digest_and_refuses", func(t *testing.T) {
		oneQ := "▸ one (alt+m to send immediately)\n" + idleEmpty
		twoQ := "▸ one (alt+m to send immediately)\n▸ Explain Press ↑ to edit queued messages\n" + idleEmpty
		d1, ok1 := agyActiveQueuedDigestWithCols(oneQ, 40)
		d2, ok2 := agyActiveQueuedDigestWithCols(twoQ, 40)
		if !ok1 || !ok2 || d1 == d2 {
			t.Fatalf("P0-9 bullet-first order failed: ok1=%v ok2=%v d1=%s d2=%s", ok1, ok2, d1, d2)
		}
		curScreen = twoQ
		onSendKeys = nil
		onSendText = nil
		res := runSend("asendnow:"+idleDig+":"+d1, "keys", []string{"alt+m"}, "")
		if res.Exit != 10 || len(sentKeys) != 0 || len(sentText) != 0 {
			t.Fatalf("P0-9 stale digest after new bullet with hint phrase = %+v keys=%v, want exit 10 + 0 input", res, sentKeys)
		}
	})

	// P0-9 Round 2 counterexample 2: 17-item queue digest covers item 17 (no 16-item truncation) and >64 lines fails closed!
	t.Run("P0_9_full_queue_digest_past_16_and_scan_limit_fail_closed", func(t *testing.T) {
		makeQ := func(n int, lastText string) string {
			var ls []string
			ls = append(ls, "● Previous assistant message", "")
			for i := 1; i <= n; i++ {
				txt := fmt.Sprintf("item-%02d", i)
				if i == n && lastText != "" {
					txt = lastText
				}
				if i == 1 {
					ls = append(ls, "▸ "+txt+" (alt+m to send immediately)")
				} else {
					ls = append(ls, "▸ "+txt)
				}
			}
			ls = append(ls, idleEmpty)
			return strings.Join(ls, "\n")
		}
		q17a := makeQ(17, "item-17-a")
		q17b := makeQ(17, "item-17-b")
		da, oka := agyActiveQueuedDigestWithCols(q17a, 40)
		db, okb := agyActiveQueuedDigestWithCols(q17b, 40)
		if !oka || !okb || da == db {
			t.Fatalf("P0-9 17-item queue digest must differ: oka=%v okb=%v da=%s db=%s", oka, okb, da, db)
		}
		curScreen = q17b
		onSendKeys = nil
		onSendText = nil
		res := runSend("asendnow:"+idleDig+":"+da, "keys", []string{"alt+m"}, "")
		if res.Exit != 10 || len(sentKeys) != 0 {
			t.Fatalf("P0-9 17th item mutation must refuse alt+m: %+v keys=%v", res, sentKeys)
		}
		// Exceeding upward scan window (>64 contiguous queue lines) MUST fail closed.
		q70 := makeQ(70, "item-70")
		if _, ok70 := agyActiveQueuedDigestWithCols(q70, 40); ok70 {
			t.Fatalf("P0-9 >64-line queue exceeding scan limit must fail closed")
		}
	})

	// P0-9 Round 3 counterexamples: attachment mutation, ctrl+o expand/collapse fail-closed, literal hint bullet.
	t.Run("P0_9_round3_no_silent_drop_and_literal_hint_refuses_stale", func(t *testing.T) {
		qAttachOld := "▸ 📎 old.txt\n▸ one (alt+m to send immediately)\n" + idleEmpty
		qAttachNew := "▸ 📎 new.txt\n▸ one (alt+m to send immediately)\n" + idleEmpty
		dOld, okOld := agyActiveQueuedDigestWithCols(qAttachOld, 40)
		dNew, okNew := agyActiveQueuedDigestWithCols(qAttachNew, 40)
		if !okOld || !okNew || dOld == dNew {
			t.Fatalf("P0-9 R3 attachment digests must differ: okOld=%v okNew=%v", okOld, okNew)
		}
		curScreen = qAttachNew
		onSendKeys = nil
		onSendText = nil
		if res := runSend("asendnow:"+idleDig+":"+dOld, "keys", []string{"alt+m"}, ""); res.Exit != 10 || len(sentKeys) != 0 {
			t.Fatalf("P0-9 R3 attachment change must refuse alt+m: %+v keys=%v", res, sentKeys)
		}

		oneQ := "▸ one (alt+m to send immediately)\n" + idleEmpty
		dOne, okOne := agyActiveQueuedDigestWithCols(oneQ, 40)
		if !okOne {
			t.Fatalf("P0-9 R3 baseline oneQ digest failed")
		}
		for name, scr := range map[string]string{
			"ctrl_o_expand":   "▸ Explain (ctrl+o to expand)\n▸ one (alt+m to send immediately)\n" + idleEmpty,
			"ctrl_o_collapse": "▸ Explain (ctrl+o to collapse)\n▸ one (alt+m to send immediately)\n" + idleEmpty,
			"literal_hint":    "▸ one (alt+m to send immediately)\n▸ (alt+m to send immediately)\n" + idleEmpty,
		} {
			curScreen = scr
			if res := runSend("asendnow:"+idleDig+":"+dOne, "keys", []string{"alt+m"}, ""); res.Exit != 10 || len(sentKeys) != 0 {
				t.Fatalf("P0-9 R3 %s must refuse stale oneQ digest with Exit=10: %+v keys=%v", name, res, sentKeys)
			}
		}
	})

	// P1-1 Round 2 counterexample: col-0 "● Everything is working" / "● The tests are running" MUST reject box & astop Esc!
	for _, prose := range []string{"● Everything is working", "● The tests are running"} {
		t.Run("P1_1_prose_footer_rejected_"+prose, func(t *testing.T) {
			scr := r40 + "\n>\n" + r40 + "\n" + prose + "\n" + r40 + "\n"
			if _, ok := agyBoxWithCols(scr, 40); ok {
				t.Fatalf("P1-1 corrald agyBoxWithCols must reject %q", prose)
			}
			curScreen = scr
			onSendKeys = nil
			onSendText = nil
			res := runSend("astop", "keys", []string{"esc"}, "")
			if res.Exit == 0 || len(sentKeys) != 0 {
				t.Fatalf("P1-1 astop must refuse Esc on %q: res=%+v keys=%v", prose, res, sentKeys)
			}
		})
	}

	// P1-2 Round 2 counterexamples: historical subagent/quota text above active approval or numbered Q&A MUST refuse aescp Esc!
	for _, tc := range []struct {
		name string
		scr  string
	}{
		{
			"hist_subagent_above_approval",
			"Viewing subagent: Researcher\n● Returned to main session.\nRun this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n",
		},
		{
			"hist_quota_above_numbered_qa",
			"Quota limit reached\nWhich color?\n› 1. Red\n  2. Blue\nEnter confirm · Esc cancel\n",
		},
		{
			"hist_quota_above_wrapped_numbered_qa_40col",
			"Quota limit reached\nWhich color?\n› 1. Red for all of the primary buttons\n     and links\n  2. Blue\nEnter confirm · Esc cancel\n",
		},
	} {
		t.Run("P1_2_"+tc.name+"_refuses_aescp", func(t *testing.T) {
			if agyEscPanelSafe(tc.scr, 40) {
				t.Fatalf("P1-2 corrald agyEscPanelSafe(%s) = true, want false", tc.name)
			}
			curScreen = tc.scr
			onSendKeys = nil
			onSendText = nil
			dig := lookDigest([]byte(tc.scr))
			res := runSend("aescp:"+dig, "keys", []string{"esc"}, "")
			if res.Exit != 9 || res.Reason != "approval_protected" || len(sentKeys) != 0 {
				t.Fatalf("P1-2 aescp must refuse Esc on %s with Exit=9 approval_protected: res=%+v keys=%v", tc.name, res, sentKeys)
			}
		})
	}
}

// TestPaneSendAgyPostPasteBlankFrameRetry verifies that corrald retries
// transiently blank mid-redraw post-paste screens (exit 0 + Enter when the
// draft appears on retry) and fails closed with exit 5 + 0 Enter keys when
// the screen stays blank across all retries.
func TestPaneSendAgyPostPasteBlankFrameRetry(t *testing.T) {
	uid := uint32(os.Getuid())
	home := t.TempDir()
	agySID := "66666666-6666-4666-8666-666666666666"
	procRoot, pid, start := makeFakeAgyProcRoot(t, home, "herdr", "w1:p1", agySID)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	r40 := strings.Repeat("─", 40)
	idleEmpty := r40 + "\n> \n" + r40 + "\n? for shortcuts   auto · Gemini\n"
	pastedScr := r40 + "\n> hello\n" + r40 + "\n? for shortcuts   auto · Gemini\n"
	idleDig, ok := agyBoxDigestWithCols(idleEmpty, 40)
	if !ok {
		t.Fatal("failed to compute idleDig")
	}

	var (
		curScreen      string
		postPasteQueue []string
		sentKeys       []string
	)
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		switch method {
		case "pane.get":
			return map[string]any{"pane": map[string]any{"cols": 40, "rows": 24}}, nil
		case "pane.read":
			scr := curScreen
			if len(postPasteQueue) > 0 {
				scr = postPasteQueue[0]
				if len(postPasteQueue) > 1 {
					postPasteQueue = postPasteQueue[1:]
				}
			}
			return map[string]any{"read": map[string]any{"text": scr}}, nil
		case "pane.send_text":
			return map[string]any{"ok": true}, nil
		case "pane.send_keys":
			if raw, ok := params["keys"].([]any); ok {
				for _, k := range raw {
					sentKeys = append(sentKeys, fmt.Sprint(k))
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

	t.Run("transient_blank_then_draft_succeeds", func(t *testing.T) {
		curScreen = idleEmpty
		// Read 1: initial gate check (idleEmpty); Read 2: post-paste blank redraw (""); Read 3: rendered draft.
		postPasteQueue = []string{idleEmpty, "", pastedScr}
		sentKeys = nil
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "5",
			Text:    []byte("hello"),
			Gate:    "afree:" + idleDig,
		})
		if res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "enter" {
			t.Fatalf("transient blank frame = (exit=%d, reason=%q, keys=%v), want exit 0 + [enter]", res.Exit, res.Reason, sentKeys)
		}
	})

	t.Run("persistent_blank_refuses_exit_5_no_enter", func(t *testing.T) {
		curScreen = idleEmpty
		// Read 1: initial gate check (idleEmpty); all post-paste reads remain blank ("").
		postPasteQueue = []string{idleEmpty, ""}
		sentKeys = nil
		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     agySID,
			LenSpec: "5",
			Text:    []byte("hello"),
			Gate:    "afree:" + idleDig,
		})
		if res.Exit != 5 || len(sentKeys) != 0 {
			t.Fatalf("persistent blank frame = (exit=%d, reason=%q, keys=%v), want exit 5 + 0 keys", res.Exit, res.Reason, sentKeys)
		}
	})
}

// TestLocateAgyFdsNumericOrderHintAndCheckFront verifies Fix 1:
//   - Numeric FD ordering: fd/64 (root) wins over fd/102 (subagent) even though
//     "102" sorts before "64" in ASCII.
//   - Cmdline --conversation hint: root lock wins even if a transient subagent
//     lock reused a lower numeric FD (fd/12).
//   - checkFrontOnce() uses agyHoldsSID so an interactive agy process holding
//     multiple presence/*.lock FDs passes checkFront for r.p.SID while still
//     failing for zeroSessionID.
func TestLocateAgyFdsNumericOrderHintAndCheckFront(t *testing.T) {
	uid := uint32(os.Getuid())
	home := t.TempDir()
	procRoot := t.TempDir()

	rootSID := "513a6dde-6e11-4a02-bcd9-aec56443fd09"
	subSID := "37b2eeaa-1111-4222-8333-444444444444"
	otherSID := "99999999-1111-4222-8333-444444444444"

	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLock := filepath.Join(presDir, rootSID+".lock")
	subLock := filepath.Join(presDir, subSID+".lock")
	if err := os.WriteFile(rootLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rootLogDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", rootSID, ".system_generated", "logs")
	if err := os.MkdirAll(rootLogDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLog := filepath.Join(rootLogDir, "transcript_full.jsonl")
	if err := os.WriteFile(rootLog, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Bare agy with fd/64 -> rootLock and fd/102 -> subLock ("102" < "64" in ASCII).
	pid1Dir := filepath.Join(procRoot, "2001")
	if err := os.MkdirAll(filepath.Join(pid1Dir, "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pid1Dir, "cmdline"), []byte("agy\x00"), 0o600)
	if err := os.Symlink(rootLock, filepath.Join(pid1Dir, "fd", "64")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(subLock, filepath.Join(pid1Dir, "fd", "102")); err != nil {
		t.Fatal(err)
	}
	if gotSID, gotLog := loc.agyFds(pid1Dir); gotSID != rootSID || gotLog != rootLog {
		t.Fatalf("agyFds(fd/64 vs fd/102) = (%q, %q), want (%q, %q)", gotSID, gotLog, rootSID, rootLog)
	}

	// 2. Recycled lower FD fd/12 -> subLock and fd/64 -> rootLock WITH --conversation hint in cmdline.
	pid2Dir := filepath.Join(procRoot, "2002")
	if err := os.MkdirAll(filepath.Join(pid2Dir, "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pid2Dir, "comm"), []byte("agy\n"), 0o600)
	_ = os.WriteFile(filepath.Join(pid2Dir, "cmdline"), []byte("agy\x00--conversation\x00"+rootSID+"\x00"), 0o600)
	_ = os.WriteFile(filepath.Join(pid2Dir, "stat"), []byte("2002 (agy) S 1 2002 2002 0 2002 0 0 0 0 0 0 0 0 0 20 0 1 0 123456 0 0\n"), 0o600)
	if err := os.Symlink(subLock, filepath.Join(pid2Dir, "fd", "12")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rootLock, filepath.Join(pid2Dir, "fd", "64")); err != nil {
		t.Fatal(err)
	}
	if gotSID, gotLog := loc.agyFds(pid2Dir); gotSID != rootSID || gotLog != rootLog {
		t.Fatalf("agyFds(cmdline hint over recycled fd/12) = (%q, %q), want (%q, %q)", gotSID, gotLog, rootSID, rootLog)
	}

	links2, err := loc.listFDLinksErr(pid2Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !agyHoldsSID(links2, rootSID) || !agyHoldsSID(links2, subSID) || agyHoldsSID(links2, otherSID) {
		t.Fatalf("agyHoldsSID unexpected results for links=%v", links2)
	}

	// 3. checkFrontOnce passes for rootSID even when subagent holds recycled fd/12 and
	//    even without cmdline hint, while zeroSessionID still fails (lock is open).
	_ = os.WriteFile(filepath.Join(pid2Dir, "cmdline"), []byte("agy\x00"), 0o600)
	val := NewPathValidator(home, uid, procRoot)
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		return map[string]any{"ok": true}, nil
	})
	_ = os.WriteFile(filepath.Join(pid2Dir, "environ"), []byte("HERDR_SOCKET_PATH="+sock+"\x00HERDR_PANE_ID=w1:p1\x00"), 0o600)
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
	rRoot := &gatedRun{
		ps:       ps,
		ctx:      context.Background(),
		pidStr:   "2002",
		startStr: "123456",
		p: proto.PaneSendParams{
			Mode:   "herdr",
			Socket: sock,
			Pane:   "w1:p1",
			PID:    2002,
			Start:  123456,
			SID:    rootSID,
		},
	}
	if fc := rRoot.checkFrontOnce(); fc.outcome != frontSame {
		t.Fatalf("checkFrontOnce(rootSID with fd/12 subagent + fd/64 root) = %+v, want frontSame", fc)
	}
	rZero := *rRoot
	rZero.p.SID = zeroSessionID
	if fc := rZero.checkFrontOnce(); fc.outcome != frontChanged {
		t.Fatalf("checkFrontOnce(zeroSessionID with open locks) = %+v, want frontChanged", fc)
	}
	rOther := *rRoot
	rOther.p.SID = otherSID
	if fc := rOther.checkFrontOnce(); fc.outcome != frontChanged {
		t.Fatalf("checkFrontOnce(otherSID) = %+v, want frontChanged", fc)
	}
}
