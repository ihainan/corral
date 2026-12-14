package convo

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type dialogScopeCase struct {
	Name                      string   `json:"name"`
	Agent                     string   `json:"agent"`
	ClaudeKind                string   `json:"claude_kind"`
	CodexKind                 string   `json:"codex_kind"`
	CodexQIndex               int      `json:"codex_q_index"`
	CodexQTotal               int      `json:"codex_q_total"`
	ExpectOK                  bool     `json:"expect_ok"`
	Selected                  int      `json:"selected"`
	Labels                    []string `json:"labels"`
	ForbiddenSubstrings       []string `json:"forbidden_substrings"`
	RequiredSubjectSubstrings []string `json:"required_subject_substrings"`
	Screen                    string   `json:"screen"`
}

func loadDialogScopeCases(t *testing.T) []dialogScopeCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "dialog-scope", "cases.json"))
	if err != nil {
		t.Fatalf("read dialog-scope cases: %v", err)
	}
	var cases []dialogScopeCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal dialog-scope cases: %v", err)
	}
	if len(cases) < 25 {
		t.Fatalf("expected >= 25 dialog-scope cases, got %d", len(cases))
	}
	return cases
}

func TestDialogScopeMatrixAllAgents(t *testing.T) {
	cases := loadDialogScopeCases(t)
	for _, tc := range cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			menu, ok := ParseChoiceMenuFor(tc.Agent, tc.Screen)
			if !tc.ExpectOK {
				if ok {
					t.Fatalf("ParseChoiceMenuFor(%q) unexpectedly succeeded: %+v", tc.Agent, menu)
				}
				if _, err := ResolveMenuEnterTarget(tc.Agent, tc.Screen, []string{"enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
					t.Fatalf("ResolveMenuEnterTarget(%q) err = %v, want ErrMenuUnreadable", tc.Agent, err)
				}
				if tc.Agent == "claude" {
					if sem, semOK := ParseClaudePromptSemanticWithJoined(tc.Screen, tc.Screen); semOK {
						t.Fatalf("ParseClaudePromptSemanticWithJoined unexpectedly succeeded: %+v", sem)
					}
					if sem, semOK := ParseClaudePromptSemantic(tc.Screen); semOK {
						t.Fatalf("ParseClaudePromptSemantic unexpectedly succeeded: %+v", sem)
					}
				}
				if tc.Agent == "devin" {
					ds := ParseDevinScreen(tc.Screen)
					if ds.State == DevinStateApproval || ds.Approval != nil {
						t.Fatalf("ParseDevinScreen unexpectedly returned approval: %+v", ds)
					}
				}
				return
			}

			if !ok || menu == nil {
				t.Fatalf("ParseChoiceMenuFor(%q) failed, want %d options %v", tc.Agent, len(tc.Labels), tc.Labels)
			}
			if len(menu.Options) != len(tc.Labels) {
				t.Fatalf("ParseChoiceMenuFor(%q) option count = %d (%+v), want %d (%v)", tc.Agent, len(menu.Options), menu.Options, len(tc.Labels), tc.Labels)
			}
			if menu.Selected != tc.Selected {
				t.Fatalf("ParseChoiceMenuFor(%q) Selected = %d, want %d", tc.Agent, menu.Selected, tc.Selected)
			}
			for i, want := range tc.Labels {
				if menu.Options[i].Label != want {
					t.Fatalf("ParseChoiceMenuFor(%q) option[%d].Label = %q, want %q", tc.Agent, i, menu.Options[i].Label, want)
				}
			}
			for _, bad := range tc.ForbiddenSubstrings {
				if strings.Contains(menu.Subject, bad) {
					t.Fatalf("ParseChoiceMenuFor(%q) Subject leaked chat history %q: %q", tc.Agent, bad, menu.Subject)
				}
				for i, opt := range menu.Options {
					if strings.Contains(opt.Label, bad) || strings.Contains(opt.Target, bad) {
						t.Fatalf("ParseChoiceMenuFor(%q) option[%d] leaked chat history %q: %+v", tc.Agent, i, bad, opt)
					}
				}
			}
			for _, req := range tc.RequiredSubjectSubstrings {
				if !strings.Contains(menu.Subject, req) {
					t.Fatalf("ParseChoiceMenuFor(%q) Subject missing required %q: %q", tc.Agent, req, menu.Subject)
				}
			}

			// Verify ResolveMenuEnterTarget resolves the selected option cleanly.
			wantTarget := menu.Options[tc.Selected].Target
			gotTarget, err := ResolveMenuEnterTarget(tc.Agent, tc.Screen, []string{"enter"}, wantTarget)
			if err != nil {
				t.Fatalf("ResolveMenuEnterTarget(%q, enter) err = %v", tc.Agent, err)
			}
			if gotTarget != wantTarget {
				t.Fatalf("ResolveMenuEnterTarget(%q, enter) = %q, want %q", tc.Agent, gotTarget, wantTarget)
			}

			// For Claude screens, also verify ParseClaudePromptSemanticWithJoined,
			// ParseClaudePromptSemantic, ResolveSemanticEnterTarget, and AskDialogBounds.
			if tc.Agent == "claude" {
				sem, semOK := ParseClaudePromptSemanticWithJoined(tc.Screen, tc.Screen)
				if !semOK || sem == nil {
					t.Fatalf("ParseClaudePromptSemanticWithJoined failed")
				}
				wantKind := PromptKind("")
				switch tc.ClaudeKind {
				case "ask":
					wantKind = PromptKindClaudeAsk
				case "perm":
					wantKind = PromptKindClaudePermission
				case "review":
					wantKind = PromptKindClaudeReview
				}
				if wantKind != "" && sem.Kind != wantKind {
					t.Fatalf("semantic Kind = %q, want %q", sem.Kind, wantKind)
				}
				if len(sem.Options) != len(tc.Labels) {
					t.Fatalf("semantic option count = %d (%+v), want %d", len(sem.Options), sem.Options, len(tc.Labels))
				}
				if sem.SelectedIndex != tc.Selected {
					t.Fatalf("semantic SelectedIndex = %d, want %d", sem.SelectedIndex, tc.Selected)
				}
				for i, want := range tc.Labels {
					if sem.Options[i].Label != want {
						t.Fatalf("semantic option[%d].Label = %q, want %q", i, sem.Options[i].Label, want)
					}
				}
				for _, bad := range tc.ForbiddenSubstrings {
					if strings.Contains(sem.Subject, bad) || strings.Contains(sem.Question, bad) || strings.Contains(sem.ToolName, bad) {
						t.Fatalf("semantic ToolName/Subject/Question leaked chat history %q: tool=%q subject=%q question=%q", bad, sem.ToolName, sem.Subject, sem.Question)
					}
				}
				for _, req := range tc.RequiredSubjectSubstrings {
					if !strings.Contains(sem.Subject, req) && !strings.Contains(sem.Question, req) {
						t.Fatalf("semantic Subject/Question missing required %q: subject=%q question=%q", req, sem.Subject, sem.Question)
					}
				}
				semTarget, err := ResolveSemanticEnterTarget(sem, []string{"enter"}, sem.Options[tc.Selected].Target)
				if err != nil {
					t.Fatalf("ResolveSemanticEnterTarget(enter) err = %v", err)
				}
				if semTarget != sem.Options[tc.Selected].Target {
					t.Fatalf("ResolveSemanticEnterTarget(enter) = %q, want %q", semTarget, sem.Options[tc.Selected].Target)
				}

				if semPlain, plainOK := ParseClaudePromptSemantic(tc.Screen); !plainOK || semPlain.SelectedIndex != tc.Selected || len(semPlain.Options) != len(tc.Labels) {
					t.Fatalf("ParseClaudePromptSemantic mismatch: ok=%v sem=%+v", plainOK, semPlain)
				}

				if tc.ClaudeKind == "ask" {
					lines := strings.Split(strings.TrimRight(tc.Screen, "\n"), "\n")
					top, bot, okBounds := AskDialogBounds(lines)
					if !okBounds {
						t.Fatalf("AskDialogBounds failed on %s", tc.Name)
					}
					region := strings.Join(lines[top:bot+1], "\n")
					for _, bad := range tc.ForbiddenSubstrings {
						if strings.Contains(region, bad) {
							t.Fatalf("AskDialogBounds region leaked chat history %q: %q", bad, region)
						}
					}
				}
			}

			// For Devin screens, also verify ParseDevinScreen approval extraction.
			if tc.Agent == "devin" {
				ds := ParseDevinScreen(tc.Screen)
				if ds.State != DevinStateApproval || ds.Approval == nil {
					t.Fatalf("ParseDevinScreen state = %q, approval = %+v, want approval", ds.State, ds.Approval)
				}
				if ds.Approval.Selected != tc.Selected || len(ds.Approval.Options) != len(tc.Labels) {
					t.Fatalf("ParseDevinScreen approval = %+v, want selected=%d len=%d", ds.Approval, tc.Selected, len(tc.Labels))
				}
				for _, bad := range tc.ForbiddenSubstrings {
					if strings.Contains(ds.Approval.Body, bad) || strings.Contains(ds.Approval.Title, bad) {
						t.Fatalf("ParseDevinScreen approval leaked chat history %q: title=%q body=%q", bad, ds.Approval.Title, ds.Approval.Body)
					}
				}
			}
		})
	}
}

func TestDialogScopeFakeMenuOptionsNeverAdopted(t *testing.T) {
	// Reverse safety test: when chat history has a fake menu with completely
	// different options than the real bottom dialog, navigation MUST target the
	// real bottom dialog's options and reject fake-menu targets with ErrMenuChanged.
	screen := strings.Join([]string{
		"❯ 1. FAKE_ALLOW_ALL",
		"  2. FAKE_DENY_ALL",
		"  3. FAKE_SKIP",
		"",
		"────────────────────────────────────────────────────────────",
		"  Ask  Deployment   Submit",
		"",
		"  │ Choose the rollout strategy:",
		"",
		"❯ 1. Canary 10%",
		"  2. Rolling 50%",
		"  3. Type something else",
		"",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
	}, "\n")

	sem, ok := ParseClaudePromptSemanticWithJoined(screen, screen)
	if !ok {
		t.Fatal("expected active bottom dialog to parse cleanly")
	}
	if _, err := ResolveSemanticEnterTarget(sem, []string{"enter"}, "1. FAKE_ALLOW_ALL"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("fake-menu target must fail with ErrMenuUnreadable, got %v", err)
	}
	got, err := ResolveSemanticEnterTarget(sem, []string{"down", "enter"}, "2. Rolling 50%")
	if err != nil || got != "2. Rolling 50%" {
		t.Fatalf("real bottom dialog target = (%q, %v), want (2. Rolling 50%%, nil)", got, err)
	}
}
