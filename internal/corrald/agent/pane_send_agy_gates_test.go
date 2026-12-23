//go:build linux

package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestPaneSendAgySurveyTrustStrictStopAndSubagentGuard(t *testing.T) {
	uid := uint32(os.Geteuid())
	home := t.TempDir()
	agySID := "77777777-7777-4777-8777-777777777777"
	procRoot, pid, start := makeFakeAgyProcRoot(t, home, "herdr", "w1:p1", agySID)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	val := NewPathValidator(home, uid, procRoot)

	var curScreen string
	var sentKeys []string
	var sentText []string
	var onWrite func()
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		switch method {
		case "pane.read":
			return map[string]any{"read": map[string]any{"text": curScreen}}, nil
		case "pane.get":
			return map[string]any{"cols": 80}, nil
		case "pane.send_keys":
			if ks, ok := params["keys"].([]any); ok {
				for _, k := range ks {
					if s, ok := k.(string); ok {
						sentKeys = append(sentKeys, s)
					}
				}
			}
			if onWrite != nil {
				onWrite()
			}
			return map[string]any{"ok": true}, nil
		case "pane.send_text":
			if txt, ok := params["text"].(string); ok {
				sentText = append(sentText, txt)
			}
			if onWrite != nil {
				onWrite()
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{}, nil
		}
	})
	val.UpdateHerdrSockets(LocateScopeFull, []string{sock})

	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.SetSleepForTest(func(context.Context, time.Duration) error { return nil })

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

	r80 := strings.Repeat("─", 80)
	idleBox := r80 + "\n> \n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
	idleBoxDig, ok := agyBoxDigestWithCols(idleBox, 80)
	if !ok {
		t.Fatal("expected idleBox digest")
	}

	t.Run("asurvey_explicit_0_only_and_rejects_ratings_or_quotes", func(t *testing.T) {
		surveyWithCancel := strings.Join([]string{
			"Run (gh pr merge 214) (ctrl+o to expand)",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"esc to cancel   auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
		}, "\n")
		dig := agyScreenDigest16([]byte(surveyWithCancel))

		// Reject rating keys '1'/'2'/'3' with exit 4 and 0 keys sent.
		for _, badKey := range []string{"1", "2", "3"} {
			curScreen = surveyWithCancel
			onWrite = nil
			res := send("asurvey:"+dig, "keys", []string{badKey}, "")
			if res.Exit != 4 || len(sentText) != 0 || len(sentKeys) != 0 {
				t.Fatalf("asurvey key=%q: got res=%+v text=%v keys=%v, want exit 4 + 0 keys", badKey, res, sentText, sentKeys)
			}
		}

		// Valid '0' dismisses survey and polls until screen clears.
		curScreen = surveyWithCancel
		onWrite = func() { curScreen = idleBox }
		res := send("asurvey:"+dig, "keys", []string{"0"}, "")
		if res.Exit != 0 || len(sentText) != 1 || sentText[0] != "0" {
			t.Fatalf("asurvey valid 0: got res=%+v text=%v, want exit 0 + '0'", res, sentText)
		}

		// Assistant-quoted survey MUST be refused with 0 keys.
		quoted := "● Example:\n  How's the CLI experience so far? Help us improve:\n  [1] Good  [2] Fine  [3] Bad  [0] Skip\n\n? for shortcuts\n"
		qDig := agyScreenDigest16([]byte(quoted))
		curScreen = quoted
		onWrite = nil
		resQ := send("asurvey:"+qDig, "keys", []string{"0"}, "")
		if resQ.Exit == 0 || len(sentText) != 0 || len(sentKeys) != 0 {
			t.Fatalf("asurvey on assistant quote must refuse with 0 keys: res=%+v text=%v keys=%v", resQ, sentText, sentKeys)
		}

		// Wrong digest MUST refuse with 0 keys.
		curScreen = surveyWithCancel
		resBad := send("asurvey:0000000000000000", "keys", []string{"0"}, "")
		if resBad.Exit != 10 || len(sentText) != 0 {
			t.Fatalf("asurvey wrong digest: res=%+v text=%v, want exit 10 + 0 keys", resBad, sentText)
		}
	})

	t.Run("atrust_keys_and_cursor_movement", func(t *testing.T) {
		trust0 := strings.Join([]string{
			"Accessing workspace: /workspace/demo",
			"",
			"Do you trust the contents of this project?",
			"",
			"  > Yes, I trust this folder",
			"    No, exit",
			"",
			"↑/↓ Navigate · enter Confirm",
		}, "\n")
		trust1 := strings.Replace(trust0, "  > Yes, I trust this folder\n    No, exit", "    Yes, I trust this folder\n  > No, exit", 1)
		info, ok := convo.ParseAgyWorkspaceTrust(trust0)
		if !ok {
			t.Fatal("expected ParseAgyWorkspaceTrust to parse trust0")
		}

		// action=trust with sel=0 -> sends ONLY Enter (never '1'/'2').
		curScreen = trust0
		onWrite = func() { curScreen = idleBox }
		res := send("atrust:"+info.Digest+":trust", "keys", []string{}, "")
		if res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "enter" || len(sentText) != 0 {
			t.Fatalf("atrust(sel=0, trust) = res=%+v keys=%v text=%v, want exit 0 + [enter]", res, sentKeys, sentText)
		}

		// action=trust with sel=1 -> sends Up, verifies sel=0, then Enter.
		curScreen = trust1
		step := 0
		onWrite = func() {
			step++
			if step == 1 {
				curScreen = trust0
			} else {
				curScreen = idleBox
			}
		}
		res1 := send("atrust:"+info.Digest+":trust", "keys", []string{}, "")
		if res1.Exit != 0 || len(sentKeys) != 2 || sentKeys[0] != "up" || sentKeys[1] != "enter" {
			t.Fatalf("atrust(sel=1, trust) = res=%+v keys=%v, want exit 0 + [up enter]", res1, sentKeys)
		}

		// action=exit -> sends ONLY Esc.
		curScreen = trust0
		onWrite = func() { curScreen = "" }
		resExit := send("atrust:"+info.Digest+":exit", "keys", []string{}, "")
		if resExit.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
			t.Fatalf("atrust(exit) = res=%+v keys=%v, want exit 0 + [esc]", resExit, sentKeys)
		}

		// Digest mismatch -> 0 keys.
		curScreen = trust0
		onWrite = nil
		resBad := send("atrust:0000000000000000:trust", "keys", []string{}, "")
		if resBad.Exit != 10 || len(sentKeys) != 0 {
			t.Fatalf("atrust mismatch = res=%+v keys=%v, want exit 10 + 0 keys", resBad, sentKeys)
		}
	})

	t.Run("astop_strict_positive_running_evidence", func(t *testing.T) {
		onWrite = nil
		// Boxed running turn with positive indicator + esc to cancel -> allowed.
		curScreen = "⠋ Thinking... (4s)\n" + r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"
		if res := send("astop", "keys", []string{"esc"}, ""); res.Exit != 0 || len(sentKeys) != 1 || sentKeys[0] != "esc" {
			t.Fatalf("astop(boxed running) = res=%+v keys=%v, want exit 0 + [esc]", res, sentKeys)
		}

		// Negative cases that MUST ALL refuse with 0 keys:
		refuseCases := []struct {
			name string
			scr  string
		}{
			{"idle_box_no_cancel", idleBox},
			{"boxed_stale_esc_cancel_no_running_evidence", r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"boxed_autocomplete_with_esc_cancel", r80 + "\n> /mo\n" + r80 + "\n  /model   Switch model\nesc to cancel · Tab complete\n"},
			{"boxed_search_mode_colon", r80 + "\n: foo\n" + r80 + "\nesc to cancel · search mode\n"},
			{"in_file_search_with_esc_cancel", "Search: foo (1 of 3 matches)\nesc to cancel\n"},
			{"survey_with_esc_cancel", "How's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip\nesc to cancel   auto · Gemini Carbon\n"},
		}
		for _, tc := range refuseCases {
			curScreen = tc.scr
			res := send("astop", "keys", []string{"esc"}, "")
			if res.Exit == 0 || len(sentKeys) != 0 {
				t.Fatalf("astop(%s) MUST refuse with 0 keys: res=%+v keys=%v", tc.name, res, sentKeys)
			}
		}
	})

	t.Run("subagent_approval_card_rejected_across_all_gates", func(t *testing.T) {
		onWrite = nil
		subagentCards := []struct {
			name string
			scr  string
		}{
			{
				name: "no_cursor_footer_hint",
				scr:  "Subagent Researcher wants to run shell command\n  rm -rf /tmp/x\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n",
			},
			{
				name: "wrapped_narrow_card",
				scr:  "│ Subagent Coder needs │\n│ approval             │\n│ ↑/↓ navigate · 1-3   │\n│ select · enter confirm · esc deny │\n",
			},
			{
				name: "truncated_without_esc_deny",
				scr:  "Subagent Researcher\n↑/↓ navigate · 1-3 select · enter confirm\n",
			},
			{
				name: "above_input_box",
				scr:  "╭─ Subagent approval ───────────────╮\n│ ↑/↓ navigate · 1-3 select · enter confirm · esc deny │\n╰───────────────────────────────────╯\n" + idleBox,
			},
		}
		for _, sc := range subagentCards {
			curScreen = sc.scr
			lDig64 := lookDigest([]byte(sc.scr))
			sDig16 := agyScreenDigest16([]byte(sc.scr))
			for _, g := range []struct {
				gate    string
				lenSpec string
				keys    []string
				text    string
			}{
				{"look", "keys", []string{"1"}, ""},
				{"look:" + lDig64, "keys", []string{"enter"}, ""},
				{"look:" + lDig64, "keys", []string{"1"}, ""},
				{"aescp:" + sDig16, "keys", []string{"esc"}, ""},
				{"aescp:" + lDig64, "keys", []string{"esc"}, ""},
				{"astop", "keys", []string{"esc"}, ""},
				{"afree:" + idleBoxDig, "5", nil, "hello"},
				{"amode:" + idleBoxDig, "keys", []string{"shift+tab"}, ""},
			} {
				res := send(g.gate, g.lenSpec, g.keys, g.text)
				if res.Exit == 0 || len(sentKeys) != 0 || len(sentText) != 0 {
					t.Fatalf("subagentApprovalCard(%s) gate=%q MUST refuse with 0 keys: res=%+v keys=%v text=%v", sc.name, g.gate, res, sentKeys, sentText)
				}
			}
		}
	})
}
