package web

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
)

func TestClaudeRewindRound2WrappedConfirmNotPicker(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "odd", "d347-07-conf.txt"))
	if err != nil {
		t.Fatal(err)
	}
	orig := "  Restore the conversation to the point before you sent this message:"
	if !strings.Contains(string(raw), orig) {
		t.Fatalf("fixture missing expected header")
	}
	wraps := []string{
		"  Restore the conversation to the point\n  before you sent this message:",
		"  Restore the conversation to the point before you\n  sent this message:",
		"  Restore the conversation to the point before you sent\n  this message:",
		"  Restore the conversation to the point before you sent this\n  message:",
		"  Restore the conversation to the\n  point before you sent this\n  message:",
	}
	for _, w := range wraps {
		scr := strings.Replace(string(raw), orig, w, 1)
		if pk, ok := parseRewindPicker(scr); ok {
			t.Errorf("parseRewindPicker FALSELY accepted wrapped confirm header %q: %+v", w, pk)
		}
		if cf, ok := parseRewindConfirm(scr); !ok || len(cf.quoted) == 0 || cf.quoted[0] != "1. Restore conversation" {
			t.Errorf("parseRewindConfirm failed on wrapped confirm header %q: ok=%v cf=%+v", w, ok, cf)
		}
	}
}

func TestClaudeRewindRound2RestoreFooNotFiltered(t *testing.T) {
	// Review #2: messages "restore foo", "restore foo", "ok" where target is 2nd
	// "restore foo" (steps=2), and cursor accidentally lands on 1st "restore foo".
	entries := []convo.Entry{
		{ID: "u1", Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "restore foo"}}, RewindDisplay: "restore foo"},
		{ID: "u2", Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "restore foo"}}, RewindDisplay: "restore foo"},
		{ID: "u3", Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: "ok"}}, RewindDisplay: "ok"},
	}
	plan, rwerr := buildClaudeRewindPlan(entries, "u2", "restore foo")
	if rwerr != nil {
		t.Fatalf("buildClaudeRewindPlan: %v", rwerr)
	}
	if plan.Steps != 2 {
		t.Fatalf("Steps = %d, want 2", plan.Steps)
	}
	scrRight := strings.Join([]string{
		"● reply",
		ccOverline,
		"  Rewind",
		"",
		"  Restore the code and/or conversation to the point before…",
		"",
		"    restore foo",
		"    ⚠ No code restore",
		"",
		"  ❯ restore foo",
		"    ⚠ No code restore",
		"",
		"    ok",
		"    ⚠ No code restore",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	scrWrong := strings.Join([]string{
		"● reply",
		ccOverline,
		"  Rewind",
		"",
		"  Restore the code and/or conversation to the point before…",
		"",
		"  ❯ restore foo",
		"    ⚠ No code restore",
		"",
		"    restore foo",
		"    ⚠ No code restore",
		"",
		"    ok",
		"    ⚠ No code restore",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")

	pkWrong, ok := parseRewindPicker(scrWrong)
	if !ok {
		t.Fatalf("parseRewindPicker failed on scrWrong")
	}
	if len(pkWrong.items) != 3 {
		t.Fatalf("len(pkWrong.items) = %d (%q), want 3 (second 'restore foo' must not be filtered as status line)", len(pkWrong.items), pkWrong.items)
	}
	if pickerDisambiguated(pkWrong, plan, plan.displayTexts()) {
		t.Fatalf("pickerDisambiguated FALSELY accepted wrong 'restore foo' at index 0")
	}

	pkRight, ok := parseRewindPicker(scrRight)
	if !ok || !pickerDisambiguated(pkRight, plan, plan.displayTexts()) {
		t.Fatalf("expected scrRight to disambiguate cleanly: ok=%v pk=%+v", ok, pkRight)
	}
	rightBody, okBody := extractRewindPanelBody(scrRight)
	if !okBody {
		t.Fatal("extractRewindPanelBody(scrRight) failed")
	}
	// Real sh+awk: if cursor moves from scrRight to scrWrong right before Enter, MUST exit 39 and send NO Enter.
	runPick, _ := setupFakePickerEnv(t, "tmux")
	_, code, keys := runPick(scrWrong, rightBody, true)
	if code != 39 || keys != "" {
		t.Fatalf("host picker sh/awk FALSELY sent Enter after cursor moved from 2nd to 1st 'restore foo': code=%d keys=%q", code, keys)
	}
}

func TestClaudeRewindRound2StatusAmbiguityAndNeighborDisambiguation(t *testing.T) {
	// 1) One-sided neighbor WITHOUT "↑ N more" when target is NOT at start of list MUST be rejected.
	planMid := claudeRewindPlan{
		Steps:           2,
		TargetIndex:     1,
		TargetText:      "dup",
		DisplayTexts:    []string{"dup"},
		PrevDisplay:     "above",
		NextDisplay:     "ok",
		Ambiguous:       true,
		CanDisambiguate: true,
	}
	scrMissingUpper := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the code and/or conversation to the point before…",
		"",
		"  ❯ dup",
		"    ⚠ No code restore",
		"",
		"    ok",
		"    ⚠ No code restore",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	pk, ok := parseRewindPicker(scrMissingUpper)
	if !ok {
		t.Fatal("parseRewindPicker failed")
	}
	if pickerDisambiguated(pk, planMid, planMid.displayTexts()) {
		t.Fatal("pickerDisambiguated falsely accepted missing upper neighbor without '↑ N more'")
	}

	// 2) Same screen WITH exact "↑ 1 more" backing TargetIndex=1 and Steps=2 -> allowed.
	scrWithMoreAbove := strings.Replace(scrMissingUpper, "  ❯ dup", "    ↑ 1 more\n\n  ❯ dup", 1)
	pk2, ok := parseRewindPicker(scrWithMoreAbove)
	if !ok {
		t.Fatal("parseRewindPicker failed on scrWithMoreAbove")
	}
	if !pickerDisambiguated(pk2, planMid, planMid.displayTexts()) {
		t.Fatalf("pickerDisambiguated rejected valid scrolled-off upper neighbor with exact '↑ 1 more': %+v", pk2)
	}

	// 3) Ambiguous line that matches a skipped status sub-line -> MUST be refused!
	planStatusMsg := claudeRewindPlan{
		Steps:           2,
		TargetIndex:     1,
		TargetText:      "No code changes",
		DisplayTexts:    []string{"No code changes"},
		PrevDisplay:     "first",
		NextDisplay:     "third",
		Ambiguous:       true,
		CanDisambiguate: true,
	}
	scrStatusMsg := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the code and/or conversation to the point before…",
		"",
		"    first",
		"    No code changes",
		"",
		"  ❯ No code changes",
		"    No code changes",
		"",
		"    third",
		"    No code changes",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	pk3, ok := parseRewindPicker(scrStatusMsg)
	if !ok {
		t.Fatal("parseRewindPicker failed on scrStatusMsg")
	}
	if pickerDisambiguated(pk3, planStatusMsg, planStatusMsg.displayTexts()) {
		t.Fatal("pickerDisambiguated must refuse when target text collides with skipped status lines")
	}
}

func TestClaudeRewindRound2WholePanelMawkAndGawk(t *testing.T) {
	d14Pick, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "odd", "d347-14-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d15Pick, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "odd", "d347-15-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d07Pick, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "odd", "d347-07-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d07Conf, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "odd", "d347-07-conf.txt"))
	if err != nil {
		t.Fatal(err)
	}

	d14Body, ok := extractRewindPanelBody(string(d14Pick))
	if !ok {
		t.Fatal("extractRewindPanelBody(d14Pick) failed")
	}
	d07PickBody, ok := extractRewindPanelBody(string(d07Pick))
	if !ok {
		t.Fatal("extractRewindPanelBody(d07Pick) failed")
	}
	wrappedConf := strings.Replace(
		string(d07Conf),
		"  Restore the conversation to the point before you sent this message:",
		"  Restore the conversation to the point before you\n  sent this message:",
		1,
	)

	testedAwk := 0
	for _, awkBin := range []string{"mawk", "gawk"} {
		awkPath, err := exec.LookPath(awkBin)
		if err != nil {
			continue
		}
		testedAwk++
		for _, loc := range []string{"C", "en_US.UTF-8"} {
			t.Run(awkBin+"_"+loc, func(t *testing.T) {
				runAwk := func(scr, expected string) int {
					cmd := exec.Command(awkPath, claudeRewindPanelMatchAwk)
					cmd.Env = []string{
						"PATH=" + os.Getenv("PATH"),
						"LC_ALL=" + loc,
						"EXPECTED_PANEL=" + expected,
						"MISMATCH_EXIT=39",
					}
					cmd.Stdin = strings.NewReader(scr)
					err := cmd.Run()
					if err == nil {
						return 0
					}
					var ee *exec.ExitError
					if errors.As(err, &ee) {
						return ee.ExitCode()
					}
					t.Fatalf("unexpected awk err: %v", err)
					return -1
				}

				// 1) Exact match on real step 14 picker -> 0
				if rc := runAwk(string(d14Pick), d14Body); rc != 0 {
					t.Fatalf("exact d14Pick match failed: rc=%d", rc)
				}
				// 2) Cursor moved 1 row (step 14 target on step 15 screen, same "k  z" text!) -> MUST reject (39)
				if rc := runAwk(string(d15Pick), d14Body); rc != 39 {
					t.Fatalf("cursor moved 1 row (d14 on d15): rc=%d, want 39", rc)
				}
				// 3) Extra Enter pressed onto wrapped confirm page (d07Pick body vs wrapped d07Conf) -> MUST reject (39)
				if rc := runAwk(wrappedConf, d07PickBody); rc != 39 {
					t.Fatalf("extra Enter onto wrapped confirm: rc=%d, want 39", rc)
				}
				// 4) Special chars: backslashes, %, quotes, non-UTF-8 bytes, trailing spaces on live screen
				for _, payload := range []string{
					`a\b\c \n \t \\`,
					`80% done %s %% %1$s`,
					`it's "quoted" $(id) ` + "`uname`",
					"中文\u00a0\u3000\u202f测试",
					"raw-\xff-\xfe-bytes",
				} {
					scr := strings.Replace(string(d14Pick), "k  z", payload, 1)
					body, ok := extractRewindPanelBody(scr)
					if !ok {
						t.Fatalf("extractRewindPanelBody failed for %q", payload)
					}
					// Live screen with extra trailing spaces still matches rtrimmed body.
					scrTrailing := strings.Replace(scr, payload, payload+"   \t", 1)
					if rc := runAwk(scrTrailing, body); rc != 0 {
						t.Fatalf("payload %q failed exact match: rc=%d", payload, rc)
					}
					// Any single-char change fails.
					scrDiff := strings.Replace(scr, payload, payload+"x", 1)
					if rc := runAwk(scrDiff, body); rc != 39 {
						t.Fatalf("payload %q diff falsely passed: rc=%d", payload, rc)
					}
				}
			})
		}
	}
	if testedAwk < 2 {
		t.Fatalf("expected both mawk and gawk to be tested, only tested %d", testedAwk)
	}
}

func TestClaudeRewindRound2RetryOnRelativeTimeTick(t *testing.T) {
	fastRewindTimings(t)
	opts := []string{"Restore conversation", "Summarize from here", "Never mind"}
	above := "❯ fix login\n● Answer"
	conf59s := strings.Replace(ccConfirmScreen(above, []string{"fix login"}, opts, 0), "(5s ago)", "(59s ago)", 1)
	conf1m := strings.Replace(ccConfirmScreen(above, []string{"fix login"}, opts, 0), "(5s ago)", "(1m ago)", 1)
	afterScr := ccNormalScreen("● earlier", "fix login")

	runCommitSh, _ := setupFakeCommitEnv(t, "tmux")

	t.Run("retries once when relative time ticks 59s -> 1m and succeeds on attempt 2", func(t *testing.T) {
		fp := &fakeClaudeRewindPane{curScreen: ccNormalScreen(above, "")}
		commitAttempts := 0
		fp.onPress = func(_ context.Context, p *fakeClaudeRewindPane, keys []string) error {
			switch strings.Join(keys, "+") {
			case "esc+esc":
				p.curScreen = ccPickerScreen(above, []string{"fix login", "(current)"}, 1)
			case "up":
				p.curScreen = ccPickerScreen(above, []string{"fix login", "(current)"}, 0)
			case "ctrl+c":
				p.curScreen = ccNormalScreen("● earlier", "")
			}
			return nil
		}
		fp.onPickerEnter = func(_ context.Context, p *fakeClaudeRewindPane, _ string) error {
			p.curScreen = conf59s
			return nil
		}
		fp.onCommitEnterOpt = func(_ context.Context, p *fakeClaudeRewindPane, panelBody string, _ bool, _ []string) (claudeRewindCommit, error) {
			commitAttempts++
			if commitAttempts == 1 {
				// Clock ticks from 59s ago -> 1m ago right before host awk runs!
				p.curScreen = conf1m
			}
			out, code, keys := runCommitSh(p.curScreen, panelBody, true)
			if code != 0 {
				if keys != "" {
					t.Fatalf("attempt %d sent Enter despite mismatch: keys=%q", commitAttempts, keys)
				}
				return evalCommitExec(sshx.ExecResult{Ended: true, Started: true}, &sshxExitStub{code})
			}
			if keys == "" {
				t.Fatalf("attempt %d did not send Enter on match", commitAttempts)
			}
			p.curScreen = afterScr
			ok, remoteAt := parseClaudeRewindCommitOut([]byte(out))
			if !ok {
				t.Fatalf("unexpected commit output: %q", out)
			}
			return claudeRewindCommit{started: true, remoteAt: remoteAt}, nil
		}

		plan := claudeRewindPlan{Steps: 1, TargetText: "fix login", DisplayTexts: []string{"fix login"}, RawText: "fix login"}
		res, rwerr := claudeRewind(context.Background(), fp, plan)
		if rwerr != nil || !res.OK {
			t.Fatalf("expected retry to succeed, got res=%+v err=%v", res, rwerr)
		}
		if commitAttempts != 2 {
			t.Fatalf("commitAttempts = %d, want 2", commitAttempts)
		}
	})

	t.Run("aborts after 3 consecutive mismatches without sending Enter", func(t *testing.T) {
		fp := &fakeClaudeRewindPane{curScreen: ccNormalScreen(above, "")}
		commitAttempts := 0
		entersSent := 0
		fp.onPress = func(_ context.Context, p *fakeClaudeRewindPane, keys []string) error {
			switch strings.Join(keys, "+") {
			case "esc+esc":
				p.curScreen = ccPickerScreen(above, []string{"fix login", "(current)"}, 1)
			case "up":
				p.curScreen = ccPickerScreen(above, []string{"fix login", "(current)"}, 0)
			case "esc":
				p.curScreen = ccNormalScreen(above, "")
			}
			return nil
		}
		fp.onPickerEnter = func(_ context.Context, p *fakeClaudeRewindPane, _ string) error {
			p.curScreen = conf59s
			return nil
		}
		fp.onCommitEnterOpt = func(_ context.Context, p *fakeClaudeRewindPane, panelBody string, _ bool, _ []string) (claudeRewindCommit, error) {
			commitAttempts++
			// Always shift timestamp right before host check.
			live := strings.Replace(p.curScreen, "(59s ago)", "("+strconv.Itoa(commitAttempts)+"m ago)", 1)
			_, code, keys := runCommitSh(live, panelBody, true)
			if keys != "" {
				entersSent++
			}
			return evalCommitExec(sshx.ExecResult{Ended: true, Started: true}, &sshxExitStub{code})
		}

		plan := claudeRewindPlan{Steps: 1, TargetText: "fix login", DisplayTexts: []string{"fix login"}, RawText: "fix login"}
		_, rwerr := claudeRewind(context.Background(), fp, plan)
		if rwerr == nil || rwerr.code != "confirm_mismatch" {
			t.Fatalf("expected confirm_mismatch after 3 retries, got %v", rwerr)
		}
		if commitAttempts != 3 || entersSent != 0 {
			t.Fatalf("commitAttempts=%d entersSent=%d, want 3 and 0", commitAttempts, entersSent)
		}
	})
}

func TestClaudeRewindRound2ScriptOrderAndGuardedCtrlC(t *testing.T) {
	// 1) Verify ZERO commands between awk exit check and send-keys (no second check_id, no date before Enter/Ctrl+C).
	const sid = "11111111-2222-3333-4444-555555555555"
	for _, mode := range []string{"tmux", "herdr"} {
		pane := "%7"
		if mode == "herdr" {
			pane = "w1:p1"
		}
		for _, tc := range []struct {
			name string
			sh   string
		}{
			{"picker", mustSh(t, func() (string, error) {
				return claudeRewindPickerEnterShWithTmux(mode, pane, "/tmp/h.sock", "9001", 4242, 987654, sid, "  Rewind", tmuxTargetID{SessionID: "$0", ServerPID: "504"})
			})},
			{"commit", mustSh(t, func() (string, error) {
				return claudeRewindCommitOptShWithTmux(mode, pane, "/tmp/h.sock", "9001", 4242, 987654, sid, "  Rewind", false, nil, tmuxTargetID{SessionID: "$0", ServerPID: "504"})
			})},
			{"clear", mustSh(t, func() (string, error) {
				return claudeRewindClearInputShWithTmux(mode, pane, "/tmp/h.sock", "9001", 4242, 987654, sid, "❯ hello", tmuxTargetID{SessionID: "$0", ServerPID: "504"})
			})},
		} {
			lines := strings.Split(tc.sh, "\n")
			rcIdx := -1
			for i, l := range lines {
				if l == `[ "$rc" -eq 0 ] || exit "$rc"` {
					rcIdx = i
					break
				}
			}
			if rcIdx < 0 || rcIdx+1 >= len(lines) {
				t.Fatalf("%s/%s: missing rc guard", mode, tc.name)
			}
			nextLine := lines[rcIdx+1]
			if !strings.Contains(nextLine, "send-keys") {
				t.Fatalf("%s/%s: line immediately after awk check must be send-keys, got %q", mode, tc.name, nextLine)
			}
		}
	}

	// 2) Run guarded Ctrl+C script end-to-end with real sh + awk (both tmux and herdr).
	do16After, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "after", "do16-after.txt"))
	if err != nil {
		t.Fatal(err)
	}
	do17After, err := os.ReadFile(filepath.Join("testdata", "claude-rewind", "after", "do17-after.txt"))
	if err != nil {
		t.Fatal(err)
	}
	box16, ok := extractRewindInputBox(string(do16After))
	if !ok {
		t.Fatal("extractRewindInputBox(do16After) failed")
	}

	for _, mode := range []string{"tmux", "herdr"} {
		t.Run("clearInput_"+mode, func(t *testing.T) {
			const (
				pid   = int64(4242)
				start = int64(987654)
				sock  = "/tmp/test-herdr.sock"
			)
			pane := "%7"
			if mode == "herdr" {
				pane = "w1:p1"
			}
			binDir, homeDir, fakeProc, _ := setupFakeRewindHost(t, pid, start, sid, pane, sock)
			scrFile := filepath.Join(t.TempDir(), "screen.txt")
			keyLog := filepath.Join(t.TempDir(), "keys.log")
			if mode == "tmux" {
				stub := "#!/bin/sh\n" +
					"case \"$1\" in -u) shift ;; esac\n" +
					"case \"$1\" in\n" +
					"  display-message)\n" +
					"    for a in \"$@\"; do last=$a; done\n" +
					"    case \"$last\" in\n" +
					"      *pane_pid*) echo '504 $0 " + pane + " 9001 0 /dev/pts/9' ;;\n" +
					"      *pane_tty*) echo '/dev/pts/9' ;;\n" +
					"    esac ;;\n" +
					"  capture-pane) cat " + sshx.QuoteShell(scrFile) + " ;;\n" +
					"  send-keys) echo \"$*\" >> " + sshx.QuoteShell(keyLog) + " ;;\n" +
					"esac\n"
				if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(stub), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				stub := "#!/bin/sh\n" +
					"if [ \"$1\" = pane ] && [ \"$2\" = read ]; then\n" +
					"  cat " + sshx.QuoteShell(scrFile) + "\n" +
					"elif [ \"$1\" = pane ] && [ \"$2\" = send-keys ]; then\n" +
					"  echo \"$*\" >> " + sshx.QuoteShell(keyLog) + "\n" +
					"fi\n"
				if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(stub), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			runClear := func(screen, wantBox string) (string, int, string) {
				_ = os.Remove(keyLog)
				if err := os.WriteFile(scrFile, []byte(screen), 0o644); err != nil {
					t.Fatal(err)
				}
				sh, err := claudeRewindClearInputShWithTmux(mode, pane, sock, "9001", pid, start, sid, wantBox, tmuxTargetID{SessionID: "$0", ServerPID: "504"})
				if err != nil {
					t.Fatal(err)
				}
				out, code := runRewindSh(t, sh, binDir, homeDir, fakeProc)
				logged, _ := os.ReadFile(keyLog)
				return out, code, string(logged)
			}
			// Exact match -> sends Ctrl+C.
			out, code, keys := runClear(string(do16After), box16)
			if code != 0 || strings.TrimSpace(out) != "ok" || keys == "" {
				t.Fatalf("matching box failed to send Ctrl+C: code=%d out=%q keys=%q", code, out, keys)
			}
			// User edited box to image-only (do17After) -> MUST exit 39 and NOT send Ctrl+C!
			_, code, keys = runClear(string(do17After), box16)
			if code != 39 || keys != "" {
				t.Fatalf("edited box falsely sent Ctrl+C: code=%d keys=%q", code, keys)
			}
			// Running screen ("esc to interrupt") -> MUST exit 39 and NOT send Ctrl+C!
			busyScr := string(do16After) + "\n  esc to interrupt\n"
			_, code, keys = runClear(busyScr, box16)
			if code != 39 || keys != "" {
				t.Fatalf("busy screen falsely sent Ctrl+C: code=%d keys=%q", code, keys)
			}
		})
	}

	// 3) claudeRewind flow: clearInput returns screen_changed -> Warning="input_not_cleared" and NO ctrl+c sent.
	fastRewindTimings(t)
	fp, plan := newStandardRewindFake(nil)
	clearAttempted := false
	fp.onClearInput = func(_ context.Context, _ *fakeClaudeRewindPane, boxBody string) error {
		clearAttempted = true
		if !strings.Contains(boxBody, "fix login") {
			t.Fatalf("unexpected boxBody passed to clearInput: %q", boxBody)
		}
		return mapRewindExitErr(&sshxExitStub{39})
	}
	res, rwerr := claudeRewind(context.Background(), fp, plan)
	if rwerr != nil || !res.OK || res.Warning != "input_not_cleared" || !clearAttempted {
		t.Fatalf("expected input_not_cleared warning on clearInput mismatch, got res=%+v err=%v clearAttempted=%v", res, rwerr, clearAttempted)
	}
	if slices.Contains(fp.recordedKeys(), "ctrl+c") {
		t.Fatalf("must not send ctrl+c when guarded clearInput fails: keys=%v", fp.recordedKeys())
	}
}

func TestClaudeRewindRound2MatchInputRefillStrict(t *testing.T) {
	// Review #4: image-only input box must NOT match a message that has text on line 3.
	target := "[Image #19]\n\nwords on the third line"
	if matchInputRefill("[Image #22]", target) {
		t.Errorf("image-only box matched image+text target %q", target)
	}
	// Image count must match: 1 image box vs 2 image target -> reject.
	if matchInputRefill("[Image #22] 1. first point", "[Image #16] [Image #17] 1. first point") {
		t.Errorf("1-image box matched 2-image target")
	}
	// Pure-text target vs box with image -> reject.
	if matchInputRefill("[Image #1] hello world", "hello world") {
		t.Errorf("image+text box matched pure-text target")
	}
	// Image-only target vs image-only box (same count 1) -> accept.
	if !matchInputRefill("[Image #22]", "[Image #18]") {
		t.Errorf("1-image box should match 1-image target")
	}
	// Image-only target vs 2-image box -> reject.
	if matchInputRefill("[Image #22] [Image #23]", "[Image #18]") {
		t.Errorf("2-image box matched 1-image target")
	}
	// refillMatchCandidates must not include stripped TargetText when RawText has images.
	plan := claudeRewindPlan{
		TargetText:   "正常环境",
		DisplayTexts: []string{"[Image #12]正常环境"},
		RawText:      "[Image #12]正常环境",
	}
	if matchInputRefillAny("正常环境", plan.refillMatchCandidates()) {
		t.Errorf("0-image box matched image-bearing plan candidates: %q", plan.refillMatchCandidates())
	}
}

func TestClaudeRewindRound2ImageCheckBSDStatAndFailure(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "bsd.png")
	if err := os.WriteFile(f1, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgTime := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	validEpoch := strconv.FormatInt(msgTime.Add(-5*time.Second).Unix(), 10)
	overwrittenEpoch := strconv.FormatInt(msgTime.Add(15*time.Second).Unix(), 10)

	// 1) BSD-only stat stub (rejects -c, supports -L -f %m).
	bsdBin := t.TempDir()
	bsdStat := "#!/bin/sh\nif [ \"$1\" = '-L' ] && [ \"$2\" = '-f' ] && [ \"$3\" = '%m' ]; then echo " + validEpoch + "; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bsdBin, "stat"), []byte(bsdStat), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", claudeRewindCheckImagesSh([]string{f1}))
	cmd.Env = []string{"PATH=" + bsdBin + ":" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("BSD stat fallback failed: %v", err)
	}
	if got := parseRewindCheckImagesOut(out, []string{f1}, msgTime); !slices.Equal(got, []string{f1}) {
		t.Fatalf("BSD stat fallback got=%q want=%q (out=%q)", got, []string{f1}, string(out))
	}

	// 2) BSD-only stat reporting mtime > msgTime+10s -> rejected.
	bsdStatLate := "#!/bin/sh\nif [ \"$1\" = '-L' ] && [ \"$2\" = '-f' ] && [ \"$3\" = '%m' ]; then echo " + overwrittenEpoch + "; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bsdBin, "stat"), []byte(bsdStatLate), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("sh", "-c", claudeRewindCheckImagesSh([]string{f1}))
	cmd.Env = []string{"PATH=" + bsdBin + ":" + os.Getenv("PATH")}
	out, err = cmd.Output()
	if err != nil {
		t.Fatalf("BSD stat late failed: %v", err)
	}
	if got := parseRewindCheckImagesOut(out, []string{f1}, msgTime); len(got) != 0 {
		t.Fatalf("overwritten BSD file should be rejected, got=%q (out=%q)", got, string(out))
	}

	// 3) Failing stat (cannot read mtime) -> treated as not recovered.
	failBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(failBin, "stat"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("sh", "-c", claudeRewindCheckImagesSh([]string{f1}))
	cmd.Env = []string{"PATH=" + failBin + ":" + os.Getenv("PATH")}
	out, err = cmd.Output()
	if err != nil {
		t.Fatalf("failing stat script errored: %v", err)
	}
	if got := parseRewindCheckImagesOut(out, []string{f1}, msgTime); len(got) != 0 {
		t.Fatalf("unreadable mtime must not restore file, got=%q (out=%q)", got, string(out))
	}
}

func TestClaudeRewindRound2ExpandedImagePathLengthLimit(t *testing.T) {
	// Review #12: 102399 bytes text + 1 image path exceeds 102400 (maxSendText).
	bigText := strings.Repeat("a", maxSendText-1)
	entries := []convo.Entry{
		{
			ID:   "u1",
			Role: convo.RoleUser,
			Parts: []convo.Part{
				{Kind: convo.KindText, Text: bigText},
				{Kind: convo.KindImage, Path: "/tmp/screenshot.png"},
			},
			RewindDisplay: "[Image #1] " + bigText[:64],
		},
	}
	msg := &convo.ClaudeRewindMessage{
		RefillText:   bigText,
		DisplayTexts: []string{"[Image #1] " + bigText},
		RawText:      "[Image #1] " + bigText,
		ImageCount:   1,
	}
	_, rwerr := buildClaudeRewindPlanWithMsg(entries, "u1", msg)
	if rwerr == nil || rwerr.code != "message_too_long" {
		t.Fatalf("expected message_too_long when expanded image path pushes over maxSendText, got %v", rwerr)
	}
}

func mustSh(t *testing.T, fn func() (string, error)) string {
	t.Helper()
	sh, err := fn()
	if err != nil {
		t.Fatal(err)
	}
	return sh
}
