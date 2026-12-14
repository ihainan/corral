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
			// On a partial Codex menu, an option whose full text is visible (and
			// every row between cursor and it is visible) must be answerable via
			// down+enter; truncated options stay refused fail-closed.
			if m.Options[1].Truncated {
				if _, err := ResolveMenuEnterTarget("codex", screen, []string{"down", "enter"}, m.Options[1].Label); !errors.Is(err, ErrMenuUnreadable) {
					t.Errorf("%s: truncated partial down+enter err = %v, want ErrMenuUnreadable", tag, err)
				}
			} else {
				if got, err := ResolveMenuEnterTarget("codex", screen, []string{"down", "enter"}, m.Options[1].Label); err != nil || got != m.Options[1].Target {
					t.Errorf("%s: complete visible partial down+enter = (%q, %v), want (%q, nil)", tag, got, err, m.Options[1].Target)
				}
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
				if !MenuPromptSameFor("codex", a.screen, a.cols, b.screen, b.cols) {
					t.Errorf("MenuPromptSameFor(%s, %s) = false, want true", a.tag, b.tag)
				}
				if !MenuPromptSameFor("codex", b.screen, b.cols, a.screen, a.cols) {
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
			if a != nil && b != nil && MenuPromptSameFor("codex", a.screen, a.cols, b.screen, b.cols) {
				t.Errorf("MenuPromptSameFor(%s, %s) = true, want false for distinct cases", a.tag, b.tag)
			}
		}
	}
	t.Logf("verified %d fixtures (%d full, %d partial) and %d cross-width same-prompt pairs", total, fullCount, partialCount, samePairs)
}

func TestRefineCodexLabelWithCmd(t *testing.T) {
	// Ambiguous exact-fill token wrap: screen joined "foo" + "bar" as "foobar"
	// (or "foo bar"), log cmd disambiguates ONLY at '\n' wrap points while
	// keeping in-line screen spacing authoritative.
	cases := []struct {
		name    string
		wrapped string
		label   string
		cmd     string
		want    string
	}{
		{
			name:    "exact_fill_missing_space",
			wrapped: "Yes, and don't ask again for commands that start with `curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaa\nout.bin` (p)",
			label:   "Yes, and don't ask again for commands that start with `curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaout.bin` (p)",
			cmd:     "curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaa out.bin",
			want:    "Yes, and don't ask again for commands that start with `curl https://example.com/aaaaaaaaaaaaaaaaaaaaaaaaaaaaa out.bin` (p)",
		},
		{
			name:    "exact_fill_spurious_space",
			wrapped: "Yes, and don't ask again for commands that start with `curl https://example.com/aaa\nbbb` (p)",
			label:   "Yes, and don't ask again for commands that start with `curl https://example.com/aaa bbb` (p)",
			cmd:     "curl https://example.com/aaabbb",
			want:    "Yes, and don't ask again for commands that start with `curl https://example.com/aaabbb` (p)",
		},
		{
			name:    "compound_command_prefix_slice",
			wrapped: "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/\nbackup` (p)",
			label:   "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/ backup` (p)",
			cmd:     "mkdir -p /home/alice/backup && cp .env /home/alice/backup/env.bak",
			want:    "Yes, and don't ask again for commands that start with `mkdir -p /home/alice/backup` (p)",
		},
		{
			name:    "truncated_preserves_ellipsis_never_extends",
			wrapped: "Yes, and don't ask again for commands that start with `touch /home/alice/\nproj…",
			label:   "Yes, and don't ask again for commands that start with `touch /home/alice/ proj…",
			cmd:     "touch /home/alice/projects/file.txt",
			want:    "Yes, and don't ask again for commands that start with `touch /home/alice/proj…",
		},
		{
			name:    "unrelated_log_cmd_untouched",
			wrapped: "Yes, and don't ask again for commands that start with `rm -rf\n/tmp/a` (p)",
			label:   "Yes, and don't ask again for commands that start with `rm -rf /tmp/a` (p)",
			cmd:     "ls -la /tmp/b",
			want:    "Yes, and don't ask again for commands that start with `rm -rf /tmp/a` (p)",
		},
		{
			name:    "single_line_inline_spacing_authoritative",
			wrapped: "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
			label:   "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
			cmd:     "touch out .txt",
			want:    "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
		},
		{
			name:    "wrapped_inline_spacing_mismatch_rejected",
			wrapped: "Yes, and don't ask again for commands that start with `touch\nout.txt` (p)",
			label:   "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
			cmd:     "touch out .txt",
			want:    "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
		},
		{
			name:    "tab_in_log_at_wrap_rejected",
			wrapped: "Yes, and don't ask again for commands that start with `touch\nout.txt` (p)",
			label:   "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
			cmd:     "touch\tout.txt",
			want:    "Yes, and don't ask again for commands that start with `touch out.txt` (p)",
		},
		{
			name:    "comment_in_cmd_must_not_hijack_prefix_rule",
			wrapped: "Yes, and don't ask again for commands that start with `touch /tmp/file-\nname` (p)",
			label:   "Yes, and don't ask again for commands that start with `touch /tmp/file-name` (p)",
			cmd:     `touch /tmp/file-"name" # touch /tmp/file- name`,
			want:    "Yes, and don't ask again for commands that start with `touch /tmp/file-name` (p)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RefineCodexLabelWithCmd(tc.wrapped, tc.label, tc.cmd); got != tc.want {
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
	resizeCtx := WithPromptCols(context.Background(), 142, func() int { return 40 })
	if err := PressMenuEnterFor(
		resizeCtx, "codex", string(scrWide), want2, true,
		func(context.Context) (string, error) { return scrNarrowAt2, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor across resize 142->40 = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
}

func TestCodexReview2Regressions(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	menu := func(body, opt1, opt2 string) string {
		return body + "\n› 1. " + opt1 + "\n  2. " + opt2 + "\n  Press enter to confirm or esc to cancel"
	}
	cmdHead := "  Would you like to run the following command?\n\n  Environment: local\n\n  $ "

	// Finding 2: command body lines like "write file report" or nested headers
	// must NEVER be mistaken for the Codex prompt header.
	t.Run("finding2_header_in_heredoc", func(t *testing.T) {
		a := menu(cmdHead+"cat <<'EOF'\n  content A\n  write file report\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		b := menu(cmdHead+"cat <<'EOF'\n  content B\n  write file report\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		if MenuPromptSameFor("codex", a, 80, b, 80) {
			t.Fatalf("MenuPromptSameFor must reject different heredoc bodies containing 'write file report'")
		}
		target, err := ResolveMenuEnterTarget("codex", a, []string{"enter"}, "Yes, proceed (y)")
		if err != nil {
			t.Fatalf("ResolveMenuEnterTarget(a) err = %v", err)
		}
		sent := 0
		if err := PressMenuEnterFor(context.Background(), "codex", a, target, false,
			func(context.Context) (string, error) { return b, nil },
			func(context.Context) error { sent++; return nil },
		); !errors.Is(err, ErrMenuChanged) || sent != 0 {
			t.Fatalf("PressMenuEnterFor(heredoc A->B) = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
		}
		// Even a nested "Would you like to run the following command?" inside a
		// heredoc must keep the topmost real header and full body.
		c := menu(cmdHead+"cat <<'EOF'\n  content A\n  Would you like to run the following command?\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		d := menu(cmdHead+"cat <<'EOF'\n  content B\n  Would you like to run the following command?\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		if MenuPromptSameFor("codex", c, 80, d, 80) {
			t.Fatalf("MenuPromptSameFor must keep topmost Codex header when command body repeats header text")
		}
	})

	// Finding 3: whitespace tolerance ONLY at wrap points; alpha\nbeta vs
	// alpha  beta and single-line "release candidate" vs "releasecandidate"
	// must NEVER compare equal.
	t.Run("finding3_whitespace_only_at_wrap_points", func(t *testing.T) {
		heredocA := menu(cmdHead+"python3 - <<'PY'\n  print('''alpha\n  beta''')\n  PY", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		heredocB := menu(cmdHead+"python3 - <<'PY'\n  print('''alpha  beta''')\n  PY", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		if MenuPromptSameFor("codex", heredocA, 80, heredocB, 80) {
			t.Fatalf("MenuPromptSameFor equated alpha\\nbeta with alpha  beta")
		}
		printfA := menu(cmdHead+"printf '%s' 'hello\n  world'", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		printfB := menu(cmdHead+"printf '%s' 'hello  world'", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		if MenuPromptSameFor("codex", printfA, 80, printfB, 80) {
			t.Fatalf("MenuPromptSameFor equated hello\\nworld with hello  world")
		}
		qHead := "Questions 1/1\nWhich directory?"
		qA := menu(qHead, "release candidate", "releasecandidate")
		qB := menu(qHead, "releasecandidate", "release candidate")
		if MenuPromptSameFor("codex", qA, 80, qB, 80) {
			t.Fatalf("MenuPromptSameFor equated swapped 'release candidate' and 'releasecandidate' options")
		}
		if MenuSelectedSameFor("codex", qA, qB) {
			t.Fatalf("MenuSelectedSameFor equated 'release candidate' and 'releasecandidate'")
		}
		if _, err := ResolveMenuEnterTarget("codex", qB, []string{"enter"}, "release candidate"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuEnterTarget('release candidate' on 'releasecandidate') err = %v, want ErrMenuUnreadable", err)
		}
	})

	// Finding 4: backend must reject in-line whitespace mismatch on Codex choice.
	t.Run("finding4_inline_whitespace_choice_rejected", func(t *testing.T) {
		const rule = "Yes, and don't ask again for commands that start with `touch out.txt` (p)"
		shows := cmdHead + "touch out.txt\n› 1. Yes, proceed (y)\n  2. " + rule + "\n  3. No, and tell Codex what to do differently (esc)\n  Press enter to confirm or esc to cancel"
		if _, err := ResolveMenuEnterTarget("codex", shows, []string{"down", "enter"}, "Yes, and don't ask again for commands that start with `touch out .txt` (p)"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuEnterTarget accepted mismatched inline space 'touch out .txt': err=%v", err)
		}
		if _, err := ResolveMenuEnterTarget("codex", shows, []string{"down", "enter"}, "Yes, and don't ask again for commands that start with `touch\tout.txt` (p)"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuEnterTarget accepted tab 'touch\\tout.txt': err=%v", err)
		}
		if got, err := ResolveMenuEnterTarget("codex", shows, []string{"down", "enter"}, rule); err != nil || got != "2. "+rule {
			t.Fatalf("ResolveMenuEnterTarget exact screen target = (%q, %v), want (2. %s, nil)", got, err, rule)
		}
	})

	// Finding 6: partial Codex menu allows down+enter on fully visible option 2
	// (including when Codex scrolls option 3 into view after down), while still
	// refusing truncated options.
	t.Run("finding6_partial_codex_visible_option_answerable", func(t *testing.T) {
		raw60, err := os.ReadFile(filepath.Join("testdata", "codex-width", "0.177.4-60x14-exec-justify-visible.txt"))
		if err != nil {
			t.Fatal(err)
		}
		s60 := string(raw60)
		m60, ok := ParseChoiceMenuFor("codex", s60)
		if !ok || !m60.Scrolled || len(m60.Options) != 2 || m60.Options[1].Truncated {
			t.Fatalf("60x14-exec-justify parsed = (ok=%v, m=%+v), want scrolled with untruncated opt2", ok, m60)
		}
		want2, err := ResolveMenuEnterTarget("codex", s60, []string{"down", "enter"}, m60.Options[1].Label)
		if err != nil || want2 != m60.Options[1].Target {
			t.Fatalf("ResolveMenuEnterTarget 60x14 opt2 = (%q, %v), want (%q, nil)", want2, err, m60.Options[1].Target)
		}
		// Simulate cursor moved to option 2 AND Codex scrolling option 3 into view.
		s60Moved := strings.Replace(
			strings.Replace(s60, "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
			"  2. Yes, and don't ask again", "› 2. Yes, and don't ask again", 1,
		)
		s60MovedScrolled := strings.Replace(
			s60Moved,
			"  Press enter to confirm or esc to cancel",
			"  3. No, and tell Codex what to do differently (esc)\n  Press enter to confirm or esc to cancel",
			1,
		)
		sent := 0
		if err := PressMenuEnterFor(context.Background(), "codex", s60, want2, true,
			func(context.Context) (string, error) { return s60MovedScrolled, nil },
			func(context.Context) error { sent++; return nil },
		); err != nil || sent != 1 {
			t.Fatalf("PressMenuEnterFor 60x14 opt2 scrolled = (err=%v, sent=%d), want (nil, 1)", err, sent)
		}

		// Truncated option 2 on 40x14-exec-short stays refused.
		raw40, err := os.ReadFile(filepath.Join("testdata", "codex-width", "0.177.4-40x14-exec-short-visible.txt"))
		if err != nil {
			t.Fatal(err)
		}
		s40 := string(raw40)
		m40, ok := ParseChoiceMenuFor("codex", s40)
		if !ok || !m40.Scrolled || len(m40.Options) != 2 || !m40.Options[1].Truncated {
			t.Fatalf("40x14-exec-short parsed = (ok=%v, m=%+v), want scrolled with truncated opt2", ok, m40)
		}
		if _, err := ResolveMenuEnterTarget("codex", s40, []string{"down", "enter"}, m40.Options[1].Label); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("40x14-exec-short truncated opt2 down+enter err = %v, want ErrMenuUnreadable", err)
		}
		if _, err := ResolveMenuDigitTarget("codex", s40, []string{"2"}, m40.Options[1].Label); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("40x14-exec-short truncated opt2 digit err = %v, want ErrMenuUnreadable", err)
		}
	})

	// Finding 8: ZWJ emoji display width matches tmux 3.5a and TS textCols.
	t.Run("finding8_zwj_emoji_display_width", func(t *testing.T) {
		if got := MenuDisplayWidth("👩‍💻👩‍💻👩‍💻👩‍💻👩‍💻 abcdefghij"); got != 21 {
			t.Fatalf("MenuDisplayWidth(5x ZWJ + ascii) = %d, want 21", got)
		}
		if got := MenuDisplayWidth("👨‍👩‍👧‍👦👍🏽☀️🇨🇳"); got != 8 {
			t.Fatalf("MenuDisplayWidth(family+skintone+sunVS16+flag) = %d, want 8", got)
		}
		zwjScreen, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "codex-zwj-emoji-width.txt"))
		if err != nil {
			t.Fatal(err)
		}
		m, ok := ParseChoiceMenuFor("codex", string(zwjScreen))
		if !ok || len(m.Options) != 2 || m.Options[1].Label != "Yes, for `touch abcdefghijklmnopq` (p)" {
			t.Fatalf("ZWJ menu parsed = (%v, %+v)", ok, m)
		}
	})

	// Finding 9: CJK-to-CJK wrap preserves real spaces when line broke early,
	// and joins without space only when the wrap was forced at pane width.
	t.Run("finding9_cjk_early_vs_forced_wrap", func(t *testing.T) {
		earlyRaw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-cjk-early-wrap-space.txt"))
		if err != nil {
			t.Fatal(err)
		}
		earlyM, ok := ParseChoiceMenuFor("claude", string(earlyRaw))
		if !ok || len(earlyM.Options) != 2 || earlyM.Options[0].Label != "甲 乙" {
			t.Fatalf("early CJK wrap parsed = (%v, %+v), want '甲 乙'", ok, earlyM)
		}
		forcedRaw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-cjk-forced-wrap-join.txt"))
		if err != nil {
			t.Fatal(err)
		}
		forcedM, ok := ParseChoiceMenuFor("claude", string(forcedRaw))
		if !ok || len(forcedM.Options) != 2 || forcedM.Options[0].Label != "甲乙丙丁戊己" {
			t.Fatalf("forced CJK wrap parsed = (%v, %+v), want '甲乙丙丁戊己'", ok, forcedM)
		}
	})
}

func TestCodexReview3Regressions(t *testing.T) {
	menu := func(body, opt1, opt2 string) string {
		return body + "\n\n› 1. " + opt1 + "\n  2. " + opt2 + "\n\n  Press enter to confirm or esc to cancel"
	}
	const cmdHead = "  Would you like to run the following command?\n\n  Environment: local\n\n  $ "

	// Finding 5: blank lines and leading indentation inside a command body must
	// be preserved in menu prompt comparison; only soft-wrap points are tolerated.
	t.Run("finding5_heredoc_blank_lines_and_indent", func(t *testing.T) {
		noBlank := menu(cmdHead+"cat <<'EOF'\n  alpha\n  beta\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		withBlank := menu(cmdHead+"cat <<'EOF'\n  alpha\n\n  beta\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		withIndent2 := menu(cmdHead+"cat <<'EOF'\n  alpha\n    beta\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		withIndent1 := menu(cmdHead+"cat <<'EOF'\n  alpha\n   beta\n  EOF", "Yes, proceed (y)", "No, and tell Codex what to do differently (esc)")
		fixtureBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "codex-heredoc-blank-indent.txt"))
		if err != nil {
			t.Fatal(err)
		}
		fixtureScreen := string(fixtureBytes)

		if MenuPromptSameFor("codex", withBlank, 80, noBlank, 80) {
			t.Fatalf("MenuPromptSameFor must NOT equate heredoc with blank line against heredoc without blank line")
		}
		if MenuPromptSameFor("codex", withIndent2, 80, noBlank, 80) {
			t.Fatalf("MenuPromptSameFor must NOT equate heredoc with 2-space indented beta against unindented beta")
		}
		if MenuPromptSameFor("codex", withIndent1, 80, noBlank, 80) {
			t.Fatalf("MenuPromptSameFor must NOT equate heredoc with 1-space indented beta against unindented beta")
		}
		if MenuPromptSameFor("codex", fixtureScreen, 80, noBlank, 80) {
			t.Fatalf("MenuPromptSameFor must NOT equate shared fixture (blank line + indent) against unindented heredoc")
		}
		// Positive: same heredoc with blank line + indent wrapped at narrower width must still match.
		wrappedSame := "  Would you like to run the following\n  command?\n\n  Environment: local\n\n  $ cat <<'EOF'\n  alpha\n\n    beta\n  EOF\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do\n     differently (esc)\n\n  Press enter to confirm or esc to\n  cancel"
		if !MenuPromptSameFor("codex", fixtureScreen, 80, wrappedSame, 40) {
			t.Fatalf("MenuPromptSameFor must match same heredoc (keeping blank line + indent) across width wrap")
		}
	})

	// Finding 6: literal double spaces inside permanent-allow backticks must be
	// preserved by the parser and enforced strictly when resolving a submitted choice.
	t.Run("finding6_backtick_literal_spaces", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "codex-backtick-double-space.txt"))
		if err != nil {
			t.Fatal(err)
		}
		screen := string(raw)
		const exactLabel = "Yes, and don't ask again for commands that start with `printf '%s' 'a  b'` (p)"
		const collapsedLabel = "Yes, and don't ask again for commands that start with `printf '%s' 'a b'` (p)"

		m, ok := ParseChoiceMenuFor("codex", screen)
		if !ok || len(m.Options) != 3 {
			t.Fatalf("ParseChoiceMenuFor = (%v, %+v), want 3 options", ok, m)
		}
		if m.Options[1].Label != exactLabel {
			t.Fatalf("option[1].Label = %q, want %q", m.Options[1].Label, exactLabel)
		}
		if _, err := ResolveMenuEnterTarget("codex", screen, []string{"down", "enter"}, collapsedLabel); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuEnterTarget accepted single-space collapsed label %q: err=%v, want ErrMenuUnreadable", collapsedLabel, err)
		}
		if _, err := ResolveMenuDigitTarget("codex", screen, []string{"2"}, collapsedLabel); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuDigitTarget accepted single-space collapsed label %q: err=%v, want ErrMenuUnreadable", collapsedLabel, err)
		}
		if got, err := ResolveMenuEnterTarget("codex", screen, []string{"down", "enter"}, exactLabel); err != nil || got != "2. "+exactLabel {
			t.Fatalf("ResolveMenuEnterTarget(exact) = (%q, %v), want (%q, nil)", got, err, "2. "+exactLabel)
		}
		if got, err := ResolveMenuDigitTarget("codex", screen, []string{"2"}, exactLabel); err != nil || got != "2. "+exactLabel {
			t.Fatalf("ResolveMenuDigitTarget(exact) = (%q, %v), want (%q, nil)", got, err, "2. "+exactLabel)
		}
	})

	// Finding 1 (convo unit): CodexPendingCallMatchesScreen must match all 120
	// real Codex width fixtures against their own input.json and reject
	// mismatched commands, non-tool prompts, and mismatched question prompts.
	t.Run("finding1_pending_call_matches_screen_all_fixtures", func(t *testing.T) {
		dir := filepath.Join("testdata", "codex-width")
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		matched := 0
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), "-visible.txt") {
				continue
			}
			tag := strings.TrimSuffix(e.Name(), "-visible.txt")
			visBytes, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			inBytes, err := os.ReadFile(filepath.Join(dir, tag+"-input.json"))
			if err != nil {
				t.Fatal(err)
			}
			var in codexWidthInput
			if err := json.Unmarshal(inBytes, &in); err != nil {
				t.Fatal(err)
			}
			args := in.Case.Turn[0].Args
			cmd, _ := args["cmd"].(string)
			just, _ := args["justification"].(string)
			ownCall := CodexInstanceMatch{
				Status:        InstanceOK,
				CallID:        "call_own",
				Name:          "exec_command",
				Cmd:           clean(cmd),
				Justification: clean(just),
			}
			if !CodexPendingCallMatchesScreen(ownCall, string(visBytes)) {
				t.Fatalf("%s: CodexPendingCallMatchesScreen(ownCall) = false, want true", tag)
			}
			wrongCall := CodexInstanceMatch{
				Status:        InstanceOK,
				CallID:        "call_wrong",
				Name:          "exec_command",
				Cmd:           "rm -rf /definitely-not-this-command",
				Justification: "different reason",
			}
			if CodexPendingCallMatchesScreen(wrongCall, string(visBytes)) {
				t.Fatalf("%s: CodexPendingCallMatchesScreen(wrongCall) = true, want false", tag)
			}
			matched++
		}
		if matched != 120 {
			t.Fatalf("checked %d fixtures, want 120", matched)
		}

		// Non-tool prompts (e.g. Implement this plan?, Trust this folder?) must
		// never bind to a pending tool call.
		planScreen := "  Plan body\n\n  Implement this plan?\n\n› 1. Yes, implement this plan\n  2. No, stay in Plan mode\n\n  Press enter to confirm or esc to go back"
		anyExec := CodexInstanceMatch{Status: InstanceOK, CallID: "call_1", Name: "exec_command", Cmd: "touch out.txt"}
		if CodexPendingCallMatchesScreen(anyExec, planScreen) {
			t.Fatal("Implement this plan? must not match a pending exec_command")
		}
		qScreen := "Questions 1/1\nWhich release?\n› 1. release candidate\n  2. release  candidate\n  tab to add notes | enter to submit answer"
		if CodexPendingCallMatchesScreen(anyExec, qScreen) {
			t.Fatal("Questions 1/1 must not match a pending exec_command")
		}
		qMatch := CodexInstanceMatch{Status: InstanceOK, CallID: "call_q", Name: "request_user_input", Questions: []string{"Which release?"}}
		if !CodexPendingCallMatchesScreen(qMatch, qScreen) {
			t.Fatal("Questions 1/1 must match matching request_user_input")
		}
		qWrong := CodexInstanceMatch{Status: InstanceOK, CallID: "call_q2", Name: "request_user_input", Questions: []string{"Different question?"}}
		if CodexPendingCallMatchesScreen(qWrong, qScreen) {
			t.Fatal("Questions 1/1 must not match request_user_input with different question")
		}
	})
}
