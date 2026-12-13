package convo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type codexWidthInput struct {
	Case struct {
		Name string `json:"name"`
		Turn []struct {
			Args map[string]any `json:"args"`
		} `json:"turn"`
	} `json:"case"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	Version string `json:"version"`
}

// expectedCodexApprovalLabels derives the full (untruncated) Codex option labels
// directly from the fixture's input.json cmd.
func expectedCodexApprovalLabels(caseName, cmd string) []string {
	if caseName == "exec-multiline" {
		return []string{
			"Yes, proceed (y)",
			"No, and tell Codex what to do differently (esc)",
		}
	}
	prefix := cmd
	if caseName == "exec-justify" {
		// Codex splits compound "&&" commands to the first command prefix.
		if head, _, ok := strings.Cut(cmd, " && "); ok {
			prefix = head
		}
	} else if caseName == "exec-very-long" {
		// Codex uses the first command in the multiline script and single-quotes its arg.
		first := strings.SplitN(cmd, "\n", 2)[0]
		prefix = strings.ReplaceAll(first, `"`, `'`)
	}
	return []string{
		"Yes, proceed (y)",
		"Yes, and don't ask again for commands that start with `" + prefix + "` (p)",
		"No, and tell Codex what to do differently (esc)",
	}
}

func isCodexFixturePartialScreen(screen string, wantLabels []string) (partial, opt2Truncated, elided bool) {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "↓" || t == "↑" {
			partial = true
		}
		if strings.HasPrefix(t, "[… ") && strings.HasSuffix(t, "^a view all") {
			elided = true
		}
	}
	if len(wantLabels) == 3 {
		if !strings.Contains(screen, "No, and tell Codex") {
			partial = true
		}
		if !strings.Contains(screen, "(p)") {
			partial = true
			opt2Truncated = true
		}
	}
	return partial, opt2Truncated, elided
}

func TestCodexWidthFixtures(t *testing.T) {
	dir := filepath.Join("testdata", "codex-width")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	type capture struct {
		tag           string
		caseName      string
		cols, rows    int
		cmd           string
		justification string
		screen        string
		menu          *ParsedMenu
		wantLabels    []string
		partial       bool
		opt2Truncated bool
		elided        bool
	}
	byCase := map[string][]*capture{}
	total := 0
	partialCount := 0
	fullCount := 0
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, "-input.json") {
			continue
		}
		tag := strings.TrimSuffix(name, "-input.json")
		rawIn, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var in codexWidthInput
		if err := json.Unmarshal(rawIn, &in); err != nil {
			t.Fatalf("unmarshal %s: %v", name, err)
		}
		visBytes, err := os.ReadFile(filepath.Join(dir, tag+"-visible.txt"))
		if err != nil {
			t.Fatalf("read %s-visible.txt: %v", tag, err)
		}
		screen := string(visBytes)
		var cmd, just string
		if len(in.Case.Turn) > 0 {
			cmd, _ = in.Case.Turn[0].Args["cmd"].(string)
			just, _ = in.Case.Turn[0].Args["justification"].(string)
		}
		wantLabels := expectedCodexApprovalLabels(in.Case.Name, cmd)
		partial, opt2Trunc, elided := isCodexFixturePartialScreen(screen, wantLabels)

		m, ok := ParseChoiceMenuFor("codex", screen)
		if !ok || m == nil {
			t.Fatalf("%s: ParseChoiceMenuFor(codex) failed", tag)
		}
		if m.Kind != "numbered" {
			t.Errorf("%s: Kind = %q, want numbered", tag, m.Kind)
		}
		if m.Selected != 0 {
			t.Errorf("%s: Selected = %d, want 0", tag, m.Selected)
		}
		if len(m.Options) < 2 {
			t.Fatalf("%s: got %d options, want >= 2", tag, len(m.Options))
		}
		if m.Options[0].Label != "Yes, proceed (y)" || m.Options[0].Number != 1 {
			t.Errorf("%s: option[0] = (%d, %q), want (1, Yes, proceed (y))", tag, m.Options[0].Number, m.Options[0].Label)
		}
		for i, o := range m.Options {
			if o.Number != i+1 {
				t.Errorf("%s: option[%d].Number = %d, want %d", tag, i, o.Number, i+1)
			}
		}

		squash := stripMenuWhitespace
		if partial {
			partialCount++
			if !m.Scrolled {
				t.Errorf("%s: expected Scrolled=true for partial/short-pane fixture", tag)
			}
			if opt2Trunc {
				got2 := m.Options[1].Label
				if !strings.HasSuffix(got2, "…") {
					t.Errorf("%s: truncated option[1] must end with ellipsis: %q", tag, got2)
				}
				visPrefix := strings.TrimSuffix(got2, "…")
				if !strings.HasPrefix(squash(wantLabels[1]), squash(visPrefix)) || squash(visPrefix) == squash(wantLabels[1]) {
					t.Errorf("%s: truncated option[1] %q is not a strict prefix of %q", tag, got2, wantLabels[1])
				}
			} else if len(m.Options) >= 2 && m.Options[1].Label != wantLabels[1] {
				t.Errorf("%s: complete option[1] mismatch:\n  got  %q\n  want %q", tag, m.Options[1].Label, wantLabels[1])
			}
			// Selected option 1 must still be answerable with standalone Enter.
			if got, err := ResolveMenuEnterTarget("codex", screen, []string{"enter"}, "Yes, proceed (y)"); err != nil || got != "1. Yes, proceed (y)" {
				t.Errorf("%s: partial Enter on selected opt1 = (%q, %v), want (1. Yes, proceed (y), nil)", tag, got, err)
			}
			// Multi-key arrow+Enter on scrolled menu must still fail closed.
			if _, err := ResolveMenuEnterTarget("codex", screen, []string{"down", "enter"}, m.Options[1].Label); !errors.Is(err, ErrMenuUnreadable) {
				t.Errorf("%s: partial down+enter err = %v, want ErrMenuUnreadable", tag, err)
			}
		} else {
			fullCount++
			if m.Scrolled {
				t.Errorf("%s: expected Scrolled=false for full fixture", tag)
			}
			if len(m.Options) != len(wantLabels) {
				t.Errorf("%s: option count = %d, want %d", tag, len(m.Options), len(wantLabels))
			} else {
				for i, want := range wantLabels {
					if m.Options[i].Label != want {
						t.Errorf("%s: option[%d] mismatch:\n  got  %q\n  want %q", tag, i, m.Options[i].Label, want)
					}
				}
			}
		}

		// Subject must contain the command's first line and justification
		// whenever Codex drew them on screen. On very short panes (14 rows),
		// Codex can elide the entire command (and even the tail of Reason:)
		// behind "[… N lines] ^a view all"; in those elided captures, assert
		// that the subject preserves the elision marker and whatever prefix
		// of the command/justification actually appeared on screen.
		firstLine := strings.SplitN(cmd, "\n", 2)[0]
		if !elided {
			if firstLine != "" && !strings.Contains(squash(m.Subject), squash(firstLine)) {
				t.Errorf("%s: subject lacks command first line %q; subject=%q", tag, firstLine, m.Subject)
			}
			if just != "" && !strings.Contains(squash(m.Subject), squash(just)) {
				t.Errorf("%s: subject lacks justification %q; subject=%q", tag, just, m.Subject)
			}
		} else {
			if !strings.Contains(m.Subject, "^a view all") {
				t.Errorf("%s: elided subject lacks elision marker; subject=%q", tag, m.Subject)
			}
			if firstLine != "" && strings.Contains(screen, "\n  $ ") {
				cmdLead := firstLine
				if r := []rune(cmdLead); len(r) > 20 {
					cmdLead = string(r[:20])
				}
				if !strings.Contains(squash(m.Subject), squash(cmdLead)) {
					t.Errorf("%s: elided subject lacks visible command start %q; subject=%q", tag, cmdLead, m.Subject)
				}
			}
			if just != "" {
				if strings.Contains(squash(screen), squash(just)) {
					if !strings.Contains(squash(m.Subject), squash(just)) {
						t.Errorf("%s: elided subject lacks visible justification %q; subject=%q", tag, just, m.Subject)
					}
				} else {
					justLead := just
					if r := []rune(justLead); len(r) > 10 {
						justLead = string(r[:10])
					}
					if !strings.Contains(squash(m.Subject), squash(justLead)) {
						t.Errorf("%s: elided subject lacks justification prefix %q; subject=%q", tag, justLead, m.Subject)
					}
				}
			}
		}

		total++
		byCase[in.Case.Name] = append(byCase[in.Case.Name], &capture{
			tag:           tag,
			caseName:      in.Case.Name,
			cols:          in.Cols,
			rows:          in.Rows,
			cmd:           cmd,
			justification: just,
			screen:        screen,
			menu:          m,
			wantLabels:    wantLabels,
			partial:       partial,
			opt2Truncated: opt2Trunc,
			elided:        elided,
		})
	}
	if total != 120 {
		t.Fatalf("checked %d fixtures, want 120", total)
	}

	// Cross-width identity: every non-partial, non-elided capture of a case must
	// be recognized as the exact same prompt as every other non-partial, non-elided
	// capture of that case, and must NEVER match a different case.
	caseNames := make([]string, 0, len(byCase))
	for k := range byCase {
		caseNames = append(caseNames, k)
	}
	sort.Strings(caseNames)
	samePairs := 0
	for _, cname := range caseNames {
		var fulls []*capture
		for _, c := range byCase[cname] {
			if !c.partial && !c.elided {
				fulls = append(fulls, c)
			}
		}
		for i := 0; i < len(fulls); i++ {
			for j := i + 1; j < len(fulls); j++ {
				a, b := fulls[i], fulls[j]
				if !MenuPromptSameFor("codex", a.screen, b.screen) {
					t.Errorf("MenuPromptSameFor(%s, %s) = false, want true", a.tag, b.tag)
				}
				if !MenuPromptSameFor("codex", b.screen, a.screen) {
					t.Errorf("MenuPromptSameFor(%s, %s) = false, want true", b.tag, a.tag)
				}
				samePairs++
			}
		}
	}
	// Negative cross-case check: widest capture of each case must not match any other case.
	for i := 0; i < len(caseNames); i++ {
		for j := i + 1; j < len(caseNames); j++ {
			var a, b *capture
			for _, c := range byCase[caseNames[i]] {
				if c.cols == 142 && c.rows == 40 {
					a = c
				}
			}
			for _, c := range byCase[caseNames[j]] {
				if c.cols == 142 && c.rows == 40 {
					b = c
				}
			}
			if a != nil && b != nil && MenuPromptSameFor("codex", a.screen, b.screen) {
				t.Errorf("MenuPromptSameFor(%s, %s) = true, want false for distinct cases", a.tag, b.tag)
			}
		}
	}
	t.Logf("verified %d fixtures (%d full, %d partial) and %d cross-width same-prompt pairs", total, fullCount, partialCount, samePairs)
}

func TestRefineCodexLabelWithCmd(t *testing.T) {
	// Ambiguous exact-fill token wrap: screen joined "foo" + "bar" as "foobar"
	// (or "foo bar"), log cmd disambiguates exact whitespace.
	cases := []struct {
		name  string
		label string
		cmd   string
		want  string
	}{
		{
			name:  "exact_fill_missing_space",
			label: "Yes, and don't ask again for commands that start with `curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaout.bin` (p)",
			cmd:   "curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaa out.bin",
			want:  "Yes, and don't ask again for commands that start with `curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaa out.bin` (p)",
		},
		{
			name:  "exact_fill_spurious_space",
			label: "Yes, and don't ask again for commands that start with `curl https://example.com/aaa bbb` (p)",
			cmd:   "curl https://example.com/aaabbb",
			want:  "Yes, and don't ask again for commands that start with `curl https://example.com/aaabbb` (p)",
		},
		{
			name:  "compound_command_prefix_slice",
			label: "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/ backup` (p)",
			cmd:   "mkdir -p /home/alice/backup && cp .env /home/alice/backup/env.bak",
			want:  "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/backup` (p)",
		},
		{
			name:  "truncated_preserves_ellipsis_never_extends",
			label: "Yes, and don't ask again for commands that start with `touch /home/alice/ proj…",
			cmd:   "touch /home/alice/projects/file.txt",
			want:  "Yes, and don't ask again for commands that start with `touch /home/alice/proj…",
		},
		{
			name:  "unrelated_log_cmd_untouched",
			label: "Yes, and don't ask again for commands that start with `rm -rf /tmp/a` (p)",
			cmd:   "ls -la /tmp/b",
			want:  "Yes, and don't ask again for commands that start with `rm -rf /tmp/a` (p)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RefineCodexLabelWithCmd(tc.label, tc.cmd); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestCJKWrapJoinAllAgentsAndCodexScrollUp(t *testing.T) {
	// CJK-to-CJK wrap must never insert a space for Claude Code or agy either.
	claudeCJK := strings.Join([]string{
		"  Bash command",
		"  Do you want to proceed?",
		"❯ 1. Yes",
		"  2. 允许以后自动执行推送地",
		"     址同步任务",
		"  3. No",
		"  Esc to cancel",
	}, "\n")
	cm, ok := ParseChoiceMenuFor("claude", claudeCJK)
	if !ok || len(cm.Options) != 3 {
		t.Fatalf("ParseChoiceMenuFor(claude, CJK) = (%v, %+v)", ok, cm)
	}
	if cm.Options[1].Label != "允许以后自动执行推送地址同步任务" {
		t.Fatalf("claude CJK wrapped option = %q, want no spurious space", cm.Options[1].Label)
	}

	// Codex scrolled down with "↑" above options 2 and 3.
	codexUp := strings.Join([]string{
		"  Would you like to run the following command?",
		"",
		"  Environment: local",
		"",
		"  $ touch out.txt",
		"",
		"↑",
		"  2. Yes, and don't ask again for commands that start with `touch out.txt` (p)",
		"› 3. No, and tell Codex what to do differently (esc)",
		"  Press enter to confirm or esc to cancel",
	}, "\n")
	um, ok := ParseChoiceMenuFor("codex", codexUp)
	if !ok || !um.Scrolled || len(um.Options) != 2 || um.Selected != 1 || um.Options[0].Number != 2 || um.Options[1].Number != 3 {
		t.Fatalf("ParseChoiceMenuFor(codex, ↑ scrolled) = (%v, %+v)", ok, um)
	}

	// PressMenuEnterFor tolerates Codex wrap-spacing differences across resize on option 2.
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()
	scrWide, err := os.ReadFile(filepath.Join("testdata", "codex-width", "0.177.4-142x40-exec-cjk-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrNarrow, err := os.ReadFile(filepath.Join("testdata", "codex-width", "0.177.4-40x40-exec-cjk-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrNarrowAt2 := strings.Replace(
		strings.Replace(string(scrNarrow), "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again for", "› 2. Yes, and don't ask again for", 1,
	)
	want2, err := ResolveMenuEnterTarget("codex", string(scrWide), []string{"down", "enter"}, "")
	if err != nil || want2 == "" {
		t.Fatalf("ResolveMenuEnterTarget wide opt2 = (%q, %v)", want2, err)
	}
	sent := 0
	if err := PressMenuEnterFor(
		context.Background(), "codex", string(scrWide), want2, true,
		func(context.Context) (string, error) { return scrNarrowAt2, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor across resize 142->40 = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
}
