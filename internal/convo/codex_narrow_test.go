package convo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wrapCodexCols simulates Codex CLI's terminal line wrapping at a given pane
// width: CJK/wide runes take 2 display columns, words break on spaces when
// possible, and tokens/paths wider than the available line width are hard-split
// mid-token at column boundaries.
func wrapCodexCols(text string, firstPrefix, contPrefix string, cols int) []string {
	firstW := cols - MenuDisplayWidth(firstPrefix)
	contW := cols - MenuDisplayWidth(contPrefix)
	if firstW < 4 {
		firstW = 4
	}
	if contW < 4 {
		contW = 4
	}
	var out []string
	curPrefix := firstPrefix
	limit := firstW
	var line strings.Builder
	lineW := 0

	flush := func() {
		out = append(out, curPrefix+line.String())
		line.Reset()
		lineW = 0
		curPrefix = contPrefix
		limit = contW
	}

	// Tokenize into runs separated by single spaces; CJK runes can break between
	// any two runes (as Codex/unicode-width line-wrapping does).
	runes := []rune(text)
	i := 0
	for i < len(runes) {
		// Consume space separator
		if runes[i] == ' ' {
			if lineW > 0 {
				// Look ahead to next token to decide whether it fits after a space
				nextTok, _ := nextCodexToken(runes, i+1)
				nextW := MenuDisplayWidth(string(nextTok))
				if lineW+1+nextW <= limit {
					line.WriteRune(' ')
					lineW++
				} else if lineW+1 <= limit && nextW > contW {
					// Even on a fresh line the next token won't fit; flush first so
					// Codex puts the long path on a new line (matching screen53/22).
					flush()
				} else {
					flush()
				}
			}
			i++
			continue
		}
		tok, nextIdx := nextCodexToken(runes, i)
		tokW := MenuDisplayWidth(string(tok))
		if lineW == 0 {
			if tokW <= limit {
				line.WriteString(string(tok))
				lineW += tokW
			} else {
				// Hard-break oversized token across lines by column width.
				for _, r := range tok {
					rw := MenuDisplayWidth(string(r))
					if lineW > 0 && lineW+rw > limit {
						flush()
					}
					line.WriteRune(r)
					lineW += rw
				}
			}
		} else if lineW+tokW <= limit {
			line.WriteString(string(tok))
			lineW += tokW
		} else {
			flush()
			if tokW <= limit {
				line.WriteString(string(tok))
				lineW += tokW
			} else {
				for _, r := range tok {
					rw := MenuDisplayWidth(string(r))
					if lineW > 0 && lineW+rw > limit {
						flush()
					}
					line.WriteRune(r)
					lineW += rw
				}
			}
		}
		i = nextIdx
	}
	if lineW > 0 || len(out) == 0 {
		out = append(out, curPrefix+line.String())
	}
	return out
}

func nextCodexToken(runes []rune, start int) ([]rune, int) {
	if start >= len(runes) {
		return nil, start
	}
	r0 := runes[start]
	// Wide (CJK) runes wrap individually.
	if MenuDisplayWidth(string(r0)) >= 2 {
		return runes[start : start+1], start + 1
	}
	end := start + 1
	for end < len(runes) && runes[end] != ' ' && MenuDisplayWidth(string(runes[end])) < 2 {
		end++
	}
	return runes[start:end], end
}

func buildCodexApprovalScreenAtWidth(cols int, header, envLine, reason, cmd string, opts []string) string {
	var lines []string
	// Include preceding Codex scrollback (including wide/CJK text and Running spinner)
	// just like real screen53.txt / screen22.txt.
	lines = append(lines, wrapCodexCols("我会申请工作区外的写入权限，只执行你指定的命令。", "• ", "  ", cols)...)
	lines = append(lines, "")
	runLine := "    ▸ Running " + cmd
	// Truncate running status line to cols (like Codex's single-line status)
	var cutRun strings.Builder
	w := 0
	for _, r := range runLine {
		rw := MenuDisplayWidth(string(r))
		if w+rw > cols {
			break
		}
		cutRun.WriteRune(r)
		w += rw
	}
	lines = append(lines, cutRun.String(), "", "")
	lines = append(lines, wrapCodexCols(header, "  ", "  ", cols)...)
	lines = append(lines, "")
	if envLine != "" {
		lines = append(lines, wrapCodexCols(envLine, "  ", "  ", cols)...)
		lines = append(lines, "")
	}
	if reason != "" {
		lines = append(lines, "  Reason:")
		lines = append(lines, wrapCodexCols(reason, "  ", "  ", cols)...)
		lines = append(lines, "")
	}
	if cmd != "" {
		lines = append(lines, wrapCodexCols("$ "+cmd, "  ", "  ", cols)...)
		lines = append(lines, "", "")
	}
	for i, opt := range opts {
		lead := fmt.Sprintf("  %d. ", i+1)
		if i == 0 {
			lead = fmt.Sprintf("› %d. ", i+1)
		}
		lines = append(lines, wrapCodexCols(opt, lead, "     ", cols)...)
	}
	lines = append(lines, "")
	lines = append(lines, wrapCodexCols("Press enter to confirm or esc to cancel", "  ", "  ", cols)...)
	return strings.Join(lines, "\n") + "\n"
}

func TestCodexNarrowRealFixturesAndWidthMatrix(t *testing.T) {
	b53, err := os.ReadFile(filepath.Join("testdata", "codex-narrow-53.txt"))
	if err != nil {
		t.Fatalf("read codex-narrow-53.txt: %v", err)
	}
	b22, err := os.ReadFile(filepath.Join("testdata", "codex-narrow-22.txt"))
	if err != nil {
		t.Fatalf("read codex-narrow-22.txt: %v", err)
	}
	screen53 := string(b53)
	screen22 := string(b22)

	m53, ok53 := ParseChoiceMenuForWithCols("codex", screen53, 53)
	m22, ok22 := ParseChoiceMenuForWithCols("codex", screen22, 22)
	if !ok53 || !ok22 {
		t.Fatalf("ParseChoiceMenuForWithCols failed: ok53=%v ok22=%v", ok53, ok22)
	}
	if len(m53.Options) != 3 || len(m22.Options) != 3 {
		t.Fatalf("expected 3 options on both screens, got %d and %d", len(m53.Options), len(m22.Options))
	}
	if !MenuPromptSameFor("codex", screen53, 53, screen22, 22) {
		t.Errorf("MenuPromptSameFor(codex, screen53@53, screen22@22) = false, want true\nsubject53:\n%q\nsubject22:\n%q", m53.Subject, m22.Subject)
	}
	if !MenuPromptSameFor("codex", screen22, 22, screen53, 53) {
		t.Errorf("MenuPromptSameFor(codex, screen22@22, screen53@53) = false, want true")
	}
	// Unknown pane width on either side MUST fail closed (strict newline comparison).
	if MenuPromptSameFor("codex", screen53, 0, screen22, 22) || MenuPromptSameFor("codex", screen53, 53, screen22, 0) || MenuPromptSameFor("codex", screen53, 0, screen22, 0) {
		t.Errorf("MenuPromptSameFor must fail closed when either screen width is unknown (0)")
	}

	const (
		origHeader = "Would you like to run the following command?"
		origEnv    = "Environment: local"
		origReason = "当前沙箱为只读，是否允许在工作区外执行指定的 touch 命令？"
		origCmd    = "touch /home/ihainan/tmp/corral/ux114/outside-cxtest-v3.txt"
	)
	origOpts := []string{
		"Yes, proceed (y)",
		"Yes, and don't ask again for commands that start with `touch /home/ihainan/tmp/corral/ux114/outside-cxtest-v3.txt` (p)",
		"No, and tell Codex what to do differently (esc)",
	}

	// Width matrix: every width from 20 to 120 columns must match screen53 and screen22.
	for cols := 20; cols <= 120; cols++ {
		sw := buildCodexApprovalScreenAtWidth(cols, origHeader, origEnv, origReason, origCmd, origOpts)
		if !MenuPromptSameFor("codex", screen53, 53, sw, cols) {
			mw, okw := ParseChoiceMenuForWithCols("codex", sw, cols)
			subjW := ""
			if mw != nil {
				subjW = mw.Subject
			}
			t.Errorf("width %d: MenuPromptSameFor(codex, screen53@53, w%d) = false (ok=%v)\nsubject53:\n%q\nsubjectW:\n%q", cols, cols, okw, m53.Subject, subjW)
			break
		}
		if !MenuPromptSameFor("codex", sw, cols, screen53, 53) {
			t.Errorf("width %d: MenuPromptSameFor(codex, w%d, screen53@53) = false", cols, cols)
			break
		}
		if !MenuPromptSameFor("codex", screen22, 22, sw, cols) {
			t.Errorf("width %d: MenuPromptSameFor(codex, screen22@22, w%d) = false", cols, cols)
			break
		}
	}

	// Negative / safety cases: distinct prompts must STILL be rejected at both 53 and 22 cols.
	negatives := []struct {
		name   string
		screen string
	}{
		{
			name:   "different_command",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, origReason, "rm /home/ihainan/tmp/corral/ux114/outside-cxtest-v3.txt", origOpts),
		},
		{
			name:   "path_differs_by_one_char",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, origReason, "touch /home/ihainan/tmp/corral/ux114/outside-cxtest-v4.txt", origOpts),
		},
		{
			name:   "path_differs_mid_segment",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, origReason, "touch /home/ihainan/tmp/corral/ux115/outside-cxtest-v3.txt", origOpts),
		},
		{
			name:   "different_reason",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, "当前沙箱为可写，是否允许在工作区外执行指定的 touch 命令？", origCmd, origOpts),
		},
		{
			name: "different_option_text",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, origReason, origCmd, []string{
				"Yes, always proceed (y)",
				origOpts[1],
				origOpts[2],
			}),
		},
		{
			name: "different_option_count",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv, origReason, origCmd, []string{
				origOpts[0],
				origOpts[2],
			}),
		},
		{
			name:   "missing_environment_line",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, "", origReason, origCmd, origOpts),
		},
		{
			name:   "extra_body_line",
			screen: buildCodexApprovalScreenAtWidth(22, origHeader, origEnv+"\n  Permission rule: outside-workspace", origReason, origCmd, origOpts),
		},
	}
	for _, tc := range negatives {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if MenuPromptSameFor("codex", screen53, 53, tc.screen, 22) {
				t.Errorf("MenuPromptSameFor(codex, screen53, %s) = true, want false", tc.name)
			}
			if MenuPromptSameFor("codex", screen22, 22, tc.screen, 22) {
				t.Errorf("MenuPromptSameFor(codex, screen22, %s) = true, want false", tc.name)
			}
		})
	}
}

func TestOtherAgentsNarrowMenuPromptSame(t *testing.T) {
	// 1. Devin: real wide (80) vs narrow (44) approval fixtures match, while a different command rejects.
	t.Run("devin_wide_vs_narrow", func(t *testing.T) {
		wide, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "04-approve-exec.txt"))
		if err != nil {
			t.Fatal(err)
		}
		narrow, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "04b-approve-exec-narrow.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !MenuPromptSameFor("devin", string(wide), 80, string(narrow), 44) {
			t.Errorf("MenuPromptSameFor(devin, wide@80, narrow@44) = false, want true")
		}
		diffCmd := strings.Replace(string(narrow), "cat a.txt", "cat b.txt", 1)
		if MenuPromptSameFor("devin", string(wide), 80, diffCmd, 44) {
			t.Errorf("MenuPromptSameFor(devin, wide, diffCmd) = true, want false")
		}
	})

	// 2. Antigravity CLI (agy): single-line header + width-wrapped path/CJK body matches;
	// multi-line wrapped non-Codex headers safely reject (Rule 7).
	t.Run("agy_narrow_wrapped_body_single_line_header", func(t *testing.T) {
		wide := strings.Join([]string{
			"Earlier output from previous step",
			"Allow running this command?",
			"  touch /home/ihainan/tmp/corral/ux114/outside-agy-v3.txt",
			"  在工作区外创建测试文件",
			"",
			"› 1. Allow once",
			"  2. Always allow /home/ihainan/tmp/corral/ux114/outside-agy-v3.txt",
			"  3. Deny",
			"",
			"1-3 to select · Esc to cancel",
		}, "\n")
		narrow := strings.Join([]string{
			"Different scrollback line",
			"Allow running this command?",
			"  touch",
			"  /home/ihainan/tmp/corral/",
			"  ux114/outside-agy-v3.txt",
			"  在工作区外创建测试文件",
			"",
			"› 1. Allow once",
			"  2. Always allow /home/",
			"     ihainan/tmp/corral/",
			"     ux114/outside-agy-",
			"     v3.txt",
			"  3. Deny",
			"",
			"1-3 to select · Esc",
		}, "\n")
		if !MenuPromptSameFor("agy", wide, 80, narrow, 28) {
			t.Errorf("MenuPromptSameFor(agy, wide@80, narrow@28) = false, want true")
		}
		if !MenuPromptSameFor("agy", narrow, 28, wide, 80) {
			t.Errorf("MenuPromptSameFor(agy, narrow@28, wide@80) = false, want true")
		}
		diffPath := strings.Replace(narrow, "v3.txt", "v4.txt", 1)
		if MenuPromptSameFor("agy", wide, 80, diffPath, 28) {
			t.Errorf("MenuPromptSameFor(agy, wide, diffPath) = true, want false")
		}
	})

	// 3. OpenCode horizontal menu: single-line header + wrapped body at exact width rejects different command.
	t.Run("opencode_narrow_wrapped_body", func(t *testing.T) {
		wide := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ touch /home/ihainan/tmp/corral/ux114/outside-oc-v3.txt\n  ┃\n  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
		same := wide
		diffCmd := strings.Replace(wide, "v3.txt", "v4.txt", 1)
		if !MenuPromptSameFor("opencode", wide, 90, same, 90) {
			t.Errorf("MenuPromptSameFor(opencode, wide, same) = false, want true")
		}
		if MenuPromptSameFor("opencode", wide, 90, diffCmd, 90) {
			t.Errorf("MenuPromptSameFor(opencode, wide, diffCmd) = true, want false")
		}
	})
}

// TestMenuPromptSafetyHardRule enforces the hard safety invariant:
// prompt comparison may ONLY reject on uncertainty (false negative), NEVER
// equate distinct prompts (false positive). Subject slicing may ONLY expand
// upward to the earliest header candidate after the turn boundary, never shrink.
func TestMenuPromptSafetyHardRule(t *testing.T) {
	// 1. Antigravity body ending with 3-line "Would you like to / run / this check again?"
	t.Run("agy_body_tail_would_you_like_to_3lines", func(t *testing.T) {
		mk := func(withHead bool, op string) string {
			var lines []string
			if withHead {
				lines = append(lines, "Allow execution?")
			}
			lines = append(lines,
				op,
				"Would you like to",
				"run",
				"this check again?",
				"",
				"› 1. Allow once",
				"  2. Deny",
				"",
				"1-2 to select · Esc to cancel",
			)
			return strings.Join(lines, "\n")
		}
		for _, cols := range []int{80, 22, 0} {
			if MenuPromptSameFor("agy", mk(true, "run first operation"), cols, mk(true, "run second operation"), cols) {
				t.Errorf("cols=%d: agy prompt with 3-line tail pseudo-header (with top header) must return false", cols)
			}
			if MenuPromptSameFor("agy", mk(false, "run first operation"), cols, mk(false, "run second operation"), cols) {
				t.Errorf("cols=%d: agy prompt with 3-line tail pseudo-header (without top header) must return false", cols)
			}
		}
	})

	// 2. Antigravity body containing "Bash / command" below real header: earliest candidate wins.
	t.Run("agy_body_tail_bash_command_earliest_wins", func(t *testing.T) {
		mk := func(op string) string {
			return strings.Join([]string{
				"Allow execution?",
				op,
				"Bash",
				"command",
				"",
				"› 1. Allow once",
				"  2. Deny",
				"",
				"1-2 to select · Esc to cancel",
			}, "\n")
		}
		for _, cols := range []int{80, 22, 0} {
			if MenuPromptSameFor("agy", mk("run first operation"), cols, mk("run second operation"), cols) {
				t.Errorf("cols=%d: agy prompt with trailing Bash/command pseudo-header must return false", cols)
			}
		}
	})

	// 3. Codex clipped "Folder access" leaving differing paths above 3-line "Trust / this / folder?"
	t.Run("codex_clipped_folder_access_3line_trust", func(t *testing.T) {
		mk := func(dir string) string {
			return strings.Join([]string{
				"  " + dir,
				"",
				"  Trust",
				"  this",
				"  folder?",
				"  Codex can read files here.",
				"",
				"› 1. Yes, trust this folder",
				"  2. No, exit",
				"",
				"  Press enter to confirm or esc to go back",
			}, "\n")
		}
		for _, cols := range []int{80, 22, 0} {
			if MenuPromptSameFor("codex", mk("/one/project"), cols, mk("/two/project"), cols) {
				t.Errorf("cols=%d: codex clipped Folder access with differing paths must return false", cols)
			}
		}
		// Full Folder access (header intact) matches when wrapped at actual 26-col width, and rejects different paths.
		mkFull := func(dir string, cols int) string {
			var lines []string
			lines = append(lines, "  Folder access", "", "  "+dir, "")
			lines = append(lines, wrapCodexCols("Trust this folder? Codex can read files here.", "  ", "  ", cols-2)...)
			lines = append(lines, "", "› 1. Yes, trust this folder", "  2. No, exit", "")
			lines = append(lines, wrapCodexCols("Press enter to confirm or esc to go back", "  ", "  ", cols-2)...)
			return strings.Join(lines, "\n")
		}
		if !MenuPromptSameFor("codex", mkFull("/one/project", 80), 80, mkFull("/one/project", 28), 28) {
			t.Errorf("codex full Folder access with same path across wrap (80->28) must return true")
		}
		if MenuPromptSameFor("codex", mkFull("/one/project", 80), 80, mkFull("/two/project", 28), 28) {
			t.Errorf("codex full Folder access with different path must return false")
		}
	})

	// 4. Pseudo-header with leading Tab or full-width space (U+3000) + MenuLineLeadIndent parity.
	t.Run("leading_tab_and_fullwidth_space_indent", func(t *testing.T) {
		indentCases := []struct {
			line string
			want int
		}{
			{"plain", 0},
			{" one", 1},
			{"  two", 2},
			{"\ttab", 2},
			{" \tspace_tab", 3},
			{"\u3000fullwidth", 2},
			{"│\ttab_boxed│", 2},
			{"│ one_boxed │", 1},
			{"│  two_boxed│", 2},
		}
		for _, tc := range indentCases {
			if got := MenuLineLeadIndent(tc.line); got != tc.want {
				t.Errorf("MenuLineLeadIndent(%q) = %d, want %d", tc.line, got, tc.want)
			}
		}

		mkTab := func(body, lead string, wrapped bool) string {
			tail := []string{lead + "Would you like to", "  proceed?"}
			if !wrapped {
				tail = []string{lead + "Would you like to proceed?"}
			}
			lines := append([]string{"△ Permission required", "   " + body}, tail...)
			lines = append(lines, "", "› 1. Allow once", "  2. Deny", "", "1-2 to select · Esc to cancel")
			return strings.Join(lines, "\n")
		}
		for _, cols := range []int{80, 22, 0} {
			if MenuPromptSameFor("agy", mkTab("different body A", "\t", true), cols, mkTab("different body B", "\t", false), cols) {
				t.Errorf("cols=%d: tab-indented pseudo-header must not hide differing body above it", cols)
			}
			if MenuPromptSameFor("agy", mkTab("different body A", "\u3000", true), cols, mkTab("different body B", "\u3000", false), cols) {
				t.Errorf("cols=%d: full-width-space-indented pseudo-header must not hide differing body above it", cols)
			}
		}
		mkNoOuter := func(body, lead string) string {
			return strings.Join([]string{
				body,
				lead + "Would you like to",
				"  proceed?",
				"",
				"› 1. Allow once",
				"  2. Deny",
				"",
				"1-2 to select · Esc to cancel",
			}, "\n")
		}
		for _, cols := range []int{80, 22, 0} {
			if MenuPromptSameFor("agy", mkNoOuter("op A", "\t"), cols, mkNoOuter("op B", "\t"), cols) {
				t.Errorf("cols=%d: tab-indented pseudo-header without outer header must not drop differing line above", cols)
			}
		}
	})

	// 5. Codex scrollback pseudo-header above real approval without turn boundary:
	// must fail safe (reject mismatching scrollback, never equate distinct approvals).
	t.Run("codex_scrollback_pseudo_header_fail_safe", func(t *testing.T) {
		b53, err := os.ReadFile(filepath.Join("testdata", "codex-narrow-53.txt"))
		if err != nil {
			t.Fatal(err)
		}
		s53 := string(b53)
		idx := strings.Index(s53, "  Would you like to")
		if idx < 0 {
			t.Fatal("missing header in codex-narrow-53.txt")
		}
		ask := s53[idx:]
		prior := strings.Join([]string{
			"  Would you like to",
			"  make the following",
			"  edits?",
			"  Description: earlier output",
			"",
			"",
		}, "\n")
		if MenuPromptSameFor("codex", prior+ask, 53, ask, 53) {
			t.Errorf("codex scrollback pseudo-header without turn boundary must fail safe (return false), not shrink subject")
		}
		askOther := strings.Replace(ask, "outside-cxtest-v3.txt", "outside-cxtest-v4.txt", -1)
		if MenuPromptSameFor("codex", prior+ask, 53, prior+askOther, 53) {
			t.Errorf("codex distinct commands beneath scrollback pseudo-header must return false")
		}
	})
}

// TestReview2ExactNegativeSnapshots reproduces every exact negative snapshot
// pair from the adversarial review (.brief/leftover-review2.txt). Every pair
// MUST return false across 80-col, 22-col, and unknown (0-col) comparisons.
func TestReview2ExactNegativeSnapshots(t *testing.T) {
	agy := func(body ...string) string {
		lines := append(append([]string{}, body...), "",
			"› 1. Allow once", "  2. Deny", "", "1-2 to select · Esc to cancel")
		return strings.Join(lines, "\n")
	}
	codex := func(body ...string) string {
		lines := append(append([]string{}, body...), "",
			"› 1. Yes, proceed (y)", "  2. No, and tell Codex what to do differently (esc)",
			"", "  Press enter to confirm or esc to go back")
		return strings.Join(lines, "\n")
	}
	heading := []string{"  Would you like to run the following command?", ""}
	devin := func(body ...string) string {
		lines := append([]string{" ● Running command"}, body...)
		lines = append(lines, "",
			"❭ Allow  Write(~/projects/demo)", "  Accept edits mode", "  Bypass mode", "  Deny",
			"", "↑↓ select · e edit · ↵ confirm · esc cancel")
		return strings.Join(lines, "\n")
	}
	opencode := func(body ...string) string {
		lines := append([]string{"  ┃", "  ┃  \x1b[33m△ Permission required\x1b[0m", "  ┃"}, body...)
		lines = append(lines, "  ┃",
			"  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm",
			"  ┃                                                  ~/proj")
		return strings.Join(lines, "\n")
	}
	claude := func(body ...string) string {
		lines := append([]string{"──────────────────────────────────────────────", " Bash command", ""}, body...)
		lines = append(lines, "   Sample command", "", " Do you want to proceed?",
			" ❯ 1. Yes", "   2. No", "", " Esc to cancel · Tab to amend · ctrl+e to explain")
		return strings.Join(lines, "\n")
	}

	cases := []struct {
		name  string
		agent string
		a     string
		b     string
	}{
		{
			name:  "Agy_1_heredoc_real_newline_vs_single_line",
			agent: "agy",
			a:     agy("Allow execution?", "$ cat <<'EOF'", "Would you li", "ke to run the following command?", "EOF"),
			b:     agy("Allow execution?", "$ cat <<'EOF'", "Would you like to run the following command?", "EOF"),
		},
		{
			name:  "Agy_2_clipped_header_3line_pseudo_header",
			agent: "agy",
			a:     agy("run ALPHA", "Would you like to", "run the following", "command?"),
			b:     agy("run BRAVO", "Would you like to", "run the following", "command?"),
		},
		{
			name:  "Codex_1_clipped_header_update_available_in_body",
			agent: "codex",
			a:     codex("  ALPHA", "  Update available", "  $ printf OK"),
			b:     codex("  BRAVO", "  Update available", "  $ printf OK"),
		},
		{
			name:  "Codex_2_heredoc_decorative_box_lines",
			agent: "codex",
			a:     codex(append(append([]string{}, heading...), "  $ cat <<'EOF'", "  ────────", "  EOF")...),
			b:     codex(append(append([]string{}, heading...), "  $ cat <<'EOF'", "  ━━━━━━━━", "  EOF")...),
		},
		{
			name:  "Codex_3_quoted_newline_vs_concatenated",
			agent: "codex",
			a:     codex(append(append([]string{}, heading...), "  $ printf '%s' 'red", "  blue'")...),
			b:     codex(append(append([]string{}, heading...), "  $ printf '%s' 'redblue'")...),
		},
		{
			name:  "Devin_quoted_newline_vs_concatenated",
			agent: "devin",
			a:     devin(" │ $ printf '%s' 'red", " └   blue'"),
			b:     devin(" └ $ printf '%s' 'redblue'"),
		},
		{
			name:  "OpenCode_quoted_newline_vs_concatenated",
			agent: "opencode",
			a:     opencode("  ┃  $ printf '%s' 'red", "  ┃  blue'"),
			b:     opencode("  ┃  $ printf '%s' 'redblue'"),
		},
		{
			name:  "Claude_quoted_newline_vs_concatenated",
			agent: "claude",
			a:     claude("   printf '%s' 'red", "   blue'"),
			b:     claude("   printf '%s' 'redblue'"),
		},
	}

	for _, tc := range cases {
		for _, cols := range []int{80, 22, 0} {
			t.Run(fmt.Sprintf("%s_cols%d", tc.name, cols), func(t *testing.T) {
				if MenuPromptSameFor(tc.agent, tc.a, cols, tc.b, cols) {
					t.Errorf("MenuPromptSameFor(%q, A, %d, B, %d) = true, want false", tc.agent, cols, cols)
				}
				if MenuPromptSameFor(tc.agent, tc.b, cols, tc.a, cols) {
					t.Errorf("MenuPromptSameFor(%q, B, %d, A, %d) = true, want false", tc.agent, cols, cols)
				}
			})
		}
	}
}
