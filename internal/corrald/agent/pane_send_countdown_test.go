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

func TestParseGateReplyCountdown(t *testing.T) {
	hash := strings.Repeat("a", 64)
	want := "Yes"
	wantHex := hex.EncodeToString([]byte(want))

	g1 := parseGate("replycd:" + hash + ":100:110")
	if g1.cdBad || g1.menuWantBad || g1.cdMasked != hash || g1.cdMin != 100 || g1.cdMax != 110 || g1.menuWant != "" {
		t.Fatalf("parseGate without target = %+v", g1)
	}
	if ActionCapForGate("replycd:"+hash+":100:110") != proto.ActionAnswerCard {
		t.Fatal("replycd gate must map to ActionAnswerCard")
	}

	g2 := parseGate("replycd:" + hash + ":100:110:" + wantHex)
	if g2.cdBad || g2.menuWantBad || g2.cdMasked != hash || g2.cdMin != 100 || g2.cdMax != 110 || g2.menuWant != want {
		t.Fatalf("parseGate with target = %+v", g2)
	}

	for _, bad := range []string{
		"replycd:short:100:110",
		"replycd:" + hash + ":120:110",
		"replycd:" + hash + ":-1:110",
		"replycd:" + hash + ":100",
	} {
		if g := parseGate(bad); !g.cdBad {
			t.Errorf("parseGate(%q) expected cdBad=true, got %+v", bad, g)
		}
	}

	if g := parseGate("replycd:" + hash + ":100:110:not-hex"); !g.menuWantBad {
		t.Errorf("invalid hex target must set menuWantBad: %+v", g)
	}
}

func TestPaneSendReplyCDEnterOnlyReverifiesOriginalGate(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = origPause })

	buildScreen := func(cmd, cd string, sel int) string {
		opt1, opt2 := "   1. Yes", "   2. Yes, and don't ask again for stat *"
		if sel == 1 {
			opt1 = " ❯ 1. Yes"
		} else {
			opt2 = " ❯ 2. Yes, and don't ask again for stat *"
		}
		return strings.Join([]string{
			"────────────────────────────────────────────────────────────",
			" Bash command",
			"   " + cmd,
			"────────────────────────────────────────────────────────────",
			"",
			" ⚠ Claude Code will automatically block this request in " + cd + ", to avoid holding up an unattended session",
			"",
			" Do you want to proceed?",
			opt1,
			opt2,
			"   3. No",
			" Esc to cancel · Tab to amend",
			"",
		}, "\n")
	}

	scr150 := buildScreen("stat -c '%a %s' ~/tmp/demo", "1:50", 1)
	scr148 := buildScreen("stat -c '%a %s' ~/tmp/demo", "1:48", 1)
	scr155 := buildScreen("stat -c '%a %s' ~/tmp/demo", "1:55", 1)
	scrCmdChanged := buildScreen("rm -rf ~/tmp/demo", "1:49", 1)
	scr149Opt2 := buildScreen("stat -c '%a %s' ~/tmp/demo", "1:49", 2)

	info, ok := convo.SteadyCountdownInfo(steadyScreen([]byte(scr150)))
	if !ok || info.Secs != 110 {
		t.Fatalf("SteadyCountdownInfo(scr150) = (%+v, %v), want secs=110", info, ok)
	}
	sid := "11111111-1111-4111-8111-111111111111"
	wantYesHex := hex.EncodeToString([]byte("1. Yes"))
	wantOpt2Hex := hex.EncodeToString([]byte("2. Yes, and don't ask again for stat *"))

	runCase := func(t *testing.T, gate string, keys []string, reads []string, onDown string) (int, []string) {
		t.Helper()
		home := t.TempDir()
		uid := uint32(os.Geteuid())
		procRoot, pid, start := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", sid, "")
		sessJSON := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":"waiting","waitingFor":"permission prompt"}`, pid, sid)
		if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)), []byte(sessJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
		if err != nil {
			t.Fatal(err)
		}
		val := NewPathValidator(home, uid, procRoot)

		var mu sync.Mutex
		readIdx := 0
		movedScreen := ""
		var sentKeys []string
		sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "pane.read":
				txt := movedScreen
				if txt == "" {
					if readIdx < len(reads) {
						txt = reads[readIdx]
					} else {
						txt = reads[len(reads)-1]
					}
				}
				readIdx++
				return map[string]any{"read": map[string]any{"text": txt}}, nil
			case "pane.send_keys":
				if ks, ok := params["keys"].([]any); ok {
					for _, k := range ks {
						ksStr := fmt.Sprint(k)
						sentKeys = append(sentKeys, ksStr)
						if ksStr == "down" && onDown != "" {
							movedScreen = onDown
						}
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

		res := ps.Send(context.Background(), proto.PaneSendParams{
			OpID:    proto.NewOpID(time.Now()),
			Mode:    "herdr",
			Socket:  sock,
			Pane:    "w1:p1",
			PID:     pid,
			Start:   start,
			SID:     sid,
			LenSpec: "keys",
			Keys:    keys,
			Gate:    gate,
		})
		mu.Lock()
		gotKeys := append([]string(nil), sentKeys...)
		mu.Unlock()
		return res.Exit, gotKeys
	}

	t.Run("enter_only_command_changed_before_enter_rejected", func(t *testing.T) {
		gate := fmt.Sprintf("replycd:%s:78:110:%s", info.MaskedDigest, wantYesHex)
		exitCode, sent := runCase(t, gate, []string{"enter"}, []string{scr150, scrCmdChanged}, "")
		if exitCode != 10 {
			t.Fatalf("command changed before Enter: exit = %d, want 10 (screen_changed)", exitCode)
		}
		if len(sent) != 0 {
			t.Fatalf("command changed before Enter must NOT send keys, got %v", sent)
		}
	})

	t.Run("enter_only_countdown_reset_before_enter_rejected", func(t *testing.T) {
		gate := fmt.Sprintf("replycd:%s:78:110:%s", info.MaskedDigest, wantYesHex)
		exitCode, sent := runCase(t, gate, []string{"enter"}, []string{scr150, scr155}, "")
		if exitCode != 10 {
			t.Fatalf("countdown reset before Enter: exit = %d, want 10 (screen_changed)", exitCode)
		}
		if len(sent) != 0 {
			t.Fatalf("countdown reset before Enter must NOT send keys, got %v", sent)
		}
	})

	t.Run("enter_only_countdown_ticked_down_allowed", func(t *testing.T) {
		gate := fmt.Sprintf("replycd:%s:78:110:%s", info.MaskedDigest, wantYesHex)
		exitCode, sent := runCase(t, gate, []string{"enter"}, []string{scr150, scr148}, "")
		if exitCode != 0 {
			t.Fatalf("normal countdown decrement before Enter: exit = %d, want 0", exitCode)
		}
		if len(sent) != 1 || sent[0] != "enter" {
			t.Fatalf("sent keys = %v, want [enter]", sent)
		}
	})

	t.Run("moved_arrow_then_enter_keeps_existing_behavior", func(t *testing.T) {
		gate := fmt.Sprintf("replycd:%s:78:110:%s", info.MaskedDigest, wantOpt2Hex)
		exitCode, sent := runCase(t, gate, []string{"down", "enter"}, []string{scr150}, scr149Opt2)
		if exitCode != 0 {
			t.Fatalf("arrow+Enter with countdown: exit = %d, want 0", exitCode)
		}
		if len(sent) != 2 || sent[0] != "down" || sent[1] != "enter" {
			t.Fatalf("sent keys = %v, want [down enter]", sent)
		}
	})

	t.Run("lookcd_gate_allows_countdown_tick_and_rejects_substantive_change", func(t *testing.T) {
		ansi150 := strings.Replace(scr150, "⚠ Claude", "\x1b[38;5;220m⚠ Claude", 1)
		ansi148 := strings.Replace(ansi150, "1:50", "1:48", 1)
		ansi155 := strings.Replace(ansi150, "1:50", "1:55", 1)
		ansiCmdDiff := strings.Replace(ansi148, "stat -c '%a %s' ~/tmp/demo", "rm -rf /tmp/evil", 1)
		if ansiCmdDiff == ansi148 {
			t.Fatal("test setup bug: command was not mutated")
		}

		lInfo, ok := convo.SteadyCountdownInfo(lookNormalized([]byte(ansi150)))
		if !ok {
			t.Fatal("SteadyCountdownInfo(lookNormalized(ansi150)) failed")
		}
		gate := fmt.Sprintf("lookcd:%s:78:110", lInfo.MaskedDigest)

		// Countdown ticked down -> Enter sent.
		if rc, sent := runCase(t, gate, []string{"enter"}, []string{ansi148}, ""); rc != 0 || len(sent) != 1 || sent[0] != "enter" {
			t.Fatalf("lookcd 1:50->1:48 = (rc=%d, sent=%v), want (0, [enter])", rc, sent)
		}
		// Countdown rose -> rejected (exit 10, 0 keys).
		if rc, sent := runCase(t, gate, []string{"enter"}, []string{ansi155}, ""); rc != 10 || len(sent) != 0 {
			t.Fatalf("lookcd 1:50->1:55 = (rc=%d, sent=%v), want (10, [])", rc, sent)
		}
		// Command changed -> rejected (exit 10, 0 keys).
		if rc, sent := runCase(t, gate, []string{"enter"}, []string{ansiCmdDiff}, ""); rc != 10 || len(sent) != 0 {
			t.Fatalf("lookcd command changed = (rc=%d, sent=%v), want (10, [])", rc, sent)
		}
		// Malformed lookcd gate -> rejected (exit 4, 0 keys).
		if rc, sent := runCase(t, "lookcd:short:10:20", []string{"enter"}, []string{ansi148}, ""); rc != 4 || len(sent) != 0 {
			t.Fatalf("bad lookcd gate = (rc=%d, sent=%v), want (4, [])", rc, sent)
		}
	})
}
