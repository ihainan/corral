package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Who has Claude Code's input box, on real screens (testdata/view: Claude
// Code 2.1.314 against a stand-in API, and real panes cut to their input box
// and what is under it), by claudeOwner and by the host's awk alike.
var ownerCases = []struct {
	file          string
	before, after string
}{
	{"main-plain.txt", "main", "main"},
	{"main-renamed.txt", "main", "main"},       // (a renamed session's name on the box's top rule)
	{"main-draft-nbsp.txt", "main", "main"},    // (a no-break space after ❯, a draft in the box)
	{"main-headsup.txt", "main", "main"},       // (a card of Claude Code's above the box)
	{"main-busy-queued.txt", "main", "main"},   // (at work, a message queued)
	{"main-agents-footer.txt", "main", "main"}, // (subagents listed under it, "● main" the one shown)
	{"subagent-list-cursor.txt", "subagent", "subagent"},
	{"subagent-typed.txt", "subagent", "subagent"},
	{"subagent-live-fullscreen.txt", "subagent", "subagent"},
	{"list-focus-main.txt", "list", "list"},       // (the list of agents holds the keys)
	{"sessions-view.txt", "sessions", "sessions"}, // (← on an empty input: a message there starts a session)
	{"permission-dialog.txt", "none", "none"},     // (a dialog in the box's place)
	// (Fullscreen, a mouse-reporting terminal: a ❯ left on the row last
	// clicked or tapped, the box's status line still drawn — agent-view.md.)
	{"main-hover-main.txt", "main", "main"},
	{"main-hover-sub.txt", "main", "main"},
	{"subagent-hover-cursor.txt", "subagent", "subagent"},
	{"list-focus-from-sub.txt", "subagent", "subagent"}, // (main not the one shown: subagent first)
	{"list-focus-hover-sub.txt", "list", "list"},
	{"list-focus-main-hover.txt", "list", "list"},
	// Real Claude Code 2.1.333 shell-mode idle/after screens (normal ❯ prompt unchanged).
	{"shell-00-idle.txt", "main", "main"},
	{"shell-02-after.txt", "main", "main"},
}

// Screens made up for what the real ones above have not shown.
var ownerMade = []struct {
	name, screen  string
	before, after string
}{
	{"placeholder alone, no list", "──────────\n❯ Message @general-purpose…\n──────────\n  ⏵⏵ auto mode on\n", "subagent", "main"},
	// (A long name cut, its own "…" before the placeholder's — review563.)
	{"a long name's placeholder", "──────────\n❯ Message @code-modernization:……\n──────────\n  ⏵⏵ auto mode on\n", "subagent", "main"},
	{"a no-break space inside: a draft", "──────────\n❯ Message\u00a0@team…\n──────────\n  ⏵⏵ auto mode on\n", "main", "main"},
	// (Not the placeholder whole: a draft of the person's — review562.)
	{"our text begins with the placeholder's words", "──────────\n❯ Message @team about it\n──────────\n  ⏵⏵ auto mode on\n", "main", "main"},
	{"a draft ending as the placeholder, with blanks", "──────────\n❯ Message @team please review…\n──────────\n  ⏵⏵ auto mode on\n", "main", "main"},
	{"the thread quotes a footer and a box", "❯ ◯ main\n  enter to return · space to reply\n──────────\n❯ old\n──────────\nsome answer\n──────────\n❯ \n──────────\n  ⏵⏵ auto mode on\n", "main", "main"},
	{"a box with no rule under it", "──────────\n❯ \n  ⏵⏵ auto mode on\n", "none", "none"},
	{"blank lines at the end, CRs", "──────────\r\n❯ \r\n──────────\r\n  ◯ main\r\n  ● Explore  x\r\n\r\n \r\n", "subagent", "subagent"},
	{"nothing", "", "none", "none"},
	{"a multi-line draft", "──────────\n❯ first line\n  second line\n──────────\n  ● main\n  ◯ Plan  thinking\n", "main", "main"},
	{"heavy rules", "━━━━━━━━━━\n❯ \n━━━━━━━━━━\n", "main", "main"},
	{"wrapped: the sessions view's words", "──────────\n❯ describe a\n  task for a\n  new session\n──────────\n  enter to\n  return\n", "sessions", "sessions"},
	{"wrapped: the list's keys", "──────────\n❯ \n──────────\n  ↑/↓ to\n  select\n", "list", "list"},
	{"wrapped placeholder", "──────────\n❯ Message\n  @general-purpose…\n──────────\n", "subagent", "main"},
	{"a picker under an old box", "──────────\n❯ \n──────────\n Select model\n ❯ 1. Default\n   2. Opus\n Enter to select · Esc to cancel\n", "none", "none"},
	{"ideographic spaces are no blank lines", "──────────\n❯ \n──────────\n" + strings.Repeat("\u3000\n", 13), "none", "none"},
	{"a CR inside a line", "──────────\n❯ Message \r@general-purpose…\n──────────\n", "main", "main"},
	// (A subagent's description holding a hint's words: refused, as unsure — review556.)
	{"an agent's description with a hint's words: unsure", "──────────\n❯ \n──────────\n  ● main\n  ◯ Explore  inspect Enter to confirm handler\n", "none", "none"},
	{"a hint after the agents, two spaces in it", "──────────\n❯ \n──────────\n  ● main\n  ◯ Explore  x\n  ● Enter  to confirm · Esc to cancel\n", "none", "none"},
	{"the list's keys after the agents, two spaces", "──────────\n❯ \n──────────\n  ● main\n  ◯ Explore  x\n  ● ↑/↓  to select\n", "list", "list"},
	{"a picker drawn with bullets, its keys too", "──────────\n❯ \n──────────\n Select model\n  ● Default\n  ◯ Opus\n  ● Enter to select · Esc to cancel\n", "none", "none"},
	{"a bullet hint: confirm", "──────────\n❯ \n──────────\n  ● Enter to confirm · Esc to cancel\n", "none", "none"},
	{"a bullet hint after the agents: the list's keys", "──────────\n❯ \n──────────\n  ● main\n  ◯ Explore  x\n  ● ↑/↓ to select\n", "list", "list"},
	{"a bullet hint: the sessions' view", "──────────\n❯ \n──────────\n  ● enter to return · space to reply\n", "sessions", "sessions"},
	// (A picker under the box has its cursor on one of its choices: refused, whatever its rows look like.
	// One without a cursor is no picker of Claude Code's: its pickers keep the cursor on a choice.)
	{"a branch picker, its cursor on main", "──────────\n❯ \n──────────\n Select git branch\n❯ ● main\n  ◯ feature/login  Add login\n", "list", "list"},
	{"a branch picker, its cursor on another", "──────────\n❯ \n──────────\n Select git branch\n  ● main\n❯ ◯ feature/login  Add login\n", "list", "list"},
	{"agents with a trailing space", "──────────\n❯ \n──────────\n  ● main \n  ◯ Explore  inspect the handler\n", "main", "main"},
	{"wrapped: a picker's keys", "──────────\n❯ \n──────────\n  Esc to\n  cancel\n", "none", "none"},
	{"a numbered choice under the box", "──────────\n❯ \n──────────\n  1. Yes\n  2. No\n", "none", "none"},
	{"too much under the box", "──────────\n❯ \n──────────\n" + strings.Repeat("  status\n", 13), "none", "none"},
	{"many agents listed", "──────────\n❯ \n──────────\n  ⏵⏵ auto mode on\n\n  ● main\n" + strings.Repeat("  ◯ Explore  reading\n", 15), "main", "main"},
	// (Main shown as the one in front: the box's words are a draft, whatever they are — review561.)
	{"main shown, a draft with a placeholder's words", "──────────\n❯ Message @team, the report\n──────────\n  ⏸ manual mode on\n\n  ● main\n  ◯ Explore  x\n", "main", "main"},
	{"main shown, a draft with the sessions' words", "──────────\n❯ describe a task for a new session\n──────────\n  ⏸ manual mode on\n\n  ● main\n  ◯ Explore  x\n", "main", "main"},
	// (Words of a description, or a picker's title: not the line of the keys — review559.)
	{"a picker's title with a mode's words", "──────────\n❯ \n──────────\n Select branch (? for shortcuts)\n  ● main\n❯ ◯ feature/login  Add login\n", "list", "list"},
	{"a description with a mode's mark", "──────────\n❯ \n──────────\n  ● main\n❯ ◯ Explore  ⏸ pause the job\n", "list", "list"},
	// (The ❯ of a click: taken for one only under the box's own status line.)
	{"a click's ❯ under the busy status line", "──────────\n❯ \n──────────\n  ⏵⏵ auto mode on · esc to interrupt\n\n  ● main\n❯ ◯ Explore  x\n", "main", "main"},
	{"a ❯ on a row, no status line: the cursor", "──────────\n❯ \n──────────\n\n  ● main\n❯ ◯ Explore  x\n", "list", "list"},
	{"a status line under the list is not the box's", "──────────\n❯ \n──────────\n  ● main\n❯ ◯ Explore  x\n  ? for shortcuts\n", "list", "list"},
	{"a ❯ off the list, a status line: still unsure", "──────────\n❯ \n──────────\n  ⏸ manual mode on\n  ❯ something\n", "none", "none"},
	{"main-agent is not main", "──────────\n❯ \n──────────\n  ◯ main-agent  x\n  ● main\n", "main", "main"},
	// Real working screens from user reports (pop-1: spinner + background 1 shell; pop-2: spinner + auto mode).
	{"working spinner with background shell (pop-1)", "Fetching the full issue doc\n* Reticulating… (48s · ↓ 1.4k tokens)\n  └ Tip: Hit shift+tab\n\n──────────\n❯ \n──────────\n  Opus 5.5·H | Ctx 342.6K (34.3% / u 42.8%) | $474.35 (24h57m) | +7408 -17\n  ⏵⏵ auto mode on · 1 shell · esc to interrupt · ↓ to manage\n", "main", "main"},
	{"working spinner after send (pop-2)", "> 帮我开好实验 2\n\n* Enchanting… (7s · ↓ 5 tokens · thinking with high effort)\n  └ Tip: Use ctrl+v to paste images\n\n──────────\n❯ \n──────────\n  Opus 5.5·H | Ctx 132.6K (13.3% / u 16.6%) | $5.61 (24m) | +15 -0 | main ✓\n  ⏵⏵ auto mode on (shift+tab to cycle) · esc to interrupt\n", "main", "main"},
}

// ownerLocale: the locale the awk runs in (C, and a UTF-8 one: a host may have either).
var ownerLocale = "C"

func runOwnerAwk(t *testing.T, awk, screen string, after bool) string {
	return runOwnerAwkWant(t, awk, screen, after, "", false)
}

func runOwnerAwkWant(t *testing.T, awk, screen string, after bool, want string, passWant bool) string {
	t.Helper()
	a := "0"
	if after {
		a = "1"
	}
	args := []string{"-v", "after=" + a}
	if passWant {
		wf := filepath.Join(t.TempDir(), "want")
		if err := os.WriteFile(wf, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "-v", "haswant=1", claudeOwnerAwk, wf, "-")
	} else {
		args = append(args, claudeOwnerAwk)
	}
	if awk == "busybox" {
		args = append([]string{"awk"}, args...)
	}
	cmd := exec.Command(awk, args...)
	cmd.Stdin = strings.NewReader(screen)
	cmd.Env = append(os.Environ(), "LC_ALL="+ownerLocale)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v", awk, err)
	}
	return strings.TrimSpace(string(out))
}

func TestClaudeOwner(t *testing.T) {
	var awks []string
	for _, a := range []string{"gawk", "mawk", "busybox"} {
		if _, err := exec.LookPath(a); err == nil {
			awks = append(awks, a)
		}
	}
	if len(awks) == 0 {
		t.Log("no awk here: the host's program not run")
	}
	check := func(name, screen, before, after string) {
		for _, c := range []struct {
			after bool
			want  string
		}{{false, before}, {true, after}} {
			if got := claudeOwner(screen, c.after); got != c.want {
				t.Errorf("%s (after=%v): claudeOwner %q, want %q", name, c.after, got, c.want)
			}
			for _, a := range awks {
				if got := runOwnerAwk(t, a, screen, c.after); got != c.want {
					t.Errorf("%s (after=%v): %s %q, want %q", name, c.after, a, got, c.want)
				}
			}
		}
	}
	for _, loc := range []string{"C", "C.UTF-8"} {
		ownerLocale = loc
		runOwnerCases(t, check)
	}
}

func runOwnerCases(t *testing.T, check func(name, screen, before, after string)) {
	for _, c := range ownerCases {
		b, err := os.ReadFile(filepath.Join("testdata", "view", c.file))
		if err != nil {
			t.Fatal(err)
		}
		check(c.file, string(b), c.before, c.after)
	}
	for _, c := range ownerMade {
		check(c.name, c.screen, c.before, c.after)
	}
}

// (Put in the host's script between single quotes: none of their own.)
func TestAwkHoldsNoQuote(t *testing.T) {
	for name, prog := range map[string]string{
		"claudeOwnerAwk":      claudeOwnerAwk,
		"claudeBoxAwk":        claudeBoxAwk,
		"claudeBoxSqueezeAwk": claudeBoxSqueezeAwk,
		"cardRegionAwk":       cardRegionAwk,
	} {
		if strings.Contains(prog, "'") {
			t.Fatalf("%s holds a single quote: the script around it breaks", name)
		}
	}
}

// Claude Code "!" shell mode: pre-Enter (after=true) accepts a "!" prompt box
// with "! for shell mode" in the footer ONLY when the message being sent starts
// with "!" and its squeezed text matches the box. Tested against real Claude
// Code 2.1.333 captures and synthetic guard cases in Go and across all awks.
func TestClaudeOwnerShellMode(t *testing.T) {
	var awks []string
	for _, a := range []string{"gawk", "mawk", "busybox"} {
		if _, err := exec.LookPath(a); err == nil {
			awks = append(awks, a)
		}
	}
	readFixture := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "view", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	idleScreen := readFixture("shell-00-idle.txt")
	pastedScreen := readFixture("shell-01-pasted.txt")
	afterScreen := readFixture("shell-02-after.txt")
	longPastedScreen := readFixture("shell-03-long-pasted.txt")
	// Claude Code 2.1.333 after a bracketed paste through tmux: a focus-events notice above the box,
	// quotes, CJK, < > & in the command.
	realScreen := readFixture("shell-04-real-special.txt")
	realCmd := "!echo \"hello-bang\" && printf '%s\\n' 中文 '<a>&b' && pwd"

	shortCmd := "!echo hello-bang && pwd"
	shortCmdSpaced := "! echo hello-bang && pwd"
	longCmd := `!(umask 077; read "u?Keycloak 管理员用户名："; read -s "p?密码："; echo; printf "KC_ADMIN_USER=%s\nKC_ADMIN_PASS=%s\n" "$u" "$p" > /dev/null; echo 已保存)`
	longCmdSpaced := `! (umask 077; read "u?Keycloak 管理员用户名："; read -s "p?密码："; echo; printf "KC_ADMIN_USER=%s\nKC_ADMIN_PASS=%s\n" "$u" "$p" > /dev/null; echo 已保存)`

	cases := []struct {
		name     string
		screen   string
		after    bool
		wantText string
		want     string
	}{
		// 01-pasted: matching "!" message on after=true -> main.
		{"01-pasted matching bang", pastedScreen, true, shortCmd, "main"},
		{"01-pasted matching bang with space", pastedScreen, true, shortCmdSpaced, "main"},
		// 01-pasted: rejected before paste, without leading "!", or mismatched content.
		{"01-pasted before paste", pastedScreen, false, shortCmd, "none"},
		{"01-pasted non-bang want", pastedScreen, true, "echo hello-bang && pwd", "none"},
		{"01-pasted leading space before bang", pastedScreen, true, " " + shortCmd, "none"},
		{"01-pasted empty want", pastedScreen, true, "", "none"},
		{"01-pasted mismatched content", pastedScreen, true, "!echo other && pwd", "none"},

		// 03-long-pasted (wrapped 2 lines, CJK, quotes, literal \n): matching vs rejected.
		{"03-long-pasted matching bang", longPastedScreen, true, longCmd, "main"},
		{"03-long-pasted matching bang with space", longPastedScreen, true, longCmdSpaced, "main"},
		{"03-long-pasted before paste", longPastedScreen, false, longCmd, "none"},
		{"03-long-pasted non-bang want", longPastedScreen, true, longCmd[1:], "none"},
		{"03-long-pasted modified content", longPastedScreen, true, strings.Replace(longCmd, "/dev/null", "/tmp/out", 1), "none"},

		{"04-real matching bang", realScreen, true, realCmd, "main"},
		{"04-real mismatched content", realScreen, true, "!echo \"hello-bang\" && pwd", "none"},
		{"04-real before paste", realScreen, false, realCmd, "none"},

		// 00-idle and 02-after: existing judgments unchanged regardless of want.
		{"00-idle before empty", idleScreen, false, "", "main"},
		{"00-idle after empty", idleScreen, true, "", "main"},
		{"00-idle before bang", idleScreen, false, shortCmd, "main"},
		{"00-idle after bang", idleScreen, true, shortCmd, "main"},
		{"02-after before empty", afterScreen, false, "", "main"},
		{"02-after after empty", afterScreen, true, "", "main"},
		{"02-after after bang", afterScreen, true, shortCmd, "main"},

		// Synthetic guards: footer & view checks stay enforced on shell-mode boxes.
		{"shell box without shell-mode footer", "──────────\n! echo hi\n──────────\n  ⏸ manual mode on\n", true, "!echo hi", "none"},
		{"shell box with subagent footer", "──────────\n! echo hi\n──────────\n  ! for shell mode\n  ◯ main\n  ● Explore  reading\n", true, "!echo hi", "subagent"},
		{"shell box with list focus", "──────────\n! echo hi\n──────────\n  ! for shell mode\n  ↑/↓ to select\n", true, "!echo hi", "list"},
		{"shell box with permission choice", "──────────\n! echo hi\n──────────\n  ! for shell mode\n  1. Yes\n  2. No\n", true, "!echo hi", "none"},
		{"shell box with quoted ❯ above, mismatch must not fall through", "──────────\n❯ old\n──────────\nsome answer\n──────────\n! echo hi\n──────────\n  ! for shell mode\n", true, "!echo other", "none"},
		{"shell box with quoted ❯ above, non-bang must not fall through", "──────────\n❯ old\n──────────\nsome answer\n──────────\n! echo hi\n──────────\n  ! for shell mode\n", true, "hello", "none"},
		{"bare bang command", "──────────\n!\u00a0\n──────────\n  ! for shell mode\n", true, "!", "main"},

		// Multi-line "!" commands: 3-line stays expanded; 6-line folds to
		// "! [Pasted text #N +M lines]" with "paste again to expand" footer.
		{"3-line expanded bang", "──────────\n!\u00a0echo 1\n  echo 2\n  echo 3\n──────────\n  ! for shell mode\n", true, "!echo 1\necho 2\necho 3", "main"},
		{"6-line folded bang matching +5 lines", "                  tmux focus-events off\n──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "main"},
		{"6-line folded bang matching +6 lines (nl+1)", "──────────\n!\u00a0[Pasted text #1 +6 lines]\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "main"},
		{"6-line folded bang with trailing newline", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f\n", "main"},
		{"6-line folded bang with ! for shell mode footer", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  ! for shell mode\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "main"},
		{"folded bang wrong line count", "──────────\n!\u00a0[Pasted text #1 +9 lines]\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
		{"folded bang vs 3-line want", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", true, "!echo 1\necho 2\necho 3", "none"},
		{"folded bang vs single-line want", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", true, "!echo hi", "none"},
		{"folded bang before paste rejected", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", false, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
		{"folded bang non-bang want rejected", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n", true, "printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
		{"folded bang extra appended text rejected", "──────────\n!\u00a0[Pasted text #1 +5 lines] && rm -rf /\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
		{"folded bang with subagent footer", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n  ◯ main\n  ● Explore  reading\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "subagent"},
		{"folded bang with list focus", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n  ↑/↓ to select\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "list"},
		{"folded bang with permission choice", "──────────\n!\u00a0[Pasted text #1 +5 lines]\n──────────\n  paste again to expand\n  1. Yes\n  2. No\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
		{"folded bang mismatch with quoted ❯ above must not fall through", "──────────\n❯ old\n──────────\nsome answer\n──────────\n!\u00a0[Pasted text #1 +9 lines]\n──────────\n  paste again to expand\n", true, "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f", "none"},
	}

	for _, loc := range []string{"C", "C.UTF-8"} {
		ownerLocale = loc
		for _, tc := range cases {
			if got := claudeOwnerFor(tc.screen, tc.after, tc.wantText); got != tc.want {
				t.Errorf("[%s] %s: claudeOwnerFor = %q, want %q", loc, tc.name, got, tc.want)
			}
			for _, a := range awks {
				if got := runOwnerAwkWant(t, a, tc.screen, tc.after, tc.wantText, tc.wantText != ""); got != tc.want {
					t.Errorf("[%s] %s: %s = %q, want %q", loc, tc.name, a, got, tc.want)
				}
			}
		}
	}
}
