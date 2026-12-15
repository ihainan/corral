package web

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func wrapWordsAt(lead, text string, width int, contIndent string) string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return lead
	}
	var lines []string
	cur := lead + words[0]
	for _, w := range words[1:] {
		if len(cur)+1+len(w) <= width {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			cur = contIndent + w
		}
	}
	lines = append(lines, cur)
	return strings.Join(lines, "\n")
}

func autoModeApprovalScreen(cdSentence string, width int, opt2, cmd, question string) string {
	body := []string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"   " + cmd,
		"────────────────────────────────────────────────────────────",
		"",
		wrapWordsAt(" ", "3 consecutive actions were blocked. Please review the transcript before continuing.", width, "  "),
		"",
		wrapWordsAt(" ", "Latest blocked action: [Credential Materialization]", width, "  "),
		"",
		wrapWordsAt(" ", cdSentence, width, "   "),
		"",
		" " + question,
		" ❯ 1. Yes",
		"   2. " + opt2,
		"   3. No",
		" Esc to cancel · Tab to amend",
	}
	return strings.Join(body, "\n") + "\n"
}

func runCountdownAwk(t *testing.T, awkBin, screen string) (secs int, maskedDigest string) {
	t.Helper()
	pipe := strings.ReplaceAll(steadyPipe, "LC_ALL=C awk", "LC_ALL=C "+awkBin) + " | " + strings.ReplaceAll(countdownPipe, "LC_ALL=C awk", "LC_ALL=C "+awkBin)
	cmd := exec.Command("sh", "-c", pipe)
	cmd.Stdin = strings.NewReader(screen)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s failed: %v", awkBin, err)
	}
	first, rest, ok := strings.Cut(string(out), "\n")
	if !ok {
		t.Fatalf("%s produced no newline: %q", awkBin, string(out))
	}
	s, err := strconv.Atoi(strings.TrimSpace(first))
	if err != nil {
		t.Fatalf("%s bad secs line %q: %v", awkBin, first, err)
	}
	if s < 0 {
		return -1, ""
	}
	sum := sha256.Sum256([]byte(rest))
	return s, hex.EncodeToString(sum[:])
}

func TestCountdownMaskParityAndWidths(t *testing.T) {
	if strings.Contains(countdownAwk, "'") {
		t.Fatal("countdownAwk contains a single quote")
	}

	var awks []string
	for _, awk := range []string{"awk", "mawk", "gawk", "nawk", "busybox awk", "original-awk"} {
		if _, err := exec.LookPath(strings.Fields(awk)[0]); err == nil {
			awks = append(awks, awk)
		}
	}
	if len(awks) == 0 {
		t.Skip("no awk installed")
	}

	times := []struct {
		raw  string
		secs int
		step int
	}{
		{"1:50", 110, 1},
		{"1:49", 109, 1},
		{"0:09", 9, 1},
		{"45s", 45, 1},
		{"2m 5s", 125, 1},
		{"about 2 minutes", 120, 60},
		{"about 45 seconds", 45, 1},
	}
	widths := []int{40, 60, 80, 120}

	baseCmd := "stat -c '%a %s' ~/tmp/mhub/qweni"
	baseOpt2 := "Yes, and don't ask again for stat *"
	baseQ := "Do you want to proceed?"

	for _, w := range widths {
		var wantDigest string
		for _, tc := range times {
			sent := "⚠ Claude Code will automatically block this request in " + tc.raw + ", to avoid holding up an unattended session"
			scr := autoModeApprovalScreen(sent, w, baseOpt2, baseCmd, baseQ)
			info, ok := convo.SteadyCountdownInfo(steadyScreen([]byte(scr)))
			if !ok {
				t.Fatalf("width=%d time=%q: Go did not detect countdown\n%s", w, tc.raw, scr)
			}
			if info.Secs != tc.secs || info.Step != tc.step {
				t.Fatalf("width=%d time=%q: got (secs=%d, step=%d), want (%d, %d)", w, tc.raw, info.Secs, info.Step, tc.secs, tc.step)
			}
			if wantDigest == "" {
				wantDigest = info.MaskedDigest
			} else if info.MaskedDigest != wantDigest {
				t.Fatalf("width=%d time=%q: masked digest differed from 1:50 (%s vs %s)", w, tc.raw, info.MaskedDigest, wantDigest)
			}
			for _, awk := range awks {
				gotSecs, gotDig := runCountdownAwk(t, awk, scr)
				if gotSecs != info.Secs || gotDig != info.MaskedDigest {
					t.Errorf("width=%d time=%q awk=%s parity mismatch: awk=(%d, %s) go=(%d, %s)\nscreen:\n%s",
						w, tc.raw, awk, gotSecs, gotDig, info.Secs, info.MaskedDigest, scr)
				}
			}
		}

		// Mutations outside the time string MUST change the masked digest.
		baseSent := "⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session"
		mutations := []struct {
			name string
			scr  string
		}{
			{"option_changed", autoModeApprovalScreen(baseSent, w, "Yes, and don't ask again for rm *", baseCmd, baseQ)},
			{"command_changed", autoModeApprovalScreen(baseSent, w, baseOpt2, "rm -rf ~/tmp/mhub/qweni", baseQ)},
			{"question_changed", autoModeApprovalScreen(baseSent, w, baseOpt2, baseCmd, "Do you want to delete this file?")},
			{"cursor_moved", strings.Replace(autoModeApprovalScreen(baseSent, w, baseOpt2, baseCmd, baseQ), " ❯ 1. Yes\n   2. ", "   1. Yes\n ❯ 2. ", 1)},
		}
		for _, m := range mutations {
			info, ok := convo.SteadyCountdownInfo(steadyScreen([]byte(m.scr)))
			if !ok {
				t.Fatalf("width=%d %s: expected countdown to still parse", w, m.name)
			}
			if info.MaskedDigest == wantDigest {
				t.Fatalf("width=%d %s: masked digest MUST differ after mutation", w, m.name)
			}
		}
	}

	// Sentence variants: legacy deny/blocking progress on, without warning sign, with trailing period, CRLF.
	variants := []struct {
		name string
		sent string
		secs int
	}{
		{"legacy_deny", "⚠ Claude Code will automatically deny this request in 1:50, to avoid blocking progress on an unattended session", 110},
		{"no_warn_sign", "Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session", 110},
		{"trailing_dot", "⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session.", 110},
		{"legacy_no_warn_dot", "Claude Code will automatically deny this request in 45s, to avoid blocking progress on an unattended session.", 45},
	}
	for _, v := range variants {
		scr := autoModeApprovalScreen(v.sent, 60, baseOpt2, baseCmd, baseQ)
		for _, crlf := range []bool{false, true} {
			in := scr
			if crlf {
				in = strings.ReplaceAll(in, "\n", "\r\n")
			}
			info, ok := convo.SteadyCountdownInfo(steadyScreen([]byte(in)))
			if !ok || info.Secs != v.secs {
				t.Fatalf("variant=%s crlf=%v: got (ok=%v, secs=%d), want (true, %d)", v.name, crlf, ok, info.Secs, v.secs)
			}
			for _, awk := range awks {
				gotSecs, gotDig := runCountdownAwk(t, awk, in)
				if gotSecs != info.Secs || gotDig != info.MaskedDigest {
					t.Errorf("variant=%s crlf=%v awk=%s mismatch: awk=(%d,%s) go=(%d,%s)", v.name, crlf, awk, gotSecs, gotDig, info.Secs, info.MaskedDigest)
				}
			}
		}
	}

	// Rejections: 2 countdowns, partial sentence, inline in command, extra trailing text, blank line in sentence, none.
	fullSent := "⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session"
	rejects := []struct {
		name string
		scr  string
	}{
		{
			"two_countdowns",
			autoModeApprovalScreen(fullSent, 80, baseOpt2, baseCmd, baseQ) + "\n" + fullSent + "\n",
		},
		{
			"partial_sentence",
			autoModeApprovalScreen("⚠ Claude Code will automatically block this request in 1:50", 80, baseOpt2, baseCmd, baseQ),
		},
		{
			"inline_command_text",
			autoModeApprovalScreen(`echo "`+fullSent+`"`, 120, baseOpt2, baseCmd, baseQ),
		},
		{
			"trailing_words",
			autoModeApprovalScreen(fullSent+" extra words", 120, baseOpt2, baseCmd, baseQ),
		},
		{
			"blank_line_inside_sentence",
			"⚠ Claude Code will automatically block this request\n\nin 1:50, to avoid holding up an unattended session\n ❯ 1. Yes\n",
		},
		{
			"no_countdown",
			" Bash command\n   stat foo\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n",
		},
		{
			"countdown_in_command_body_above_dashed_rule",
			strings.Join([]string{
				"────────────────────────────────────────────────────────────",
				" Bash command",
				"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
				" " + fullSent,
				"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
				" Do you want to proceed?",
				" ❯ 1. Yes",
				"   2. No",
				"",
			}, "\n"),
		},
		{
			"countdown_in_plain_output_no_menu",
			" $ cat log.txt\n " + fullSent + "\n $ echo ok\n",
		},
		{
			"countdown_above_unmarked_numbered_list",
			" " + fullSent + "\n 1. first item\n 2. second item\n",
		},
		{
			"countdown_in_output_before_later_menu",
			" " + fullSent + "\n 1. printed list item\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n",
		},
	}
	for _, r := range rejects {
		if _, ok := convo.SteadyCountdownInfo(steadyScreen([]byte(r.scr))); ok {
			t.Errorf("reject case %q: Go unexpectedly matched countdown", r.name)
		}
		for _, awk := range awks {
			if gotSecs, _ := runCountdownAwk(t, awk, r.scr); gotSecs >= 0 {
				t.Errorf("reject case %q awk=%s: unexpectedly returned secs=%d", r.name, awk, gotSecs)
			}
		}
	}
}

func TestScreenCountdownsCacheBoundsAndExpiry(t *testing.T) {
	var cache screenCountdowns
	t0 := time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)

	scr150 := autoModeApprovalScreen(
		"⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session",
		60, "Yes, and don't ask again for stat *", "stat -c '%a %s' ~/tmp/mhub/qweni", "Do you want to proceed?",
	)
	scr148 := strings.Replace(scr150, "1:50", "1:48", 1)
	scr151 := strings.Replace(scr150, "1:50", "1:51", 1)
	scrOptChanged := strings.Replace(scr148, "stat *", "rm *", 1)

	_, dig150, _ := screenOf([]byte(scr150))
	cache.rememberAt(dig150, []byte(scr150), t0)

	g, ok := cache.gate(dig150, t0.Add(2*time.Second))
	if !ok {
		t.Fatal("expected replycd gate")
	}
	masked, mn, mx, _, ok := parseReplyCDGate(g)
	if !ok || mx != 110 || mn != 110-(2+1+countdownMarginSecs) {
		t.Fatalf("unexpected gate %q: masked=%q min=%d max=%d ok=%v", g, masked, mn, mx, ok)
	}
	if !cache.matches(dig150, []byte(scr148), t0.Add(2*time.Second)) {
		t.Fatal("1:50 -> 1:48 should match")
	}
	if cache.matches(dig150, []byte(scr151), t0.Add(2*time.Second)) {
		t.Fatal("1:50 -> 1:51 (rising) must NOT match")
	}
	if cache.matches(dig150, []byte(scrOptChanged), t0.Add(2*time.Second)) {
		t.Fatal("changed option must NOT match")
	}

	// Normal decrement passes; upper bound tightens as time elapses and lower
	// bound allows a 30s margin (pre-read + host pane-lock wait + RTT).
	if countdownMarginSecs != 30 {
		t.Fatalf("countdownMarginSecs = %d, want 30", countdownMarginSecs)
	}
	if !cache.matches(dig150, []byte(strings.Replace(scr150, "1:50", "1:17", 1)), t0.Add(2*time.Second)) {
		t.Fatal("1:50 -> 1:17 (77s == minSecs with 30s margin) should match")
	}
	if cache.matches(dig150, []byte(strings.Replace(scr150, "1:50", "1:16", 1)), t0.Add(2*time.Second)) {
		t.Fatal("1:50 -> 1:16 (76s < minSecs) must NOT match")
	}
	// After 10s elapsed, maxSecs tightens to min(110, 110-10+1+2) = 103.
	if _, mn10, mx10, ok := cache.bounds(dig150, t0.Add(10*time.Second)); !ok || mn10 != 69 || mx10 != 103 {
		t.Fatalf("bounds at +10s = (min=%d max=%d ok=%v), want (69, 103, true)", mn10, mx10, ok)
	}
	if !cache.matches(dig150, []byte(strings.Replace(scr150, "1:50", "1:40", 1)), t0.Add(10*time.Second)) {
		t.Fatal("1:50 -> 1:40 at +10s should match tightened bounds")
	}
	if cache.matches(dig150, []byte(strings.Replace(scr150, "1:50", "1:49", 1)), t0.Add(10*time.Second)) {
		t.Fatal("1:50 -> 1:49 at +10s (above tightened max 103) must NOT match")
	}

	// Initial 2:00 (120s): after 125s a newly drawn identical prompt at 1:59 (119s)
	// must be rejected (bounds returns ok=false, matches returns false).
	scr200 := strings.Replace(scr150, "1:50", "2:00", 1)
	scr159 := strings.Replace(scr150, "1:50", "1:59", 1)
	_, dig200, _ := screenOf([]byte(scr200))
	cache.rememberAt(dig200, []byte(scr200), t0)
	if _, _, _, ok := cache.bounds(dig200, t0.Add(125*time.Second)); ok {
		t.Fatal("2:00 after 125s must return ok=false")
	}
	if cache.matches(dig200, []byte(scr159), t0.Add(125*time.Second)) {
		t.Fatal("2:00 -> 1:59 after 125s must NOT match")
	}

	// Re-recording the same digest must preserve the FIRST observation timestamp
	// so another page reading the same screen cannot push the start time forward.
	cache.rememberAt(dig200, []byte(scr200), t0.Add(100*time.Second))
	if _, mn15, mx15, ok := cache.bounds(dig200, t0.Add(15*time.Second)); !ok || mn15 != 120-15-1-30 || mx15 != 120-15+1+2 {
		t.Fatalf("repeat rememberAt shifted start time: bounds(+15s) = (min=%d max=%d ok=%v), want (74, 108, true)", mn15, mx15, ok)
	}
	if _, _, _, ok := cache.bounds(dig200, t0.Add(125*time.Second)); ok {
		t.Fatal("repeat rememberAt at +100s must not extend 2:00 expiry to +125s")
	}
	if cache.matches(dig200, []byte(scr159), t0.Add(125*time.Second)) {
		t.Fatal("repeat rememberAt at +100s must still reject 1:59 at +125s")
	}

	// Minute granularity ("about 2 minutes" -> "about 1 minute").
	scrAbout2m := strings.Replace(scr150, "1:50", "about 2 minutes", 1)
	scrAbout1m := strings.Replace(scr150, "1:50", "about 1 minute", 1)
	_, dig2m, _ := screenOf([]byte(scrAbout2m))
	cache.rememberAt(dig2m, []byte(scrAbout2m), t0)
	if !cache.matches(dig2m, []byte(scrAbout1m), t0.Add(5*time.Second)) {
		t.Fatal("about 2 minutes -> about 1 minute should match within minute granularity")
	}
	if cache.matches(dig2m, []byte(scr159), t0.Add(125*time.Second)) {
		t.Fatal("about 2 minutes -> 1:59 after 125s must NOT match tightened max")
	}

	// Elapsed past original countdown + step + margin -> falls back to strict reply:.
	if _, ok := cache.gate(dig150, t0.Add(130*time.Second)); ok {
		t.Fatal("elapsed past countdown expiry must fall back to strict reply:")
	}
	// Expired past TTL -> falls back.
	if _, ok := cache.gate(dig150, t0.Add(countdownEntryTTL+time.Second)); ok {
		t.Fatal("past TTL must fall back to strict reply:")
	}

	// Capacity bound (maxCountdownEntries).
	var capped screenCountdowns
	for i := 0; i < maxCountdownEntries+16; i++ {
		s := strings.Replace(scr150, "qweni", fmt.Sprintf("f%04d", i), 1)
		_, d, _ := screenOf([]byte(s))
		capped.rememberAt(d, []byte(s), t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(capped.m) > maxCountdownEntries {
		t.Fatalf("cache size %d exceeded maxCountdownEntries %d", len(capped.m), maxCountdownEntries)
	}
}

func TestConvoGateCountdownOnHostTmuxAndHerdr(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum", "awk", "sed"} {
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
	afterKey := filepath.Join(dir, "after-key.txt") // (when there: what the screen shows once a key came)

	// Start a fake foreground agent inside a PTY and make sure BOTH helper and
	// forked child are reaped cleanly on cleanup.
	helper := exec.Command("python3", "-c", `import pty, os, time
pid, fd = pty.fork()
if pid == 0:
    os.environ["HERDR_PANE_ID"] = "p1"
    os.environ["TMUX_PANE"] = "%3"
    os.environ["TMUX"] = "/tmp/tmux-fake,999,0"
    os.execvp("sleep", ["sleep", "30"])
print(pid, flush=True)
time.sleep(30)`)
	out, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Fscan(out, &pid); err != nil {
		_ = helper.Process.Kill()
		_ = helper.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	time.Sleep(150 * time.Millisecond)

	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.Fields(string(statBytes[strings.LastIndexByte(string(statBytes), ')')+2:]))
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	ptyPath, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
	if err != nil {
		t.Fatal(err)
	}

	// Fake tmux binary supporting display-message, capture-pane, send-keys, delete-buffer.
	fakeTmux := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "-u" ]; then shift; fi
if [ "$1" = "-S" ]; then shift 2; fi
cmd=$1; shift
case $cmd in
  display-message)
    fmt=""
    for a in "$@"; do fmt=$a; done
    case $fmt in
      *"#{pane_tty}"*) printf '%%s\n' %q ;;
      *"#{pane_pid}"*) printf '%%s\n' '%d' ;;
      *"#{session_id}"*) printf '%%s\n' '999 $1 %%3' ;;
      *) printf '%%s\n' '%%3' ;;
    esac
    exit 0 ;;
  capture-pane)
    cat %q
    exit 0 ;;
  send-keys)
    printf '%%s\n' "$*" >> %q
    if [ -f %q ]; then cat %q > %q; fi
    exit 0 ;;
  delete-buffer)
    exit 0 ;;
esac
exit 0
`, ptyPath, pid, screenFile, typed, afterKey, afterKey, screenFile)
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake herdr binary supporting pane read and pane send-keys.
	fakeHerdr := fmt.Sprintf(`#!/bin/sh
if [ "$1 $2" = "pane read" ]; then
  cat %q
  exit 0
fi
printf '%%s\n' "$*" >> %q
if [ -f %q ]; then cat %q > %q; fi
`, screenFile, typed, afterKey, afterKey, screenFile)
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(fakeHerdr), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(dir, ".claude", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	setState := func(status, why string) {
		b := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":%q,"waitingFor":%q}`, pid, sidA, status, why)
		if err := os.WriteFile(filepath.Join(dir, ".claude", "sessions", strconv.Itoa(pid)+".json"), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setScreen := func(s string) {
		if err := os.WriteFile(screenFile, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	env := append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
	tid := tmuxTargetID{SessionID: "$1", ServerPID: "999"}

	runMode := func(mode, gate string, keys []string) (int, string) {
		_ = os.Remove(typed)
		var cmd string
		if mode == "tmux" {
			cmd = convoGatedWithTmux(gate, "tmux", "s", "%3", "", int64(pid), start, sidA, "keys", keys, 0, tid)
		} else {
			cmd = convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, keys, 0)
		}
		c := exec.Command("sh", "-c", cmd)
		c.Env = env
		err := c.Run()
		b, _ := os.ReadFile(typed)
		out := strings.TrimSpace(string(b))
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out
		}
		if err != nil {
			t.Fatalf("mode=%s unexpected exec error: %v", mode, err)
		}
		return 0, out
	}

	baseCmd := "stat -c '%a %s' ~/tmp/mhub/qweni"
	baseOpt2 := "Yes, and don't ask again for stat *"
	baseQ := "Do you want to proceed?"
	scr150 := autoModeApprovalScreen(
		"⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session",
		60, baseOpt2, baseCmd, baseQ,
	)
	scr149 := strings.Replace(scr150, "1:50", "1:49", 1)
	scr147 := strings.Replace(scr150, "1:50", "1:47", 1)
	scr151 := strings.Replace(scr150, "1:50", "1:51", 1)
	scr010 := strings.Replace(scr150, "1:50", "0:10", 1)
	scrOptChanged := strings.Replace(scr149, "stat *", "rm *", 1)
	scrCmdChanged := strings.Replace(scr149, "stat -c", "rm -rf", 1)
	scrTwoCD := scr149 + "\n⚠ Claude Code will automatically block this request in 1:48, to avoid holding up an unattended session\n"

	// Gateway reads screen at t0 (1:50) and computes replycd gate 1s later.
	var s Server
	t0 := time.Now()
	_, dig150, _ := screenOf([]byte(scr150))
	s.countdowns.rememberAt(dig150, []byte(scr150), t0)
	cdGate, ok := s.countdowns.gate(dig150, t0.Add(time.Second))
	if !ok {
		t.Fatal("expected replycd gate from remembered countdown screen")
	}

	// Gateway menu Enter target resolution also accepts the ticked 1:49 screen.
	wantTarget, code, msg, ok := s.replyMenuTargetForScreen("claude", []byte(scr149), dig150, []string{"enter"}, "Yes")
	if !ok || wantTarget != "1. Yes" {
		t.Fatalf("replyMenuTargetForScreen(1:49) = (%q, %q, %q, %v), want 1. Yes", wantTarget, code, msg, ok)
	}
	// Gateway menu Enter target resolution rejects a rising countdown (1:51).
	if _, code, _, ok := s.replyMenuTargetForScreen("claude", []byte(scr151), dig150, []string{"enter"}, "Yes"); ok || code != "screen_changed" {
		t.Fatalf("replyMenuTargetForScreen(1:51) = (code=%q, ok=%v), want screen_changed", code, ok)
	}

	setState("waiting", "permission prompt")
	for _, mode := range []string{"tmux", "herdr"} {
		// 1. Countdown decreased by 1s (1:50 -> 1:49): key allowed.
		setScreen(scr149)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 0 || out == "" {
			t.Fatalf("mode=%s 1:50->1:49: rc=%d out=%q, want 0 and sent key", mode, rc, out)
		}

		// 2. Countdown decreased by 3s (1:50 -> 1:47): key allowed.
		setScreen(scr147)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 0 || out == "" {
			t.Fatalf("mode=%s 1:50->1:47: rc=%d out=%q, want 0 and sent key", mode, rc, out)
		}

		// 3. Countdown rose (1:50 -> 1:51, redrawn new prompt): exit 10, nothing sent.
		setScreen(scr151)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 10 || out != "" {
			t.Fatalf("mode=%s 1:50->1:51 (rising): rc=%d out=%q, want exit 10 and empty", mode, rc, out)
		}

		// 4. Countdown below minSecs (1:50 -> 0:10): exit 10, nothing sent.
		setScreen(scr010)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 10 || out != "" {
			t.Fatalf("mode=%s 1:50->0:10 (below min): rc=%d out=%q, want exit 10 and empty", mode, rc, out)
		}

		// 5. Option text changed while countdown ticked down: exit 10, nothing sent.
		setScreen(scrOptChanged)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 10 || out != "" {
			t.Fatalf("mode=%s option changed: rc=%d out=%q, want exit 10 and empty", mode, rc, out)
		}

		// 6. Command text changed while countdown ticked down: exit 10, nothing sent.
		setScreen(scrCmdChanged)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 10 || out != "" {
			t.Fatalf("mode=%s command changed: rc=%d out=%q, want exit 10 and empty", mode, rc, out)
		}

		// 7. Two countdown sentences on screen: exit 10, nothing sent.
		setScreen(scrTwoCD)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 10 || out != "" {
			t.Fatalf("mode=%s two countdowns: rc=%d out=%q, want exit 10 and empty", mode, rc, out)
		}

		// 8. Not waiting: exit 9, nothing sent.
		setState("idle", "")
		setScreen(scr149)
		if rc, out := runMode(mode, cdGate, []string{"1"}); rc != 9 || out != "" {
			t.Fatalf("mode=%s idle: rc=%d out=%q, want exit 9 and empty", mode, rc, out)
		}
		setState("waiting", "permission prompt")
	}

	// Clearing a question's draft over plain SSH: Ctrl+E, then Ctrl+U only where the
	// words are still the ones seen — run here as the host runs it, in a real sh.
	draft := makeClaudeAskDraftScreen(true, "keep the old name")
	_, digDraft, _ := screenOf([]byte(draft))
	setState("waiting", "input needed")
	for _, c := range []struct{ name, before, after, gate string }{
		{"question", draft, strings.Replace(draft, "keep the old name", "keep the old names", 1), "reply:" + digDraft},
		{"countdown", scr149, strings.Replace(scr149, "stat *", "stats *", 1), cdGate},
	} {
		for _, mode := range []string{"tmux", "herdr"} {
			_ = os.Remove(afterKey)
			setScreen(c.before)
			if rc, out := runMode(mode, c.gate, []string{"C-e", "C-u"}); rc != 0 || !strings.Contains(out, "C-e") || !strings.Contains(out, "C-u") {
				t.Fatalf("%s mode=%s unchanged: rc=%d out=%q, want both keys", c.name, mode, rc, out)
			}
			if err := os.WriteFile(afterKey, []byte(c.after), 0o644); err != nil {
				t.Fatal(err)
			}
			setScreen(c.before)
			if rc, out := runMode(mode, c.gate, []string{"C-e", "C-u"}); rc != 10 || !strings.Contains(out, "C-e") || strings.Contains(out, "C-u") {
				t.Fatalf("%s mode=%s words changed after Ctrl+E: rc=%d out=%q, want exit 10 and no Ctrl+U", c.name, mode, rc, out)
			}
			_ = os.Remove(afterKey)
			setScreen(c.before)
			for _, keys := range [][]string{{"C-e"}, {"C-u", "C-u"}, {"C-u", "Enter"}} {
				if rc, out := runMode(mode, c.gate, keys); rc != 21 || out != "" {
					t.Fatalf("%s mode=%s keys %v: rc=%d out=%q, want exit 21 and nothing sent", c.name, mode, keys, rc, out)
				}
			}
		}
	}
}

func TestRunGatedSSHFallbackReplyCDEnterOnly(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum", "awk", "sed"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}

	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = origPause })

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

	dir := t.TempDir()
	typed := filepath.Join(dir, "typed")
	screenFile := filepath.Join(dir, "screen.txt")

	helper := exec.Command("python3", "-c", `
import fcntl, os, pty, signal, sys, termios, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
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
	helper.ExtraFiles = []*os.File{pw}
	helper.Env = cleanEnv("HERDR_PANE_ID=p1", "HOME="+dir)
	if err := helper.Start(); err != nil {
		pw.Close()
		pr.Close()
		t.Fatal(err)
	}
	pw.Close()
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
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
	t.Cleanup(func() {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.Fields(string(statBytes[strings.LastIndexByte(string(statBytes), ')')+2:]))
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(dir, ".claude", "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	sessJSON := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"status":"waiting","waitingFor":"permission prompt"}`, pid, sidA)
	if err := os.WriteFile(filepath.Join(dir, ".claude", "sessions", strconv.Itoa(pid)+".json"), []byte(sessJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeHerdr := fmt.Sprintf(`#!/bin/sh
if [ "$1 $2" = "pane read" ]; then
  cat %q
  exit 0
fi
printf '%%s\n' "$*" >> %q
`, screenFile, typed)
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(fakeHerdr), 0o755); err != nil {
		t.Fatal(err)
	}

	env := cleanEnv("PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)

	var hookMu sync.Mutex
	var onExec func(cmd string)

	sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			hookMu.Lock()
			fn := onExec
			hookMu.Unlock()
			if fn != nil {
				fn(cmd)
			}
			c := exec.Command("sh", "-c", cmd)
			c.Env = env
			c.Stdout = ch
			c.Stderr = ch.Stderr()
			stdinPipe, _ := c.StdinPipe()
			if err := c.Start(); err != nil {
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{1}))
				return
			}
			go func() {
				_, _ = io.Copy(stdinPipe, ch)
				_ = stdinPipe.Close()
			}()
			code := uint32(0)
			if err := c.Wait(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = uint32(ee.ExitCode())
				} else {
					code = 1
				}
			}
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{code}))
		}
	})

	sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	t.Cleanup(func() { _ = sshClient.Close() })

	tm := term.NewManager(time.Hour, 10)
	t.Cleanup(func() { tm.Shutdown() })
	res, err := tm.Reserve(1)
	if err != nil {
		t.Fatalf("reserve term slot: %v", err)
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	// HostID == 0 forces runGated onto sshFallback directly.
	sess, err := tm.Start(sctx, res, 1, 0, "box", sshClient, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start term session: %v", err)
	}

	baseCmd := "stat -c '%a %s' ~/tmp/mhub/qweni"
	baseOpt2 := "Yes, and don't ask again for stat *"
	baseQ := "Do you want to proceed?"
	scr150 := autoModeApprovalScreen(
		"⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session",
		60, baseOpt2, baseCmd, baseQ,
	)
	scr148 := strings.Replace(scr150, "1:50", "1:48", 1)
	scrCmdChanged := strings.Replace(strings.Replace(scr150, "1:50", "1:49", 1), "stat -c", "rm -rf", 1)

	var srv Server
	t0 := time.Now()
	_, dig150, _ := screenOf([]byte(scr150))
	srv.countdowns.rememberAt(dig150, []byte(scr150), t0)
	cdGate, ok := srv.countdowns.gate(dig150, t0.Add(time.Second))
	if !ok {
		t.Fatal("expected replycd gate")
	}
	wantTarget := "1. Yes"
	cdGateWithTarget := cdGate + ":" + hex.EncodeToString([]byte(wantTarget))

	setScreen := func(s string) {
		if err := os.WriteFile(screenFile, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("enter_only_command_changed_rejected", func(t *testing.T) {
		_ = os.Remove(typed)
		hookMu.Lock()
		onExec = nil
		hookMu.Unlock()
		// Command swapped between original read and Enter, while "❯ 1. Yes" stays highlighted.
		setScreen(scrCmdChanged)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := srv.runGated(ctx, sess, gatedReq{
			Gate:     cdGateWithTarget,
			Mode:     "herdr",
			Pane:     "p1",
			Socket:   "/run/x.sock",
			PID:      int64(pid),
			Start:    start,
			SID:      sidA,
			Keys:     []string{"enter"},
			Agent:    "claude",
			MenuWant: wantTarget,
		})
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 10 {
			t.Fatalf("command changed before Enter: err = %v, want *sshx.ExitError{Status: 10}", err)
		}
		if b, _ := os.ReadFile(typed); strings.TrimSpace(string(b)) != "" {
			t.Fatalf("command changed must NOT send Enter, typed=%q", string(b))
		}
	})

	t.Run("enter_only_command_changed_between_reads_rejected", func(t *testing.T) {
		_ = os.Remove(typed)
		setScreen(scr148)
		hookMu.Lock()
		onExec = func(cmd string) {
			if strings.Contains(cmd, "corral-send-") {
				// Swap screen right before host-side convoGated runs.
				setScreen(scrCmdChanged)
			}
		}
		hookMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := srv.runGated(ctx, sess, gatedReq{
			Gate:     cdGateWithTarget,
			Mode:     "herdr",
			Pane:     "p1",
			Socket:   "/run/x.sock",
			PID:      int64(pid),
			Start:    start,
			SID:      sidA,
			Keys:     []string{"enter"},
			Agent:    "claude",
			MenuWant: wantTarget,
		})
		var ee *sshx.ExitError
		if !errors.As(err, &ee) || ee.Status != 10 {
			t.Fatalf("command changed between reads: err = %v, want *sshx.ExitError{Status: 10}", err)
		}
		if b, _ := os.ReadFile(typed); strings.TrimSpace(string(b)) != "" {
			t.Fatalf("command changed between reads must NOT send Enter, typed=%q", string(b))
		}
	})

	t.Run("enter_only_countdown_ticked_down_allowed", func(t *testing.T) {
		_ = os.Remove(typed)
		hookMu.Lock()
		onExec = nil
		hookMu.Unlock()
		setScreen(scr148)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := srv.runGated(ctx, sess, gatedReq{
			Gate:     cdGateWithTarget,
			Mode:     "herdr",
			Pane:     "p1",
			Socket:   "/run/x.sock",
			PID:      int64(pid),
			Start:    start,
			SID:      sidA,
			Keys:     []string{"enter"},
			Agent:    "claude",
			MenuWant: wantTarget,
		})
		if err != nil {
			t.Fatalf("normal countdown decrement on Enter failed: %v", err)
		}
		b, _ := os.ReadFile(typed)
		if !strings.Contains(string(b), "enter") {
			t.Fatalf("expected enter key sent, typed=%q", string(b))
		}
	})
}

func TestPanelLiveCountdownHerdrFastPath(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(filepath.Join(root, "menu-claude-parsecheck-auto-short-2.1.340.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scr126 := strings.TrimRight(string(rawBytes), "\n")
	// Wrap the countdown line in ANSI SGR color sequences like the real 2.1.340 .ansi capture.
	scr126ANSI := strings.Replace(
		scr126,
		"⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session",
		"\x1b[38;5;220m⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session\x1b[39m",
		1,
	)
	scr123ANSI := strings.Replace(scr126ANSI, "1:26", "1:23", 1)
	scr129ANSI := strings.Replace(scr126ANSI, "1:26", "1:29", 1)
	scrDiffCmdANSI := strings.Replace(scr123ANSI, "echo done", "rm -rf /tmp/x", 1)
	scrDiffCurANSI := strings.Replace(scr123ANSI, "❯ 1. Yes\n   2. No", "  1. Yes\n ❯ 2. No", 1)

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked"}}
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked"}}
	hd.setScreen(scr126ANSI)
	_, id := herdrReplyEnv(t, h, admin, hd)
	// Ensure herdrSocks has pane metadata so agentKind resolves to "claude".
	eventually(t, "herdr pane metadata discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	body := map[string]any{"pane": "w1:p1", "pid": 1, "start": 1, "session": sidA}
	rScr := admin.do("POST", "/api/sessions/"+id+"/conversation/panel-screen", body)
	mustStatus(t, rScr, 200, "panel-screen")
	lookDig, _ := rScr.json()["look"].(string)
	if lookDig == "" {
		t.Fatal("expected non-empty look digest from panel-screen")
	}

	pressEnter := func(dig string) resp {
		return admin.do("POST", "/api/sessions/"+id+"/conversation/panel", map[string]any{
			"pane": "w1:p1", "pid": 1, "start": 1, "session": sidA,
			"keys": []string{"enter"}, "digest": dig, "live": true,
		})
	}

	// 1. Only countdown ticked down (1:26 -> 1:23): Enter MUST succeed.
	hd.setScreen(scr123ANSI)
	rOK := pressEnter(lookDig)
	mustStatus(t, rOK, 200, "panel enter after countdown tick 1:26 -> 1:23")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "enter" {
		t.Fatalf("expected enter sent once, got %v", got)
	}

	// 2. Countdown rose (1:26 -> 1:29, redrawn prompt): MUST refuse with 409 screen_changed.
	hd.setScreen(scr129ANSI)
	rRise := pressEnter(lookDig)
	mustStatus(t, rRise, 409, "panel enter on rising countdown")
	if rRise.json()["error"] != "screen_changed" {
		t.Fatalf("rising countdown error = %v, want screen_changed", rRise.json())
	}

	// 3. Substantive change (command changed while countdown ticked): MUST refuse with 409 screen_changed.
	hd.setScreen(scrDiffCmdANSI)
	rCmd := pressEnter(lookDig)
	mustStatus(t, rCmd, 409, "panel enter on changed command")
	if rCmd.json()["error"] != "screen_changed" {
		t.Fatalf("changed command error = %v, want screen_changed", rCmd.json())
	}

	// 4. Cursor moved (1. Yes -> 2. No while countdown ticked): MUST refuse with 409 screen_changed.
	hd.setScreen(scrDiffCurANSI)
	rCur := pressEnter(lookDig)
	mustStatus(t, rCur, 409, "panel enter on moved cursor")
	if rCur.json()["error"] != "screen_changed" {
		t.Fatalf("moved cursor error = %v, want screen_changed", rCur.json())
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("refused cases must not send keys, got %d sends", len(hd.typed()))
	}

	// 5. Verify lookNormPipe | countdownPipe parity with Go SteadyCountdownInfo(lookNormalized(...)).
	if _, err := exec.LookPath("awk"); err == nil {
		goInfo, ok := convo.SteadyCountdownInfo(lookNormalized([]byte(scr126ANSI)))
		if !ok || goInfo.Secs != 86 {
			t.Fatalf("Go SteadyCountdownInfo(lookNormalized) = (%+v, %v), want secs=86", goInfo, ok)
		}
		cmd := exec.Command("sh", "-c", lookNormPipe+" | "+countdownPipe)
		cmd.Stdin = strings.NewReader(scr126ANSI + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("lookNormPipe | countdownPipe failed: %v", err)
		}
		first, rest, ok := strings.Cut(string(out), "\n")
		if !ok {
			t.Fatalf("unexpected awk output: %q", string(out))
		}
		gotSecs, err := strconv.Atoi(strings.TrimSpace(first))
		if err != nil || gotSecs != goInfo.Secs {
			t.Fatalf("awk secs = %q (%v), want %d", first, err, goInfo.Secs)
		}
		sum := sha256.Sum256([]byte(rest))
		if hex.EncodeToString(sum[:]) != goInfo.MaskedDigest {
			t.Fatalf("lookNormPipe masked digest %s != Go %s", hex.EncodeToString(sum[:]), goInfo.MaskedDigest)
		}
	}

	// 6. Countdown-looking text inside command body (NOT directly above the
	//    approval menu) MUST NOT be cached by lookcd: ticking 1:26 -> 1:23
	//    MUST refuse with 409 screen_changed.
	bodyLine126 := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		" Bash command",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" ⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
	}, "\n")
	bodyLine123 := strings.Replace(bodyLine126, "1:26", "1:23", 1)
	hd.setScreen(bodyLine126)
	rBodyScr := admin.do("POST", "/api/sessions/"+id+"/conversation/panel-screen", body)
	mustStatus(t, rBodyScr, 200, "panel-screen with countdown in command body")
	bodyLookDig, _ := rBodyScr.json()["look"].(string)
	hd.setScreen(bodyLine123)
	rBodyEnter := pressEnter(bodyLookDig)
	mustStatus(t, rBodyEnter, 409, "panel enter must refuse when countdown-like line is in command body")
	if rBodyEnter.json()["error"] != "screen_changed" {
		t.Fatalf("body countdown error = %v, want screen_changed", rBodyEnter.json())
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("body countdown refusal must not send keys, got %d sends", len(hd.typed()))
	}
}

func TestTmuxPanelPostKeyRegistersLookCountdown(t *testing.T) {
	scrSel1 := strings.Join([]string{
		" │ echo hello",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" \x1b[38;5;220m⚠ Claude Code will automatically block this request in 1:26, to avoid holding up an unattended session\x1b[39m",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" ↑ 4 more lines",
	}, "\n")
	scrSel2 := strings.Replace(scrSel1, " ❯ 1. Yes\n   2. No", "   1. Yes\n ❯ 2. No", 1)
	scrSel2Ticked := strings.Replace(scrSel2, "1:26", "1:25", 1)

	f := newSSHFallbackReplyFixture(t, true, scrSel1, "")
	f.mu.Lock()
	// After the first key ("down") is sent, capture-pane returns the moved cursor screen (1:26).
	f.liveScreenFn = func() string {
		if f.paneSendCalls.Load() >= 1 {
			return scrSel2
		}
		return scrSel1
	}
	f.mu.Unlock()

	// 1. Send non-settling arrow key ("down") via tmux /panel.
	//    The response carries the post-key screen's `look` digest, which MUST be
	//    registered in s.lookCountdowns so a subsequent Enter tolerates countdown ticks.
	pDown := f.basePayload()
	pDown["keys"] = []string{"down"}
	pDown["live"] = true
	st, resp := f.call("panel", pDown)
	if st != http.StatusOK {
		t.Fatalf("tmux panel down = (%d, %+v), want 200 OK", st, resp)
	}
	postLook, _ := resp["look"].(string)
	if postLook == "" {
		t.Fatalf("expected non-empty look digest from tmux panel response, got %+v", resp)
	}
	if !f.env.srv.lookCountdowns.matchesNormalized(postLook, lookNormalized([]byte(scrSel2Ticked)), time.Now()) {
		t.Fatalf("post-key look digest %q was not registered in lookCountdowns for ticked screen", postLook)
	}

	// 2. Now send Enter with postLook after countdown ticked 1:26 -> 1:25:
	//    gateway MUST construct a lookcd: gate (not strict look:) and succeed.
	f.mu.Lock()
	f.liveScreenFn = func() string { return scrSel2Ticked }
	f.mu.Unlock()
	pEnter := f.basePayload()
	pEnter["keys"] = []string{"enter"}
	pEnter["digest"] = postLook
	pEnter["live"] = true
	stEnter, respEnter := f.call("panel", pEnter)
	if stEnter != http.StatusOK {
		t.Fatalf("tmux panel enter with post-arrow look digest = (%d, %+v), want 200 OK", stEnter, respEnter)
	}
	f.mu.Lock()
	gotGate := f.lastPaneSend.Gate
	f.mu.Unlock()
	if !strings.HasPrefix(gotGate, "lookcd:") {
		t.Fatalf("tmux panel enter gate = %q, want lookcd:... (registered from post-arrow response)", gotGate)
	}
}
