package convo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadAskDraftCap(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ask-draft", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func loadAskDraftToolInput(t *testing.T, name string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ask-draft", name))
	if err != nil {
		t.Fatalf("read script %s: %v", name, err)
	}
	var items []struct {
		Tool  string          `json:"tool"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(b, &items); err != nil || len(items) == 0 {
		t.Fatalf("parse script %s: %v", name, err)
	}
	return items[0].Input
}

func TestAskDraftParsingAndLogBinding(t *testing.T) {
	singleIn := loadAskDraftToolInput(t, "s-single.json")
	multiIn := loadAskDraftToolInput(t, "s-multi.json")
	tabsIn := loadAskDraftToolInput(t, "s-tabs.json")

	longDraft := "allow everyone who can talk to the agent to create scheduled tasks, but log every task with its creator so the owner can review and remove them later from the dashboard"

	cases := []struct {
		file      string
		wantOwn   int
		wantDraft string
		input     json.RawMessage
	}{
		{"old-0.txt", 3, "", singleIn},
		{"old-3.txt", 3, "allow everyone who can talk to the agent to create tasks", singleIn},
		{"old-5.txt", 3, "allow everyone who can talk to the agent to create tasks", singleIn},
		{"single-0.txt", 3, "", singleIn},
		{"single-3.txt", 3, "allow everyone who can talk to the agent to create tasks", singleIn},
		// New style with cursor moved off draft row: screen-only must not guess,
		// while log-assisted matching still succeeds.
		{"single-5.txt", 0, "", singleIn},
		{"wrap-3.txt", 3, longDraft, singleIn},
		{"oldwrap-3.txt", 3, longDraft, singleIn},
		{"multi-0.txt", 3, "", multiIn},
		{"multi-3.txt", 3, "audit log", multiIn},
		{"multi-4.txt", 3, "audit log", multiIn},
		{"oldmulti-0.txt", 3, "", multiIn},
		{"oldmulti-3.txt", 3, "audit log", multiIn},
		{"oldmulti-4.txt", 3, "audit log", multiIn},
		{"tabs-0.txt", 3, "", tabsIn},
		{"tabs-3.txt", 3, "allow everyone", tabsIn},
		{"tabs-4.txt", 0, "", tabsIn},
		{"oldtabs-0.txt", 3, "", tabsIn},
		{"oldtabs-3.txt", 3, "allow everyone", tabsIn},
		{"digit-3.txt", 3, "abc", singleIn},
		{"digit-4.txt", 3, "abc1", singleIn},
		{"digit-5.txt", 3, "", singleIn},
		{"olddigit-3.txt", 3, "abc", singleIn},
		{"olddigit-4.txt", 3, "abc1", singleIn},
		{"olddigit-5.txt", 3, "", singleIn},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.file, func(t *testing.T) {
			raw := loadAskDraftCap(t, tc.file)
			sem, ok := ParseClaudePromptSemantic(raw)
			if !ok || sem == nil {
				t.Fatalf("ParseClaudePromptSemantic(%s) failed", tc.file)
			}
			if sem.Kind != PromptKindClaudeAsk {
				t.Fatalf("Kind = %q, want %q", sem.Kind, PromptKindClaudeAsk)
			}
			if sem.OwnNumber != tc.wantOwn {
				t.Fatalf("OwnNumber = %d, want %d", sem.OwnNumber, tc.wantOwn)
			}
			if sem.OwnDraft != tc.wantDraft {
				t.Fatalf("OwnDraft = %q, want %q", sem.OwnDraft, tc.wantDraft)
			}
			if !ClaudeToolInputMatchesPromptVersion("AskUserQuestion", tc.input, "", "2.1.347", sem) {
				t.Fatalf("ClaudeToolInputMatchesPromptVersion(%s) = false, want true", tc.file)
			}
		})
	}
}

func TestAskDraftCounterExampleRealThirdOption(t *testing.T) {
	real3Screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────",
		"  Ask · Mode",
		"",
		"  Which mode should we enable?",
		"  ❯ 1. strict",
		"       Block all unknown callers.",
		"    2. warn",
		"       Log warnings only.",
		"    3. off",
		"",
		"  ↑/↓ to navigate · enter to select · esc to cancel",
	}, "\n")

	sem, ok := ParseClaudePromptSemantic(real3Screen)
	if !ok || sem == nil {
		t.Fatal("ParseClaudePromptSemantic failed on 3-option prompt")
	}
	if sem.OwnNumber != 0 || sem.OwnDraft != "" {
		t.Fatalf("real 3rd option without desc must not be misidentified as draft: own=%d draft=%q", sem.OwnNumber, sem.OwnDraft)
	}
	in3 := json.RawMessage(`{"questions":[{"header":"Mode","question":"Which mode should we enable?","multiSelect":false,"options":[{"label":"strict","description":"Block all unknown callers."},{"label":"warn","description":"Log warnings only."},{"label":"off"}]}]}`)
	if !ClaudeToolInputMatchesPromptVersion("AskUserQuestion", in3, "", "2.1.347", sem) {
		t.Fatal("log with 3 real options (3rd without desc) must match")
	}
}

func TestAskDraftBlocksDigitWhenCursorOnDraftRow(t *testing.T) {
	for _, file := range []string{"digit-3.txt", "digit-4.txt", "olddigit-3.txt", "olddigit-4.txt", "single-3.txt", "old-3.txt", "multi-3.txt", "oldmulti-3.txt"} {
		file := file
		t.Run(file, func(t *testing.T) {
			raw := loadAskDraftCap(t, file)
			if _, err := ResolveMenuDigitTarget("claude", raw, []string{"1"}, "none (Recommended)"); !errors.Is(err, ErrMenuUnreadable) {
				t.Fatalf("ResolveMenuDigitTarget(%s, 1) err = %v, want ErrMenuUnreadable", file, err)
			}
			if _, err := ResolveMenuDigitTargetFromScreen("claude", raw, []string{"1"}); !errors.Is(err, ErrMenuUnreadable) {
				t.Fatalf("ResolveMenuDigitTargetFromScreen(%s, 1) err = %v, want ErrMenuUnreadable", file, err)
			}
			sem, ok := ParseClaudePromptSemantic(raw)
			if !ok {
				t.Fatalf("ParseClaudePromptSemantic(%s) failed", file)
			}
			if _, err := ResolveSemanticDigitTarget(sem, []string{"1"}, "none (Recommended)"); !errors.Is(err, ErrMenuUnreadable) {
				t.Fatalf("ResolveSemanticDigitTarget(%s, 1) err = %v, want ErrMenuUnreadable", file, err)
			}
			sent := false
			_, err := StepSemanticKey(
				context.Background(),
				sem,
				"1",
				nil,
				func(context.Context) (string, error) { return raw, nil },
				func(context.Context) error { sent = true; return nil },
			)
			if !errors.Is(err, ErrPromptStateChanged) {
				t.Fatalf("StepSemanticKey(%s, 1) err = %v, want ErrPromptStateChanged", file, err)
			}
			if sent {
				t.Fatalf("StepSemanticKey(%s, 1) sent digit key while cursor was on draft row", file)
			}
		})
	}
}

func TestAskDraftStepSemanticKeyCtrlU(t *testing.T) {
	oldSched := SemanticStepPollSchedule
	SemanticStepPollSchedule = []time.Duration{0}
	defer func() { SemanticStepPollSchedule = oldSched }()

	for _, pair := range [][2]string{
		{"digit-4.txt", "digit-5.txt"},
		{"olddigit-4.txt", "olddigit-5.txt"},
	} {
		before := loadAskDraftCap(t, pair[0])
		after := loadAskDraftCap(t, pair[1])
		curSem, ok := ParseClaudePromptSemantic(before)
		if !ok {
			t.Fatalf("parse %s failed", pair[0])
		}
		live := before
		var sentKeys []string
		nextSem, err := StepSemanticKey(
			context.Background(),
			curSem,
			"ctrl+u",
			nil,
			func(context.Context) (string, error) { return live, nil },
			func(context.Context) error {
				sentKeys = append(sentKeys, "ctrl+u")
				live = after
				return nil
			},
		)
		if err != nil {
			t.Fatalf("StepSemanticKey(%s, ctrl+u) err = %v", pair[0], err)
		}
		if len(sentKeys) != 1 || nextSem == nil || nextSem.OwnNumber != 3 || nextSem.OwnDraft != "" {
			t.Fatalf("after ctrl+u: sent=%v nextSem=%+v", sentKeys, nextSem)
		}
	}

	// Refuses ctrl+u when cursor is NOT on the own row (e.g. old-5 has cursor on row 1).
	old5 := loadAskDraftCap(t, "old-5.txt")
	sem5, ok := ParseClaudePromptSemantic(old5)
	if !ok {
		t.Fatal("parse old-5 failed")
	}
	sent := false
	_, err := StepSemanticKey(
		context.Background(),
		sem5,
		"ctrl+u",
		nil,
		func(context.Context) (string, error) { return old5, nil },
		func(context.Context) error { sent = true; return nil },
	)
	if !errors.Is(err, ErrPromptStateChanged) || sent {
		t.Fatalf("ctrl+u off own row: err=%v sent=%v, want ErrPromptStateChanged and sent=false", err, sent)
	}
}

func TestAskDraftR2WrappedJoinSpaceToggleAndCheckboxDraft(t *testing.T) {
	// R2-5: Long URL filling line width joins without space; CJK+Latin non-full keeps space.
	url := "https://example.com/deployments/2026/12/15/very-long-release-artifact-name-without-any-spaces/v2.1.347-alpha"
	line1 := url[:75]
	line2 := url[75:]
	urlScreen := strings.Join([]string{
		strings.Repeat("─", 80),
		"  Ask · Endpoint",
		"",
		"  Which URL should we use?",
		"    1. Prod",
		"       Production cluster",
		"    2. Staging",
		"       Staging cluster",
		"  ❯ 3. " + line1,
		"       " + line2,
		"",
		"  ↑/↓ to navigate · enter to submit · ctrl+g to edit in Vim · esc to cancel",
	}, "\n")
	semURL, ok := ParseClaudePromptSemantic(urlScreen)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(urlScreen) failed")
	}
	if semURL.OwnNumber != 3 || semURL.OwnDraft != url {
		t.Fatalf("urlScreen: own=(%d, %q), want (3, %q)", semURL.OwnNumber, semURL.OwnDraft, url)
	}

	cjkLatinScreen := strings.Join([]string{
		strings.Repeat("─", 80),
		"  Ask · Note",
		"",
		"  Add a note?",
		"    1. Yes",
		"    2. No",
		"  ❯ 3. 请确认以下内容",
		"       hello world",
		"",
		"  ↑/↓ to navigate · enter to submit · ctrl+g to edit in Vim · esc to cancel",
	}, "\n")
	semCL, ok := ParseClaudePromptSemantic(cjkLatinScreen)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(cjkLatinScreen) failed")
	}
	if semCL.OwnNumber != 3 || semCL.OwnDraft != "请确认以下内容 hello world" {
		t.Fatalf("cjkLatinScreen: own=(%d, %q), want (3, %q)", semCL.OwnNumber, semCL.OwnDraft, "请确认以下内容 hello world")
	}

	// R2-8: ask-multiselect-space-toggle.txt with option 3 ticked must NOT be own.
	spaceRaw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "ask-multiselect-space-toggle.txt"))
	if err != nil {
		t.Fatalf("read space-toggle fixture: %v", err)
	}
	ticked3 := strings.Replace(string(spaceRaw), "  3. [ ] Telemetry", "  3. [✔] Telemetry", 1)
	semST, ok := ParseClaudePromptSemantic(ticked3)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(ticked3) failed")
	}
	if semST.OwnNumber != 0 || semST.OwnDraft != "" {
		t.Fatalf("space-toggle ticked 3: own=(%d, %q), want (0, \"\")", semST.OwnNumber, semST.OwnDraft)
	}
	pmST, ok := ParseChoiceMenuFor("claude", ticked3)
	if !ok {
		t.Fatal("ParseChoiceMenuFor(ticked3) failed")
	}
	if pmST.OwnNumber != 0 || pmST.OwnDraft != "" {
		t.Fatalf("ParsedMenu space-toggle ticked 3: own=(%d, %q), want (0, \"\")", pmST.OwnNumber, pmST.OwnDraft)
	}

	// R2-10: Single-select draft starting with "[ ] " stays non-checkbox and preserves "[ ] ".
	s3 := loadAskDraftCap(t, "single-3.txt")
	cbDraft := strings.Replace(s3, "allow everyone who can talk to the agent to create tasks", "[ ] checklist item", 1)
	semCB, ok := ParseClaudePromptSemantic(cbDraft)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(cbDraft) failed")
	}
	if semCB.OwnNumber != 3 || semCB.OwnDraft != "[ ] checklist item" {
		t.Fatalf("cbDraft: own=(%d, %q), want (3, %q)", semCB.OwnNumber, semCB.OwnDraft, "[ ] checklist item")
	}
	for _, o := range semCB.Options {
		if o.Checkbox {
			t.Fatalf("cbDraft must not be parsed as checkbox multi-select: %+v", semCB.Options)
		}
	}
}

func TestAskDraftValidClearKeys(t *testing.T) {
	valid := [][]string{
		{"ctrl+u"},
		{"C-u"},
		{"ctrl+e", "ctrl+u"},
		{"C-e", "C-u", "C-u", "C-u"},
		{"ctrl+e", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u"},
	}
	for _, ks := range valid {
		if !KeysHaveOwnDraftClear(ks) || !IsValidOwnDraftClearKeys(ks) {
			t.Errorf("keys %v: have=%v valid=%v, want true/true", ks, KeysHaveOwnDraftClear(ks), IsValidOwnDraftClearKeys(ks))
		}
	}
	invalid := [][]string{
		{"ctrl+e"},
		{"C-e"},
		{"ctrl+u", "ctrl+e"},
		{"ctrl+e", "ctrl+e", "ctrl+u"},
		{"ctrl+e", "ctrl+u", "enter"},
		{"down", "ctrl+u"},
		{"ctrl+e", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u"},
	}
	for _, ks := range invalid {
		if !KeysHaveOwnDraftClear(ks) || IsValidOwnDraftClearKeys(ks) {
			t.Errorf("keys %v: have=%v valid=%v, want true/false", ks, KeysHaveOwnDraftClear(ks), IsValidOwnDraftClearKeys(ks))
		}
	}
	if KeysHaveOwnDraftClear([]string{"down", "enter"}) {
		t.Errorf("down+enter must not be flagged as own draft clear")
	}
}

func TestAskDraftStepSemanticKeyCtrlEAndWrappedCtrlU(t *testing.T) {
	oldSched := SemanticStepPollSchedule
	SemanticStepPollSchedule = []time.Duration{0}
	defer func() { SemanticStepPollSchedule = oldSched }()

	mkScreen := func(draftLines []string, cursorOnOwn bool) string {
		c1, c3 := "  ", "❯ "
		if !cursorOnOwn {
			c1, c3 = "❯ ", "  "
		}
		lines := []string{
			strings.Repeat("─", 60),
			"Ask · Members",
			"",
			"│ Once enabled, how far may ordinary members go?",
			"",
			c1 + "1. none (Recommended)",
			"     Only the owner can create scheduled tasks.",
			"  2. propose",
			"     Members may propose; the owner confirms with a code.",
		}
		if len(draftLines) == 0 {
			lines = append(lines, c3+"3. Type something else")
		} else {
			lines = append(lines, c3+"3. "+draftLines[0])
			for _, cont := range draftLines[1:] {
				lines = append(lines, "     "+cont)
			}
		}
		lines = append(lines, "", "Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel")
		return strings.Join(lines, "\n")
	}

	s3 := mkScreen([]string{"first line of wrapped draft", "second line of wrapped draft", "third line of wrapped draft"}, true)
	s2 := mkScreen([]string{"first line of wrapped draft", "second line of wrapped draft"}, true)
	s1 := mkScreen([]string{"first line of wrapped draft"}, true)
	s0 := mkScreen(nil, true)
	sUserTyped := mkScreen([]string{"first line of wrapped draft", "second line of wrapped draft", "third line of wrapped draft EXTRA"}, true)
	sOff := mkScreen([]string{"first line"}, false)

	// 1. ctrl+e on own row succeeds even though screen text is unchanged.
	sem, ok := ParseClaudePromptSemantic(s3)
	if !ok {
		t.Fatal("parse s3 failed")
	}
	live := s3
	nextSem, err := StepSemanticKey(context.Background(), sem, "ctrl+e", nil,
		func(context.Context) (string, error) { return live, nil },
		func(context.Context) error { return nil },
	)
	if err != nil || nextSem == nil {
		t.Fatalf("StepSemanticKey(ctrl+e) = (%+v, %v), want nil err", nextSem, err)
	}

	// 2. Line-by-line ctrl+u: 3 lines -> 2 -> 1 -> empty -> extra no-op ctrl+u.
	cur := nextSem
	transitions := []string{s2, s1, s0, s0}
	for i, after := range transitions {
		cur, err = StepSemanticKey(context.Background(), cur, "ctrl+u", nil,
			func(context.Context) (string, error) { return live, nil },
			func(context.Context) error { live = after; return nil },
		)
		if err != nil || cur == nil {
			t.Fatalf("ctrl+u step %d failed: err=%v cur=%+v", i+1, err, cur)
		}
	}
	if cur.OwnDraft != "" {
		t.Fatalf("after clearing all lines, OwnDraft = %q, want empty", cur.OwnDraft)
	}

	// 3. ctrl+e off own row MUST refuse with ErrPromptStateChanged and 0 sends.
	semOff, ok := ParseClaudePromptSemantic(sOff)
	if !ok {
		t.Fatal("parse sOff failed")
	}
	sent := false
	if _, err := StepSemanticKey(context.Background(), semOff, "ctrl+e", nil,
		func(context.Context) (string, error) { return sOff, nil },
		func(context.Context) error { sent = true; return nil },
	); !errors.Is(err, ErrPromptStateChanged) || sent {
		t.Fatalf("ctrl+e off own row: err=%v sent=%v, want ErrPromptStateChanged and sent=false", err, sent)
	}

	// 4. ctrl+u when user typed extra text (draft grew instead of shortening) -> ErrStepNotApplied.
	live = s3
	if _, err := StepSemanticKey(context.Background(), sem, "ctrl+u", nil,
		func(context.Context) (string, error) { return live, nil },
		func(context.Context) error { live = sUserTyped; return nil },
	); !errors.Is(err, ErrStepNotApplied) {
		t.Fatalf("ctrl+u when draft grew: err=%v, want ErrStepNotApplied", err)
	}
}
