package web

import (
	"bufio"
	"context"
	"encoding/json"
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

	"github.com/ihainan/corral/internal/sshx"
)

// What may be typed into a pane: valid UTF-8, normalized via normalizeSendText
// (line/paragraph separators and \v/\f/NEL/CR/CRLF -> \n; remaining C0 controls
// other than \t/\n and 0x7f-0x9f deleted), non-blank after normalization, and
// within maxSendText bytes.
func TestSendText(t *testing.T) {
	ok := map[string]string{
		"hi":                          "hi",
		"a\r\nb\rc\nd":                "a\nb\nc\nd",
		"tab\there":                   "tab\there",
		"中文，带标点！":                     "中文，带标点！",
		"  spaced  ":                  "  spaced  ",
		string(make([]byte, 0)) + "x": "x",
		"ls\u2028next":                "ls\nnext",
		"ps\u2029next":                "ps\nnext",
		"vt\vff\fnel\u0085end":        "vt\nff\nnel\nend",
		"esc\x1b[201~":                "esc[201~",
		"ctrl-b \x02":                 "ctrl-b ",
		"del\x7f":                     "del",
		"c1\u009b":                    "c1",
		"nul\x00":                     "nul",
		"非常抱歉。\u2028目前我把我知道的":                       "非常抱歉。\n目前我把我知道的",
		strings.Repeat("a", maxSendText-1) + "\r\n": strings.Repeat("a", maxSendText-1) + "\n",
		strings.Repeat("x", maxSendText) + "\x1b":   strings.Repeat("x", maxSendText),
		strings.Repeat("a\u2028", maxSendText/2):    strings.Repeat("a\n", maxSendText/2),
	}
	for in, want := range ok {
		if got, code := sendTextCheck(in); code != "" || got != want {
			t.Errorf("sendTextCheck(%q) = %q, %q; want %q, \"\"", in, got, code, want)
		}
		if got, good := sendText(in); !good || got != want {
			t.Errorf("sendText(%q) = %q, %v; want %q", in, got, good, want)
		}
	}
	for _, tc := range []struct {
		name string
		in   string
		code string
	}{
		{"empty", "", "text_invalid"},
		{"whitespace_only", "   \n ", "text_invalid"},
		{"controls_only", "\x1b\x00\x02\x7f\u009b", "text_invalid"},
		{"separators_and_controls_only_space", " \u2028\u2029\v\f\u0085\x1b\t ", "text_invalid"},
		{"invalid_utf8", "\xff\xfe", "text_invalid"},
		{"nul_over_limit_empty", string(make([]byte, maxSendText+1)), "text_invalid"},
		{"too_long", strings.Repeat("a", maxSendText+1), "text_too_long"},
	} {
		if got, code := sendTextCheck(tc.in); code != tc.code {
			t.Errorf("%s: sendTextCheck = (%q, %q), want code %q", tc.name, got, code, tc.code)
		}
		if _, good := sendText(tc.in); good {
			t.Errorf("%s: sendText accepted", tc.name)
		}
	}
}

// TestNormalizeSendTextSharedCases verifies Go's normalizeSendText and
// sendTextCheck against the shared cross-language fixture also run by web tests.
func TestNormalizeSendTextSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/send_text_cases.json")
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	var cases []struct {
		Name       string `json:"name"`
		Input      string `json:"input"`
		Normalized string `json:"normalized"`
		Valid      bool   `json:"valid"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal shared fixture: %v", err)
	}
	if len(cases) < 10 {
		t.Fatalf("expected at least 10 shared cases, got %d", len(cases))
	}
	for _, tc := range cases {
		if got := normalizeSendText(tc.Input); got != tc.Normalized {
			t.Errorf("%s: normalizeSendText(%q) = %q, want %q", tc.Name, tc.Input, got, tc.Normalized)
		}
		got, code := sendTextCheck(tc.Input)
		if tc.Valid {
			if code != "" || got != tc.Normalized {
				t.Errorf("%s: sendTextCheck(%q) = (%q, %q), want (%q, \"\")", tc.Name, tc.Input, got, code, tc.Normalized)
			}
		} else if code != "text_invalid" {
			t.Errorf("%s: sendTextCheck(%q) = (%q, %q), want code text_invalid", tc.Name, tc.Input, got, code)
		}
	}
}

// TestConvoPressTextErrorCodes verifies distinct HTTP 400 error codes
// (text_invalid / text_too_long vs bad_request) across text-taking endpoints.
func TestConvoPressTextErrorCodes(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	_, id := herdrReplyEnv(t, h, admin, hd)
	base := "/api/sessions/" + id + "/conversation/"
	validWho := map[string]any{
		"pane":    "w1:p1",
		"pid":     123,
		"start":   456,
		"session": sidA,
	}
	with := func(extra map[string]any) map[string]any {
		m := make(map[string]any, len(validWho)+len(extra))
		for k, v := range validWho {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	dig := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name     string
		endpoint string
		body     map[string]any
		wantCode string
	}{
		{"send_empty", "send", with(map[string]any{"text": ""}), "text_invalid"},
		{"send_controls_only", "send", with(map[string]any{"text": "\x1b\x00\u009b\u2028 "}), "text_invalid"},
		{"send_too_long", "send", with(map[string]any{"text": strings.Repeat("x", maxSendText+1)}), "text_too_long"},
		{"send_bad_param", "send", with(map[string]any{"text": "hi", "fill": true}), "bad_request"},
		{"sent_missing_empty", "sent-missing", with(map[string]any{"text": " \u2028\x1b "}), "text_invalid"},
		{"sent_enter_too_long", "sent-enter", with(map[string]any{"text": strings.Repeat("x", maxSendText+1)}), "text_too_long"},
		{"command_multiline_u2028", "command", with(map[string]any{"text": "/rename a\u2028b"}), "text_invalid"},
		{"command_too_long", "command", with(map[string]any{"text": "/compact " + strings.Repeat("x", 2001)}), "text_too_long"},
		{"command_unknown", "command", with(map[string]any{"text": "/unknown"}), "bad_request"},
		{"reply_u2028", "reply", with(map[string]any{"digest": dig, "text": "a\u2028b"}), "text_invalid"},
		{"reply_too_long", "reply", with(map[string]any{"digest": dig, "text": strings.Repeat("字", maxReplyText+1)}), "text_too_long"},
		{"fill_u2028", "reply", with(map[string]any{"digest": dig, "fill": true, "text": "a\u2028b"}), "text_invalid"},
		{"fill_too_long", "reply", with(map[string]any{"digest": dig, "fill": true, "text": strings.Repeat("字", maxFillText+1)}), "text_too_long"},
		{"reply_bad_digest", "reply", with(map[string]any{"digest": "bad", "text": "ok"}), "bad_request"},
	} {
		r := admin.do("POST", base+tc.endpoint, tc.body)
		mustStatus(t, r, 400, tc.name)
		if got := r.code(); got != tc.wantCode {
			t.Errorf("%s: code = %q, want %q (body=%s)", tc.name, got, tc.wantCode, r.Body)
		}
	}
}

// convoSendCommand types nothing unless the process is still the one in
// front in that pane, and the text came whole: run here with a stand-in
// herdr that notes what it was asked to type.
func TestConvoSendCommandChecksFirst(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	// The agent: a process whose pane is p1 (not in front of any terminal: a test has none).
	agent := exec.Command("sleep", "30")
	agent.Env = append(os.Environ(), "HERDR_PANE_ID=p1")
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	defer agent.Process.Kill()
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", agent.Process.Pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	run := func(text string, length int, pid, st int64) int {
		cmd := convoSendCommand("herdr", "", "p1", "/run/x.sock", pid, st, sidA, length, nil, 0)
		c := exec.Command("sh", "-c", cmd) // (as the host runs it)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		c.Stdin = strings.NewReader(text)
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	if got := run("hi", 2, int64(agent.Process.Pid), start); got != 3 {
		t.Errorf("not in front: exit %d, want 3", got)
	}
	if got := run("hi", 2, int64(agent.Process.Pid), start+1); got != 3 {
		t.Errorf("another start: exit %d, want 3", got)
	}
	if got := run("h", 2, int64(agent.Process.Pid), start); got != 4 {
		t.Errorf("cut short: exit %d, want 4", got)
	}
	if _, err := os.Stat(typed); err == nil {
		t.Error("something was typed")
	}
}

// One message at a time to a pane; a pane given back by all is forgotten,
// one waited for in vain too.
func TestPaneTurns(t *testing.T) {
	p := paneTurns{m: map[string]*paneTurn{}}
	r1, ok := p.take(context.Background(), "a")
	if !ok {
		t.Fatal("first: no turn")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, ok := p.take(ctx, "a"); ok {
		t.Fatal("second while the first has it: a turn")
	}
	got := make(chan bool)
	go func() {
		_, ok := p.take(context.Background(), "a")
		got <- ok
	}()
	time.Sleep(20 * time.Millisecond)
	r1()
	r1() // (once only)
	if !<-got {
		t.Fatal("after the first: no turn")
	}
	p.mu.Lock()
	n := p.m["a"].n
	p.mu.Unlock()
	if n != 1 {
		t.Fatalf("holders %d, want 1", n)
	}
}

// A message in parts (convoGatedPasteCommand): its parts' lengths checked
// before anything — none empty, none too long, their sum the message's —
// and each cut out whole into a folder of its own, gone after (review505).
// (Not in front here: a valid one gets as far as that check, exit 3.)
func TestConvoPasteParts(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir, tmp := t.TempDir(), t.TempDir()
	typed := filepath.Join(dir, "typed")
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	agent := exec.Command("sleep", "30")
	agent.Env = append(os.Environ(), "HERDR_PANE_ID=p1")
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	defer agent.Process.Kill()
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", agent.Process.Pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	run := func(text, lens string) int {
		cmd := convoGatedCommand("", "herdr", "", "p1", "/run/x.sock", int64(agent.Process.Pid), start, sidA, 0, nil, 0)
		cmd = strings.Replace(cmd, " 0 '/run/x.sock'", " "+lens+" '/run/x.sock'", 1) // (the length as convoGatedPasteCommand gives it, or not)
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir, "TMPDIR="+tmp)
		c.Stdin = strings.NewReader(text)
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	msg := "看看 /tmp/a.png 说说"
	n1, n2 := len("看看 "), len("/tmp/a.png")
	ok := fmt.Sprintf("%d+%d+%d", n1, n2, len(msg)-n1-n2)
	if !strings.Contains(convoGatedPasteCommand("", "herdr", "", "p1", "/run/x.sock", 1, 1, sidA, []int{n1, n2, len(msg) - n1 - n2}, 0), " "+ok+" ") {
		t.Fatalf("its lengths not given as %s", ok)
	}
	for _, c := range []struct {
		lens string
		want int
	}{
		{ok, 3}, // (cut out whole: on to the check of the process in front)
		{fmt.Sprintf("%d+0+%d", n1, len(msg)-n1), 4},
		{fmt.Sprintf("%d+%d", n1, len(msg)), 4},          // (its sum not the message's)
		{"9223372036854775807+9223372036854775807+7", 4}, // (too long: no sum run over)
		{"+3", 4},
		{"3+x", 4},
	} {
		if got := run(msg, c.lens); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.lens, got, c.want)
		}
	}
	if _, err := os.Stat(typed); err == nil {
		t.Error("something was typed")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A reply's text only pasted (Fill): its length "N-", nothing else, checked
// before anything as a send's; then it pastes and does not press Enter
// (not in front here: a valid one gets as far as that check, exit 3).
func TestConvoFillLength(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >>"+typed+"\n"), 0o755)
	agent := exec.Command("sleep", "30")
	agent.Env = append(os.Environ(), "HERDR_PANE_ID=p1")
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	defer agent.Process.Kill()
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", agent.Process.Pid))
	rest := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	start, _ := strconv.ParseInt(rest[19], 10, 64)
	cmd := convoGatedFillCommand("", "herdr", "", "p1", "/run/x.sock", int64(agent.Process.Pid), start, sidA, 5, 0)
	if !strings.Contains(cmd, " 5- '/run/x.sock'") {
		t.Fatalf("its length not given as 5-: %s", cmd[len(cmd)-80:])
	}
	run := func(text, n string) int {
		c := exec.Command("sh", "-c", strings.Replace(cmd, " 5- '/run/x.sock'", " "+n+" '/run/x.sock'", 1))
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		c.Stdin = strings.NewReader(text)
		err := c.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 0
	}
	for _, c := range []struct {
		text, n string
		want    int
	}{{"hello", "5-", 3}, {"hello", "4-", 4}, {"hello", "-", 4}, {"hello", "5x-", 4}, {"hello", "5--", 4}} {
		if got := run(c.text, c.n); got != c.want {
			t.Errorf("%q %s: exit %d, want %d", c.text, c.n, got, c.want)
		}
	}
	if _, err := os.Stat(typed); err == nil {
		t.Error("something was typed")
	}
}

// fillOK / fillTextCheck: one line after normalizeSendText, not blank, no line
// break or tab, at most 1000 runes.
func TestFillOK(t *testing.T) {
	d := strings.Repeat("a", 64)
	for text, want := range map[string]bool{
		"用 MongoDB 吧":             true,
		" leading space":          true,
		"-x flag":                 true,
		"use\x1b MongoDB\x7f":     true,
		"":                        false,
		"   ":                     false,
		"\x1b\x00\u009b":          false,
		"two\nlines":              false,
		"a\tb":                    false,
		"a\u2028b":                false,
		"a\u2029b":                false,
		"a\vb":                    false,
		"a\fb":                    false,
		"a\u0085b":                false,
		strings.Repeat("字", 1000): true,
		strings.Repeat("字", 1001): false,
	} {
		if got := fillOK(d, text); got != want {
			t.Errorf("%q: %v", text[:min(len(text), 12)], got)
		}
	}
	if got, code := fillTextCheck(d, "use\x1b MongoDB\u009b"); code != "" || got != "use MongoDB" {
		t.Errorf("fillTextCheck normalized = (%q, %q), want (\"use MongoDB\", \"\")", got, code)
	}
	if _, code := fillTextCheck(d, strings.Repeat("字", 1001)); code != "text_too_long" {
		t.Errorf("fillTextCheck too long code = %q, want text_too_long", code)
	}
	if _, code := fillTextCheck(d, "a\u2028b"); code != "text_invalid" {
		t.Errorf("fillTextCheck u2028 code = %q, want text_invalid", code)
	}
	if fillOK("nothex", "ok") {
		t.Error("no digest: ok")
	}
}

// modeLines must not ask convoGated to sleep and re-read the screen after a
// send: convoPress ignores res.Out for "send", and a failing post-send screen
// read used to exit 8 and surface as 502 "unknown" even after Enter succeeded.
func TestModeLinesDoesNotReadAfterSend(t *testing.T) {
	if got := modeLines("send"); got != 0 {
		t.Fatalf("modeLines(send) = %d, want 0", got)
	}
	if got := modeLines("mode"); got <= 0 {
		t.Fatalf("modeLines(mode) = %d, want > 0", got)
	}
}

// When herdr pane read fails before typing, owned() must exit exitOwnerUnread
// (19 → 502 no_screen) rather than exitOwnerNone (15 → 409 no_input), and
// callers must treat it as nothing typed / gate refused.
func TestConvoGatedOwnerUnreadExits19(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cmd := convoGatedCommand("free", "herdr", "", "p1", "/run/x.sock", 1, 1, sidA, 2, nil, 0)
	// Extract the shell body of convoGated and test owner()/owned() directly with
	// a stub herdr whose `pane read` fails.
	bodyStart := strings.Index(cmd, "sh -c ") + len("sh -c ")
	bodyEnd := strings.Index(cmd, " corral ")
	quotedScript := cmd[bodyStart:bodyEnd]
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "gated.sh")
	if out, err := exec.Command("sh", "-c", "printf %s "+quotedScript+" > "+scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("extract script: %v %s", err, out)
	}
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Keep only owner() and owned() so we can invoke owned 0 0 in isolation.
	ownerIdx := strings.Index(string(raw), "\nowner() {")
	idx := strings.Index(string(raw), "\nb=corral-send-$$")
	if ownerIdx < 0 || idx < 0 {
		t.Fatal("could not find owner()/owned() markers")
	}
	harness := string(raw[ownerIdx:idx]) + "\nkind=claude cx= mode=herdr p=p1 sock=/s gate=free\nowned 0 0\n"
	os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	c := exec.Command("sh", "-c", harness)
	c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	err = c.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != exitOwnerUnread {
		t.Fatalf("owned with unreadable screen: err=%v, want exit %d", err, exitOwnerUnread)
	}
	// Also verify stop gate with unreadable screen exits 19 rather than 15.
	harnessStop := string(raw[ownerIdx:idx]) + "\nkind=claude cx= mode=herdr p=p1 sock=/s gate=stop\nowned 0 0\n"
	c2 := exec.Command("sh", "-c", harnessStop)
	c2.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	err = c2.Run()
	if !errors.As(err, &ee) || ee.ExitCode() != exitOwnerUnread {
		t.Fatalf("stop owned with unreadable screen: err=%v, want exit %d", err, exitOwnerUnread)
	}
	// lineNotTyped and gateRefused must recognize exitOwnerUnread as nothing typed.
	unreadErr := &sshx.ExitError{Status: exitOwnerUnread}
	if !lineNotTyped(unreadErr) {
		t.Error("lineNotTyped(exitOwnerUnread) = false, want true")
	}
	if !gateRefused(unreadErr) {
		t.Error("gateRefused(exitOwnerUnread) = false, want true")
	}
}

// Sending text identical to Claude Code's greyed-out suggestion (single-line or
// wrapped across lines) must NOT make pasted() spin 47 iterations waiting for
// plain-text boxread() to differ from b0; taken() must succeed immediately when
// Enter clears the box and still exit 18 if Enter truly fails.
func TestConvoGatedSuggestionMatchSkipsPasteSpin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cmd := convoGatedCommand("free", "herdr", "", "p1", "/run/x.sock", 1, 1, sidA, 2, nil, 0)
	bodyStart := strings.Index(cmd, "sh -c ") + len("sh -c ")
	bodyEnd := strings.Index(cmd, " corral ")
	quotedScript := cmd[bodyStart:bodyEnd]
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "gated.sh")
	if out, err := exec.Command("sh", "-c", "printf %s "+quotedScript+" > "+scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("extract script: %v %s", err, out)
	}
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Extract owner/owned/boxread/boxbefore/pasted/taken from convoGated.
	// Find start of owner() and end of taken().
	ownerIdx := strings.Index(string(raw), "\nowner() {")
	ownedEnd := strings.Index(string(raw), "\nb=corral-send-$$")
	boxIdx := strings.Index(string(raw), "\ncc= b0= b1=")
	takenEnd := strings.Index(string(raw), "\nif [ -n \"$gate\" ]; then")
	if ownerIdx < 0 || ownedEnd < 0 || boxIdx < 0 || takenEnd < 0 {
		t.Fatal("could not locate convoGated functions")
	}
	funcs := string(raw[ownerIdx:ownedEnd]) + "\n" + string(raw[boxIdx:takenEnd]) + "\n"
	rule := strings.Repeat("─", 40)
	foot := "  Opus 5.5·H | Ctx 132.6K\n  ⏵⏵ auto mode on (shift+tab to cycle)"

	for _, tc := range []struct {
		name      string
		boxBefore string
		msg       string
	}{
		{"single-line suggestion", "❯ 帮我开好实验 2", "帮我开好实验 2"},
		{"wrapped suggestion", "❯ 帮我开好\n  实验 2", "帮我开好实验 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subDir := t.TempDir()
			msgFile := filepath.Join(subDir, "msg")
			os.WriteFile(msgFile, []byte(tc.msg), 0o600)
			beforeScreen := filepath.Join(subDir, "before.txt")
			afterScreen := filepath.Join(subDir, "after.txt")
			os.WriteFile(beforeScreen, []byte(rule+"\n"+tc.boxBefore+"\n"+rule+"\n"+foot+"\n"), 0o600)
			os.WriteFile(afterScreen, []byte("> "+tc.msg+"\n\n* Enchanting… (1s)\n"+rule+"\n❯ \n"+rule+"\n"+foot+"\n"), 0o600)
			countFile := filepath.Join(subDir, "reads")
			stateFile := filepath.Join(subDir, "state")
			os.WriteFile(stateFile, []byte("before"), 0o600)
			herdrStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then
  printf x >> %q
  if [ "$(cat %q)" = before ]; then cat %q; else cat %q; fi
  exit 0
fi
exit 0
`, countFile, stateFile, beforeScreen, afterScreen)
			os.WriteFile(filepath.Join(subDir, "herdr"), []byte(herdrStub), 0o755)
			harness := funcs + fmt.Sprintf(`
kind=claude cx= oc= noenter= mode=herdr p=p1 sock=/s gate=free f=%q
gate_enter() { return 0; }
boxbefore
pasted
reads_after_pasted=$(wc -c < %q | tr -d ' ')
printf after > %q
taken
reads_after_taken=$(wc -c < %q | tr -d ' ')
printf '%%s %%s\n' "$reads_after_pasted" "$reads_after_taken"
`, msgFile, countFile, stateFile, countFile)
			c := exec.Command("sh", "-c", harness)
			c.Env = append(os.Environ(), "PATH="+subDir+":"+os.Getenv("PATH"))
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("harness failed: %v\n%s", err, out)
			}
			fields := strings.Fields(string(out))
			if len(fields) != 2 {
				t.Fatalf("unexpected output: %q", out)
			}
			// boxbefore() does 1 read; pasted() must do 0 reads (not 47!); taken() does 1 read.
			if fields[0] != "1" {
				t.Errorf("reads after boxbefore+pasted = %s, want 1 (pasted must not spin 47x on suggestion match)", fields[0])
			}
			if fields[1] != "2" {
				t.Errorf("reads after taken = %s, want 2", fields[1])
			}
		})
	}
	// If Enter truly fails to send the matched suggestion, taken() must still
	// retry Enter once and exit 18 (enter_not_taken).
	t.Run("stuck suggestion still exits 18", func(t *testing.T) {
		subDir := t.TempDir()
		msg := "帮我开好实验 2"
		msgFile := filepath.Join(subDir, "msg")
		os.WriteFile(msgFile, []byte(msg), 0o600)
		stuckScreen := filepath.Join(subDir, "stuck.txt")
		os.WriteFile(stuckScreen, []byte(rule+"\n❯ "+msg+"\n"+rule+"\n"+foot+"\n"), 0o600)
		enterLog := filepath.Join(subDir, "enters")
		herdrStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then cat %q; exit 0; fi
if [ "$1" = pane ] && [ "$2" = send-keys ]; then printf x >> %q; exit 0; fi
exit 0
`, stuckScreen, enterLog)
		os.WriteFile(filepath.Join(subDir, "herdr"), []byte(herdrStub), 0o755)
		harness := funcs + fmt.Sprintf(`
kind=claude cx= oc= noenter= mode=herdr p=p1 sock=/s gate=free f=%q
gate_enter() { return 0; }
boxbefore
pasted
taken
`, msgFile)
		c := exec.Command("sh", "-c", harness)
		c.Env = append(os.Environ(), "PATH="+subDir+":"+os.Getenv("PATH"))
		err := c.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 18 {
			t.Fatalf("stuck suggestion: err=%v, want exit 18", err)
		}
		if b, _ := os.ReadFile(enterLog); len(b) != 1 {
			t.Errorf("retry enters = %d, want 1", len(b))
		}
	})
}

func TestHasPicturePath(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"/tmp/a.png\ninspect this", true},
		{"/tmp/a.png inspect this", true},
		{"'/tmp/my shot.png'\ninspect this", true},
		{`"/tmp/a.JPG" check`, true},
		{"看看 /tmp/a.webp", true},
		{"帮我开好实验 2", false},
		{"请看abc/a.png后面还有字", false},
		{"plain text without images", false},
	} {
		if got := hasPicturePath(tc.text); got != tc.want {
			t.Errorf("hasPicturePath(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// Reproduces the slow-image-paste regression: Claude Code's greyed-out
// suggestion matches the message text after squeezing whitespace
// ("/tmp/a.png inspect this" vs "/tmp/a.png\ninspect this"), and Claude Code
// takes >0.3s to load the image into "[Image #1]". With haspic=1, boxbefore()
// must NOT skip pasted() and taken() must NOT treat "[Image #1]..." as sent:
// the message must either actually be sent or exit 18 — never exit 0 with 0 sends.
func TestConvoGatedSlowImagePasteWithMatchingSuggestion(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	msg := "/tmp/a.png\ninspect this"
	if !hasPicturePath(msg) {
		t.Fatalf("expected hasPicturePath(%q) = true", msg)
	}
	cmd := convoGatedPicCommand("free", "herdr", "", "p1", "/run/x.sock", 1, 1, sidA, len(msg), 0)
	if !strings.Contains(cmd, fmt.Sprintf(" %d@ '/run/x.sock'", len(msg))) {
		t.Fatalf("convoGatedPicCommand did not tag length with @: %s", cmd[max(0, len(cmd)-80):])
	}
	bodyStart := strings.Index(cmd, "sh -c ") + len("sh -c ")
	bodyEnd := strings.Index(cmd, " corral ")
	quotedScript := cmd[bodyStart:bodyEnd]
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "gated.sh")
	if out, err := exec.Command("sh", "-c", "printf %s "+quotedScript+" > "+scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("extract script: %v %s", err, out)
	}
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	ownerIdx := strings.Index(string(raw), "\nowner() {")
	ownedEnd := strings.Index(string(raw), "\nb=corral-send-$$")
	boxIdx := strings.Index(string(raw), "\ncc= b0= b1=")
	takenEnd := strings.Index(string(raw), "\nif [ -n \"$gate\" ]; then")
	if ownerIdx < 0 || ownedEnd < 0 || boxIdx < 0 || takenEnd < 0 {
		t.Fatal("could not locate convoGated functions")
	}
	funcs := string(raw[ownerIdx:ownedEnd]) + "\n" + string(raw[boxIdx:takenEnd]) + "\n"
	rule := strings.Repeat("─", 40)
	foot := "  Opus 5.5·H | Ctx 132.6K\n  ⏵⏵ auto mode on (shift+tab to cycle)"

	// Subtest 1: Claude Code takes 4 reads (~0.4s+) to replace the suggestion
	// with "[Image #1]\ninspect this" and drops any Enter received beforehand.
	t.Run("slow image load waits in pasted and sends once", func(t *testing.T) {
		subDir := t.TempDir()
		msgFile := filepath.Join(subDir, "msg")
		os.WriteFile(msgFile, []byte(msg), 0o600)
		suggScreen := filepath.Join(subDir, "sugg.txt")
		loadedScreen := filepath.Join(subDir, "loaded.txt")
		sentScreen := filepath.Join(subDir, "sent.txt")
		os.WriteFile(suggScreen, []byte(rule+"\n❯ /tmp/a.png inspect this\n"+rule+"\n"+foot+"\n"), 0o600)
		os.WriteFile(loadedScreen, []byte(rule+"\n❯ [Image #1]\n  inspect this\n"+rule+"\n"+foot+"\n"), 0o600)
		os.WriteFile(sentScreen, []byte("> [Image #1] inspect this\n\n* Enchanting… (1s)\n"+rule+"\n❯ \n"+rule+"\n"+foot+"\n"), 0o600)
		readsFile := filepath.Join(subDir, "reads")
		sentCountFile := filepath.Join(subDir, "sent_count")
		herdrStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then
  printf x >> %q
  n=$(wc -c < %q | tr -d ' ')
  if [ -f %q ]; then cat %q
  elif [ "$n" -ge 5 ]; then cat %q
  else cat %q
  fi
  exit 0
fi
if [ "$1" = pane ] && [ "$2" = send-keys ] && [ "$4" = enter ]; then
  n=$(wc -c < %q 2>/dev/null | tr -d ' ')
  # Claude Code drops Enter until image finishes loading (read >= 5).
  if [ "${n:-0}" -ge 5 ]; then printf x >> %q; fi
  exit 0
fi
exit 0
`, readsFile, readsFile, sentCountFile, sentScreen, loadedScreen, suggScreen, readsFile, sentCountFile)
		os.WriteFile(filepath.Join(subDir, "herdr"), []byte(herdrStub), 0o755)
		harness := funcs + fmt.Sprintf(`
kind=claude cx= oc= noenter= haspic=1 mode=herdr p=p1 sock=/s gate=free f=%q
gate_enter() { return 0; }
boxbefore
pasted
herdr pane send-keys "$p" enter
taken
`, msgFile)
		c := exec.Command("sh", "-c", harness)
		c.Env = append(os.Environ(), "PATH="+subDir+":"+os.Getenv("PATH"))
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("slow image paste failed: %v\n%s", err, out)
		}
		got, _ := os.ReadFile(sentCountFile)
		if len(got) != 1 {
			t.Fatalf("actual send count = %d, want 1", len(got))
		}
	})

	// Subtest 2: Two-step transition where the raw pasted text briefly differs
	// from b0 (causing pasted() to return early and first Enter to be dropped),
	// then Claude Code switches the box to "[Image #1]\ninspect this". taken()
	// must recognize "[Image #1]" as unsent and retry Enter (sending once), and
	// if Enter keeps failing, exit 18 instead of returning 0.
	for _, acceptRetry := range []bool{true, false} {
		name := "two-step transition retries Enter and sends once"
		if !acceptRetry {
			name = "two-step transition with stuck retry exits 18"
		}
		t.Run(name, func(t *testing.T) {
			subDir := t.TempDir()
			msgFile := filepath.Join(subDir, "msg")
			os.WriteFile(msgFile, []byte(msg), 0o600)
			suggScreen := filepath.Join(subDir, "sugg.txt")
			rawPasteScreen := filepath.Join(subDir, "raw.txt")
			loadedScreen := filepath.Join(subDir, "loaded.txt")
			sentScreen := filepath.Join(subDir, "sent.txt")
			os.WriteFile(suggScreen, []byte(rule+"\n❯ /tmp/a.png inspect this\n"+rule+"\n"+foot+"\n"), 0o600)
			os.WriteFile(rawPasteScreen, []byte(rule+"\n❯ /tmp/a.png\n  inspect this\n"+rule+"\n"+foot+"\n"), 0o600)
			os.WriteFile(loadedScreen, []byte(rule+"\n❯ [Image #1]\n  inspect this\n"+rule+"\n"+foot+"\n"), 0o600)
			os.WriteFile(sentScreen, []byte(rule+"\n❯ \n"+rule+"\n"+foot+"\n"), 0o600)
			readsFile := filepath.Join(subDir, "reads")
			entersFile := filepath.Join(subDir, "enters")
			sentCountFile := filepath.Join(subDir, "sent_count")
			acceptFlag := "0"
			if acceptRetry {
				acceptFlag = "1"
			}
			herdrStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then
  printf x >> %q
  n=$(wc -c < %q | tr -d ' ')
  if [ -f %q ]; then cat %q
  elif [ "$n" -eq 1 ]; then cat %q
  elif [ "$n" -eq 2 ]; then cat %q
  else cat %q
  fi
  exit 0
fi
if [ "$1" = pane ] && [ "$2" = send-keys ] && [ "$4" = enter ]; then
  printf x >> %q
  e=$(wc -c < %q | tr -d ' ')
  # First Enter is dropped while image loads; second Enter succeeds only if acceptFlag=1.
  if [ "$e" -ge 2 ] && [ %q = 1 ]; then printf x >> %q; fi
  exit 0
fi
exit 0
`, readsFile, readsFile, sentCountFile, sentScreen, suggScreen, rawPasteScreen, loadedScreen, entersFile, entersFile, acceptFlag, sentCountFile)
			os.WriteFile(filepath.Join(subDir, "herdr"), []byte(herdrStub), 0o755)
			harness := funcs + fmt.Sprintf(`
kind=claude cx= oc= noenter= haspic=1 mode=herdr p=p1 sock=/s gate=free f=%q
gate_enter() { return 0; }
boxbefore
pasted
herdr pane send-keys "$p" enter
taken
`, msgFile)
			c := exec.Command("sh", "-c", harness)
			c.Env = append(os.Environ(), "PATH="+subDir+":"+os.Getenv("PATH"))
			err := c.Run()
			got, _ := os.ReadFile(sentCountFile)
			if acceptRetry {
				if err != nil {
					t.Fatalf("expected retry Enter to succeed, got %v", err)
				}
				if len(got) != 1 {
					t.Fatalf("actual send count = %d, want 1", len(got))
				}
			} else {
				var ee *exec.ExitError
				if !errors.As(err, &ee) || ee.ExitCode() != 18 {
					t.Fatalf("expected exit 18 when retry Enter also fails, got %v", err)
				}
				if len(got) != 0 {
					t.Fatalf("actual send count = %d, want 0", len(got))
				}
			}
		})
	}
}

// End-to-end send tests for Claude Code "!" shell-mode commands across both
// tmux and herdr paths using the full convoGatedCommand script and fake pane
// stubs: matching pasted shell-mode box sends Enter and exits 0; modified
// content in the box refuses Enter and exits 16 (exitOwnerTyped).
func TestConvoGatedBangShellMode(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}

	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = filepath.Join(t.TempDir(), "run-user")
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	cleanEnv := func(extra ...string) []string {
		out := make([]string, 0, len(os.Environ())+len(extra))
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			switch k {
			case "TMUX", "TMUX_PANE", "HERDR_PANE_ID", "HERDR_SOCKET_PATH", "CLAUDE_CONFIG_DIR", "HOME", "XDG_RUNTIME_DIR":
				continue
			}
			out = append(out, kv)
		}
		return append(out, extra...)
	}

	readFixture := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "view", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	idleScreen := readFixture("shell-00-idle.txt")
	pastedScreen := readFixture("shell-01-pasted.txt")
	afterScreen := readFixture("shell-02-after.txt")
	longPastedScreen := readFixture("shell-03-long-pasted.txt")
	tamperedScreen := []byte(strings.Replace(string(pastedScreen), "echo hello-bang && pwd", "echo tampered && pwd", 1))
	rule80 := strings.Repeat("─", 80)
	folded6Screen := []byte(rule80 + "\n!\u00a0[Pasted text #1 +5 lines]\n" + rule80 + "\n  paste again to expand\n")
	foldedWrongScreen := []byte(rule80 + "\n!\u00a0[Pasted text #1 +9 lines]\n" + rule80 + "\n  paste again to expand\n")

	shortCmd := "!echo hello-bang && pwd"
	longCmd := `!(umask 077; read "u?Keycloak 管理员用户名："; read -s "p?密码："; echo; printf "KC_ADMIN_USER=%s\nKC_ADMIN_PASS=%s\n" "$u" "$p" > /dev/null; echo 已保存)`
	sixLineCmd := "!printf a\nprintf b\nprintf c\nprintf d\nprintf e\nprintf f"

	// Start one foreground pty process carrying both HERDR_PANE_ID and TMUX_PANE
	// so front() succeeds for both herdr and tmux paths.
	homeDir := t.TempDir()
	child := exec.Command("python3", "-c", `
import os, pty, signal, sys, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
os.close(3)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{pw}
	child.Env = cleanEnv("HERDR_PANE_ID=p1", "TMUX_PANE=%1", "HOME="+homeDir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	pidLine, err := bufio.NewReader(pr).ReadString('\n')
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(pidLine))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	ttyPath, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
	if err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(homeDir, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessBody := fmt.Sprintf(`{"sessionId":"%s","status":"idle"}`, sidA)
	if err := os.WriteFile(filepath.Join(sessDir, fmt.Sprintf("%d.json", pid)), []byte(sessBody), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"tmux", "herdr"} {
		for _, tc := range []struct {
			name        string
			msg         string
			afterPaste  []byte
			wantExit    int
			wantEntered bool
		}{
			{"short bang sends enter", shortCmd, pastedScreen, 0, true},
			{"long wrapped bang sends enter", longCmd, longPastedScreen, 0, true},
			{"folded 6-line bang sends enter", sixLineCmd, folded6Screen, 0, true},
			{"folded wrong line count refuses enter", sixLineCmd, foldedWrongScreen, exitOwnerTyped, false},
			{"modified content refuses enter", shortCmd, tamperedScreen, exitOwnerTyped, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				idleFile := filepath.Join(dir, "idle.txt")
				pastedFile := filepath.Join(dir, "pasted.txt")
				afterFile := filepath.Join(dir, "after.txt")
				stateFile := filepath.Join(dir, "state")
				logFile := filepath.Join(dir, "ops.log")
				_ = os.WriteFile(idleFile, idleScreen, 0o600)
				_ = os.WriteFile(pastedFile, tc.afterPaste, 0o600)
				_ = os.WriteFile(afterFile, afterScreen, 0o600)
				_ = os.WriteFile(stateFile, []byte("idle"), 0o600)

				if mode == "tmux" {
					tmuxStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = -u ]; then shift; fi
case "$1" in
  display-message)
    case "$*" in
      *pane_tty*) printf '%%s\n' %q ;;
      *session_id*) printf '%%s\n' '504 $0 %%1' ;;
      *session_name*) printf 's1\n' ;;
    esac
    exit 0 ;;
  capture-pane)
    st=$(cat %q)
    case "$st" in
      idle) cat %q ;;
      pasted) cat %q ;;
      after) cat %q ;;
    esac
    exit 0 ;;
  load-buffer)
    printf 'load-buffer\n' >> %q
    exit 0 ;;
  paste-buffer)
    printf 'paste-buffer\n' >> %q
    printf pasted > %q
    exit 0 ;;
  delete-buffer)
    exit 0 ;;
  send-keys)
    printf 'send-keys %%s\n' "$*" >> %q
    printf after > %q
    exit 0 ;;
esac
exit 0
`, ttyPath, stateFile, idleFile, pastedFile, afterFile, logFile, logFile, stateFile, logFile, stateFile)
					if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(tmuxStub), 0o755); err != nil {
						t.Fatal(err)
					}
				} else {
					herdrStub := fmt.Sprintf(`#!/bin/sh
if [ "$1" = pane ] && [ "$2" = read ]; then
  st=$(cat %q)
  case "$st" in
    idle) cat %q ;;
    pasted) cat %q ;;
    after) cat %q ;;
  esac
  exit 0
fi
if [ "$1" = pane ] && [ "$2" = send-text ]; then
  printf 'send-text\n' >> %q
  printf pasted > %q
  exit 0
fi
if [ "$1" = pane ] && [ "$2" = send-keys ]; then
  printf 'send-keys %%s\n' "$*" >> %q
  printf after > %q
  exit 0
fi
exit 0
`, stateFile, idleFile, pastedFile, afterFile, logFile, stateFile, logFile, stateFile)
					if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdrStub), 0o755); err != nil {
						t.Fatal(err)
					}
				}

				pane, sess, sock := "%1", "$0", ""
				if mode == "herdr" {
					pane, sess, sock = "p1", "", "/run/x.sock"
				}
				cmd := convoGatedCommand("free", mode, sess, pane, sock, int64(pid), start, sidA, len(tc.msg), nil, 0)
				c := exec.Command("sh", "-c", cmd)
				c.Env = cleanEnv("PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+homeDir)
				c.Stdin = strings.NewReader(tc.msg)
				out, err := c.CombinedOutput()
				code := 0
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
				} else if err != nil {
					t.Fatalf("unexpected err: %v (%s)", err, out)
				}
				if code != tc.wantExit {
					t.Fatalf("exit = %d, want %d (out=%q)", code, tc.wantExit, out)
				}
				opsBytes, _ := os.ReadFile(logFile)
				ops := string(opsBytes)
				enterSent := strings.Contains(ops, "Enter") || strings.Contains(ops, "enter")
				if enterSent != tc.wantEntered {
					t.Fatalf("enterSent = %v, want %v (ops=%q)", enterSent, tc.wantEntered, ops)
				}
			})
		}
	}
}
