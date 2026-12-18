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
			Gate:    "amode",
		})
		if resMode.Exit != 0 {
			t.Fatalf("agy amode = (exit=%d, reason=%q), want exit 0", resMode.Exit, resMode.Reason)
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
