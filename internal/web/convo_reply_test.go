package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReplyOK(t *testing.T) {
	d := strings.Repeat("a", 64)
	ok := []struct {
		keys []string
		text string
		want string
	}{
		{[]string{"1"}, "", ""},
		{[]string{"down", "enter"}, "", ""},
		{[]string{"ctrl+u"}, "", ""},
		{[]string{"ctrl+e", "ctrl+u"}, "", ""},
		{[]string{"ctrl+e", "ctrl+u", "ctrl+u", "ctrl+u"}, "", ""},
		{[]string{"ctrl+e", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u"}, "", ""},
		{nil, "用 pnpm", "用 pnpm"},
		{nil, "use\x1b pnpm\x7f\u009b", "use pnpm"},
	}
	for _, c := range ok {
		if !replyOK(d, c.keys, c.text) {
			t.Errorf("refused: %+v", c)
		}
		if got, code := replyTextCheck(d, c.keys, c.text); code != "" || got != c.want {
			t.Errorf("replyTextCheck(%+v) = (%q, %q), want (%q, \"\")", c, got, code, c.want)
		}
	}
	bad := []struct {
		digest   string
		keys     []string
		text     string
		wantCode string
	}{
		{"", []string{"1"}, "", "bad_request"},                         // no screen named
		{strings.Repeat("A", 64), []string{"1"}, "", "bad_request"},    // not as the gateway writes it
		{d, []string{"1"}, "and text", "bad_request"},                  // both
		{d, nil, "", "bad_request"},                                    // neither
		{d, []string{"C-c"}, "", "bad_request"},                        // not a key an answer presses
		{d, []string{"ctrl+u", "enter"}, "", "bad_request"},            // ctrl+u must not mix with other keys
		{d, []string{"ctrl+e"}, "", "bad_request"},                     // standalone ctrl+e rejected (has other meaning in permission popups)
		{d, []string{"ctrl+u", "ctrl+e"}, "", "bad_request"},           // ctrl+e must be first
		{d, []string{"ctrl+e", "ctrl+e", "ctrl+u"}, "", "bad_request"}, // at most one ctrl+e
		{d, []string{"ctrl+e", "ctrl+u", "enter"}, "", "bad_request"},  // cannot mix with enter
		{d, []string{"down", "ctrl+u"}, "", "bad_request"},             // cannot mix with navigation
		{d, []string{"ctrl+e", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u", "ctrl+u"}, "", "bad_request"}, // > 9 keys
		{d, []string{"1", "1", "1", "1", "1"}, "", "bad_request"},                                                                            // too many
		{d, nil, "line\nbreak", "text_invalid"},                                                                                              // multi-line
		{d, nil, "line\u2028break", "text_invalid"},                                                                                          // U+2028 -> \n -> multi-line
		{d, nil, "line\u2029break", "text_invalid"},                                                                                          // U+2029 -> \n -> multi-line
		{d, nil, "line\vbreak", "text_invalid"},                                                                                              // \v -> \n -> multi-line
		{d, nil, "line\fbreak", "text_invalid"},                                                                                              // \f -> \n -> multi-line
		{d, nil, "line\u0085break", "text_invalid"},                                                                                          // NEL -> \n -> multi-line
		{d, nil, "a\tb", "text_invalid"},                                                                                                     // tab
		{d, nil, "\x1b\x00\u009b ", "text_invalid"},                                                                                          // blank after normalization
		{d, nil, strings.Repeat("长", maxReplyText+1), "text_too_long"},                                                                       // too long
	}
	for _, c := range bad {
		if replyOK(c.digest, c.keys, c.text) {
			t.Errorf("accepted: %+v", c)
		}
		if _, code := replyTextCheck(c.digest, c.keys, c.text); code != c.wantCode {
			t.Errorf("replyTextCheck(%+v) code = %q, want %q", c, code, c.wantCode)
		}
	}
}

func TestReplyPress(t *testing.T) {
	if got := strings.Join(replyPress("tmux", []string{"2", "esc", "down", "enter", "ctrl+e", "ctrl+u"}), " "); got != "2 Escape Down Enter C-e C-u" {
		t.Fatalf("tmux: %s", got)
	}
	if got := strings.Join(replyPress("herdr", []string{"2", "esc", "ctrl+e", "ctrl+u"}), " "); got != "2 esc ctrl+e ctrl+u" {
		t.Fatalf("herdr: %s", got)
	}
}

// The digest is of the screen as read, byte for byte: what sha256sum says
// of the same output on the host.
func TestScreenOfDigest(t *testing.T) {
	raw := []byte(" Do you want to proceed?\n ❯ 1. Yes\n\n\n")
	text, digest, cut := screenOf(raw)
	sum := sha256.Sum256(raw)
	if digest != hex.EncodeToString(sum[:]) || cut || text != " Do you want to proceed?\n ❯ 1. Yes" {
		t.Fatalf("%q %s %v", text, digest, cut)
	}
	if _, err := exec.LookPath("sha256sum"); err == nil {
		out, err := exec.Command("sh", "-c", `printf ' Do you want to proceed?\n ❯ 1. Yes\n\n\n' | sha256sum`).Output()
		if err != nil || strings.Fields(string(out))[0] != digest {
			t.Fatalf("sha256sum says %s", out)
		}
	}
}

// The gate and host instance arguments are individually quoted before the keys.
func TestConvoGateArgument(t *testing.T) {
	cmd := convoGatedCommand("reply:"+strings.Repeat("b", 64), "tmux", "s", "%3", "", 7, 9, sidA, 0, []string{"1"}, 0)
	if !strings.HasSuffix(cmd, ` 0 'reply:`+strings.Repeat("b", 64)+`' '' '' '1'`) {
		t.Fatalf("%s", cmd[len(cmd)-110:])
	}
}

// The gate on the host (convoGatedCommand's script), run here: a stand-in
// agent in front of a terminal of its own (a pseudo-terminal), Claude Code's
// session file in a home of the test's, and a herdr that shows a screen and
// notes what it is asked to type.
func TestConvoGateOnTheHost(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	title := filepath.Join(dir, "title.json")
	// (Its screen: screen.txt; a text pasted makes it next.txt, where there is one.)
	screenFile, nextFile := filepath.Join(dir, "screen.txt"), filepath.Join(dir, "next.txt")
	asked := "Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nif [ \"$1 $2\" = 'pane read' ]; then cat "+screenFile+"; [ -e "+screenFile+".fails ] && exit 1; exit 0; fi\nif [ \"$1 $2\" = 'pane get' ]; then cat "+title+"; exit 0; fi\nif [ \"$1 $2\" = 'pane send-text' ] && [ -f "+nextFile+" ]; then if [ -f "+nextFile+".delay ]; then (sleep $(cat "+nextFile+".delay); mv "+nextFile+" "+screenFile+") & else mv "+nextFile+" "+screenFile+"; fi; fi\n"+
		// (As Claude Code: Enter takes what its box shows (next.entered, the
		// box after); come before a slow paste is shown (next still there:
		// a picture's path, its file read first), dropped.)
		"if [ \"$1 $2 $4\" = 'pane send-keys enter' ] && [ -f "+nextFile+".entered ] && [ ! -f "+nextFile+" ]; then mv "+nextFile+".entered "+screenFile+"; fi\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	showing := func(s string) {
		os.WriteFile(screenFile, []byte(s), 0o644)
		os.Remove(nextFile)
		os.Remove(nextFile + ".delay")
		os.Remove(nextFile + ".entered")
	}
	showing(asked)
	// (The agent: sleep, a session's leader with the pseudo-terminal its own, in front of it.)
	helper := exec.Command("python3", "-c", `import pty, os, sys, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "p1"
    os.execvp("sleep", ["sleep", "120"])
print(pid, flush=True)
time.sleep(120)`)
	out, _ := helper.StdoutPipe()
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer helper.Process.Kill()
	var pid int
	if _, err := fmt.Fscan(out, &pid); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	os.MkdirAll(filepath.Join(dir, ".claude", "sessions"), 0o755)
	state := func(status, why string) {
		os.WriteFile(filepath.Join(dir, ".claude", "sessions", strconv.Itoa(pid)+".json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":%q,"waitingFor":%q}`, pid, sidA, status, why)), 0o644)
	}
	sum := sha256.Sum256([]byte(asked))
	shown := hex.EncodeToString(sum[:])
	run := func(gate string, keys []string) int {
		os.Remove(typed)
		cmd := convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	wrote := func() string { b, _ := os.ReadFile(typed); return strings.TrimSpace(string(b)) }
	state("waiting", "permission prompt")
	if got := run("free", []string{"ctrl+x", "ctrl+s"}); got != 9 || wrote() != "" {
		t.Fatalf("keys while it waits: exit %d, typed %q", got, wrote())
	}
	if got := run("reply:"+strings.Repeat("0", 64), []string{"1"}); got != 10 || wrote() != "" {
		t.Fatalf("another screen: exit %d, typed %q", got, wrote())
	}
	if got := run("reply:"+shown, []string{"1"}); got != 0 || wrote() != "pane send-keys p1 1" {
		t.Fatalf("the screen answered: exit %d, typed %q", got, wrote())
	}
	// An unreadable/cursorless screen must be refused (exit 21) on single-digit reply,
	// matching corrald's pre-digit menu verification.
	unreadable := "Do you want to proceed?\n 1. Yes\n"
	unreadableSum := sha256.Sum256([]byte(unreadable))
	showing(unreadable)
	if got := run("reply:"+hex.EncodeToString(unreadableSum[:]), []string{"1"}); got != 21 || wrote() != "" {
		t.Fatalf("unreadable screen digit reply: exit %d, typed %q, want 21 and empty", got, wrote())
	}
	showing(asked)
	state("waiting", "dialog open")
	if got := run("reply:"+shown, []string{"1"}); got != 9 || wrote() != "" {
		t.Fatalf("a dialog of its own is no question: exit %d, typed %q", got, wrote())
	}
	// Escape for a dialog of its own: only while one is open — not for a
	// question, nor once it was closed (a turn begun since would stop).
	for _, why := range []string{"dialog open", "other"} {
		state("waiting", why)
		if got := run("dialog", []string{"esc"}); got != 0 || wrote() != "pane send-keys p1 esc" {
			t.Fatalf("%s, Escape closes it: exit %d, typed %q", why, got, wrote())
		}
	}
	// A panel of its own: its input box back on the screen, the session file
	// not yet saying so: no key goes past it. Nor on a screen not read, nor one
	// showing a subagent's box. A key that settles something: on the screen shown.
	state("waiting", "dialog open")
	for _, g := range []string{"dialog", "panel"} {
		showing("──────────────────────────────\n❯ \n──────────────────────────────\n  ⏵⏵ auto mode on\n")
		if got := run(g, []string{"esc"}); got != 9 || wrote() != "" {
			t.Fatalf("%s, its box back: exit %d, typed %q", g, got, wrote())
		}
		os.Remove(screenFile)
		if got := run(g, []string{"esc"}); got != 9 || wrote() != "" {
			t.Fatalf("%s, no screen read: exit %d, typed %q", g, got, wrote())
		}
		showing(asked)
		if got := run(g, []string{"esc"}); got != 0 || wrote() != "pane send-keys p1 esc" {
			t.Fatalf("%s, open: exit %d, typed %q", g, got, wrote())
		}
	}
	onShow := panelDigest([]byte("\x1b[7m" + asked))
	if got := run("panel:"+onShow, []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("on the screen shown: exit %d, typed %q", got, wrote())
	}
	if got := run("panel:"+strings.Repeat("a", 64), []string{"enter"}); got != 10 || wrote() != "" {
		t.Fatalf("on another: exit %d, typed %q", got, wrote())
	}
	// The terminal shown as it is: a key that settles goes on the screen shown, in
	// any state, nor where the state cannot be read; one that does not, as in the terminal.
	onLook := lookDigest([]byte("\x1b[7m" + asked))
	for _, st := range [][2]string{{"waiting", "dialog open"}, {"busy", ""}, {"idle", ""}, {"", ""}} {
		state(st[0], st[1])
		if got := run("look:"+onLook, []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
			t.Fatalf("look, %q, the screen shown: exit %d, typed %q", st[0], got, wrote())
		}
		if got := run("look:"+strings.Repeat("a", 64), []string{"enter"}); got != 10 || wrote() != "" {
			t.Fatalf("look, %q, another screen: exit %d, typed %q", st[0], got, wrote())
		}
		if got := run("look", []string{"esc"}); got != 0 || wrote() != "pane send-keys p1 esc" {
			t.Fatalf("look, %q, a key that settles nothing: exit %d, typed %q", st[0], got, wrote())
		}
	}
	// (With its colours and what moves, as a real screen is: read again a moment on.)
	moving := func(sec string) string {
		return "\x1b[38;5;246m●\x1b[39m Needs permission\n\x1b[1m✽ Nucleating… (" + sec + "s)\x1b[0m\n" + asked + "  ◯ main\n❯ ● general-purpose  Count the files      " + sec + "s\n"
	}
	showing(moving("9"))
	seen := lookDigest([]byte(moving("10")))
	if got := run("look:"+seen, []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("look, only what moves has moved: exit %d, typed %q", got, wrote())
	}
	showing("\x1b[1mDelete production?\x1b[0m\n" + asked)
	if got := run("look:"+seen, []string{"enter"}); got != 10 || wrote() != "" {
		t.Fatalf("look, another question: exit %d, typed %q", got, wrote())
	}
	showing(asked)
	os.WriteFile(screenFile+".fails", nil, 0o644)
	if got := run("look:"+onLook, []string{"enter"}); got != 10 || wrote() != "" {
		t.Fatalf("look, the read failed, its output as shown: exit %d, typed %q", got, wrote())
	}
	os.Remove(screenFile + ".fails")
	os.Remove(screenFile)
	if got := run("look:"+onLook, []string{"enter"}); got != 10 || wrote() != "" {
		t.Fatalf("look, no screen read: exit %d, typed %q", got, wrote())
	}
	showing(asked)
	state("waiting", "dialog open")
	for _, st := range [][2]string{{"waiting", "permission prompt"}, {"waiting", "input needed"}, {"busy", ""}, {"idle", ""}} {
		state(st[0], st[1])
		if got := run("dialog", []string{"esc"}); got != 9 || wrote() != "" {
			t.Fatalf("%v, no dialog: exit %d, typed %q", st, got, wrote())
		}
		if got := run("panel", []string{"esc"}); got != 9 || wrote() != "" {
			t.Fatalf("%v, no panel: exit %d, typed %q", st, got, wrote())
		}
	}
	state("idle", "")
	if got := run("reply:"+shown, []string{"1"}); got != 9 || wrote() != "" {
		t.Fatalf("no longer waiting: exit %d, typed %q", got, wrote())
	}
	// (Claude Code's own: keys and text only where its input box is the conversation's.)
	showing(asked)
	if got := run("free", []string{"ctrl+x"}); got != 15 || wrote() != "" {
		t.Fatalf("no input box on the screen: exit %d, typed %q", got, wrote())
	}
	ownerGateCases(t, dir, pid, start, run, wrote, showing, nextFile)
	showing(ownerMain)
	if got := run("free", []string{"ctrl+x", "ctrl+s"}); got != 0 || wrote() != "pane send-keys p1 ctrl+x\npane send-keys p1 ctrl+s" {
		t.Fatalf("not waiting, keys go: exit %d, typed %q", got, wrote())
	}
	// A command on the session: only while it is idle.
	if got := run("idle", []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("idle, a command goes: exit %d, typed %q", got, wrote())
	}
	for _, st := range []string{"busy", "waiting", "shell"} {
		state(st, "")
		if got := run("idle", []string{"enter"}); got != 12 || wrote() != "" {
			t.Fatalf("%s, a command waits: exit %d, typed %q", st, got, wrote())
		}
	}
	// A Codex's gates (5d-2): its terminal's title says whether it waits, not
	// a session file of Claude Code's (here saying the other thing each time).
	// (The stand-in is not named codex: its identity is checked as Claude Code's.)
	state("idle", "")
	showing(asked) // (Codex's gates read no box: answered on the screen of a question)
	titled := func(ti string) {
		os.WriteFile(title, []byte(fmt.Sprintf(`{"result":{"pane":{"pane_id":"p1","terminal_title":%q}}}`, ti)), 0o644)
	}
	for _, ti := range []string{"[ ! ] Action Required | proj", "[ . ] Action Required | proj", "[ ! ] Action Required | Review | proj", "[ . ] Action Required | Review | proj"} {
		titled(ti)
		if got := run("cfree", []string{"ctrl+x"}); got != 9 || wrote() != "" {
			t.Fatalf("%q: a message while it waits: exit %d, typed %q", ti, got, wrote())
		}
		if got := run("creply:"+strings.Repeat("0", 64), []string{"1"}); got != 10 || wrote() != "" {
			t.Fatalf("%q: another screen: exit %d, typed %q", ti, got, wrote())
		}
		if got := run("creply:"+shown, []string{"1"}); got != 0 || wrote() != "pane send-keys p1 1" {
			t.Fatalf("%q: the screen answered: exit %d, typed %q", ti, got, wrote())
		}
	}
	state("waiting", "permission prompt")
	for _, ti := range []string{"proj", "Action Required", "x [ ! ] Action Required", "Review | proj | [ ! ] Action Required", "proj | [ . ] Action Required"} {
		titled(ti)
		if got := run("creply:"+shown, []string{"1"}); got != 9 || wrote() != "" {
			t.Fatalf("%q: not waiting, no answer: exit %d, typed %q", ti, got, wrote())
		}
		if got := run("cfree", []string{"ctrl+x"}); got != 0 || wrote() != "pane send-keys p1 ctrl+x" {
			t.Fatalf("%q: not waiting, a message goes: exit %d, typed %q", ti, got, wrote())
		}
	}
	// A Codex's command (cscreen:): on the screen read, not while it waits.
	titled("proj")
	if got := run("cscreen:"+shown, []string{"ctrl+x"}); got != 0 || wrote() != "pane send-keys p1 ctrl+x" {
		t.Fatalf("command, the screen read, not waiting: exit %d, typed %q", got, wrote())
	}
	if got := run("cscreen:"+strings.Repeat("0", 64), []string{"ctrl+x"}); got != 10 || wrote() != "" {
		t.Fatalf("command, another screen: exit %d, typed %q", got, wrote())
	}
	titled("[ ! ] Action Required | proj")
	if got := run("cscreen:"+shown, []string{"ctrl+x"}); got != 9 || wrote() != "" {
		t.Fatalf("command while it waits: exit %d, typed %q", got, wrote())
	}
	codexUnreadCases(t, run, wrote, title, shown)
	// (Claude Code's file saying a status of its own that is no word of the
	// gate's, "unknown": a message goes, as before.)
	state("unknown", "")
	showing(ownerMain)
	if got := run("free", []string{"ctrl+x"}); got != 0 || wrote() != "pane send-keys p1 ctrl+x" {
		t.Fatalf("Claude Code, status unknown: exit %d, typed %q", got, wrote())
	}
}

// (Its title not read — herdr failing, or its answer without the title: no
// message and no answer go.)
func codexUnreadCases(t *testing.T, run func(string, []string) int, wrote func() string, title, shown string) {
	for _, how := range []string{"gone", `{"result":{"pane":{"pane_id":"p1"}}}`} {
		if how == "gone" {
			os.Remove(title)
		} else {
			os.WriteFile(title, []byte(how), 0o644)
		}
		if got := run("cfree", []string{"ctrl+x"}); got != 11 || wrote() != "" {
			t.Fatalf("%s: a message, its title not read: exit %d, typed %q", how, got, wrote())
		}
		if got := run("creply:"+shown, []string{"1"}); got != 9 || wrote() != "" {
			t.Fatalf("%s: an answer, its title not read: exit %d, typed %q", how, got, wrote())
		}
	}
}

// The same titles as the host's gate takes for a Codex that waits.
func TestCodexTitleWaits(t *testing.T) {
	for title, want := range map[string]bool{
		"[ ! ] Action Required | proj": true, "[ . ] Action Required | proj": true, "[ ! ] Action Required": true,
		"proj": false, "": false, "Action Required": false, "x [ ! ] Action Required": false, "[ ? ] Action Required": false,
	} {
		if got := codexTitleWaits(title); got != want {
			t.Errorf("%q: %v", title, got)
		}
	}
}

func TestCommandText(t *testing.T) {
	for in, ok := range map[string]bool{
		"/compact": true, "/compact keep the plan": true, "/clear": true, "/rename 部署排查": true,
		"/rename 部署\x1b排查\x7f": true,
		"/rename ":             false, "/rename": false, "/compact\n/clear": false, "/rename a\u2028b": false,
		"/rename a\vb": false, "/model opus": false, "hello": false, "/clear now": false,
	} {
		if _, got := commandText(in); got != ok {
			t.Errorf("%q: %v", in, got)
		}
	}
	if got, code := commandTextCheck("/rename 部署\x1b排查\u009b"); code != "" || got != "/rename 部署排查" {
		t.Errorf("commandTextCheck normalized = (%q, %q), want (\"/rename 部署排查\", \"\")", got, code)
	}
	if _, code := commandTextCheck("/rename a\u2028b"); code != "text_invalid" {
		t.Errorf("commandTextCheck u2028 code = %q, want text_invalid", code)
	}
	if _, code := commandTextCheck("/compact " + strings.Repeat("x", 2001)); code != "text_too_long" {
		t.Errorf("commandTextCheck too long code = %q, want text_too_long", code)
	}
}

// The screen shown for an answer has the lines the terminal wrapped joined;
// its digest is still that of the screen as shown, which the host checks
// before the answer's keys (10-31; review496). A herdr with no such source:
// the screen as shown.
func TestScreenJoinedForAnswer(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	old := filepath.Join(dir, "old") // (there: a herdr with no such source)
	const wrapped = " Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and switch to auto mode · auto mode handles these prompts f\nor you\n   3. No\n"
	// (Joined, herdr's goes back above the screen: an old prompt there.)
	const joined = " Old question?\n ❯ 1. Something\n Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and switch to auto mode · auto mode handles these prompts for you\n   3. No\n"
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nif [ \"$1 $2\" = 'pane read' ]; then\n  if [ \"$5\" = recent-unwrapped ]; then [ -e "+old+" ] && exit 2; printf '%s' '"+joined+"'; exit 0; fi\n  printf '%s' '"+wrapped+"'; exit 0\nfi\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	helper := exec.Command("python3", "-c", `import pty, os, sys, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "p1"
    os.execvp("sleep", ["sleep", "120"])
print(pid, flush=True)
time.sleep(120)`)
	out, _ := helper.StdoutPipe()
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer helper.Process.Kill()
	var pid int
	if _, err := fmt.Fscan(out, &pid); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	os.MkdirAll(filepath.Join(dir, ".claude", "sessions"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "sessions", strconv.Itoa(pid)+".json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":"waiting","waitingFor":"permission prompt"}`, pid, sidA)), 0o644)
	env := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
	shownFor := func() (text, digest string) {
		c := exec.Command("sh", "-c", convoScreenJoinedCommand("herdr", "p1", "/run/x.sock"))
		c.Env = env
		raw, err := c.Output()
		if err != nil {
			t.Fatal(err)
		}
		shown, j, ok := screenJoined(raw)
		if !ok {
			t.Fatalf("not framed: %q", raw)
		}
		_, digest, _ = screenOf(shown)
		text, _, _ = screenOf([]byte(j))
		return text, digest
	}
	answer := func(digest string) (int, string) {
		os.Remove(typed)
		c := exec.Command("sh", "-c", convoGatedCommand("reply:"+digest, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, []string{"1"}, 0))
		c.Env = env
		err := c.Run()
		b, _ := os.ReadFile(typed)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), strings.TrimSpace(string(b))
		}
		return 0, strings.TrimSpace(string(b))
	}
	text, digest := shownFor()
	if !strings.Contains(text, "prompts for you") || strings.Contains(text, "\nor you") || strings.Contains(text, "Old question") {
		t.Fatalf("not the screen, joined: %q", text)
	}
	vis := sha256.Sum256([]byte(wrapped))
	if digest != hex.EncodeToString(vis[:]) {
		t.Fatal("its digest not that of the screen as shown")
	}
	if got, keys := answer(digest); got != 0 || keys != "pane send-keys p1 1" {
		t.Fatalf("its screen as shown: exit %d, typed %q", got, keys)
	}
	os.WriteFile(old, nil, 0o644)
	if text, digest = shownFor(); !strings.Contains(text, "\nor you") {
		t.Fatalf("an older herdr: %q", text)
	}
	if got, keys := answer(digest); got != 0 || keys != "pane send-keys p1 1" {
		t.Fatalf("an older herdr, its screen as shown: exit %d, typed %q", got, keys)
	}
}

// The screen as shown is framed by its length: no letters of its own (or
// of the joined read) move where its digest's bytes end; one that cannot be
// read fails the command, as it did (review497).
func TestScreenJoinedFraming(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	dir := t.TempDir()
	fail := filepath.Join(dir, "fail")
	shownText := "a line\n\x01corral-joined\nnot a mark\n"
	joinedText := "earlier\n\x01corral-joined\nx\na line\n\x01corral-joined\nnot a mark\n"
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\n[ -e "+fail+" ] && exit 3\nif [ \"$5\" = recent-unwrapped ]; then printf '%b' '"+strings.ReplaceAll(joinedText, "\n", "\\n")+"'; exit 0; fi\nprintf '%b' '"+strings.ReplaceAll(shownText, "\n", "\\n")+"'\n"), 0o755)
	run := func() ([]byte, error) {
		c := exec.Command("sh", "-c", convoScreenJoinedCommand("herdr", "p1", "/run/x.sock"))
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir) // (the script looks in $HOME's bin first)
		return c.Output()
	}
	raw, err := run()
	if err != nil {
		t.Fatal(err)
	}
	shown, _, ok := screenJoined(raw)
	if !ok || string(shown) != shownText {
		t.Fatalf("framed: %v %q", ok, shown)
	}
	os.WriteFile(fail, nil, 0o644)
	if out, err := run(); err == nil {
		t.Fatalf("a screen not read: %q, no failure", out)
	}
	if _, _, ok := screenJoined([]byte("12\nshort")); ok {
		t.Fatal("a length past the output taken")
	}
	if _, _, ok := screenJoined([]byte("9223372036854775807\nx")); ok {
		t.Fatal("a length too great to add taken")
	}
}

// Ended while it reads (the request given up: SIGTERM), the screen read
// leaves no file of the screen behind (review499).
func TestScreenJoinedEndedLeavesNothing(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	os.Mkdir(tmp, 0o700)
	hanging := filepath.Join(dir, "hanging")
	// (The joined read hangs: the command is ended there.)
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nif [ \"$5\" = recent-unwrapped ]; then : >'"+strings.ReplaceAll(hanging, "'", "'\\''")+"'; exec sleep 20; fi\nprintf 'a screen\\n'\n"), 0o755)
	c := exec.Command("sh", "-c", convoScreenJoinedCommand("herdr", "p1", "/run/x.sock"))
	c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir, "TMPDIR="+tmp)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // (its group ended, as the SSH session's end ends it)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(hanging); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(hanging); err != nil {
		t.Fatalf("joined read did not start: %v", err)
	}
	if es, _ := os.ReadDir(tmp); len(es) != 2 {
		t.Fatalf("its files not made: %d", len(es))
	}
	syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	c.Wait()
	cleanDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(cleanDeadline) {
		if es, _ := os.ReadDir(tmp); len(es) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if es, _ := os.ReadDir(tmp); len(es) != 0 {
		t.Fatalf("left behind: %d files", len(es))
	}
}

const ownerMain = "some answer\n──────────\n❯ \n──────────\n  ⏵⏵ auto mode on\n"

// Who has Claude Code's input box, on the host (convo_view.go): keys and a
// text go only to the conversation's own; where the box goes to another
// between the paste and Enter, Enter is held back.
func ownerGateCases(t *testing.T, dir string, pid int, start int64, run func(string, []string) int, wrote func() string, showing func(string), nextFile string) {
	t.Helper()
	sub := "──────────\n❯ Message @general-purpose…\n──────────\n  ◯ main\n  ● general-purpose  x\n"
	list := "──────────\n❯ \n──────────\n  ↑/↓ to select\n\n❯ ● main\n  ◯ Explore  x\n"
	sessions := "──────────\n❯ describe a task for a new session\n──────────\n  enter to return · space to reply\n"
	for _, c := range []struct {
		name, screen string
		gate         string
		want         int
		typed        string
	}{
		{"a subagent's", sub, "free", 13, ""}, {"the sessions' view", sessions, "free", 14, ""},
		{"a subagent's, a command", sub, "idle", 13, ""},
		// (The list holding the keys: refused, no key pressed: the person's to let go of.)
		{"the list of agents", list, "free", 14, ""},
		{"the list of agents, Enter again", list, "enter", 14, ""},
		// (Stop on a subagent's placeholder alone, its list out of sight: not pressed — review560.)
		{"a subagent's placeholder alone, stop", "──────────\n❯ Message @general-purpose…\n──────────\n  ⏵⏵ auto mode on\n", "stop", 13, ""},
	} {
		showing(c.screen)
		if got := run(c.gate, []string{"enter"}); got != c.want || wrote() != c.typed {
			t.Fatalf("%s: exit %d, typed %q", c.name, got, wrote())
		}
	}
	// (Enter for words already in the box, the message's: only while the box
	// still holds them as read — review571.)
	same := "──────────\n❯ the same words\n──────────\n  ⏵⏵ auto mode on\n"
	showing(same)
	if got := run("box:"+boxDigest(same), []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("Enter for the same words in the box: exit %d, typed %q", got, wrote())
	}
	if got := run("box:"+boxDigest("──────────\n❯ other words\n──────────\n"), []string{"enter"}); got != 10 || wrote() != "" {
		t.Fatalf("the box changed since it was read: exit %d, typed %q", got, wrote())
	}
	// (Keys go after a text of ours: what the box holds is not read.)
	showing("──────────\n❯ Message @team, the report\n──────────\n  ⏵⏵ auto mode on\n")
	if got := run("enter", []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("Enter again after a text of ours: exit %d, typed %q", got, wrote())
	}
	text := func(gate, msg string) int {
		os.Remove(filepath.Join(dir, "typed"))
		cmd := convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, len(msg), nil, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Stdin = strings.NewReader(msg)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	showing(ownerMain)
	if got := text("free", "hello"); got != 0 || !strings.HasSuffix(wrote(), "pane send-keys p1 enter") {
		t.Fatalf("a text to the conversation: exit %d, typed %q", got, wrote())
	}
	showing(sub)
	if got := text("free", "hello"); got != 13 || wrote() != "" {
		t.Fatalf("a text to a subagent's: exit %d, typed %q", got, wrote())
	}
	// (Gone to a subagent's once pasted: typed, Enter held back.)
	showing(ownerMain)
	os.WriteFile(nextFile, []byte("──────────\n❯ hello\n──────────\n  ◯ main\n  ● general-purpose  x\n"), 0o644)
	if got := text("free", "hello"); got != 16 || strings.Contains(wrote(), "send-keys") || !strings.Contains(wrote(), "send-text") {
		t.Fatalf("the box went to a subagent before Enter: exit %d, typed %q", got, wrote())
	}
	// (A dialog come over it once pasted, its keys' hint wrapped: Enter held back — review551-1.)
	showing(ownerMain)
	os.WriteFile(nextFile, []byte("──────────\n❯ hello\n──────────\n  Esc to\n  cancel\n"), 0o644)
	if got := text("free", "hello"); got != 16 || strings.Contains(wrote(), "send-keys") {
		t.Fatalf("a dialog's wrapped hint before Enter: exit %d, typed %q", got, wrote())
	}
	// (A message of ours beginning as the placeholder does: once pasted, not read.)
	showing(ownerMain)
	os.WriteFile(nextFile, []byte("──────────\n❯ Message @team, the report\n──────────\n  ⏵⏵ auto mode on\n"), 0o644)
	os.WriteFile(nextFile+".entered", []byte(ownerMain), 0o644)
	if got := text("free", "Message @team, the report"); got != 0 {
		t.Fatalf("a message beginning Message @: exit %d, typed %q", got, wrote())
	}
	// A picture's path pasted: Claude Code reads the file before its box shows
	// anything, and drops an Enter come meanwhile (11-15, a message lost).
	// Enter once the box shows it: sent, one Enter.
	showing(ownerMain)
	os.WriteFile(nextFile, []byte("──────────\n❯ [Image #1]look at this\n──────────\n  ⏵⏵ auto mode on\n"), 0o644)
	os.WriteFile(nextFile+".delay", []byte("0.8"), 0o644)
	os.WriteFile(nextFile+".entered", []byte(ownerMain), 0o644)
	if got := text("free", "/tmp/a.png\nlook at this"); got != 0 || strings.Count(wrote(), "send-keys p1 enter") != 1 {
		t.Fatalf("a picture's path, read slowly: exit %d, typed %q", got, wrote())
	}
	if _, err := os.Stat(nextFile + ".entered"); err == nil {
		t.Fatalf("a picture's path, read slowly: its Enter dropped, not sent")
	}
	// (Its words in the box still after Enter, and after another: not sent, said.)
	showing(ownerMain)
	os.WriteFile(nextFile, []byte("──────────\n❯ hello\n──────────\n  ⏵⏵ auto mode on\n"), 0o644)
	if got := text("free", "hello"); got != 18 || strings.Count(wrote(), "send-keys p1 enter") != 2 {
		t.Fatalf("Enter not taken: exit %d, typed %q", got, wrote())
	}
}

// Multi-tab AskUserQuestion with background task timers and spinners changing
// between screen read and reply/fill:
// - Background timer / spinner / status / Tip changes still allow submit (down -> fill -> enter).
// - Question text changing is still refused (exit 10, screen_changed).
// - Option text or cursor changing is still refused (exit 10, screen_changed).
// - Already answered (tab marked answered or no longer waiting) is still refused.
func TestAskUserQuestionFreeInputWithBackgroundTasks(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	screenFile := filepath.Join(dir, "screen.txt")
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nif [ \"$1 $2\" = 'pane read' ]; then cat "+screenFile+"; exit 0; fi\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	helper := exec.Command("python3", "-c", `import pty, os, sys, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "p1"
    os.execvp("sleep", ["sleep", "120"])
print(pid, flush=True)
time.sleep(120)`)
	out, _ := helper.StdoutPipe()
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer helper.Process.Kill()
	var pid int
	if _, err := fmt.Fscan(out, &pid); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	os.MkdirAll(filepath.Join(dir, ".claude", "sessions"), 0o755)
	state := func(status, why string) {
		os.WriteFile(filepath.Join(dir, ".claude", "sessions", strconv.Itoa(pid)+".json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":%q,"waitingFor":%q}`, pid, sidA, status, why)), 0o644)
	}
	env := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
	runKeys := func(gate string, keys []string) int {
		os.Remove(typed)
		cmd := convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = env
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	runFill := func(gate, msg string) int {
		os.Remove(typed)
		cmd := convoGatedFillCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, len(msg), 0)
		c := exec.Command("sh", "-c", cmd)
		c.Stdin = strings.NewReader(msg)
		c.Env = env
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	wrote := func() string { b, _ := os.ReadFile(typed); return strings.TrimSpace(string(b)) }

	makeScreen := func(spinner, tabs, question, opt2, row4 string, cursor int, footer, bgTimer string) string {
		cur := func(n int) string {
			if cursor == n {
				return "❯ "
			}
			return "  "
		}
		return strings.Join([]string{
			spinner,
			"────────────────────────────────────────────────────────────",
			tabs,
			"",
			question,
			"",
			cur(1) + "1. 只留给机构与导入账号 (Recommended)",
			"     个人一律走统一登录；4 个公众号机构账号和定时导入程序仍用密码。",
			cur(2) + "2. " + opt2,
			"     只能统一登录；机构账号与导入程序需要另想办法。",
			cur(3) + "3. 全部保留",
			"     两种方式并存，登录页同时显示。",
			cur(4) + "4. " + row4,
			"────────────────────────────────────────────────────────────",
			"  5. Chat about this",
			"",
			footer,
			"  ● main",
			"  ◯ general-purpose  Run Codex adversarial review of P…  " + bgTimer,
			"  2 background tasks running · Run Codex adversarial review  " + bgTimer,
		}, "\n") + "\n"
	}

	const (
		tabsQ2 = "←  ☒ 登录范围  ☐ 密码登录  ☐ 生产应用  ☐ 写入授权  ✔ Submit  →"
		q2Text = "接入统一登录后，博客原来的账号密码登录怎么处理?"
		ownMsg = "机构账号我们后面会做特殊处理"
	)

	state("waiting", "input needed")

	// 1. Background spinner, elapsed timer, and footer hint all tick while user
	//    submits free text: move cursor to row 4 -> fill -> enter all succeed.
	s0 := makeScreen("✽ Orchestrating… (13m 18s · ↓ 44.1k tokens)", tabsQ2, q2Text, "全部关闭", "Type something.", 1,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 18s")
	_, d0, _ := screenOf([]byte(s0))
	s0Ticked := makeScreen("* Pondering… (13m 19s · ↓ 45.0k tokens)", tabsQ2, q2Text, "全部关闭", "Type something.", 1,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 19s")
	os.WriteFile(screenFile, []byte(s0Ticked), 0o644)
	if got := runKeys("reply:"+d0, []string{"down", "down", "down"}); got != 0 || strings.Count(wrote(), "send-keys p1 down") != 3 {
		t.Fatalf("cursor move while bg timer ticked: exit %d, typed %q", got, wrote())
	}

	s1 := makeScreen("✻ Waiting for 2 background tasks… (13m 20s)", tabsQ2, q2Text, "全部关闭", "Type something.", 4,
		"Enter to submit · Tab/Arrow keys to navigate · Esc to cancel", "13m 20s")
	_, d1, _ := screenOf([]byte(s1))
	if d1 == d0 {
		t.Fatal("moving cursor to row 4 did not change digest")
	}
	s1Ticked := makeScreen("· Running… (13m 21s)", tabsQ2, q2Text, "全部关闭", "Type something.", 4,
		"Enter to submit · Tab/Arrow keys to navigate · Esc to cancel", "13m 21s")
	os.WriteFile(screenFile, []byte(s1Ticked), 0o644)
	if got := runFill("reply:"+d1, ownMsg); got != 0 || !strings.Contains(wrote(), "pane send-text p1") {
		t.Fatalf("fill while bg timer ticked: exit %d, typed %q", got, wrote())
	}

	s2 := makeScreen("✽ Orchestrating… (13m 22s)", tabsQ2, q2Text, "全部关闭", ownMsg, 4,
		"Enter to submit · Tab/Arrow keys to navigate · Esc to cancel", "13m 22s")
	_, d2, _ := screenOf([]byte(s2))
	if d2 == d1 {
		t.Fatal("pasting text into row 4 did not change digest")
	}
	s2Ticked := makeScreen("✶ Compacting conversation… (13m 23s)", tabsQ2, q2Text, "全部关闭", ownMsg, 4,
		"Enter to submit · Tab/Arrow keys to navigate · Esc to cancel", "13m 23s")
	os.WriteFile(screenFile, []byte(s2Ticked), 0o644)
	if got := runKeys("reply:"+d2, []string{"enter"}); got != 0 || wrote() != "pane send-keys p1 enter" {
		t.Fatalf("enter while bg timer ticked: exit %d, typed %q", got, wrote())
	}

	// 2. Question changed (different question / next tab): MUST be refused (exit 10).
	sOtherQ := makeScreen("✽ Orchestrating… (13m 18s)", tabsQ2, "生产应用使用哪个域名?", "全部关闭", "Type something.", 1,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 18s")
	os.WriteFile(screenFile, []byte(sOtherQ), 0o644)
	if got := runKeys("reply:"+d0, []string{"down"}); got != 10 || wrote() != "" {
		t.Fatalf("question changed: exit %d, typed %q", got, wrote())
	}

	// 3. Option changed: MUST be refused (exit 10).
	sOtherOpt := makeScreen("✽ Orchestrating… (13m 18s)", tabsQ2, q2Text, "仅关闭普通用户", "Type something.", 1,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 18s")
	os.WriteFile(screenFile, []byte(sOtherOpt), 0o644)
	if got := runKeys("reply:"+d0, []string{"down"}); got != 10 || wrote() != "" {
		t.Fatalf("option changed: exit %d, typed %q", got, wrote())
	}

	// 4. Cursor moved unexpectedly: MUST be refused (exit 10).
	sOtherCur := makeScreen("✽ Orchestrating… (13m 18s)", tabsQ2, q2Text, "全部关闭", "Type something.", 2,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 18s")
	os.WriteFile(screenFile, []byte(sOtherCur), 0o644)
	if got := runKeys("reply:"+d0, []string{"down"}); got != 10 || wrote() != "" {
		t.Fatalf("cursor changed: exit %d, typed %q", got, wrote())
	}

	// 5. Already answered:
	// 5a) Tab status changed (☐ 密码登录 -> ☒ 密码登录): MUST be refused (exit 10).
	tabsAnswered := "←  ☒ 登录范围  ☒ 密码登录  ☐ 生产应用  ☐ 写入授权  ✔ Submit  →"
	sTabAnswered := makeScreen("✽ Orchestrating… (13m 18s)", tabsAnswered, q2Text, "全部关闭", "Type something.", 1,
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", "13m 18s")
	os.WriteFile(screenFile, []byte(sTabAnswered), 0o644)
	if got := runKeys("reply:"+d0, []string{"down"}); got != 10 || wrote() != "" {
		t.Fatalf("already answered (tab ticked): exit %d, typed %q", got, wrote())
	}

	// 5b) No longer waiting (dialog answered & dismissed): MUST be refused (exit 9).
	state("busy", "")
	os.WriteFile(screenFile, []byte(s0), 0o644)
	if got := runKeys("reply:"+d0, []string{"down"}); got != 9 || wrote() != "" {
		t.Fatalf("already answered (not waiting): exit %d, typed %q", got, wrote())
	}

	// 6. Question body containing a tab-like line ("☐ Preview ✔ Submit"):
	//    changing the real question above it MUST be refused (exit 10).
	state("waiting", "input needed")
	fakeTabQ := func(lead, timer string) string {
		return makeScreen("✽ Orchestrating… ("+timer+")", tabsQ2, lead+"\n☐ Preview ✔ Submit\nChoose:", "全部关闭", "Type something.", 1,
			"Enter to select · Tab/Arrow keys to navigate · Esc to cancel", timer)
	}
	sFakeStg := fakeTabQ("Delete staging?", "13m 18s")
	_, dFakeStg, _ := screenOf([]byte(sFakeStg))
	os.WriteFile(screenFile, []byte(fakeTabQ("Delete staging?", "13m 19s")), 0o644)
	if got := runKeys("reply:"+dFakeStg, []string{"down"}); got != 0 || wrote() != "pane send-keys p1 down" {
		t.Fatalf("fake tab in body, timer tick only: exit %d, typed %q", got, wrote())
	}
	os.WriteFile(screenFile, []byte(fakeTabQ("Delete production?", "13m 19s")), 0o644)
	if got := runKeys("reply:"+dFakeStg, []string{"down"}); got != 10 || wrote() != "" {
		t.Fatalf("fake tab in body, question changed staging->production: exit %d, typed %q", got, wrote())
	}
}

func TestReplyMenuTargetForScreenDigitKeys(t *testing.T) {
	// 1. Real Codex 0.167.2 ANSI approval screen fixture.
	codexANSI, err := os.ReadFile(filepath.Join("testdata", "codex-shapes", "dialog-approve.ansi"))
	if err != nil {
		t.Fatal(err)
	}
	_, codexDig, _ := screenOf(codexANSI)
	wantOpt1 := "1. Yes, proceed (y)"
	wantOpt2 := "2. Yes, and don't ask again for commands that start with `touch /home/alice/cxreal/approved.flag` (p)"
	wantOpt3 := "3. No, and tell Codex what to do differently (esc)"

	// Matching digit + wantChoice passes and returns canonical target.
	if got, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"1"}, "Yes, proceed (y)"); !ok || code != "" || got != wantOpt1 {
		t.Fatalf("codex digit 1 = (%q, %q, %v), want (%q, \"\", true)", got, code, ok, wantOpt1)
	}
	if got, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"2"}, "Yes, and don't ask again for commands that start with `touch /home/alice/cxreal/approved.flag` (p)"); !ok || code != "" || got != wantOpt2 {
		t.Fatalf("codex digit 2 = (%q, %q, %v), want (%q, \"\", true)", got, code, ok, wantOpt2)
	}
	if got, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"3"}, "No, and tell Codex what to do differently (esc)"); !ok || code != "" || got != wantOpt3 {
		t.Fatalf("codex digit 3 = (%q, %q, %v), want (%q, \"\", true)", got, code, ok, wantOpt3)
	}
	// Empty wantChoice must fail closed with menu_unreadable.
	if _, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"2"}, ""); ok || code != "menu_unreadable" {
		t.Fatalf("codex digit 2 empty wantChoice = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	// Mismatched wantChoice -> refused with menu_unreadable.
	if _, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"2"}, "Yes, proceed (y)"); ok || code != "menu_unreadable" {
		t.Fatalf("codex digit 2 mismatch = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	// Non-existent option number -> refused with menu_unreadable.
	if _, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"4"}, ""); ok || code != "menu_unreadable" {
		t.Fatalf("codex digit 4 = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	// Stale digest -> refused with screen_changed.
	if _, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, strings.Repeat("0", 64), []string{"1"}, "Yes, proceed (y)"); ok || code != "screen_changed" {
		t.Fatalf("codex stale digest = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}
	// Enter path unchanged.
	if got, code, _, ok := replyMenuTargetForScreen("codex", codexANSI, codexDig, []string{"down", "enter"}, "Yes, and don't ask again for commands that start with `touch /home/alice/cxreal/approved.flag` (p)"); !ok || code != "" || got != wantOpt2 {
		t.Fatalf("codex enter path = (%q, %q, %v), want (%q, \"\", true)", got, code, ok, wantOpt2)
	}
	// Esc behavior unchanged (even when screen has no menu).
	noMenu := []byte("plain terminal output\nwith no approval menu\n")
	_, noMenuDig, _ := screenOf(noMenu)
	if _, code, _, ok := replyMenuTargetForScreen("codex", noMenu, noMenuDig, []string{"1"}, ""); ok || code != "menu_unreadable" {
		t.Fatalf("codex no menu digit 1 = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	if got, code, _, ok := replyMenuTargetForScreen("codex", noMenu, noMenuDig, []string{"esc"}, ""); !ok || code != "" || got != "" {
		t.Fatalf("codex no menu esc = (%q, %q, %v), want (\"\", \"\", true)", got, code, ok)
	}

	// 2. Option text wrapped onto second line: printed numbers stay aligned.
	wrappedCodex := []byte(strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"  $ make release-check",
		"",
		"› 1. Yes, proceed once after verifying",
		"     local workspace status (y)",
		"  2. Yes, and don't ask again for commands",
		"     starting with `make release-check` (p)",
		"  3. No, and tell Codex what to do differently (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n"))
	_, wrappedDig, _ := screenOf(wrappedCodex)
	wantWrapped2 := "2. Yes, and don't ask again for commands starting with `make release-check` (p)"
	if got, code, _, ok := replyMenuTargetForScreen("codex", wrappedCodex, wrappedDig, []string{"2"}, "Yes, and don't ask again for commands starting with `make release-check` (p)"); !ok || code != "" || got != wantWrapped2 {
		t.Fatalf("wrapped codex digit 2 = (%q, %q, %v), want (%q, \"\", true)", got, code, ok, wantWrapped2)
	}
	if got, code, _, ok := replyMenuTargetForScreen("codex", wrappedCodex, wrappedDig, []string{"3"}, "No, and tell Codex what to do differently (esc)"); !ok || code != "" || got != "3. No, and tell Codex what to do differently (esc)" {
		t.Fatalf("wrapped codex digit 3 = (%q, %q, %v), want option 3", got, code, ok)
	}
	if _, code, _, ok := replyMenuTargetForScreen("codex", wrappedCodex, wrappedDig, []string{"2"}, "No, and tell Codex what to do differently (esc)"); ok || code != "menu_unreadable" {
		t.Fatalf("wrapped codex digit 2 mismatch = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}

	// 3. Real Claude Code menu fixtures (approval + narrow wrapped + countdown tolerance).
	claudeApproval, err := os.ReadFile(filepath.Join("testdata", "trust-screens", "claude-approval-2.1.334.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, claudeDig, _ := screenOf(claudeApproval)
	if got, code, _, ok := replyMenuTargetForScreen("claude", claudeApproval, claudeDig, []string{"1"}, "Yes"); !ok || code != "" || got != "1. Yes" {
		t.Fatalf("claude digit 1 = (%q, %q, %v), want (1. Yes, \"\", true)", got, code, ok)
	}
	if got, code, _, ok := replyMenuTargetForScreen("claude", claudeApproval, claudeDig, []string{"4"}, "No"); !ok || code != "" || got != "4. No" {
		t.Fatalf("claude digit 4 = (%q, %q, %v), want (4. No, \"\", true)", got, code, ok)
	}
	if _, code, _, ok := replyMenuTargetForScreen("claude", claudeApproval, claudeDig, []string{"4"}, "Yes"); ok || code != "menu_unreadable" {
		t.Fatalf("claude digit 4 mismatch = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	if _, code, _, ok := replyMenuTargetForScreen("claude", claudeApproval, claudeDig, []string{"5"}, ""); ok || code != "menu_unreadable" {
		t.Fatalf("claude digit 5 out of range = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}

	// Claude countdown tolerance preserved for digit replies.
	claudeNarrow, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "menu-claude-narrow-60-allow.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cdLine := func(tstr string) []byte {
		return []byte(strings.Replace(
			string(claudeNarrow),
			" Do you want to proceed?",
			" ⚠ Claude Code will automatically deny this request in "+tstr+", to avoid blocking progress on an unattended session.\n Do you want to proceed?",
			1,
		))
	}
	s := &Server{}
	scr150 := cdLine("1:50")
	scr149 := cdLine("1:49")
	scr151 := cdLine("1:51")
	_, dig150, _ := screenOf(scr150)
	s.countdowns.remember(dig150, scr150)
	if got, code, _, ok := s.replyMenuTargetForScreen("claude", scr149, dig150, []string{"3"}, "No"); !ok || code != "" || got != "3. No" {
		t.Fatalf("claude countdown digit 3 (1:49) = (%q, %q, %v), want (3. No, \"\", true)", got, code, ok)
	}
	if _, code, _, ok := s.replyMenuTargetForScreen("claude", scr149, dig150, []string{"3"}, "Yes"); ok || code != "menu_unreadable" {
		t.Fatalf("claude countdown digit 3 mismatch = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	if _, code, _, ok := s.replyMenuTargetForScreen("claude", scr151, dig150, []string{"3"}, "No"); ok || code != "screen_changed" {
		t.Fatalf("claude countdown digit 3 (1:51) = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 4. Devin branch remains unchanged.
	devinApproval, err := os.ReadFile(filepath.Join("testdata", "devin-approval-3000.16.11.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, devinDig, _ := screenOf(devinApproval)
	if got, code, _, ok := replyMenuTargetForScreen("devin", devinApproval, devinDig, []string{"enter"}, ""); !ok || code != "" || got == "" {
		t.Fatalf("devin enter = (%q, %q, %v), want non-empty target", got, code, ok)
	}
	if _, code, _, ok := replyMenuTargetForScreen("devin", devinApproval, devinDig, []string{"esc"}, ""); !ok || code != "" {
		t.Fatalf("devin esc = (code=%q, ok=%v), want (\"\", true)", code, ok)
	}
}

func TestReplyMenuTargetForScreenDigitReviewFixes(t *testing.T) {
	// 1. Numeric-prefixed option label (Item 3): keys:["2"], choice:"2. Canary" must be refused.
	numPrefixed := []byte("Choose track?\n› 1. 2. Canary\n  2. Canary\n\nPress enter to confirm or esc to cancel\n")
	_, numDig, _ := screenOf(numPrefixed)
	if _, code, _, ok := replyMenuTargetForScreen("codex", numPrefixed, numDig, []string{"2"}, "2. Canary"); ok || code != "menu_unreadable" {
		t.Fatalf("numeric-prefix mismatch = (code=%q, ok=%v), want (menu_unreadable, false)", code, ok)
	}
	if got, code, _, ok := replyMenuTargetForScreen("codex", numPrefixed, numDig, []string{"1"}, "2. Canary"); !ok || code != "" || got != "1. 2. Canary" {
		t.Fatalf("numeric-prefix match = (%q, %q, %v), want (1. 2. Canary, \"\", true)", got, code, ok)
	}

	// 2. Scrolled Claude multi-select slice (Review3 #4): visible 2..4 + Next allowed for both digit and Enter.
	multiBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrolledStr := strings.Replace(string(multiBytes), "  ❯ 1. [✔] Search\n           Full-text search\n    2. ", "  ❯ 2. ", 1)
	scrolledStr = strings.Replace(scrolledStr, "  ↑/↓ to navigate", "  ↑ 1 more line\n  ↑/↓ to navigate", 1)
	scrolled := []byte(scrolledStr)
	_, scrollDig, _ := screenOf(scrolled)
	if got, code, _, ok := replyMenuTargetForScreen("claude", scrolled, scrollDig, []string{"2"}, "Export"); !ok || code != "" || got != "2. [ ] Export" {
		t.Fatalf("scrolled claude digit 2 = (%q, %q, %v), want (2. [ ] Export, \"\", true)", got, code, ok)
	}
	if got, code, _, ok := replyMenuTargetForScreen("claude", scrolled, scrollDig, []string{"enter"}, "[ ] Export"); !ok || code != "" || got != "2. [ ] Export" {
		t.Fatalf("scrolled claude enter = (%q, %q, %v), want (2. [ ] Export, \"\", true)", got, code, ok)
	}

	// 3. Antigravity soft-wrapped option label (Item 6): ignores whitespace split across rows.
	agySoftWrap := []byte(strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n"))
	_, agyDig, _ := screenOf(agySoftWrap)
	if got, code, _, ok := replyMenuTargetForScreen("agy", agySoftWrap, agyDig, []string{"2"}, "Always allow /work/long-directory/bin/tool"); !ok || code != "" || got != "2. Always allow /work/long-directory/bin/tool" {
		t.Fatalf("agy soft-wrapped digit 2 = (%q, %q, %v), want target", got, code, ok)
	}
}

func TestReplyRejectsDigitCombosAndZero(t *testing.T) {
	d := strings.Repeat("b", 64)
	for _, keys := range [][]string{
		{"0"},
		{"down", "2"},
		{"down", "1"},
		{"1", "enter"},
		{"2", "esc"},
		{"up", "0"},
		{"1", "2"},
	} {
		if validReplyKeys(keys) {
			t.Errorf("validReplyKeys(%v) = true, want false", keys)
		}
		if replyOK(d, keys, "") {
			t.Errorf("replyOK(%v) = true, want false", keys)
		}
		if _, code := replyTextCheck(d, keys, ""); code != "bad_request" {
			t.Errorf("replyTextCheck(%v) code = %q, want bad_request", keys, code)
		}
	}
	for _, keys := range [][]string{
		{"1"},
		{"9"},
		{"down", "enter"},
		{"up", "up", "enter"},
		{"esc"},
	} {
		if !validReplyKeys(keys) {
			t.Errorf("validReplyKeys(%v) = false, want true", keys)
		}
	}
	plain := []byte("ordinary shell output\n$ \n")
	_, pDig, _ := screenOf(plain)
	for _, keys := range [][]string{{"down", "2"}, {"0"}} {
		if _, code, _, ok := replyMenuTargetForScreen("claude", plain, pDig, keys, "Yes"); ok || code != "bad_request" {
			t.Fatalf("replyMenuTargetForScreen(%v) = (code=%q, ok=%v), want (bad_request, false)", keys, code, ok)
		}
	}
}
