package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// fakePicker stands in for Claude Code's /model picker: what each step does
// to it, and the screen after.
type fakePicker struct {
	models  []string
	current int  // the session's model (index in models; 0 is Default)
	cursor  int  // (index)
	open    bool // the picker shows
	asking  bool // "Switch model?" shows
	history bool // the session has turns: "s" asks first
	pressed []string
	saved   bool // the default of new sessions was changed (a digit, Enter on the picker, /model NAME)
	session string
	said    []string // the thread above the input ("Set model to …", words quoted)
	draft   string   // in its input
	greyed  bool     // (the draft is the suggestion it greys in: typing replaces it)
	busy    bool
}

func (f *fakePicker) screen() string {
	var b strings.Builder
	for _, l := range f.said {
		b.WriteString(l + "\n")
	}
	if f.busy {
		b.WriteString("✻ Crunching… (12s · esc to interrupt)\n")
	}
	b.WriteString("────────────────────────\n❯ " + f.draft + "\n────────────────────────\n  Opus 5.5·H │ Ctx 0\n")
	if f.open && !f.asking { // (its question takes the picker's place)
		b.WriteString("   Select model\n   Switch between Claude models. Your pick becomes the default for new sessions.\n")
		for i, m := range f.models {
			mark, check := "  ", ""
			if i == f.cursor {
				mark = "❯ "
			}
			if i == f.current {
				check = " ✔"
			}
			fmt.Fprintf(&b, "   %s%d.  %s%s             For some tasks\n", mark, i+1, m, check)
		}
		b.WriteString("   Enter to set as default · s to use this session only · Esc to cancel\n")
	}
	if f.asking {
		b.WriteString("   Switch model?\n   ❯ 1. Yes, switch to " + f.models[f.cursor] + "\n     2. No, go back\n")
	}
	return b.String()
}

func (f *fakePicker) step(keys []string, text string, read int) (string, error) {
	for _, k := range keys {
		if _, ok := modelKeys[k]; !ok {
			return "", fmt.Errorf("key not of the set: %q", k)
		}
		f.pressed = append(f.pressed, k)
		switch {
		case f.asking && k == "yes":
			f.asking, f.open, f.current, f.session = false, false, f.cursor, f.models[f.cursor]
			f.said = append(f.said, "  ⎿  Set model to "+f.session+" for this session only")
		case f.asking && k == "esc":
			f.asking = false
		case f.open && k == "down" && f.cursor < len(f.models)-1:
			f.cursor++
		case f.open && k == "up" && f.cursor > 0:
			f.cursor--
		case f.open && k == "this":
			if f.history {
				f.asking = true
			} else {
				f.open, f.current, f.session = false, f.cursor, f.models[f.cursor]
				f.said = append(f.said, "  ⎿  Set model to "+f.session+" for this session only")
			}
		case f.open && k == "yes":
			f.saved = true
		case f.open && k == "esc":
			f.open = false
		}
	}
	if text != "" {
		f.pressed = append(f.pressed, "text:"+text)
		if f.greyed {
			f.draft, f.greyed = "", false
		}
		switch {
		case f.open:
			f.saved = true // (Enter on the picker, after the text: the default saved)
		case strings.TrimSpace(f.draft+text) == "/model":
			f.open, f.cursor, f.draft = true, f.current, ""
		default:
			f.saved = f.saved || strings.HasPrefix(strings.TrimSpace(f.draft+text), "/model ")
			f.draft = ""
		}
	}
	return f.screen(), nil
}

func newFake(history bool) *fakePicker {
	return &fakePicker{models: []string{"Default (recommended)", "Opus 5.5", "Fable 5.1", "Sonnet 5.5", "Haiku 5.5"}, current: 1, history: history}
}

func TestModelFlowLists(t *testing.T) {
	f := newFake(false)
	opts, err := modelFlow(f.step, f.step, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, o := range opts {
		labels = append(labels, o.Label)
	}
	if strings.Join(labels, ",") != "Opus 5.5,Fable 5.1,Sonnet 5.5,Haiku 5.5" || !opts[0].Current {
		t.Fatalf("listed %v (%+v)", labels, opts)
	}
	if f.open || f.saved {
		t.Fatalf("left open %v, saved %v", f.open, f.saved)
	}
}

func TestModelFlowSwitches(t *testing.T) {
	for _, history := range []bool{false, true} {
		for _, target := range []string{"Haiku 5.5", "Opus 5.5", "Fable 5.1"} {
			f := newFake(history)
			f.current, f.cursor = 3, 3 // (Sonnet now: up as well as down)
			if _, err := modelFlow(f.step, f.step, target, ""); err != nil {
				t.Fatalf("%v %s: %v", history, target, err)
			}
			if f.session != target || f.saved || f.open || f.asking {
				t.Errorf("%v %s: session %q saved %v open %v asking %v (%v)", history, target, f.session, f.saved, f.open, f.asking, f.pressed)
			}
			for _, k := range f.pressed {
				if k == "yes" && !history {
					t.Errorf("Enter pressed with no question: %v", f.pressed)
				}
			}
		}
	}
}

// Not in the picker (or Default): nothing taken, the picker closed.
func TestModelFlowRefuses(t *testing.T) {
	for _, target := range []string{"Default (recommended)", "GPT-6", ""} {
		if target == "" {
			continue
		}
		f := newFake(true)
		if _, err := modelFlow(f.step, f.step, target, ""); !errors.Is(err, errNoModel) {
			t.Errorf("%q: %v", target, err)
		}
		if f.open || f.saved || f.session != "" {
			t.Errorf("%q: open %v saved %v session %q", target, f.open, f.saved, f.session)
		}
	}
	// The picker not showing (busy, another program): Escape, nothing more.
	f := newFake(false)
	none := func(keys []string, text string, read int) (string, error) {
		f.pressed = append(f.pressed, strings.Join(keys, "+")+"|"+text)
		return "$ ", nil
	}
	if _, err := modelFlow(none, none, "Haiku 5.5", ""); !errors.Is(err, errScreen) {
		t.Fatalf("no input on the screen: %v", err)
	}
	if got := strings.Join(f.pressed, " "); got != "|" {
		t.Fatalf("pressed %q", got)
	}
}

// What review 234 found: none of these presses a key that could save the
// default, nor says it switched when it is not known.
func TestModelFlowCareful(t *testing.T) {
	// The picker left open: closed with Escape first, then opened anew.
	f := newFake(true)
	f.open, f.cursor = true, 3
	if _, err := modelFlow(f.step, f.step, "Haiku 5.5", ""); err != nil || f.saved || f.session != "Haiku 5.5" {
		t.Errorf("picker left open: %v saved %v session %q %v", err, f.saved, f.session, f.pressed)
	}
	// Its question left open too.
	f = newFake(true)
	f.open, f.asking, f.cursor = true, true, 2
	if _, err := modelFlow(f.step, f.step, "Haiku 5.5", ""); err != nil || f.saved || f.session != "Haiku 5.5" {
		t.Errorf("question left open: %v saved %v session %q %v", err, f.saved, f.session, f.pressed)
	}
	// Words of the thread like its question, the picker still up after "s": no Enter.
	f = newFake(false)
	f.said = []string{"● Switch model?", "  ❯ 1. Yes, switch to Haiku 5.5"}
	stuck := func(keys []string, text string, read int) (string, error) {
		scr, err := f.step(keys, text, read)
		if len(keys) == 1 && keys[0] == "this" { // (it does not take "s")
			f.open, f.session, f.current = true, "", 1
			f.said = f.said[:2]
			return f.screen(), err
		}
		return scr, err
	}
	if _, err := modelFlow(stuck, f.step, "Haiku 5.5", ""); !errors.Is(err, errNotTaken) || f.saved {
		t.Errorf("quoted question: %v saved %v %v", err, f.saved, f.pressed)
	}
	for _, k := range f.pressed {
		if k == "yes" {
			t.Errorf("Enter pressed: %v", f.pressed)
		}
	}
	// Text in its input, or at work: nothing pressed at all.
	for name, set := range map[string]func(*fakePicker){"draft": func(f *fakePicker) { f.draft = "half a thought" }, "busy": func(f *fakePicker) { f.busy = true }} {
		f := newFake(false)
		set(f)
		_, err := modelFlow(f.step, f.step, "Haiku 5.5", "")
		if err == nil || len(f.pressed) != 0 {
			t.Errorf("%s: %v, pressed %v", name, err, f.pressed)
		}
	}
	// Its greyed suggestion in the input (as a read with colours found it):
	// no draft — switched; the read with colours made only when the box shows
	// words. The same words found typed by then (Tab took the suggestion,
	// say: the read with colours finds no greyed box), words typed past it,
	// or before it: refused. (11-04: a suggestion stopped every switch;
	// review of 9eedda3: decided on the read with colours itself.)
	grey := func(s string, n *int) func() string { return func() string { *n++; return s } }
	var looks int
	f = newFake(false)
	if _, err := modelFlow(f.step, f.step, "Haiku 5.5", "", grey("commit and push", &looks)); err != nil || looks != 0 {
		t.Errorf("empty box: %v, read with colours %d times", err, looks)
	}
	f = newFake(false)
	f.draft, f.greyed = "commit and push", true
	if _, err := modelFlow(f.step, f.step, "Haiku 5.5", "", grey("commit and push", &looks)); err != nil || f.session != "Haiku 5.5" || looks != 1 {
		t.Errorf("suggestion: %v, session %q, looks %d, pressed %v", err, f.session, looks, f.pressed)
	}
	for name, c := range map[string]struct{ draft, grey string }{
		"taken with Tab since (none greyed now)": {"commit and push", ""},
		"typed past it":                          {"commit and push now", "commit and push"},
		"typed, its first words":                 {"commit", "commit and push"},
	} {
		f = newFake(false)
		f.draft = c.draft
		if _, err := modelFlow(f.step, f.step, "Haiku 5.5", "", grey(c.grey, &looks)); !errors.Is(err, errDraft) || len(f.pressed) != 0 {
			t.Errorf("%s: %v, pressed %v", name, err, f.pressed)
		}
	}
	// A suggestion wrapped in a narrow pane: its lines down to the rule.
	wrapped := "● done\n────────────────────────\n❯ run the tests and\n  fix what fails\n────────────────────────\n  Opus 5.5·H │ Ctx 0\n"
	if err := idleInput(wrapped, func() string { return "run the tests and fix what fails" }); err != nil {
		t.Errorf("wrapped suggestion: %v", err)
	}
	if err := idleInput(wrapped, func() string { return "" }); !errors.Is(err, errDraft) {
		t.Errorf("wrapped words typed: %v", err)
	}
	// A draft with a line of dashes in it (after a blank line): not the box's
	// foot — that is the rule over it again, to the letter. (Review of 4b4dddd.)
	dashes := "● done\n────────────────────────\n❯ \n  \n  ────────\n  not sent yet\n────────────────────────\n  Opus 5.5·H │ Ctx 0\n"
	if err := idleInput(dashes, func() string { return "" }); !errors.Is(err, errDraft) {
		t.Errorf("draft with a line of dashes: %v", err)
	}
	// New lines only, over two lines: words typed, not an empty box.
	blank := "● done\n────────────────────────\n❯ \n  \n────────────────────────\n  Opus 5.5·H │ Ctx 0\n"
	if err := idleInput(blank, func() string { return "" }); !errors.Is(err, errDraft) {
		t.Errorf("new lines typed: %v", err)
	}
	// Its placeholder: one line (Claude Code cuts it short in a narrow pane:
	// as it drew it at 22 columns), greyed; words typed beginning so, on one
	// line or over two, a draft (review batch4).
	foot := "\x1b[39m  \x1b[1m\x1b[35mOpus 5.5\x1b[0;2m\x1b[38;5;246m·\x1b[0m\x1b[35mH\x1b[2m\x1b[38;5;246m │ \x1b[0m\x1b[38;5;246mCtx \x1b[32m…\x1b[39m\n  \x1b[38;5;220m⏵⏵ auto mode on\x1b[38;5;246m \x1b[39m"
	rule22 := strings.Repeat("─", 22)
	try22 := "● done\n\x1b[38;5;244m" + rule22 + "\n\x1b[39m❯\u00a0\x1b[2mTry \"edit <filepath…\n\x1b[0m\x1b[38;5;244m" + rule22 + "\n" + foot
	plain := func(s string) string { return sgr.ReplaceAllString(s, "") }
	if err := idleInput(plain(try22), func() string { return greyedIn(try22) }); err != nil {
		t.Errorf("placeholder, cut short: %v", err)
	}
	typedTry := strings.Replace(try22, "\x1b[2mTry \"edit <filepath…", "Try \"npm test\"", 1)
	if err := idleInput(plain(typedTry), func() string { return greyedIn(typedTry) }); !errors.Is(err, errDraft) {
		t.Errorf("draft beginning as the placeholder does: %v", err)
	}
	typedTry2 := strings.Replace(typedTry, "Try \"npm test\"\n", "Try \"npm test\"\n  then fix the errors\n", 1)
	if err := idleInput(plain(typedTry2), func() string { return greyedIn(typedTry2) }); !errors.Is(err, errDraft) {
		t.Errorf("draft beginning as the placeholder does, two lines: %v", err)
	}
	if got := suggestionOf(try22); got != "" {
		t.Errorf("the placeholder is no suggestion: %q", got)
	}
	// A renamed session in a narrow pane: no rule before its name at all (as
	// Claude Code drew it at 30 and 22 columns).
	for _, top := range []string{" 重命名后的一个很长的会话名… ─", " 重命名后的一个很长… ─"} {
		w := 30
		if strings.Contains(top, "很长…") {
			w = 22
		}
		scr := "● done\n\x1b[38;5;244m" + top + "\n\x1b[39m❯\u00a0\n\x1b[38;5;244m" + strings.Repeat("─", w) + "\n" + foot
		if err := idleInput(plain(scr), func() string { return greyedIn(scr) }); err != nil {
			t.Errorf("renamed, %d columns, empty: %v", w, err)
		}
		draft := strings.Replace(scr, "❯\u00a0\n", "❯\u00a0not sent yet\n  ──────────\n  more\n", 1)
		if err := idleInput(plain(draft), func() string { return greyedIn(draft) }); !errors.Is(err, errDraft) {
			t.Errorf("renamed, %d columns, a draft with dashes: %v", w, err)
		}
		sug := strings.Replace(scr, "❯\u00a0\n", "❯\u00a0\x1b[2mcommit and push\x1b[0m\n", 1)
		if err := idleInput(plain(sug), func() string { return greyedIn(sug) }); err != nil {
			t.Errorf("renamed, %d columns, a suggestion: %v", w, err)
		}
	}
	// A renamed session: its name on the box's top rule, the foot a rule
	// alone. Empty, and with a draft; a draft's dashes are still no foot.
	named := "● done\n──────────────────────── 重命名后的会话 ─\n❯ \n────────────────────────────────────\n  Opus 5.5·H │ Ctx 0\n"
	if err := idleInput(named); err != nil {
		t.Errorf("renamed, empty: %v", err)
	}
	if err := idleInput(strings.Replace(named, "❯ \n", "❯ not sent yet\n", 1)); !errors.Is(err, errDraft) {
		t.Errorf("renamed, a draft: %v", err)
	}
	if err := idleInput(strings.Replace(named, "❯ \n", "❯ \n  ────────────────────────────\n  not sent yet\n", 1), func() string { return "" }); !errors.Is(err, errDraft) {
		t.Errorf("renamed, a draft with dashes: %v", err)
	}
	// The picker gone, nothing said: not known (not "switched").
	f = newFake(false)
	silent := func(keys []string, text string, read int) (string, error) {
		f.step(keys, text, read)
		f.said = nil
		return f.screen(), nil
	}
	if _, err := modelFlow(silent, f.step, "Haiku 5.5", ""); !errors.Is(err, errUnsure) {
		t.Errorf("nothing said: %v", err)
	}
}

func TestParseModelPickerDefaultCurrentTransfer(t *testing.T) {
	scr := strings.Join([]string{
		"   Select model",
		"   Switch between Claude models. Your pick becomes the default for new sessions.",
		"   ❯ 1.  Default (recommended) ✔  Sonnet 5.5 · Best for everyday tasks",
		"     2.  Opus 5.5                 Most capable for complex work",
		"     3.  Sonnet 5.5               Everyday coding model",
		"     4.  Haiku 5.5                Fastest for quick answers",
		"   Enter to set as default · s to use this session only · Esc to cancel",
	}, "\n")
	pk := parseModelPicker(scr)
	if !pk.ok {
		t.Fatalf("parseModelPicker failed")
	}
	opts := pk.offered()
	if len(opts) != 3 {
		t.Fatalf("offered len = %d, want 3: %+v", len(opts), opts)
	}
	if opts[0].Current || !opts[1].Current || opts[1].Label != "Sonnet 5.5" || opts[2].Current {
		t.Fatalf("expected Sonnet 5.5 to inherit Current=true from Default row, got %+v", opts)
	}
}
