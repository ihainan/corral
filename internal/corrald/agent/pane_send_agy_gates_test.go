//go:build linux

package agent

import (
	"context"
	"os"
	"strings"
	"sync"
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

	var mu sync.Mutex
	var curScreen string
	var readErrOnce bool
	var sentKeys []string
	var sentText []string
	var onWrite func()
	setState := func(scr string, cb func()) {
		mu.Lock()
		curScreen = scr
		onWrite = cb
		readErrOnce = false
		mu.Unlock()
	}
	getSent := func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sentKeys...), append([]string(nil), sentText...)
	}
	sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "pane.read":
			if readErrOnce {
				return nil, &struct{ Code, Message string }{Code: "read_failed", Message: "transient read error"}
			}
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
		mu.Lock()
		sentKeys = nil
		sentText = nil
		mu.Unlock()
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

	t.Run("asurvey_explicit_choices_and_rejects_invalid_or_quotes", func(t *testing.T) {
		surveyWithCancel := strings.Join([]string{
			"Run (gh pr merge 214) (ctrl+o to expand)",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"esc to cancel   auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
		}, "\n")
		dig := agyScreenDigest16([]byte(surveyWithCancel))

		// Reject invalid keys and multi-key payloads with exit 4 and 0 keys sent.
		for _, badKeys := range [][]string{{"4"}, {"9"}, {"y"}, {"Enter"}, {""}, {"0", "0"}, {}} {
			setState(surveyWithCancel, nil)
			res := send("asurvey:"+dig, "keys", badKeys, "")
			sk, st := getSent()
			if res.Exit != 4 || len(st) != 0 || len(sk) != 0 {
				t.Fatalf("asurvey keys=%q: got res=%+v text=%v keys=%v, want exit 4 + 0 keys", badKeys, res, st, sk)
			}
		}

		// Valid choices '0', '1', '2', '3' submit that exact choice and poll until screen clears.
		for _, choice := range []string{"0", "1", "2", "3"} {
			setState(surveyWithCancel, func() { curScreen = idleBox })
			res := send("asurvey:"+dig, "keys", []string{choice}, "")
			sk, st := getSent()
			if res.Exit != 0 || len(sk) != 0 || len(st) != 1 || st[0] != choice {
				t.Fatalf("asurvey valid %q: got res=%+v text=%v keys=%v, want exit 0 + %q", choice, res, st, sk, choice)
			}
		}

		// Assistant-quoted survey MUST be refused with 0 keys (for both Skip and ratings).
		quoted := "● Example:\n  How's the CLI experience so far? Help us improve:\n  [1] Good  [2] Fine  [3] Bad  [0] Skip\n\n? for shortcuts\n"
		qDig := agyScreenDigest16([]byte(quoted))
		for _, choice := range []string{"0", "1"} {
			setState(quoted, nil)
			resQ := send("asurvey:"+qDig, "keys", []string{choice}, "")
			sk, st := getSent()
			if resQ.Exit == 0 || len(st) != 0 || len(sk) != 0 {
				t.Fatalf("asurvey choice=%q on assistant quote must refuse with 0 keys: res=%+v text=%v keys=%v", choice, resQ, st, sk)
			}
		}

		// Wrong digest MUST refuse with 0 keys.
		setState(surveyWithCancel, nil)
		resBad := send("asurvey:0000000000000000", "keys", []string{"1"}, "")
		_, st := getSent()
		if resBad.Exit != 10 || len(st) != 0 {
			t.Fatalf("asurvey wrong digest: res=%+v text=%v, want exit 10 + 0 keys", resBad, st)
		}

		// Steady digest stability across ticking active-item durations, bracketed
		// wall-clock timer rows, and leading spinners (including mid-80ms double-read tick).
		tickPairs := []struct {
			name string
			t1   string
			t2   string
		}{
			{
				name: "active_subagent_elapsed_dot_duration",
				t1:   "  ● Agent(self: Worker)  Matrix review... · 5m12s\n\n" + surveyWithCancel,
				t2:   "  ● Agent(self: Worker)  Matrix review... · 5m13s\n\n" + surveyWithCancel,
			},
			{
				name: "active_subagent_hms_vs_s",
				t1:   "  ● Agent(self: Worker)  Matrix review... · 1h 2m 3s\n\n" + surveyWithCancel,
				t2:   "  ● Agent(self: Worker)  Matrix review... · 12s\n\n" + surveyWithCancel,
			},
			{
				name: "bracketed_wall_clock_timer_row",
				t1:   "  ● [20:38:04] 4m timer running\n\n" + surveyWithCancel,
				t2:   "  ● [20:38:05] 3m59s timer running\n\n" + surveyWithCancel,
			},
			{
				name: "leading_spinner_and_paren_duration",
				t1:   "  ⠋ Working (12s)\n\n" + surveyWithCancel,
				t2:   "  ⠙ Working (13s)\n\n" + surveyWithCancel,
			},
		}
		for _, tp := range tickPairs {
			d1 := agyScreenDigest16([]byte(tp.t1))
			d2 := agyScreenDigest16([]byte(tp.t2))
			if d1 != d2 {
				t.Fatalf("agyScreenDigest16(%s) drifted across tick: %q vs %q", tp.name, d1, d2)
			}
		}

		// Simulate a 1-second timer tick happening during the 80ms sleep between
		// double-read 1 and double-read 2: asurvey MUST still succeed and send '1'.
		ticked1 := "  ● Agent(self: Worker)  Matrix review... · 5m12s\n  ● [20:38:04] 4m timer running\n\n" + surveyWithCancel
		ticked2 := "  ● Agent(self: Worker)  Matrix review... · 5m13s\n  ● [20:38:05] 3m59s timer running\n\n" + surveyWithCancel
		tickDig := agyScreenDigest16([]byte(ticked1))
		setState(ticked1, func() { curScreen = idleBox })
		ps.SetSleepForTest(func(context.Context, time.Duration) error {
			mu.Lock()
			if curScreen == ticked1 {
				curScreen = ticked2
			}
			mu.Unlock()
			return nil
		})
		resTick := send("asurvey:"+tickDig, "keys", []string{"1"}, "")
		ps.SetSleepForTest(func(context.Context, time.Duration) error { return nil })
		skTick, stTick := getSent()
		if resTick.Exit != 0 || len(skTick) != 0 || len(stTick) != 1 || stTick[0] != "1" {
			t.Fatalf("asurvey across mid-double-read timer tick: got res=%+v text=%v keys=%v, want exit 0 + '1'", resTick, stTick, skTick)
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
		setState(trust0, func() { curScreen = idleBox })
		res := send("atrust:"+info.Digest+":trust", "keys", []string{}, "")
		sk, st := getSent()
		if res.Exit != 0 || len(sk) != 1 || sk[0] != "enter" || len(st) != 0 {
			t.Fatalf("atrust(sel=0, trust) = res=%+v keys=%v text=%v, want exit 0 + [enter]", res, sk, st)
		}

		// action=trust with sel=1 -> sends Up, verifies sel=0, then Enter.
		step := 0
		setState(trust1, func() {
			step++
			if step == 1 {
				curScreen = trust0
			} else {
				curScreen = idleBox
			}
		})
		res1 := send("atrust:"+info.Digest+":trust", "keys", []string{}, "")
		sk, _ = getSent()
		if res1.Exit != 0 || len(sk) != 2 || sk[0] != "up" || sk[1] != "enter" {
			t.Fatalf("atrust(sel=1, trust) = res=%+v keys=%v, want exit 0 + [up enter]", res1, sk)
		}

		// action=exit -> sends ONLY Esc; succeeds when screen leaves trust prompt.
		setState(trust0, func() { curScreen = "$ \n" })
		resExit := send("atrust:"+info.Digest+":exit", "keys", []string{}, "")
		sk, _ = getSent()
		if resExit.Exit != 0 || len(sk) != 1 || sk[0] != "esc" {
			t.Fatalf("atrust(exit) = res=%+v keys=%v, want exit 0 + [esc]", resExit, sk)
		}

		// P2-1: action=exit MUST NOT report success on persistent read error while
		// foreground agy (pid, start) is still alive.
		setState(trust0, func() { readErrOnce = true })
		resExitErr := send("atrust:"+info.Digest+":exit", "keys", []string{}, "")
		if resExitErr.Exit != 5 {
			t.Fatalf("atrust(exit, read error while still alive) = %+v, want exit 5 (cannot_verify)", resExitErr)
		}

		// Digest mismatch -> 0 keys.
		setState(trust0, nil)
		resBad := send("atrust:0000000000000000:trust", "keys", []string{}, "")
		sk, _ = getSent()
		if resBad.Exit != 10 || len(sk) != 0 {
			t.Fatalf("atrust mismatch = res=%+v keys=%v, want exit 10 + 0 keys", resBad, sk)
		}
	})

	t.Run("astop_strict_positive_running_evidence", func(t *testing.T) {
		// Boxed running turn with positive indicator + esc to cancel -> allowed.
		setState("⠋ Thinking... (4s)\n"+r80+"\n> \n"+r80+"\nesc to cancel   auto · Gemini Carbon · high\n", nil)
		resRun := send("astop", "keys", []string{"esc"}, "")
		sk, _ := getSent()
		if resRun.Exit != 0 || len(sk) != 1 || sk[0] != "esc" {
			t.Fatalf("astop(boxed running) = res=%+v keys=%v, want exit 0 + [esc]", resRun, sk)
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
			{"p1_7_completed_assistant_4s_not_running", "● Tests passed (4s)\n" + r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"p1_7_completed_assistant_running_prose_not_running", "● Running tests is now complete.\n" + r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"p1_7_input_draft_4s_not_running", r80 + "\n> timeout (4s)\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"p1_7_three_divider_draft_spinner_not_running", r80 + "\n> hello\n  ⠋ Thinking... (4s)\n" + r80 + "\n? for shortcuts\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
		}
		for _, tc := range refuseCases {
			setState(tc.scr, nil)
			res := send("astop", "keys", []string{"esc"}, "")
			sk, _ := getSent()
			if res.Exit == 0 || len(sk) != 0 {
				t.Fatalf("astop(%s) MUST refuse with 0 keys: res=%+v keys=%v", tc.name, res, sk)
			}
		}
	})

	t.Run("subagent_approval_card_rejected_across_all_gates", func(t *testing.T) {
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
			{
				name: "p0_1_dangling_closing_fence_at_top_of_window",
				scr:  "```\nSome prior output\n╭─ Subagent approval ───────────────╮\n│ ↑/↓ navigate · 1-3 select · enter confirm · esc deny │\n╰───────────────────────────────────╯\n" + idleBox,
			},
			{
				name: "p0_1_r2_orphan_tilde_above_and_tilde_inside_draft_box",
				scr:  "~~~\n╭─ Subagent approval ───────────────╮\n│ ↑/↓ navigate · 1-3 select · enter confirm · esc deny │\n╰───────────────────────────────────╯\n" + r80 + "\n> sample\n  ~~~\n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n",
			},
			{
				name: "p0_4_r2_ordinary_unbound_tool_approval_above_input_box",
				scr:  "Run this command?\n  rm -rf /tmp/demo\n› 1. Yes, run command\n  2. No, cancel\nEnter confirm · Esc cancel\n" + idleBox,
			},
		}
		for _, sc := range subagentCards {
			setState(sc.scr, nil)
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
				sk, st := getSent()
				if res.Exit == 0 || len(sk) != 0 || len(st) != 0 {
					t.Fatalf("subagentApprovalCard(%s) gate=%q MUST refuse with 0 keys: res=%+v keys=%v text=%v", sc.name, g.gate, res, sk, st)
				}
			}
		}
	})

	t.Run("p1_6_draft_mentioning_subagent_approval_allowed_and_p0_4_approval_beats_survey", func(t *testing.T) {
		// P1-6: User draft "Explain subagent approval" inside PromptModel MUST NOT
		// trip subagentApprovalCard on abox:<digest> enter/clear or post-paste.
		draftSubAppr := r80 + "\n> Explain subagent approval\n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
		draftDig, ok := agyBoxDigestWithCols(draftSubAppr, 80)
		if !ok {
			t.Fatal("expected draftSubAppr to parse as valid input box")
		}
		setState(draftSubAppr, nil)
		res := send("abox:"+draftDig, "keys", []string{"enter"}, "")
		sk, _ := getSent()
		if res.Exit != 0 || len(sk) != 1 || sk[0] != "enter" {
			t.Fatalf("P1-6 abox enter on 'Explain subagent approval' draft MUST succeed: res=%+v keys=%v", res, sk)
		}

		// P0-4: Unbound tool approval above survey MUST beat survey (exit 9, 0 keys on asurvey/look).
		apprPlusSurvey := strings.Join([]string{
			"Run this command?",
			"  rm -rf /tmp/demo",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"? for shortcuts   auto · Gemini Carbon · high",
		}, "\n")
		setState(apprPlusSurvey, nil)
		sDig := agyScreenDigest16([]byte(apprPlusSurvey))
		lDig := lookDigest([]byte(apprPlusSurvey))
		for _, g := range []struct {
			gate string
			keys []string
		}{
			{"asurvey:" + sDig, []string{"0"}},
			{"asurvey:" + sDig, []string{"1"}},
			{"look:" + lDig, []string{"1"}},
			{"astop", []string{"esc"}},
		} {
			resP04 := send(g.gate, "keys", g.keys, "")
			sk, st := getSent()
			if resP04.Exit == 0 || len(sk) != 0 || len(st) != 0 {
				t.Fatalf("P0-4 unbound approval + survey gate=%q MUST refuse with 0 keys: res=%+v keys=%v text=%v", g.gate, resP04, sk, st)
			}
		}
	})

	t.Run("p1_9_assistant_prose_allow_once_deny_not_blocked_and_p1_7_finished_bg_task_not_running", func(t *testing.T) {
		// P1-9: Assistant prose indented continuation mentioning "Allow once" and "Deny"
		// above an empty PromptModel box MUST NOT trigger unbound approval lock!
		asstProse := "● 权限设置说明\n  可选 Allow once 和 Deny 两项。\n" + idleBox
		if _, ok := agyBoxWithCols(asstProse, 80); !ok {
			t.Fatal("P1-9 corrald: assistant prose mentioning Allow once & Deny MUST allow empty input box")
		}
		if st := agyStopGateState(asstProse, 80); st == "waiting" {
			t.Fatalf("P1-9 corrald: assistant prose MUST NOT classify as waiting, got %q", st)
		}
		// Real unnumbered cursor tool approval above box MUST STILL be blocked!
		realUnnumberedAppr := "Run this command?\n  > Yes, run command\n    No, cancel\nEnter confirm · Esc cancel\n" + idleBox
		if _, ok := agyBoxWithCols(realUnnumberedAppr, 80); ok {
			t.Fatal("P1-9 corrald: real unnumbered cursor tool approval above box MUST still be rejected")
		}
		if st := agyStopGateState(realUnnumberedAppr, 80); st != "waiting" {
			t.Fatalf("P1-9 corrald: real unnumbered cursor tool approval above box = %q, want waiting", st)
		}

		// P1-7: 3-divider ActiveItemsModel with finished background task row
		// ("● [00:01:02] Background tests finished" or "✓ ...") + stale "esc to cancel"
		// MUST classify as "dialog" (NOT "running") and refuse astop with 0 keys!
		for _, tc := range []struct {
			name string
			row  string
		}{
			{"col0_solid_dot_finished", "● [00:01:02] Background tests finished"},
			{"indented_solid_dot_finished", "  ● [00:01:02] Background tests finished"},
			{"check_mark_passed", "  ✓ [00:01:02] Background tests passed"},
			{"cross_mark_failed", "  ✗ [00:01:02] Background tests failed"},
		} {
			scr := r80 + "\n> \n" + r80 + "\n" + tc.row + "\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"
			if st := agyStopGateState(scr, 80); st != "dialog" {
				t.Fatalf("P1-7 corrald (%s): agyStopGateState = %q, want dialog", tc.name, st)
			}
			setState(scr, nil)
			res := send("astop", "keys", []string{"esc"}, "")
			sk, st := getSent()
			if res.Exit == 0 || len(sk) != 0 || len(st) != 0 {
				t.Fatalf("P1-7 corrald (%s): astop MUST refuse finished bg task with 0 keys: res=%+v keys=%v text=%v", tc.name, res, sk, st)
			}
		}
		// Active spinner task row + esc to cancel MUST still allow astop ("running").
		activeBg := r80 + "\n> \n" + r80 + "\n  ⠋ [00:01:02] Running background tests\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"
		if st := agyStopGateState(activeBg, 80); st != "running" {
			t.Fatalf("P1-7 corrald active spinner bg task: agyStopGateState = %q, want running", st)
		}
	})

	t.Run("suggestion_model_col0_cursor_and_broadened_active_footer", func(t *testing.T) {
		// Live agy 1.6.7 SuggestionModel after bracketed-pasting /model gemini-4-carbon-high:
		// col-0 "> Gemini Carbon (High)  gemini-4-carbon-high" above "tab complete" MUST
		// parse as a valid PromptModel box and MUST NOT misclassify as approval/waiting!
		acScreen := strings.Join([]string{
			r80,
			"> /model gemini-4-carbon-high",
			r80,
			"> Gemini Carbon (High)  gemini-4-carbon-high",
			"",
			"  ↑/↓ navigate · enter select · tab complete",
			"esc to cancel   auto · Gemini Neon · high",
		}, "\n") + "\n"
		box, okBox := agyBoxWithCols(acScreen, 80)
		if !okBox || len(box) < 3 || !strings.Contains(box[1], "/model gemini-4-carbon-high") {
			t.Fatalf("corrald agyBoxWithCols(SuggestionModel col0 cursor) = (%v, %v), want valid box", box, okBox)
		}
		if agyHasSubagentApprovalOrUnboundApproval([]byte(acScreen), 80) {
			t.Fatal("corrald agyHasSubagentApprovalOrUnboundApproval(SuggestionModel) = true, want false")
		}
		if st := agyStopGateState(acScreen, 80); st != "dialog" {
			t.Fatalf("corrald agyStopGateState(SuggestionModel) = %q, want dialog (not waiting/running)", st)
		}

		// End-to-end afree: paste of "/model gemini-4-carbon-high" transitions from idleBox
		// to acScreen (with col-0 "> Gemini Carbon (High)") and then submits Enter cleanly!
		pastedStep := 0
		setState(idleBox, func() {
			pastedStep++
			if pastedStep == 1 {
				curScreen = acScreen
			} else {
				curScreen = "● Model set to Gemini Carbon (High)\n" + idleBox
			}
		})
		resModel := send("afree:"+idleBoxDig, "27", nil, "/model gemini-4-carbon-high")
		skM, stM := getSent()
		if resModel.Exit != 0 || len(stM) != 1 || !strings.Contains(stM[0], "/model gemini-4-carbon-high") || len(skM) != 1 || skM[0] != "enter" {
			t.Fatalf("corrald afree(/model with SuggestionModel col0 cursor) = res=%+v text=%q keys=%v, want exit 0 + paste + [enter]", resModel, stM, skM)
		}

		// Negative guards for col-0 chevrons in autocomplete footer:
		// numbered option, '!' / ':' chevrons, bare '>', and missing 'tab complete' MUST ALL be rejected!
		badACScreens := []struct {
			name string
			scr  string
		}{
			{"numbered_option_with_tab_complete", r80 + "\n> /model x\n" + r80 + "\n> 1. Yes, allow\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"bang_chevron_with_tab_complete", r80 + "\n> /model x\n" + r80 + "\n! bash command\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"colon_chevron_with_tab_complete", r80 + "\n> /model x\n" + r80 + "\n: search term\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"bare_gt_with_tab_complete", r80 + "\n> /model x\n" + r80 + "\n>   \n  ↑/↓ navigate · enter select · tab complete\n"},
			{"col0_gt_without_tab_complete", r80 + "\n> /model x\n" + r80 + "\n> Gemini Carbon (High)\n? for shortcuts\n"},
			{"empty_box_with_autocomplete_cursor", r80 + "\n> \n" + r80 + "\n> Gemini Carbon (High)\n  ↑/↓ navigate · enter select · tab complete\n"},
		}
		for _, bc := range badACScreens {
			if _, ok := agyBoxWithCols(bc.scr, 80); ok {
				t.Fatalf("corrald agyBoxWithCols(%s) = true, want false (rejected)", bc.name)
			}
		}

		// Broadened active-item footer rows: braille spinners, star spinners, and
		// right-edge-clipped agent/bash/run/command/task/timer/tool/mcp/skill rows.
		goodRows := []string{
			"  ⠋ Running go test...",
			"  ⠙ Bash(go test ./internal/web",
			"  ✽ Agent(self: Codebase Resea",
			"  ✻ Run(gh pr list --state open",
			"  ● Task(indexing workspace",
			"  ○ Timer(4m countdown",
			"  ◐ Tool(read_file",
			"  ▸ MCP(notion-search",
			"  ● Skill(zgcai-knowledge",
			"  ● Command(npm run build",
			"  ● Analyzing repository…",
		}
		for _, row := range goodRows {
			scr := r80 + "\n> \n" + r80 + "\n" + row + "\n? for shortcuts   auto · Gemini Carbon · high\n"
			if _, ok := agyBoxWithCols(scr, 80); !ok {
				t.Fatalf("corrald agyBoxWithCols rejected active footer row %q", row)
			}
		}

		// Strict modal precedence: numbered option, question header, modal close hint,
		// approval phrase, and col-0 prose ending in "..." MUST still be rejected!
		badRows := []string{
			"  1. Yes, continue...",
			"  Question 1/2...",
			"  ⠋ Allow sandbox bypass...",
			"  ✽ esc to close...",
			"● Assistant prose ending in...",
		}
		for _, row := range badRows {
			scr := r80 + "\n> \n" + r80 + "\n" + row + "\n? for shortcuts   auto · Gemini Carbon · high\n"
			if _, ok := agyBoxWithCols(scr, 80); ok {
				t.Fatalf("corrald agyBoxWithCols MUST reject modal/prose footer row %q", row)
			}
		}
	})
}
