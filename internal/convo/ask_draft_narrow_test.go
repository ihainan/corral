package convo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadNarrowFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ask-draft-narrow", name))
	if err != nil {
		t.Fatalf("read narrow fixture %s: %v", name, err)
	}
	return string(b)
}

func TestAskDraftNarrowCorpusGoParity(t *testing.T) {
	dir := filepath.Join("testdata", "ask-draft-narrow")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	if len(entries) < 150 {
		t.Fatalf("expected >= 150 narrow fixtures, got %d", len(entries))
	}

	const wantLong347 = "abc all members of the platform team may create scheduled tasks themselves but the owner must be told by message within one working day and may stop any task at once"
	const wantLong335 = "all members of the platform team may create scheduled tasks themselves but the owner must be told by message within one working day and may stop any task at onceabc"

	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".txt") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			raw := loadNarrowFixture(t, name)
			is347 := strings.HasPrefix(name, "2.1.347-")
			isMulti := strings.Contains(name, "-multi-")

			sem, ok := ParseClaudePromptSemantic(raw)
			if !ok {
				t.Fatalf("ParseClaudePromptSemantic(%s) failed", name)
			}
			if sem.Kind != PromptKindClaudeAsk {
				t.Fatalf("sem.Kind = %q, want %q", sem.Kind, PromptKindClaudeAsk)
			}

			pm, pmOK := ParseChoiceMenuFor("claude", raw)
			if !pmOK {
				t.Fatalf("ParseChoiceMenuFor(claude, %s) failed", name)
			}

			// Check cursor position & IsSemanticCursorOnOwnRow by state name.
			var selOpt PromptOption
			if sem.SelectedIndex >= 0 && sem.SelectedIndex < len(sem.Options) {
				selOpt = sem.Options[sem.SelectedIndex]
			}
			switch {
			case strings.Contains(name, "-0-open"):
				if selOpt.Number != 1 || IsSemanticCursorOnOwnRow(sem) {
					t.Fatalf("0-open: sel=%+v onOwn=%v, want num=1 onOwn=false", selOpt, IsSemanticCursorOnOwnRow(sem))
				}
			case strings.Contains(name, "-1-opt2"), strings.Contains(name, "-4-off-short"), strings.Contains(name, "-6-off-long"):
				if selOpt.Number != 2 || IsSemanticCursorOnOwnRow(sem) {
					t.Fatalf("opt2/off: sel=%+v onOwn=%v, want num=2 onOwn=false", selOpt, IsSemanticCursorOnOwnRow(sem))
				}
			case strings.Contains(name, "-2-own-empty"), strings.Contains(name, "-3-own-short"), strings.Contains(name, "-5-own-long"):
				if selOpt.Number != 3 || !IsSemanticCursorOnOwnRow(sem) {
					t.Fatalf("own: sel=%+v ownNum=%d onOwn=%v, want num=3 onOwn=true", selOpt, sem.OwnNumber, IsSemanticCursorOnOwnRow(sem))
				}
			case strings.Contains(name, "-7-after-own"):
				if IsSemanticCursorOnOwnRow(sem) {
					t.Fatalf("7-after-own must NOT report cursor on own row: sem=%+v", sem)
				}
				if isMulti {
					if !selOpt.IsSubmit {
						t.Fatalf("multi 7-after-own: sel=%+v, want IsSubmit=true", selOpt)
					}
				} else {
					if selOpt.Number != 4 || !strings.EqualFold(strings.TrimSpace(selOpt.Label), "Chat about this") {
						t.Fatalf("legacy tabs 7-after-own: sel=%+v, want 4. Chat about this", selOpt)
					}
				}
			}

			// Check checkbox state on multi-select.
			if isMulti {
				hasOpt3 := false
				wantTick3 := strings.Contains(name, "-3-own-short") || strings.Contains(name, "-4-off-short") ||
					strings.Contains(name, "-5-own-long") || strings.Contains(name, "-6-off-long") || strings.Contains(name, "-7-after-own")
				for _, o := range sem.Options {
					if o.Number == 3 {
						hasOpt3 = true
						if !o.Checkbox || o.Checked != wantTick3 {
							t.Fatalf("multi opt 3 checkbox=%v checked=%v, want checkbox=true checked=%v", o.Checkbox, o.Checked, wantTick3)
						}
					}
				}
				if !hasOpt3 {
					t.Fatalf("multi missing option 3: %+v", sem.Options)
				}
			}

			// Check OwnNumber / OwnDraft parity between PromptSemantic and ParsedMenu.
			if sem.OwnNumber != pm.OwnNumber || sem.OwnDraft != pm.OwnDraft {
				t.Fatalf("semantic own=(%d, %q) != menu own=(%d, %q)", sem.OwnNumber, sem.OwnDraft, pm.OwnNumber, pm.OwnDraft)
			}

			// Check draft content when screen identifies own row.
			if sem.OwnNumber == 3 {
				switch {
				case strings.Contains(name, "-0-open"), strings.Contains(name, "-1-opt2"), strings.Contains(name, "-2-own-empty"):
					if sem.OwnDraft != "" {
						t.Fatalf("empty draft state got OwnDraft=%q", sem.OwnDraft)
					}
				case strings.Contains(name, "-3-own-short"), strings.Contains(name, "-4-off-short"):
					if sem.OwnDraft != "abc" {
						t.Fatalf("short draft got %q, want %q", sem.OwnDraft, "abc")
					}
				case strings.Contains(name, "-5-own-long"), strings.Contains(name, "-6-off-long"), strings.Contains(name, "-7-after-own"):
					want := wantLong335
					if is347 {
						want = wantLong347
					}
					if sem.OwnDraft != want {
						t.Fatalf("long draft = %q, want %q", sem.OwnDraft, want)
					}
				}
			}
		})
	}
}

func TestAskDraftNarrowNegativeNonAskConfirmFooter(t *testing.T) {
	// Menus with "enter to confirm · esc to cancel" that are NOT AskUserQuestion
	// MUST NEVER be classified as PromptKindClaudeAsk.
	negatives := []struct {
		name   string
		screen string
	}{
		{
			name: "permission_confirm_footer",
			screen: strings.Join([]string{
				strings.Repeat("─", 52),
				"Bash command",
				"  rm -rf /tmp/demo",
				"Do you want to proceed?",
				"❯ 1. Yes",
				"  2. No",
				"",
				"  enter to confirm · esc to cancel",
			}, "\n"),
		},
		{
			name: "trust_folder_confirm_footer",
			screen: strings.Join([]string{
				strings.Repeat("─", 52),
				"Do you trust the files in this folder?",
				"❯ 1. Yes, proceed",
				"  2. No, exit",
				"",
				"  enter to confirm · esc to cancel",
			}, "\n"),
		},
		{
			name: "plan_confirm_footer",
			screen: strings.Join([]string{
				strings.Repeat("─", 52),
				"Ready to code?",
				"Would you like to proceed?",
				"❯ 1. Yes, auto-accept edits",
				"  2. Manually approve edits",
				"  3. Tell Claude what to change",
				"",
				"  enter to confirm · esc to cancel",
			}, "\n"),
		},
		{
			name: "model_picker_confirm_footer",
			screen: strings.Join([]string{
				strings.Repeat("─", 52),
				"Select model",
				"❯ 1. Sonnet",
				"  2. Opus",
				"",
				"  enter to confirm · esc to cancel",
			}, "\n"),
		},
	}

	for _, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			if sem, ok := ParseClaudePromptSemantic(tc.screen); ok && sem.Kind == PromptKindClaudeAsk {
				t.Fatalf("%s falsely parsed as PromptKindClaudeAsk: %+v", tc.name, sem)
			}
		})
	}
}

func TestAskDraftNarrowWrapShiftStepAndEnterSemantic(t *testing.T) {
	oldSched := SemanticStepPollSchedule
	oldPause := MenuEnterRepaintPause
	SemanticStepPollSchedule = []time.Duration{0}
	MenuEnterRepaintPause = 0
	defer func() {
		SemanticStepPollSchedule = oldSched
		MenuEnterRepaintPause = oldPause
	}()

	// Moving cursor between option 2 and row 3 (long draft) changes line wrapping
	// on several widths (e.g. 46-single, 52-multi, 72-single, 72-tabs).
	// StepSemanticKey("down" and "up") MUST treat wrap-equivalent draft text as
	// the same prompt across ALL widths (36..100), both layouts, and all question
	// kinds, while still rejecting genuinely edited draft text.
	versions := []string{"2.1.335", "2.1.347"}
	widths := []int{36, 40, 46, 52, 60, 72, 80, 100}
	kinds := []string{"single", "multi", "tabs"}

	for _, ver := range versions {
		for _, w := range widths {
			for _, kind := range kinds {
				offName := fmt.Sprintf("%s-%d-%s-6-off-long.txt", ver, w, kind)
				onName := fmt.Sprintf("%s-%d-%s-5-own-long.txt", ver, w, kind)
				tcName := fmt.Sprintf("%s-%d-%s", ver, w, kind)
				t.Run(tcName, func(t *testing.T) {
					sOff := loadNarrowFixture(t, offName)
					sOn := loadNarrowFixture(t, onName)
					semOff, ok := ParseClaudePromptSemantic(sOff)
					if !ok {
						t.Fatalf("parse %s failed", offName)
					}
					semOn, ok := ParseClaudePromptSemantic(sOn)
					if !ok {
						t.Fatalf("parse %s failed", onName)
					}
					if semOff.OwnNumber > 0 && semOn.OwnNumber > 0 && semOff.ContentHash != semOn.ContentHash {
						t.Fatalf("%s: ContentHash changed when both frames confirm own row: off=%s on=%s", tcName, semOff.ContentHash, semOn.ContentHash)
					}

					// Direction 1: option 2 --down--> row 3 (own long draft)
					live := sOff
					nextOn, err := StepSemanticKey(context.Background(), semOff, "down", nil,
						func(context.Context) (string, error) { return live, nil },
						func(context.Context) error { live = sOn; return nil },
					)
					if err != nil || nextOn == nil || !IsSemanticCursorOnOwnRow(nextOn) {
						t.Fatalf("%s: StepSemanticKey(down) 6->5 failed: next=%+v err=%v", tcName, nextOn, err)
					}

					// Direction 2: row 3 --up--> option 2
					live = sOn
					nextOff, err := StepSemanticKey(context.Background(), semOn, "up", nil,
						func(context.Context) (string, error) { return live, nil },
						func(context.Context) error { live = sOff; return nil },
					)
					if err != nil || nextOff == nil || nextOff.SelectedIndex != semOff.SelectedIndex {
						t.Fatalf("%s: StepSemanticKey(up) 5->6 failed: next=%+v err=%v", tcName, nextOff, err)
					}

					// Genuine content change MUST still fail with ErrPromptChanged!
					tampered := strings.Replace(sOn, "once", "onceX", 1)
					if tampered == sOn {
						t.Fatalf("%s: test replacement did not mutate fixture", tcName)
					}
					live = sOff
					if _, err := StepSemanticKey(context.Background(), semOff, "down", nil,
						func(context.Context) (string, error) { return live, nil },
						func(context.Context) error { live = tampered; return nil },
					); err != ErrPromptChanged {
						t.Fatalf("%s: genuinely edited draft must return ErrPromptChanged, got %v", tcName, err)
					}
				})
			}
		}
	}

	// Legacy 2.1.335: moving cursor UP from "❯ 4. Chat about this" to row 3.
	t.Run("legacy-chat-about-this-up-to-own", func(t *testing.T) {
		sChat := loadNarrowFixture(t, "2.1.335-52-tabs-7-after-own.txt")
		sOwn := loadNarrowFixture(t, "2.1.335-52-tabs-5-own-long.txt")
		semChat, ok := ParseClaudePromptSemantic(sChat)
		if !ok {
			t.Fatal("parse 2.1.335-52-tabs-7-after-own failed")
		}
		live := sChat
		nextSem, err := StepSemanticKey(context.Background(), semChat, "up", nil,
			func(context.Context) (string, error) { return live, nil },
			func(context.Context) error { live = sOwn; return nil },
		)
		if err != nil || nextSem == nil || !IsSemanticCursorOnOwnRow(nextSem) {
			t.Fatalf("StepSemanticKey(up) from Chat about this = (%+v, %v), want cursor on own row", nextSem, err)
		}
	})
}
