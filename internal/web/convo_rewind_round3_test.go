package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
)

// TestClaudeRewindRound3RetryCannotAcceptOtherMessage verifies Round 3 Item 1:
//  1. After first picker verification passes, a retry (after screen_changed)
//     MUST abort if the cursor moved to another message even if its narrow-pane
//     truncated prefix also matches displayTexts.
//  2. Truncated picker selections MUST check position (stepsFromCurrent / scroll
//     counts) even when plan.Ambiguous is false, and prefix collisions against
//     other messages in the conversation are treated as ambiguous.
//  3. Confirm screen ellipsis-prefix matching colliding with another message
//     requires picker-verified position and continuous screens between keypresses.
func TestClaudeRewindRound3RetryCannotAcceptOtherMessage(t *testing.T) {
	// Build a 16-message conversation where message 2 (step 15) and message 15 (step 2)
	// have different full first lines (so plan.Ambiguous == false) but share a long
	// prefix that truncates identically on a 46-column narrow pane.
	const sharedPrefix = "Deploy the backend service to staging cluster "
	longTarget := sharedPrefix + "alpha with strict health checks"
	longOther := sharedPrefix + "beta with relaxed health checks"
	truncLine := "Deploy the backend service to staging clus…"

	var entries []convo.Entry
	for i := 1; i <= 16; i++ {
		id := fmt.Sprintf("u%02d", i)
		text := fmt.Sprintf("unique filler message number %02d", i)
		if i == 2 {
			text = longTarget
		} else if i == 15 {
			text = longOther
		}
		entries = append(entries,
			convo.Entry{ID: id, Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: text}}},
			convo.Entry{ID: fmt.Sprintf("a%02d", i), Role: convo.RoleAssistant, Parts: []convo.Part{{Kind: convo.KindText, Text: fmt.Sprintf("reply %02d", i)}}},
		)
	}
	plan, perr := buildClaudeRewindPlan(entries, "u02", longTarget)
	if perr != nil {
		t.Fatalf("buildClaudeRewindPlan: %v", perr)
	}
	if plan.Steps != 15 {
		t.Fatalf("plan.Steps = %d, want 15", plan.Steps)
	}
	if plan.Ambiguous {
		t.Fatalf("expected plan.Ambiguous=false for distinct full first lines")
	}

	// Screen at target (step 15: 1 above, 13 below + 1 visible item below = 15 steps from current).
	pickAtTarget := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    unique filler message number 01",
		"    ⚠ No code restore",
		"",
		"  ❯ " + truncLine,
		"    ⚠ No code restore",
		"",
		"    unique filler message number 03",
		"    ⚠ No code restore",
		"",
		"    ↓ 14 more",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")

	// Screen at the OTHER message (step 2: 14 above, 1 item below + (current) = 2 steps from current).
	pickAtOther := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    ↑ 13 more",
		"",
		"    unique filler message number 14",
		"    ⚠ No code restore",
		"",
		"  ❯ " + truncLine,
		"    ⚠ No code restore",
		"",
		"    unique filler message number 16",
		"    ⚠ No code restore",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")

	// 1a) Even on the first attempt, pickAtOther MUST be rejected (wrong position + prefix collision).
	pkOther, ok := parseRewindPicker(pickAtOther)
	if !ok {
		t.Fatal("parseRewindPicker(pickAtOther) failed")
	}
	if matched, _, _ := verifyPickerTarget(pkOther, plan, plan.displayTexts()); matched {
		t.Fatalf("verifyPickerTarget FALSELY accepted wrong message at step 2 with shared truncated prefix")
	}

	// 1b) Full flow: first verification succeeds on pickAtTarget, host pickerEnter
	// returns screen_changed, then terminal cursor was moved to pickAtOther.
	// Retry MUST refuse without pressing Enter on pickAtOther!
	idleScr := strings.Join([]string{
		"──────────────────────────────────────────────",
		"❯ ",
		"──────────────────────────────────────────────",
		"  ? for shortcuts",
	}, "\n")
	pickOnCurrent := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    ↑ 14 more",
		"",
		"    unique filler message number 16",
		"    ⚠ No code restore",
		"",
		"  ❯ (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")

	fp := &round3ScriptedPane{
		screens: []string{idleScr},
		onPress: func(p *round3ScriptedPane, keys []string) {
			if len(keys) == 2 && keys[0] == "esc" {
				p.screens = []string{pickOnCurrent}
				return
			}
			if len(keys) == 1 && keys[0] == "up" {
				p.ups++
				if p.ups == plan.Steps {
					p.screens = []string{pickAtTarget}
				}
			}
			if len(keys) == 1 && keys[0] == "esc" {
				p.screens = []string{idleScr}
			}
		},
		onPickerEnter: func(p *round3ScriptedPane, body string) error {
			p.pickerEnterCalls++
			if p.pickerEnterCalls == 1 {
				// Simulate concurrent terminal user moving cursor to the OTHER message!
				p.screens = []string{pickAtOther}
				return rwErr(409, "screen_changed", "rewind screen changed before confirmation")
			}
			return nil
		},
	}
	_, rwerr := claudeRewind(context.Background(), fp, plan)
	if rwerr == nil {
		t.Fatalf("claudeRewind FALSELY succeeded after retry shifted to another message!")
	}
	if fp.pickerEnterCalls != 1 {
		t.Fatalf("expected exactly 1 pickerEnter attempt (abort on cursor shift), got %d", fp.pickerEnterCalls)
	}
	if fp.commitEnterCalls != 0 {
		t.Fatalf("expected 0 commitEnter calls, got %d", fp.commitEnterCalls)
	}

	// 1c) Confirm ellipsis-prefix collision: rejected when pickerPosVerified=false,
	// accepted when pickerPosVerified=true.
	confTrunc := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before you sent this message:",
		"",
		"  │ " + truncLine,
		"  │ (59s ago)",
		"",
		"  ❯ 1. Restore conversation",
		"    2. Never mind",
		"",
		"  enter to confirm · esc to go back",
	}, "\n")
	cf, ok := parseRewindConfirm(confTrunc)
	if !ok {
		t.Fatal("parseRewindConfirm(confTrunc) failed")
	}
	if verifyConfirmQuote(cf, plan, plan.displayTexts(), false) {
		t.Fatalf("verifyConfirmQuote must reject colliding ellipsis prefix when picker position was not verified")
	}
	if !verifyConfirmQuote(cf, plan, plan.displayTexts(), true) {
		t.Fatalf("verifyConfirmQuote should accept colliding ellipsis prefix when picker position was verified")
	}
}

type round3ScriptedPane struct {
	screens          []string
	idx              int
	ups              int
	pickerEnterCalls int
	commitEnterCalls int
	clearInputCalls  int
	onPress          func(p *round3ScriptedPane, keys []string)
	onPickerEnter    func(p *round3ScriptedPane, body string) error
	onCommitEnter    func(p *round3ScriptedPane, body string) (claudeRewindCommit, error)
	onClearInput     func(p *round3ScriptedPane, body string) error
}

func (p *round3ScriptedPane) verify(context.Context) error       { return nil }
func (p *round3ScriptedPane) waitInFlight(context.Context) error { return nil }
func (p *round3ScriptedPane) colorScreen(context.Context) (string, error) {
	return "", nil
}
func (p *round3ScriptedPane) screen(context.Context) (string, error) {
	if len(p.screens) == 0 {
		return "", nil
	}
	if p.idx >= len(p.screens) {
		return p.screens[len(p.screens)-1], nil
	}
	s := p.screens[p.idx]
	if p.idx+1 < len(p.screens) {
		p.idx++
	}
	return s, nil
}
func (p *round3ScriptedPane) press(_ context.Context, keys ...string) error {
	if p.onPress != nil {
		p.onPress(p, keys)
	}
	return nil
}
func (p *round3ScriptedPane) pickerEnter(_ context.Context, panelBody string) error {
	if p.onPickerEnter != nil {
		return p.onPickerEnter(p, panelBody)
	}
	p.pickerEnterCalls++
	return nil
}
func (p *round3ScriptedPane) commitEnter(_ context.Context, panelBody string, _ bool, _ []string) (claudeRewindCommit, error) {
	p.commitEnterCalls++
	if p.onCommitEnter != nil {
		return p.onCommitEnter(p, panelBody)
	}
	return claudeRewindCommit{started: true, remoteAt: time.Now().UTC()}, nil
}
func (p *round3ScriptedPane) clearInput(_ context.Context, boxBody string) error {
	p.clearInputCalls++
	if p.onClearInput != nil {
		return p.onClearInput(p, boxBody)
	}
	return nil
}

// TestClaudeRewindRound3AwkNumericStringComparisons verifies Round 3 Item 2:
// mawk and gawk MUST compare lines strictly as strings (never numerically)
// across 001/1, 10/1e1, 0x10/16, +5/5, " 5"/"5", nan/NAN, inf/INF, inf/+inf.
func TestClaudeRewindRound3AwkNumericStringComparisons(t *testing.T) {
	pairs := [][2]string{
		{"001", "1"},
		{"10", "1e1"},
		{"0x10", "16"},
		{"+5", "5"},
		{" 5", "5"},
		{"nan", "NAN"},
		{"inf", "INF"},
		{"inf", "+inf"},
	}

	testedAwk := 0
	for _, awkBin := range []string{"mawk", "gawk"} {
		awkPath, err := exec.LookPath(awkBin)
		if err != nil {
			continue
		}
		testedAwk++
		for _, pair := range pairs {
			wantTok, gotTok := pair[0], pair[1]
			t.Run(fmt.Sprintf("%s_box_%s_vs_%s", awkBin, wantTok, gotTok), func(t *testing.T) {
				wantScr := strings.Join([]string{
					"────────────────────────────────────────",
					"❯ first line",
					wantTok,
					"────────────────────────────────────────",
				}, "\n")
				gotScr := strings.Join([]string{
					"────────────────────────────────────────",
					"❯ first line",
					gotTok,
					"────────────────────────────────────────",
				}, "\n")
				wantBody, ok := extractRewindInputBox(wantScr)
				if !ok {
					t.Fatalf("extractRewindInputBox failed")
				}
				cmd := exec.Command(awkPath, claudeRewindInputBoxMatchAwk)
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"),
					"LC_ALL=C",
					"EXPECTED_BOX=" + wantBody,
					"MISMATCH_EXIT=39",
				}
				cmd.Stdin = strings.NewReader(gotScr + "\n")
				err := cmd.Run()
				if err == nil {
					t.Fatalf("%s input box awk FALSELY matched %q against %q", awkBin, gotTok, wantTok)
				}
				if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 39 {
					t.Fatalf("%s input box awk unexpected err: %v", awkBin, err)
				}
			})
			t.Run(fmt.Sprintf("%s_panel_%s_vs_%s", awkBin, wantTok, gotTok), func(t *testing.T) {
				wantScr := strings.Join([]string{
					ccOverline,
					"  Rewind",
					"",
					"  ❯ first line",
					wantTok,
					"",
					"  ↑/↓ to navigate · enter to continue · esc to cancel",
				}, "\n")
				gotScr := strings.Join([]string{
					ccOverline,
					"  Rewind",
					"",
					"  ❯ first line",
					gotTok,
					"",
					"  ↑/↓ to navigate · enter to continue · esc to cancel",
				}, "\n")
				wantBody, ok := extractRewindPanelBody(wantScr)
				if !ok {
					t.Fatalf("extractRewindPanelBody failed")
				}
				cmd := exec.Command(awkPath, claudeRewindPanelMatchAwk)
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"),
					"LC_ALL=C",
					"EXPECTED_PANEL=" + wantBody,
					"MISMATCH_EXIT=39",
				}
				cmd.Stdin = strings.NewReader(gotScr + "\n")
				err := cmd.Run()
				if err == nil {
					t.Fatalf("%s panel awk FALSELY matched %q against %q", awkBin, gotTok, wantTok)
				}
				if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 39 {
					t.Fatalf("%s panel awk unexpected err: %v", awkBin, err)
				}
			})
		}
	}
	if testedAwk == 0 {
		t.Skip("neither mawk nor gawk found")
	}

	// Also verify palette_box_ok's awk comparison in conversation.go rejects numeric-string mismatches.
	paletteAwk := `
		NR == 1 { want = $0; next }
		NR == 2 { box = $0 }
		END {
			if ((want "") == "" || (box "") == "") exit 1
			if ((box "") == (want "")) exit 0
			exit 1
		}
	`
	for _, awkBin := range []string{"mawk", "gawk"} {
		awkPath, err := exec.LookPath(awkBin)
		if err != nil {
			continue
		}
		for _, pair := range pairs {
			t.Run(fmt.Sprintf("%s_palette_%s_vs_%s", awkBin, pair[0], pair[1]), func(t *testing.T) {
				cmd := exec.Command(awkPath, paletteAwk)
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
				cmd.Stdin = strings.NewReader(pair[0] + "\n" + pair[1] + "\n")
				if err := cmd.Run(); err == nil {
					t.Fatalf("%s palette_box_ok awk FALSELY matched %q against %q", awkBin, pair[1], pair[0])
				}
			})
		}
	}
}

// TestCodexRewindRound3BlankLineContentNotFooter verifies Round 3 Item 3:
// When no genuine footer is recognized, a paragraph after a blank line in
// Codex's input area counts as input content; if it contains image tokens or
// text not in the target, codexInputHolds MUST reject it and codexRewind MUST
// NOT send Ctrl+C.
func TestCodexRewindRound3BlankLineContentNotFooter(t *testing.T) {
	// 1) Pure-text target "继续", no footer, user appended blank line + [Image #1].
	scrWithImg := "› 继续\n\n  [Image #1]\n"
	if codexInputExactForClear(scrWithImg, "继续", 0, true, "") {
		t.Fatalf("codexInputExactForClear FALSELY ignored blank-line [Image #1] as footer")
	}
	// 2) Pure-text target "继续", no footer, user appended blank line + extra text.
	scrWithExtra := "› 继续\n\n  新增段落\n"
	if codexInputExactForClear(scrWithExtra, "继续", 0, true, "") {
		t.Fatalf("codexInputExactForClear FALSELY ignored blank-line extra text as footer")
	}
	// 3) Pure-text target "继续", no footer, user appended blank line + duplicate text.
	scrWithDup := "› 继续\n\n  继续\n"
	if codexInputExactForClear(scrWithDup, "继续", 0, true, "") {
		t.Fatalf("codexInputExactForClear FALSELY ignored blank-line repeated text as footer")
	}
	// 3b) Genuine multi-paragraph target without footer MUST still succeed!
	if !codexInputExactForClear("› 第一段\n\n  第二段\n", "第一段\n\n第二段", 0, true, "") {
		t.Fatalf("codexInputExactForClear rejected genuine multi-paragraph target without footer")
	}
	// 4) Full codexRewind flow: must NEVER send Ctrl+C when blank-line [Image #1] appears
	//    (rewind itself landed -> rewound=true, cleared=false).
	fp := &fakeCodexRewindPane{
		screens: []string{
			"› Ask Codex to do anything\n\n  ? for shortcuts\n",
			"› Ask Codex to do anything\n\n  esc again to edit previous message\n",
			"  Browsing transcript\n",
			scrWithImg,
		},
	}
	rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if rewound, cleared := codexRewind(rctx, fp, 1, "继续", 0, true, true); !rewound || cleared {
		t.Fatalf("codexRewind got rewound=%v cleared=%v, want true,false when blank-line [Image #1] was present", rewound, cleared)
	}
	for _, k := range fp.sentKeys {
		if k == "ctrl+c" {
			t.Fatalf("codexRewind sent ctrl+c despite blank-line [Image #1] in input!")
		}
	}
}

type fakeCodexRewindPane struct {
	screens  []string
	idx      int
	sentKeys []string
}

func (f *fakeCodexRewindPane) screen(context.Context) (string, error) {
	if len(f.screens) == 0 {
		return "", nil
	}
	if f.idx >= len(f.screens) {
		return f.screens[len(f.screens)-1], nil
	}
	return f.screens[f.idx], nil
}

func (f *fakeCodexRewindPane) press(_ context.Context, key string) error {
	f.sentKeys = append(f.sentKeys, key)
	if f.idx+1 < len(f.screens) {
		f.idx++
	}
	return nil
}

func (f *fakeCodexRewindPane) typeText(_ context.Context, _ string) error { return nil }

func (f *fakeCodexRewindPane) title(context.Context) (string, error) { return "", nil }

// TestClaudeRewindRound3DisplayCandidateCannotBypassImageText verifies Round 3 Item 4:
// When the raw target has both image token(s) and non-image text (e.g.
// "[Image #1] <b>说明</b>"), a display candidate whose tag-stripping left only
// "[Image #1]" MUST be discarded from refillMatchCandidates so an image-only
// terminal input box is NEVER cleared with Ctrl+C.
func TestClaudeRewindRound3DisplayCandidateCannotBypassImageText(t *testing.T) {
	line := []byte(`{"type":"user","uuid":"u-img-tag","timestamp":"2026-12-15T10:00:00Z","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},{"type":"text","text":"[Image #1] <b>说明</b>"}]}}`)
	msg, ok := convo.ClaudeRewindMessageOf(line, "u-img-tag")
	if !ok {
		t.Fatal("ClaudeRewindMessageOf failed")
	}
	plan := claudeRewindPlan{
		Steps:        1,
		TargetText:   msg.RefillText,
		DisplayTexts: msg.DisplayTexts,
		RawText:      msg.RawText,
	}
	cands := plan.refillMatchCandidates()
	if matchInputRefillAny("[Image #22]", cands) {
		t.Fatalf("image-only input box FALSELY matched refill candidates %q for image+text target %q", cands, plan.RawText)
	}
	// Original text with renumbered image MUST still match!
	if !matchInputRefillAny("[Image #22] <b>说明</b>", cands) {
		t.Fatalf("expected renumbered raw target to match refill candidates %q", cands)
	}
}

// TestClaudeRewindRound3PartialLogDuplicateDisambiguation verifies Round 3 Item 6:
// When a 20-message conversation only loaded its last 10 messages (PartialLog=true)
// and contains duplicate messages, disambiguation MUST use stepsFromCurrent (not
// local TargetIndex vs global moreAbove+selIdx) so valid rewinds succeed and
// wrong steps are still rejected.
func TestClaudeRewindRound3PartialLogDuplicateDisambiguation(t *testing.T) {
	// Loaded tail = messages 11..20 (10 user messages). Duplicates at 15 and 18.
	// Target is message 18: local TargetIndex = 7, global index = 17, Steps = 3.
	var entries []convo.Entry
	for i := 11; i <= 20; i++ {
		text := fmt.Sprintf("tail-msg-%02d", i)
		if i == 15 || i == 18 {
			text = "dup"
		}
		entries = append(entries,
			convo.Entry{ID: fmt.Sprintf("u%02d", i), Role: convo.RoleUser, Parts: []convo.Part{{Kind: convo.KindText, Text: text}}},
			convo.Entry{ID: fmt.Sprintf("a%02d", i), Role: convo.RoleAssistant, Parts: []convo.Part{{Kind: convo.KindText, Text: fmt.Sprintf("ans-%02d", i)}}},
		)
	}
	plan, perr := buildClaudeRewindPlan(entries, "u18", "dup")
	if perr != nil {
		t.Fatalf("buildClaudeRewindPlan: %v", perr)
	}
	plan.PartialLog = true
	if plan.Steps != 3 || !plan.Ambiguous || !plan.CanDisambiguate {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	// Real Claude Code picker shows ↑ 16 more (messages 1..16 above), then 17, ❯ dup (18), 19, 20, (current).
	// Global index = 16 + 1 = 17, local TargetIndex = 7, stepsFromCurrent = 3 == plan.Steps!
	scrOK := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    ↑ 16 more",
		"",
		"    tail-msg-17",
		"    ⚠ No code restore",
		"",
		"  ❯ dup",
		"    ⚠ No code restore",
		"",
		"    tail-msg-19",
		"    ⚠ No code restore",
		"",
		"    tail-msg-20",
		"    ⚠ No code restore",
		"",
		"    (current)",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	pkOK, ok := parseRewindPicker(scrOK)
	if !ok {
		t.Fatal("parseRewindPicker(scrOK) failed")
	}
	if !pickerDisambiguated(pkOK, plan, plan.displayTexts()) {
		t.Fatalf("pickerDisambiguated rejected valid partial-log duplicate at exact step 3 (moreAbove=%d selIdx=%d targetIdx=%d)",
			pkOK.moreAbove, pkOK.selIdx, plan.TargetIndex)
	}

	// Wrong step (step 6, msg 15) MUST still be rejected even with PartialLog=true.
	scrWrongStep := strings.Join([]string{
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    ↑ 13 more",
		"",
		"    tail-msg-14",
		"    ⚠ No code restore",
		"",
		"  ❯ dup",
		"    ⚠ No code restore",
		"",
		"    tail-msg-16",
		"    ⚠ No code restore",
		"",
		"    ↓ 4 more",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	pkWrong, ok := parseRewindPicker(scrWrongStep)
	if !ok {
		t.Fatal("parseRewindPicker(scrWrongStep) failed")
	}
	if pickerDisambiguated(pkWrong, plan, plan.displayTexts()) {
		t.Fatalf("pickerDisambiguated FALSELY accepted wrong step 6 on partial log")
	}
}

// TestClaudeRewindRound3SymlinkImageMtime verifies Round 3 Item 7:
// Symlinked images MUST compare the dereferenced target file's mtime (stat -L),
// not the symlink's own mtime.
func TestClaudeRewindRound3SymlinkImageMtime(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	dir := t.TempDir()
	msgTime := time.Now().UTC().Truncate(time.Second).Add(-5 * time.Minute)
	oldTime := msgTime.Add(-10 * time.Second)
	newTime := msgTime.Add(2 * time.Minute) // > msgTime + 10s slack

	// Case 1: Symlink mtime is OLD (oldTime), but target file was overwritten LATER (newTime).
	// Must be REJECTED (not restored)!
	targetReplaced := filepath.Join(dir, "replaced.png")
	if err := os.WriteFile(targetReplaced, []byte("new-png"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkReplaced := filepath.Join(dir, "latest-replaced.png")
	if err := os.Symlink(targetReplaced, linkReplaced); err != nil {
		t.Fatal(err)
	}
	// Set symlink's own mtime to oldTime (touch -h), target's mtime to newTime.
	if err := exec.Command("touch", "-h", "-d", "@"+fmt.Sprint(oldTime.Unix()), linkReplaced).Run(); err != nil {
		t.Skipf("touch -h unavailable: %v", err)
	}
	if err := os.Chtimes(targetReplaced, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	// Case 2: Both symlink mtime and target file mtime are OLD (<= msgTime) -> ACCEPTED.
	targetStable := filepath.Join(dir, "stable.png")
	if err := os.WriteFile(targetStable, []byte("orig-png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(targetStable, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	linkStable := filepath.Join(dir, "latest-stable.png")
	if err := os.Symlink(targetStable, linkStable); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command("touch", "-h", "-d", "@"+fmt.Sprint(oldTime.Unix()), linkStable).Run()

	paths := []string{linkReplaced, linkStable}
	out, err := exec.Command(shPath, "-c", claudeRewindCheckImagesSh(paths)).CombinedOutput()
	if err != nil {
		t.Fatalf("claudeRewindCheckImagesSh failed: %v (%s)", err, string(out))
	}
	got := parseRewindCheckImagesOut(out, paths, msgTime)
	if len(got) != 1 || got[0] != linkStable {
		t.Fatalf("parseRewindCheckImagesOut = %q, want [%q] (out=%q)", got, linkStable, string(out))
	}

	// Case 3: Verify BSD fallback uses `stat -L -f '%m'` (target) and `stat -f '%m'` (link).
	fakeBin := t.TempDir()
	fakeStat := filepath.Join(fakeBin, "stat")
	bsdScript := "#!/bin/sh\n" +
		"if [ \"$1\" = '-L' ] && [ \"$2\" = '-f' ] && [ \"$3\" = '%m' ]; then printf '%s\\n' '" + fmt.Sprint(oldTime.Unix()) + "'; exit 0; fi\n" +
		"if [ \"$1\" = '-f' ] && [ \"$2\" = '%m' ]; then printf '%s\\n' '" + fmt.Sprint(oldTime.Unix()) + "'; exit 0; fi\n" +
		"exit 1\n"
	if err := os.WriteFile(fakeStat, []byte(bsdScript), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(shPath, "-c", claudeRewindCheckImagesSh([]string{linkStable}))
	cmd.Env = []string{"PATH=" + fakeBin + ":" + os.Getenv("PATH")}
	bsdOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("BSD stat fallback failed: %v (%s)", err, string(bsdOut))
	}
	gotBSD := parseRewindCheckImagesOut(bsdOut, []string{linkStable}, msgTime)
	if len(gotBSD) != 1 || gotBSD[0] != linkStable {
		t.Fatalf("BSD stat -L -f fallback failed: got=%q out=%q", gotBSD, string(bsdOut))
	}
}

// TestCodexRewindRound3OmittedAtImagesAndLiteralToken verifies Round 3 Item 8:
//  1. Pure-text message literally containing "[Image #1]" succeeds when wantImages=0,
//     while an extra unexpected "[Image #2]" is still rejected.
//  2. When an older frontend omits at_images (hasWantImages=false), codexRewind
//     uses legacy matching to confirm the rewind landed AND does NOT send Ctrl+C,
//     returning true with the message left in the terminal input box.
func TestCodexRewindRound3OmittedAtImagesAndLiteralToken(t *testing.T) {
	// 1) Pure text containing literal "[Image #1]" MUST succeed.
	if !codexInputExactForClear("› 请保留 [Image #1] 原文\n\n  ? for shortcuts\n", "请保留 [Image #1] 原文", 0, true, "") {
		t.Fatalf("pure-text message with literal [Image #1] was rejected")
	}
	// Extra image token beyond literal count MUST still be rejected.
	if codexInputExactForClear("› 请保留 [Image #1] 原文 [Image #2]\n\n  ? for shortcuts\n", "请保留 [Image #1] 原文", 0, true, "") {
		t.Fatalf("extra [Image #2] beyond literal [Image #1] was falsely accepted")
	}

	// 2) Omitted at_images (old frontend) on an image-bearing message:
	// MUST return rewound=true, cleared=false AND MUST NOT send ctrl+c even when clear=true!
	fp := &fakeCodexRewindPane{
		screens: []string{
			"› Ask Codex to do anything\n\n  ? for shortcuts\n",
			"› Ask Codex to do anything\n\n  esc again to edit previous message\n",
			"  Browsing transcript\n",
			"› [Image #1] 两张图\n\n  ? for shortcuts\n",
		},
	}
	rctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if rewound, cleared := codexRewind(rctx, fp, 1, "两张图", 0, false, true); !rewound || cleared {
		t.Fatalf("old frontend omitting at_images: rewound=%v cleared=%v, want true,false", rewound, cleared)
	}
	for _, k := range fp.sentKeys {
		if k == "ctrl+c" {
			t.Fatalf("codexRewind sent ctrl+c when at_images was omitted by old frontend!")
		}
	}

	// Verify JSON unmarshalling distinguishes omitted at_images (nil) vs explicit 0.
	type req struct {
		AtImages *int `json:"at_images"`
	}
	var omitted, zero req
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil || omitted.AtImages != nil {
		t.Fatalf("expected nil for omitted at_images, got %+v err=%v", omitted, err)
	}
	if err := json.Unmarshal([]byte(`{"at_images":0}`), &zero); err != nil || zero.AtImages == nil || *zero.AtImages != 0 {
		t.Fatalf("expected *0 for explicit at_images:0, got %+v err=%v", zero, err)
	}
}
