package web

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPickerAdversarialBoundaries(t *testing.T) {
	rows := "  ❯ 8. Opus 5    Best for tasks\n    9. Haiku 5   Quick answers\n"
	for name, screen := range map[string]string{
		"title alone":          "Select model\n" + rows,
		"prompt without rule":  "Select model\n" + rows + "❯ draft\n↓",
		"numbered input draft": "Select model\n" + rows + "──────────\n❯ 10. draft\n──────────\n↓",
		"keys before title":    pickerKeys + "\nSelect model\n" + rows,
		"repeated cursor":      "Select model\n" + strings.Replace(rows, "    9.", "  ❯ 9.", 1) + pickerKeys,
		"gapped numbers":       "Select model\n" + strings.Replace(rows, "9.", "10.", 1) + pickerKeys,
		"repeated default":     "Select model\n  1. Default\n" + "  1. Default\n" + rows + pickerKeys,
		"dialog below keys":    "Select model\n" + rows + pickerKeys + "\nDo you want to proceed?\n❯ 1. Yes\n  2. No",
	} {
		t.Run(name, func(t *testing.T) {
			if p := parseModelPicker(screen); p.ok || pickerShows(screen) {
				t.Fatalf("accepted ambiguous or malformed picker: %+v", p)
			}
		})
	}
	for name, screen := range map[string]string{
		"cut head starts at eight": rows + pickerKeys,
		"cut foot":                 "Select model\n" + rows + "  … +5 models\n  ● High effort (default) ←/→ to adjust     ↓",
		"cursor scrolled off":      "Select model\n" + strings.ReplaceAll(rows, "❯", " ") + "↓",
		"arrow on model row":       "Select model\n    8. Opus 5    Best for tasks     ↓",
	} {
		t.Run(name, func(t *testing.T) {
			p := parseModelPicker(screen)
			if !p.ok || !pickerShows(screen) || p.offered()[0].N != 8 || p.offered()[0].Label != "Opus 5" || p.offered()[0].Desc != "Best for tasks" {
				t.Fatalf("did not read clipped picker: %+v", p)
			}
		})
	}
}

func TestPickerExpansionAndSummaryAreNotModels(t *testing.T) {
	screen := "Select model\n    7. Opus 5    Best for tasks\n  ❯ 8. More models    Show 8 more\n    … +5 models\n  ● High effort (default) ←/→ to adjust     ↓"
	p := parseModelPicker(screen)
	c, known := p.cursor()
	if !p.ok || len(p.offered()) != 1 || !known || c.N != 8 || c.Label != "" {
		t.Fatalf("expansion row offered as a model or cursor lost: %+v", p)
	}
	// A summary aligned with the description must not be appended to it.
	screen = "Select model\n    7. Opus 5    Best for tasks\n                … +5 models\n↓"
	if p = parseModelPicker(screen); !p.ok || p.offered()[0].Desc != "Best for tasks" {
		t.Fatalf("summary became description: %+v", p)
	}
	for _, target := range []string{"More models", "Opus…"} {
		f := newFake(false)
		f.models = append(f.models, target)
		f.current = len(f.models) - 1
		if _, err := modelFlow(f.step, f.step, target, ""); !errors.Is(err, errNoModel) {
			t.Fatalf("%q: %v", target, err)
		}
		if f.session != "" || f.saved || strings.Contains(strings.Join(f.pressed, ","), "this") {
			t.Fatalf("selected non-model %q: %+v", target, f)
		}
	}
}

func TestDescriptionAmbiguousFullWidthBoundary(t *testing.T) {
	// At column 30, width 15: either a long word was cut, or a 15-letter
	// word ended there. The capture cannot say which original was used,
	// so the words are joined with a space either way — the menu is not
	// that pane and wraps them itself.
	screen := "Select model\n" + fmt.Sprintf("    2. %-23s%s\n", "Fable", "longest-running") + strings.Repeat(" ", 30) + "tasks\n" + pickerKeys
	p := parseModelPicker(screen)
	if !p.ok || p.offered()[0].Desc != "longest-running tasks" {
		t.Fatalf("invented a word boundary: %+v", p)
	}
}

func TestDescriptionStartsWithLabel(t *testing.T) {
	screen := "Select model\n    2. Opus    Opus\n               description\n" + pickerKeys
	p := parseModelPicker(screen)
	if !p.ok || p.offered()[0].Desc != "Opus description" {
		t.Fatalf("description column confused with label: %+v", p)
	}
}

func TestTakenRequiresCommandResult(t *testing.T) {
	phrase := "Set model to Haiku 5.5 for this session only"
	for _, prefix := range []string{"", "● ", "❯ ", "You should see: "} {
		if taken(prefix+phrase, "Haiku 5.5") != 0 {
			t.Fatalf("counted prose with prefix %q", prefix)
		}
	}
	if taken("  ⎿ "+phrase+" with xhigh effort", "Haiku 5.5") != 1 {
		t.Fatal("lost real confirmation with an effort suffix")
	}
}

func TestModelFlowDoesNotSucceedWithPickerStillOpen(t *testing.T) {
	f := newFake(false)
	stuck := func(keys []string, text string, read int) (string, error) {
		s, err := f.step(keys, text, read)
		if len(keys) == 1 && keys[0] == "this" {
			f.open = true
			s = f.screen() // A confirmation in the thread cannot override this.
		}
		return s, err
	}
	if _, err := modelFlow(stuck, f.step, "Haiku 5.5", ""); !errors.Is(err, errNotTaken) {
		t.Fatalf("reported success with picker open: %v", err)
	}
}

func TestModelFlowListMustCloseDialog(t *testing.T) {
	f := newFake(false)
	surprise := func(keys []string, text string, read int) (string, error) {
		s, err := f.step(keys, text, read)
		if len(keys) == 1 && keys[0] == "esc" {
			f.open, f.asking = true, true
			s = f.screen()
		}
		return s, err
	}
	if _, err := modelFlow(surprise, f.step, "", ""); !errors.Is(err, errScreen) || f.asking || f.open {
		t.Fatalf("returned models with a dialog left open: %v, %+v", err, f)
	}
}

func TestModelFlowFindsClippedCursor(t *testing.T) {
	f := newFake(false)
	f.current = 4 // The viewport shows rows 1–3, but the cursor is on row 5.
	clipped := func(keys []string, text string, read int) (string, error) {
		s, err := f.step(keys, text, read)
		if !f.open || f.asking || err != nil {
			return s, err
		}
		var b strings.Builder
		b.WriteString("Select model\n")
		for i, label := range f.models[:3] {
			mark := " "
			if i == f.cursor {
				mark = "❯"
			}
			fmt.Fprintf(&b, "  %s %d. %s    Description\n", mark, i+1, label)
		}
		b.WriteString("  … +2 models\n  ● High effort (default) ←/→ to adjust     ↓")
		return b.String(), nil
	}
	if _, err := modelFlow(clipped, f.step, "Opus 5.5", ""); err != nil || f.session != "Opus 5.5" || f.saved {
		t.Fatalf("clipped cursor: %v, %+v", err, f)
	}
}

func TestModelFlowFindsCursorClippedAbove(t *testing.T) {
	f := newFake(false)
	f.current = 0
	clipped := func(keys []string, text string, read int) (string, error) {
		s, err := f.step(keys, text, read)
		if !f.open || f.asking || err != nil {
			return s, err
		}
		var b strings.Builder
		for i := 2; i < len(f.models); i++ {
			mark := " "
			if i == f.cursor {
				mark = "❯"
			}
			fmt.Fprintf(&b, "  %s %d. %s    Description\n", mark, i+1, f.models[i])
		}
		b.WriteString(pickerKeys)
		return b.String(), nil
	}
	if _, err := modelFlow(clipped, f.step, "Haiku 5.5", ""); err != nil || f.session != "Haiku 5.5" || f.saved {
		t.Fatalf("cursor clipped above: %v, %+v", err, f)
	}
}

func TestAskQuotedAboveInputIsNotConfirmation(t *testing.T) {
	question := "Switch model?\n❯ 1. Yes, switch to Haiku 5.5\n  2. No, go back\n"
	if askShows(question+ownerMain, "Haiku 5.5") {
		t.Fatal("quoted confirmation above input would receive Enter")
	}
	if askShows(question+"Do you want to proceed?\n❯ 1. Yes\n  2. No", "Haiku 5.5") {
		t.Fatal("quoted confirmation above another dialog would receive Enter")
	}
}

// Run the actual gate_enter shell body with controlled host state. This
// exercises Escape ordering without a terminal, SSH server or network.
func TestPickerEnterGate(t *testing.T) {
	cmd := convoGatedCommand("free", "herdr", "", "p1", "sock", 1, 1, sidA, 6, nil, 0)
	raw, err := exec.Command("sh", "-c", `sh() { printf '%s' "$2"; }; `+cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	foeStart := strings.Index(script, "front_or_exit() {")
	if foeStart < 0 {
		t.Fatal("front_or_exit not found")
	}
	foeEnd := strings.Index(script[foeStart:], "\n}\n")
	if foeEnd < 0 {
		t.Fatal("front_or_exit end not found")
	}
	frontOrExit := script[foeStart : foeStart+foeEnd+3]
	start := strings.Index(script, "gate_enter() {")
	if start < 0 {
		t.Fatal("gate_enter not found")
	}
	end := strings.Index(script[start:], "\nif [ -n \"$gate\" ]; then")
	if end < 0 {
		t.Fatal("gate_enter not found")
	}
	gate := frontOrExit + script[start:start+end]
	for _, mode := range []string{"herdr", "tmux"} {
		for _, tc := range []struct {
			name, owner, state, why, screen string
			front                           bool
			tmuxOwned                       bool
			tmuxOnly                        bool
			want                            int
			escape                          bool
		}{
			{"palette", "none", "idle", "", "    /model Switch model\n    /effort Effort", true, true, false, 0, true},
			{"one selected match", "none", "waiting", "dialog open", "  ❯ /model Switch model", true, true, false, 0, true},
			{"wrapped description", "none", "idle", "", "    /model Switch the\n           model", true, true, false, 0, true},
			{"question over old commands", "none", "waiting", "permission prompt", " /model Switch\n /effort Effort", true, true, false, 5, false},
			{"process changed", "none", "idle", "", " /model Switch\n /effort Effort", false, true, false, 16, false},
			{"pane moved", "none", "idle", "", "    /model Switch model\n    /effort Effort", true, false, true, 22, false},
			{"subagent", "subagent", "idle", "", " /model Switch\n /effort Effort", true, true, false, 16, false},
			{"list", "list", "idle", "", " /model Switch\n /effort Effort", true, true, false, 16, false},
			{"commands quoted above dialog", "none", "idle", "", "    /model Switch\n    /effort Effort\nSwitch model?\n❯ 1. Yes", true, true, false, 16, false},
			{"main input", "main", "idle", "", ownerMain, true, true, false, 0, false},
		} {
			if tc.tmuxOnly && mode != "tmux" {
				continue
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				log := filepath.Join(dir, "keys")
				wantFile := filepath.Join(dir, "want")
				_ = os.WriteFile(wantFile, []byte("/model"), 0o600)
				afterEscScreen := "────────────────────────\n❯ /model\n────────────────────────\n  ⏵⏵ auto mode on\n"
				stubs := `
kind=claude cx= gate=free cmd1=/ p=p1 sock=sock tsock= escaped=
f=$CASE_WANT_FILE
front() { [ "$CASE_FRONT" = true ]; }
check_tmux_pane() { [ "$CASE_TMUX_OWNED" = true ]; }
waiting() { st=$CASE_STATE wf=$CASE_WHY; [ -z "$escaped" ] || { st=idle; wf=; }; }
owner() { o=$CASE_OWNER os=$CASE_SCREEN; [ -z "$escaped" ] || { o=main; os=$CASE_AFTER_SCREEN; }; }
owned() { owner 1; [ "$o" = main ] || exit 16; }
date() { echo 1000; }
sleep() { :; }
herdr() { printf '%s\n' "$*" >>"$CASE_LOG"; escaped=1; }
tmux() { printf '%s\n' "$*" >>"$CASE_LOG"; escaped=1; }
`
				c := exec.Command("sh", "-c", stubs+gate+"\ngate_enter\n")
				c.Env = append(os.Environ(), "mode="+mode, "CASE_FRONT="+fmt.Sprint(tc.front), "CASE_TMUX_OWNED="+fmt.Sprint(tc.tmuxOwned), "CASE_STATE="+tc.state, "CASE_WHY="+tc.why, "CASE_OWNER="+tc.owner, "CASE_SCREEN="+tc.screen, "CASE_AFTER_SCREEN="+afterEscScreen, "CASE_WANT_FILE="+wantFile, "CASE_LOG="+log)
				out, err := c.CombinedOutput()
				code := 0
				if err != nil {
					var ee *exec.ExitError
					if !errors.As(err, &ee) {
						t.Fatal(err)
					}
					code = ee.ExitCode()
				}
				pressed, _ := os.ReadFile(log)
				if code != tc.want || (len(pressed) > 0) != tc.escape {
					t.Fatalf("exit %d, keys %q, output %s; want %d, Escape %v", code, pressed, out, tc.want, tc.escape)
				}
			})
		}
	}
}

func TestPickerEnterGatePalettePolling(t *testing.T) {
	cmd := convoGatedCommand("free", "herdr", "", "p1", "sock", 1, 1, sidA, 6, nil, 0)
	raw, err := exec.Command("sh", "-c", `sh() { printf '%s' "$2"; }; `+cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	foeStart := strings.Index(script, "front_or_exit() {")
	if foeStart < 0 {
		t.Fatal("front_or_exit not found")
	}
	foeEnd := strings.Index(script[foeStart:], "\n}\n")
	if foeEnd < 0 {
		t.Fatal("front_or_exit end not found")
	}
	frontOrExit := script[foeStart : foeStart+foeEnd+3]
	start := strings.Index(script, "gate_enter() {")
	if start < 0 {
		t.Fatal("gate_enter not found")
	}
	end := strings.Index(script[start:], "\nif [ -n \"$gate\" ]; then")
	if end < 0 {
		t.Fatal("gate_enter end not found")
	}
	gate := frontOrExit + script[start:start+end]

	rule := "────────────────────────────────────────────────────────"
	paletteScr := "    /compact Compact conversation\n    /clear Clear conversation"
	compactMainScr := rule + "\n❯ /compact\n" + rule + "\n  ⏵⏵ auto mode on\n"
	hintMainScr := rule + "\n❯ /compact [instructions]\n" + rule + "\n  ⏵⏵ auto mode on\n"
	angleHintMainScr := rule + "\n❯ /model <name>\n" + rule + "\n  ⏵⏵ auto mode on\n"
	appendedMainScr := rule + "\n❯ /compact focus on other topic\n" + rule + "\n  ⏵⏵ auto mode on\n"
	modifiedMainScr := rule + "\n❯ /clear something else\n" + rule + "\n  ⏵⏵ auto mode on\n"
	emptyMainScr := rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on\n"
	longCmd := "/compact " + strings.Repeat("abcdefghij", 26)
	longSliceScr := rule + "\n❯ " + strings.Repeat("abcdefghij", 21) + "\n" + rule + "\n  ⏵⏵ auto mode on\n"
	questionScr := "Do you want to run ls?\n❯ 1. Yes\n  2. No"
	tornScr := "\n\n" + rule + "\n"

	for _, mode := range []string{"herdr", "tmux"} {
		for _, tc := range []struct {
			name            string
			gate            string // default "free"
			msg             string // default "/compact"
			initOwner       string // default "none"
			initScreen      string // default paletteScr
			initState       string // default "idle" (use "<empty>" for "")
			preFlipAtRead   int    // 1-based pre-Escape owner() call at which preOwner/preScreen take effect (0 = none)
			preFlipAt       int    // 1-based pre-Escape sleep at which preOwner/preScreen/preState take effect (0 = none)
			preOwner        string
			preScreen       string
			preState        string
			preWhy          string
			preFrontFailAt  int // 1-based pre-Escape sleep at which front() fails (returns 1)
			prePaneMovedAt  int // 1-based pre-Escape sleep at which front() returns 22 (tmux only)
			tmuxOnly        bool
			frontFailAt     int // the poll at which the instance check fails once (0 = never)
			statusAt        int // poll at which waiting() transiently reports a non-empty status
			statusAtState   string
			statusAtWhy     string
			emptyStateAt    int // poll at which waiting() returns empty status (0 = never)
			emptyStateKeep  bool
			flipAt          int // 1-based poll count when post-Escape state changes (0 = never)
			nextOwner       string
			nextState       string
			nextWhy         string
			nextScreen      string
			dateStepPerPoll int // seconds to add to stub date per poll (0 = fixed 1000)
			secondGatePal   bool
			secondGateRetry bool
			secondB1        string
			secondOwner     string
			secondScreen    string
			wantGTaken      string // when non-empty, assert stdout equals this
			wantExit        int
			wantEscapes     int
			wantSleeps      int
			wantPreReads    int // when > 0, assert exact owner() reads before Escape (or before owned())
		}{
			{name: "closes_at_poll_12", flipAt: 12, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 12, wantPreReads: 1},
			{name: "greyed_arg_hint_succeeds", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: hintMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 1},
			{name: "angle_bracket_arg_hint_succeeds", msg: "/model", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: angleHintMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 1},
			{name: "user_appended_text_refuses_16", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: appendedMainScr, wantExit: 16, wantEscapes: 1, wantSleeps: 6},
			{name: "long_command_200char_slice_succeeds", msg: longCmd, flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: longSliceScr, wantExit: 0, wantEscapes: 1, wantSleeps: 1},
			{name: "box_modified_refuses_16", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: modifiedMainScr, wantExit: 16, wantEscapes: 1, wantSleeps: 6},
			{name: "instance_check_fails_once_then_closes", frontFailAt: 2, flipAt: 5, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 5},
			{name: "empty_status_retries_then_succeeds", emptyStateAt: 2, flipAt: 4, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 4},
			{name: "empty_status_persists_refuses_16", emptyStateAt: 1, emptyStateKeep: true, flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 16, wantEscapes: 1, wantSleeps: 6},
			{name: "legacy_empty_status_succeeds", initState: "<empty>", flipAt: 1, nextOwner: "main", nextState: "", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 1},
			{name: "empty_before_escape_then_status_then_empty_refuses_16", initState: "<empty>", statusAt: 1, statusAtState: "waiting", statusAtWhy: "dialog open", emptyStateAt: 2, emptyStateKeep: true, flipAt: 2, nextOwner: "main", nextState: "", nextScreen: compactMainScr, wantExit: 16, wantEscapes: 1, wantSleeps: 7},
			{name: "never_closes_times_out_16", flipAt: 0, nextOwner: "none", nextState: "idle", nextScreen: paletteScr, wantExit: 16, wantEscapes: 1, wantSleeps: 40},
			{name: "clock_exceeds_3s_aborts_16", flipAt: 0, nextOwner: "none", nextState: "idle", nextScreen: paletteScr, dateStepPerPoll: 1, wantExit: 16, wantEscapes: 1, wantSleeps: 4},
			{name: "approval_prompt_aborts_early_5", flipAt: 3, nextOwner: "none", nextState: "waiting", nextWhy: "permission prompt", nextScreen: questionScr, wantExit: 5, wantEscapes: 1, wantSleeps: 3},
			{name: "question_screen_aborts_early_16", flipAt: 3, nextOwner: "none", nextState: "idle", nextScreen: questionScr, wantExit: 16, wantEscapes: 1, wantSleeps: 8},
			{name: "subagent_aborts_at_once_16", flipAt: 3, nextOwner: "subagent", nextState: "idle", nextScreen: "", wantExit: 16, wantEscapes: 1, wantSleeps: 3},
			{name: "list_aborts_at_once_16", flipAt: 3, nextOwner: "list", nextState: "idle", nextScreen: "", wantExit: 16, wantEscapes: 1, wantSleeps: 3},
			{name: "idle_gate_closes_at_poll_12", gate: "idle", flipAt: 12, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 12},
			{name: "idle_gate_busy_refuses_5_no_escape", gate: "idle", initState: "busy", wantExit: 5, wantEscapes: 0, wantSleeps: 0},
			{name: "second_gate_enter_no_second_escape_16", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, secondGatePal: true, wantExit: 16, wantEscapes: 1, wantSleeps: 1},
			{name: "taken_retry_box_cleared_sets_gtaken_0", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, secondGateRetry: true, secondB1: "/compact", secondOwner: "main", secondScreen: emptyMainScr, wantGTaken: "gtaken=1\n", wantExit: 0, wantEscapes: 1, wantSleeps: 1},
			{name: "taken_retry_box_same_as_b1_mismatch_refuses_16", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, secondGateRetry: true, secondB1: "/clear something else", secondOwner: "main", secondScreen: modifiedMainScr, wantExit: 16, wantEscapes: 1, wantSleeps: 1},
			{name: "taken_retry_box_unreadable_refuses_16", flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, secondGateRetry: true, secondB1: "/compact", secondOwner: "main", secondScreen: paletteScr, wantExit: 16, wantEscapes: 1, wantSleeps: 1},
			{name: "pre_escape_torn_frame_then_palette_succeeds", initScreen: tornScr, preFlipAtRead: 2, preOwner: "none", preScreen: paletteScr, flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 2, wantPreReads: 2},
			{name: "pre_escape_torn_5_frames_6th_palette_succeeds", initScreen: tornScr, preFlipAt: 5, preOwner: "none", preScreen: paletteScr, flipAt: 1, nextOwner: "main", nextState: "idle", nextScreen: compactMainScr, wantExit: 0, wantEscapes: 1, wantSleeps: 6, wantPreReads: 6},
			{name: "pre_escape_torn_then_main_no_escape_succeeds", initScreen: tornScr, preFlipAt: 2, preOwner: "main", preScreen: compactMainScr, wantExit: 0, wantEscapes: 0, wantSleeps: 2, wantPreReads: 3},
			{name: "pre_escape_torn_then_subagent_refuses_16_no_escape", initScreen: tornScr, preFlipAt: 2, preOwner: "subagent", preScreen: "", wantExit: 16, wantEscapes: 0, wantSleeps: 2, wantPreReads: 3},
			{name: "pre_escape_torn_then_question_refuses_5_no_escape", initScreen: tornScr, preFlipAt: 2, preState: "waiting", preWhy: "permission prompt", wantExit: 5, wantEscapes: 0, wantSleeps: 2},
			{name: "pre_escape_torn_idle_gate_busy_refuses_5_no_escape", gate: "idle", initScreen: tornScr, preFlipAt: 1, preState: "busy", wantExit: 5, wantEscapes: 0, wantSleeps: 1},
			{name: "pre_escape_torn_front_lost_refuses_16_no_escape", initScreen: tornScr, preFrontFailAt: 2, wantExit: 16, wantEscapes: 0, wantSleeps: 2},
			{name: "pre_escape_torn_pane_moved_exits_22_no_escape", initScreen: tornScr, prePaneMovedAt: 2, tmuxOnly: true, wantExit: 22, wantEscapes: 0, wantSleeps: 2},
			{name: "pre_escape_6_torn_frames_refuses_16_no_escape", initScreen: tornScr, wantExit: 16, wantEscapes: 0, wantSleeps: 5, wantPreReads: 6},
			{name: "pre_escape_main_immediate_no_sleep_no_escape", initOwner: "main", initScreen: compactMainScr, wantExit: 0, wantEscapes: 0, wantSleeps: 0, wantPreReads: 1},
		} {
			if tc.tmuxOnly && mode != "tmux" {
				continue
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				keysLog := filepath.Join(dir, "keys")
				sleepsLog := filepath.Join(dir, "sleeps")
				preReadsLog := filepath.Join(dir, "pre_reads")
				wantFile := filepath.Join(dir, "want")
				msg := tc.msg
				if msg == "" {
					msg = "/compact"
				}
				_ = os.WriteFile(wantFile, []byte(msg), 0o600)
				gateName := tc.gate
				if gateName == "" {
					gateName = "free"
				}
				initOwner := tc.initOwner
				if initOwner == "" {
					initOwner = "none"
				}
				initScreen := tc.initScreen
				if initScreen == "" {
					initScreen = paletteScr
				}
				initState := tc.initState
				if initState == "" {
					initState = "idle"
				} else if initState == "<empty>" {
					initState = ""
				}
				tailCall := "\ngate_enter\n"
				if tc.secondGatePal {
					tailCall = "\ngate_enter\nsecond_call=1\ngate_enter\n"
				} else if tc.secondGateRetry {
					tailCall = "\ngate_enter\nsecond_call=2\nb1=$CASE_SECOND_B1\ngate_enter retry\nprintf 'gtaken=%s\\n' \"$_gtaken\"\n"
				}
				stubs := `
kind=claude cx= cmd1=/ p=p1 sock=sock tsock= escaped=0 pre_polls=0 polls=0 pre_reads=0 in_owned=0 second_call=0 b1=
gate=$CASE_GATE
f=$CASE_WANT_FILE
front() {
  if [ "$escaped" = 0 ]; then
    if [ "$CASE_PRE_PANE_MOVED_AT" -gt 0 ] && [ "$pre_polls" = "$CASE_PRE_PANE_MOVED_AT" ]; then return 22; fi
    if [ "$CASE_PRE_FRONT_FAIL_AT" -gt 0 ] && [ "$pre_polls" = "$CASE_PRE_FRONT_FAIL_AT" ]; then return 1; fi
    return 0
  fi
  [ "$CASE_FRONT_FAILS_AT" = 0 ] || [ "$polls" != "$CASE_FRONT_FAILS_AT" ]
}
check_tmux_pane() { return 0; }
date() { echo $((1000 + polls * CASE_DATE_STEP)); }
waiting() {
  if [ "$escaped" = 0 ]; then
    if [ "$CASE_PRE_FLIP_AT" -gt 0 ] && [ "$pre_polls" -ge "$CASE_PRE_FLIP_AT" ] && [ -n "$CASE_PRE_STATE" ]; then
      st=$CASE_PRE_STATE wf=$CASE_PRE_WHY
    else
      st=$CASE_INIT_STATE wf=
    fi
    return 0
  fi
  if [ "$CASE_STATUS_AT" -gt 0 ] && [ "$polls" = "$CASE_STATUS_AT" ]; then
    st=$CASE_STATUS_AT_STATE wf=$CASE_STATUS_AT_WHY; return 0
  fi
  if [ "$CASE_EMPTY_STATE_AT" -gt 0 ]; then
    if [ "$CASE_EMPTY_STATE_KEEP" = true ] && [ "$polls" -ge "$CASE_EMPTY_STATE_AT" ]; then
      st= wf=; return 0
    elif [ "$polls" = "$CASE_EMPTY_STATE_AT" ]; then
      st= wf=; return 0
    fi
  fi
  if [ "$CASE_FLIP_AT" -gt 0 ] && [ "$polls" -ge "$CASE_FLIP_AT" ]; then
    st=$CASE_NEXT_STATE wf=$CASE_NEXT_WHY
  else
    st=$CASE_INIT_STATE wf=
  fi
}
owner() {
  if [ "$second_call" = 1 ]; then
    o=none os=$CASE_INIT_SCREEN
    return 0
  fi
  if [ "$second_call" = 2 ]; then
    o=$CASE_SECOND_OWNER os=$CASE_SECOND_SCREEN
    return 0
  fi
  if [ "$escaped" = 0 ]; then
    pre_reads=$((pre_reads + 1))
    if [ "$in_owned" = 0 ]; then
      printf '1\n' >>"$CASE_PRE_READS"
    fi
    if [ "$CASE_PRE_FLIP_AT_READ" -gt 0 ] && [ "$pre_reads" -ge "$CASE_PRE_FLIP_AT_READ" ]; then
      o=$CASE_PRE_OWNER os=$CASE_PRE_SCREEN
    elif [ "$CASE_PRE_FLIP_AT" -gt 0 ] && [ "$pre_polls" -ge "$CASE_PRE_FLIP_AT" ] && [ -n "$CASE_PRE_OWNER" ]; then
      o=$CASE_PRE_OWNER os=$CASE_PRE_SCREEN
    else
      o=$CASE_INIT_OWNER os=$CASE_INIT_SCREEN
    fi
    return 0
  fi
  if [ "$CASE_FLIP_AT" -gt 0 ] && [ "$polls" -ge "$CASE_FLIP_AT" ]; then
    o=$CASE_NEXT_OWNER os=$CASE_NEXT_SCREEN
  else
    o=none os=$CASE_INIT_SCREEN
  fi
}
owned() { in_owned=1; owner 1; in_owned=0; [ "$o" = main ] || exit 16; }
sleep() {
  if [ "$escaped" = 0 ]; then pre_polls=$((pre_polls + 1)); else polls=$((polls + 1)); fi
  printf '%s\n' "$1" >>"$CASE_SLEEPS"
}
herdr() { printf '%s\n' "$*" >>"$CASE_LOG"; escaped=$((escaped + 1)); }
tmux() { printf '%s\n' "$*" >>"$CASE_LOG"; escaped=$((escaped + 1)); }
`
				c := exec.Command("sh", "-c", stubs+gate+tailCall)
				c.Env = append(os.Environ(),
					"mode="+mode,
					"CASE_GATE="+gateName,
					"CASE_WANT_FILE="+wantFile,
					"CASE_INIT_OWNER="+initOwner,
					"CASE_INIT_STATE="+initState,
					"CASE_INIT_SCREEN="+initScreen,
					"CASE_PRE_FLIP_AT_READ="+strconv.Itoa(tc.preFlipAtRead),
					"CASE_PRE_FLIP_AT="+strconv.Itoa(tc.preFlipAt),
					"CASE_PRE_OWNER="+tc.preOwner,
					"CASE_PRE_SCREEN="+tc.preScreen,
					"CASE_PRE_STATE="+tc.preState,
					"CASE_PRE_WHY="+tc.preWhy,
					"CASE_PRE_FRONT_FAIL_AT="+strconv.Itoa(tc.preFrontFailAt),
					"CASE_PRE_PANE_MOVED_AT="+strconv.Itoa(tc.prePaneMovedAt),
					"CASE_FLIP_AT="+strconv.Itoa(tc.flipAt),
					"CASE_FRONT_FAILS_AT="+strconv.Itoa(tc.frontFailAt),
					"CASE_STATUS_AT="+strconv.Itoa(tc.statusAt),
					"CASE_STATUS_AT_STATE="+tc.statusAtState,
					"CASE_STATUS_AT_WHY="+tc.statusAtWhy,
					"CASE_EMPTY_STATE_AT="+strconv.Itoa(tc.emptyStateAt),
					"CASE_EMPTY_STATE_KEEP="+fmt.Sprint(tc.emptyStateKeep),
					"CASE_DATE_STEP="+strconv.Itoa(tc.dateStepPerPoll),
					"CASE_NEXT_OWNER="+tc.nextOwner,
					"CASE_NEXT_STATE="+tc.nextState,
					"CASE_NEXT_WHY="+tc.nextWhy,
					"CASE_NEXT_SCREEN="+tc.nextScreen,
					"CASE_SECOND_B1="+tc.secondB1,
					"CASE_SECOND_OWNER="+tc.secondOwner,
					"CASE_SECOND_SCREEN="+tc.secondScreen,
					"CASE_LOG="+keysLog,
					"CASE_SLEEPS="+sleepsLog,
					"CASE_PRE_READS="+preReadsLog,
				)
				out, err := c.CombinedOutput()
				code := 0
				if err != nil {
					var ee *exec.ExitError
					if !errors.As(err, &ee) {
						t.Fatal(err)
					}
					code = ee.ExitCode()
				}
				keysBytes, _ := os.ReadFile(keysLog)
				sleepsBytes, _ := os.ReadFile(sleepsLog)
				preReadsBytes, _ := os.ReadFile(preReadsLog)
				gotEscapes := strings.Count(string(keysBytes), "\n")
				gotSleeps := strings.Count(string(sleepsBytes), "\n")
				gotPreReads := strings.Count(string(preReadsBytes), "\n")
				if code != tc.wantExit || gotEscapes != tc.wantEscapes || gotSleeps != tc.wantSleeps {
					t.Fatalf("got (exit=%d escapes=%d sleeps=%d preReads=%d out=%q keys=%q), want (exit=%d escapes=%d sleeps=%d)",
						code, gotEscapes, gotSleeps, gotPreReads, string(out), string(keysBytes),
						tc.wantExit, tc.wantEscapes, tc.wantSleeps)
				}
				if tc.wantPreReads > 0 && gotPreReads != tc.wantPreReads {
					t.Fatalf("pre-Escape owner reads = %d, want %d", gotPreReads, tc.wantPreReads)
				}
				if tc.wantGTaken != "" && string(out) != tc.wantGTaken {
					t.Fatalf("stdout = %q, want %q", string(out), tc.wantGTaken)
				}
			})
		}
	}
}

// TestPaletteBoxOKUTF8CharCountAllAwks runs the exact palette_box_ok shell
// function from convoGated across gawk, mawk, and busybox awk to verify UTF-8
// character counting (not byte counting) and strict greyed-hint matching.
func TestPaletteBoxOKUTF8CharCountAllAwks(t *testing.T) {
	cmd := convoGatedCommand("free", "herdr", "", "p1", "sock", 1, 1, sidA, 6, nil, 0)
	raw, err := exec.Command("sh", "-c", `sh() { printf '%s' "$2"; }; `+cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	start := strings.Index(script, "palette_box_ok() {")
	if start < 0 {
		t.Fatal("palette_box_ok not found")
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatal("palette_box_ok end not found")
	}
	fnBody := script[start : start+end+3]

	var awks []struct {
		name string
		shim string
	}
	for _, name := range []string{"gawk", "mawk", "busybox"} {
		bin, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if name == "busybox" {
			awks = append(awks, struct{ name, shim string }{"busybox-awk", fmt.Sprintf("#!/bin/sh\nexec %q awk \"$@\"\n", bin)})
		} else {
			awks = append(awks, struct{ name, shim string }{name, fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", bin)})
		}
	}
	if len(awks) == 0 {
		t.Skip("no gawk/mawk/busybox installed")
	}

	rule := "────────────────────────────────────────────────────────"
	boxScreen := func(content string) string {
		return rule + "\n❯ " + content + "\n" + rule + "\n  ⏵⏵ auto mode on\n"
	}
	hanziLong := "/compact " + strings.Repeat("汉", 240)

	cases := []struct {
		name   string
		want   string
		screen string
		ok     bool
	}{
		{"exact_match", "/compact", boxScreen("/compact"), true},
		{"bracket_hint", "/compact", boxScreen("/compact [instructions]"), true},
		{"angle_hint", "/model", boxScreen("/model <name>"), true},
		{"user_appended_rejected", "/compact", boxScreen("/compact focus on other topic"), false},
		{"hanzi_67_201bytes_rejected", hanziLong, boxScreen(strings.Repeat("汉", 67)), false},
		{"hanzi_199_597bytes_rejected", hanziLong, boxScreen(strings.Repeat("汉", 199)), false},
		{"hanzi_200_600bytes_accepted", hanziLong, boxScreen(strings.Repeat("汉", 200)), true},
	}

	for _, a := range awks {
		t.Run(a.name, func(t *testing.T) {
			shimDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(shimDir, "awk"), []byte(a.shim), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					wantFile := filepath.Join(t.TempDir(), "want")
					if err := os.WriteFile(wantFile, []byte(tc.want), 0o600); err != nil {
						t.Fatal(err)
					}
					c := exec.Command("sh", "-c", fnBody+"\nf=$CASE_WANT_FILE\nos=$CASE_SCREEN\npalette_box_ok\n")
					c.Env = append(os.Environ(),
						"PATH="+shimDir+":"+os.Getenv("PATH"),
						"CASE_WANT_FILE="+wantFile,
						"CASE_SCREEN="+tc.screen,
					)
					out, err := c.CombinedOutput()
					gotOK := err == nil
					if gotOK != tc.ok {
						t.Fatalf("%s/%s: got ok=%v (err=%v out=%q), want %v", a.name, tc.name, gotOK, err, string(out), tc.ok)
					}
				})
			}
		})
	}
}
