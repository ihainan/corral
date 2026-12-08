package convo

import (
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/testutil"
)

func stripFixtureCheckbox(label string) string {
	return strings.TrimSpace(menuCheckboxRe.ReplaceAllString(label, ""))
}

func TestScreenFixturesPromptSemanticAndMenuEnter(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := testutil.LoadScreenFixtures(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) < 40 {
		t.Fatalf("expected >= 40 fixtures, got %d", len(fixtures))
	}

	for _, fx := range fixtures {
		t.Run(fx.ID, func(t *testing.T) {
			exp := fx.Expect

			// 1. prompt_semantic (ParseClaudePromptSemantic)
			if !fx.ShouldSkip("prompt_semantic") {
				sem, ok := ParseClaudePromptSemantic(fx.Text)
				switch exp.Kind {
				case "review":
					if !ok || sem.Kind != PromptKindClaudeReview {
						t.Fatalf("prompt_semantic: got ok=%v sem=%+v, want claude_review", ok, sem)
					}
					verifyPromptSemanticOptions(t, sem, exp)
				case "question":
					if !ok || sem.Kind != PromptKindClaudeAsk {
						t.Fatalf("prompt_semantic: got ok=%v sem=%+v, want claude_ask", ok, sem)
					}
					if exp.Question != "" && sem.Question != exp.Question {
						t.Fatalf("prompt_semantic question = %q, want %q", sem.Question, exp.Question)
					}
					verifyPromptSemanticOptions(t, sem, exp)
				case "menu", "plan":
					if !ok || sem.Kind != PromptKindClaudePermission {
						t.Fatalf("prompt_semantic: got ok=%v sem=%+v, want claude_permission for kind=%s", ok, sem, exp.Kind)
					}
					if exp.PromptHead != "" && sem.ToolName != exp.PromptHead {
						t.Fatalf("prompt_semantic tool_name = %q, want %q", sem.ToolName, exp.PromptHead)
					}
					if exp.PromptBody != "" && sem.RawSubjectBody != exp.PromptBody {
						t.Fatalf("prompt_semantic raw_subject_body = %q, want %q", sem.RawSubjectBody, exp.PromptBody)
					}
					verifyPromptSemanticOptions(t, sem, exp)
				case "notice", "unknown":
					if ok {
						t.Fatalf("prompt_semantic: expected rejected for kind=%s, got %+v", exp.Kind, sem)
					}
				}
			}

			// 2. menu_enter (ParseChoiceMenuFor)
			if !fx.ShouldSkip("menu_enter") {
				m, ok := ParseChoiceMenuFor(exp.Agent, fx.Text)
				wantMenu := exp.Kind == "review" || exp.Kind == "question" || exp.Kind == "menu" || exp.Kind == "plan"
				if !wantMenu {
					if ok {
						t.Fatalf("menu_enter: expected no menu for kind=%s, got %+v", exp.Kind, m)
					}
					return
				}
				if !ok {
					t.Fatalf("menu_enter: failed to parse menu for kind=%s", exp.Kind)
				}
				gotOpts := m.Options
				expHasChat := false
				for _, o := range exp.Options {
					if strings.EqualFold(o.Label, "Chat about this") {
						expHasChat = true
					}
				}
				if !expHasChat && len(gotOpts) > len(exp.Options) && strings.EqualFold(gotOpts[len(gotOpts)-1].Label, "Chat about this") {
					gotOpts = gotOpts[:len(gotOpts)-1]
				}
				if len(gotOpts) != len(exp.Options) {
					t.Fatalf("menu_enter: option count = %d, want %d (%+v)", len(gotOpts), len(exp.Options), gotOpts)
				}
				for i, eo := range exp.Options {
					gotLbl := stripFixtureCheckbox(gotOpts[i].Label)
					wantLbl := eo.Label
					if exp.Kind == "plan" && exp.Agent == "codex" && eo.Desc != "" {
						wantLbl = eo.Label + " " + eo.Desc
					}
					if gotLbl != wantLbl {
						t.Fatalf("menu_enter: option[%d].label = %q, want %q", i, gotLbl, wantLbl)
					}
					if gotOpts[i].Selected != eo.Cursor {
						t.Fatalf("menu_enter: option[%d].selected = %v, want %v", i, gotOpts[i].Selected, eo.Cursor)
					}
				}
			}
		})
	}
}

func verifyPromptSemanticOptions(t *testing.T, sem *PromptSemantic, exp testutil.ScreenExpect) {
	t.Helper()
	gotOpts := sem.Options
	expHasChat := false
	for _, o := range exp.Options {
		if strings.EqualFold(o.Label, "Chat about this") {
			expHasChat = true
		}
	}
	if !expHasChat && len(gotOpts) > len(exp.Options) && strings.EqualFold(gotOpts[len(gotOpts)-1].Label, "Chat about this") {
		gotOpts = gotOpts[:len(gotOpts)-1]
	}
	if len(gotOpts) != len(exp.Options) {
		t.Fatalf("prompt_semantic: option count = %d, want %d (%+v)", len(gotOpts), len(exp.Options), gotOpts)
	}
	for i, eo := range exp.Options {
		if gotOpts[i].Number != eo.N {
			t.Fatalf("prompt_semantic: option[%d].Number = %d, want %d", i, gotOpts[i].Number, eo.N)
		}
		if gotOpts[i].Label != eo.Label {
			t.Fatalf("prompt_semantic: option[%d].Label = %q, want %q", i, gotOpts[i].Label, eo.Label)
		}
		if gotOpts[i].Selected != eo.Cursor {
			t.Fatalf("prompt_semantic: option[%d].Selected = %v, want %v", i, gotOpts[i].Selected, eo.Cursor)
		}
	}
}
