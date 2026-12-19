package convo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/testutil"
)

func mustReadPromptFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func TestPromptSemanticAskFixturesParityAndDiffs(t *testing.T) {
	aRaw := mustReadPromptFixture(t, "synthetic-ask-footer-a.txt")
	sbARaw := mustReadPromptFixture(t, "synthetic-ask-with-statusbar-a.txt")
	sbBRaw := mustReadPromptFixture(t, "synthetic-ask-with-statusbar-b.txt")
	otherTabRaw := mustReadPromptFixture(t, "synthetic-ask-other-tab.txt")
	cursor2Raw := mustReadPromptFixture(t, "synthetic-ask-cursor-2.txt")

	semA, ok := ParseClaudePromptSemantic(aRaw)
	if !ok {
		t.Fatal("expected synthetic-ask-footer-a to parse")
	}
	semSBA, ok := ParseClaudePromptSemantic(sbARaw)
	if !ok {
		t.Fatal("expected synthetic-ask-with-statusbar-a to parse")
	}
	semSBB, ok := ParseClaudePromptSemantic(sbBRaw)
	if !ok {
		t.Fatal("expected synthetic-ask-with-statusbar-b to parse")
	}

	if semA.Kind != PromptKindClaudeAsk {
		t.Fatalf("kind = %q, want %q", semA.Kind, PromptKindClaudeAsk)
	}
	if len(semA.Tabs) != 2 || !semA.HasSubmitTab {
		t.Fatalf("tabs = %+v (hasSubmit=%v), want 2 tabs + submit", semA.Tabs, semA.HasSubmitTab)
	}
	if semA.FullHash != semSBA.FullHash || semA.FullHash != semSBB.FullHash {
		t.Fatalf("expected identical semantic hash across footer/statusbar variants:\n  a=%s\n  sbA=%s\n  sbB=%s", semA.FullHash, semSBA.FullHash, semSBB.FullHash)
	}
	if ComparePromptSemantic(semA, semSBA) != PromptDiffSame || ComparePromptSemantic(semA, semSBB) != PromptDiffSame {
		t.Fatalf("expected PromptDiffSame across footer/statusbar variants")
	}
	// RegionText must exclude footer/status bar/auto mode chrome.
	if strings.Contains(semSBA.RegionText, "Opus 5.5") || strings.Contains(semSBA.RegionText, "auto mode") {
		t.Fatalf("RegionText leaked status bar chrome:\n%s", semSBA.RegionText)
	}

	semOther, ok := ParseClaudePromptSemantic(otherTabRaw)
	if !ok {
		t.Fatal("expected synthetic-ask-other-tab to parse")
	}
	if semOther.FullHash == semA.FullHash {
		t.Fatal("expected other-tab to differ from a")
	}
	if diff := ComparePromptSemantic(semA, semOther); diff != PromptDiffContentChanged {
		t.Fatalf("ComparePromptSemantic(a, otherTab) = %q, want %q", diff, PromptDiffContentChanged)
	}
	if !SamePromptTabSet(semA, semOther) {
		t.Fatalf("expected SamePromptTabSet(a, otherTab) == true")
	}
	if !semOther.Tabs[0].Answered || semOther.Tabs[1].Answered {
		t.Fatalf("expected tab 0 answered and tab 1 pending in other-tab, got %+v", semOther.Tabs)
	}

	semCursor2, ok := ParseClaudePromptSemantic(cursor2Raw)
	if !ok {
		t.Fatal("expected synthetic-ask-cursor-2 to parse")
	}
	if semCursor2.FullHash == semA.FullHash {
		t.Fatal("expected cursor-2 to differ from a")
	}
	if diff := ComparePromptSemantic(semA, semCursor2); diff != PromptDiffStateChanged {
		t.Fatalf("ComparePromptSemantic(a, cursor2) = %q, want %q", diff, PromptDiffStateChanged)
	}
	if semCursor2.SelectedIndex != 1 {
		t.Fatalf("cursor2 SelectedIndex = %d, want 1", semCursor2.SelectedIndex)
	}
}

func TestPromptSemanticDevAskBgTaskTwoTabs(t *testing.T) {
	raw := mustReadPromptFixture(t, "dev-ask-bg-task.txt")
	sem, ok := ParseClaudePromptSemantic(raw)
	if !ok {
		t.Fatal("expected dev-ask-bg-task to parse")
	}
	if sem.Kind != PromptKindClaudeAsk {
		t.Fatalf("kind = %q, want %q", sem.Kind, PromptKindClaudeAsk)
	}
	if len(sem.Tabs) != 2 || sem.Tabs[0].Label != "短信方案" || sem.Tabs[1].Label != "访问范围" || !sem.HasSubmitTab {
		t.Fatalf("unexpected tabs: %+v (hasSubmit=%v)", sem.Tabs, sem.HasSubmitTab)
	}
	if sem.Question != "短信的网页控制用哪种方案？" {
		t.Fatalf("question = %q", sem.Question)
	}
	if len(sem.Options) != 5 || sem.SelectedIndex != 0 {
		t.Fatalf("options=%d selected=%d", len(sem.Options), sem.SelectedIndex)
	}
}

func TestPromptSemanticWorkingScreensRejected(t *testing.T) {
	for _, name := range []string{"synthetic-working-a.txt", "synthetic-working-b.txt"} {
		raw := mustReadPromptFixture(t, name)
		if sem, ok := ParseClaudePromptSemantic(raw); ok {
			t.Fatalf("expected %s NOT to be recognized as prompt, got %+v", name, sem)
		}
	}
}

func TestPromptSemanticMultiSelectCheckboxes(t *testing.T) {
	base := strings.Join([]string{
		"────────────────────────────────────────────────────────",
		"☐ Features",
		"",
		"Which features should be enabled?",
		"",
		"❯ 1. [ ] Dark mode",
		"     Support system dark theme",
		"  2. [ ] Offline cache",
		"     Keep read-only copies locally",
		"  3. [ ] Telemetry",
		"  Submit",
		"Enter to select · Space to toggle · Esc to cancel",
	}, "\n")
	checked2 := strings.Replace(base, "  2. [ ] Offline cache", "  2. [✔] Offline cache", 1)
	checked12 := strings.Replace(checked2, "❯ 1. [ ] Dark mode", "❯ 1. [✔] Dark mode", 1)
	submitFocused := strings.Replace(strings.Replace(checked2, "❯ 1. [ ] Dark mode", "  1. [ ] Dark mode", 1), "  Submit", "❯ Submit", 1)

	s0, ok := ParseClaudePromptSemantic(base)
	if !ok {
		t.Fatal("expected multi-select base to parse")
	}
	s2, ok := ParseClaudePromptSemantic(checked2)
	if !ok {
		t.Fatal("expected multi-select checked2 to parse")
	}
	s12, ok := ParseClaudePromptSemantic(checked12)
	if !ok {
		t.Fatal("expected multi-select checked12 to parse")
	}
	sSub, ok := ParseClaudePromptSemantic(submitFocused)
	if !ok {
		t.Fatal("expected multi-select submitFocused to parse")
	}

	if len(s0.CheckedSet) != 0 {
		t.Fatalf("base CheckedSet = %v, want empty", s0.CheckedSet)
	}
	if !slices.Equal(s2.CheckedSet, []int{2}) {
		t.Fatalf("checked2 CheckedSet = %v, want [2]", s2.CheckedSet)
	}
	if !slices.Equal(s12.CheckedSet, []int{1, 2}) {
		t.Fatalf("checked12 CheckedSet = %v, want [1 2]", s12.CheckedSet)
	}
	if ComparePromptSemantic(s0, s2) != PromptDiffStateChanged {
		t.Fatalf("expected checkbox toggle to be PromptDiffStateChanged, got %q", ComparePromptSemantic(s0, s2))
	}
	if ComparePromptSemantic(s2, s12) != PromptDiffStateChanged {
		t.Fatalf("expected second checkbox toggle to be PromptDiffStateChanged, got %q", ComparePromptSemantic(s2, s12))
	}
	if ComparePromptSemantic(s2, sSub) != PromptDiffStateChanged {
		t.Fatalf("expected moving focus to Submit to be PromptDiffStateChanged, got %q", ComparePromptSemantic(s2, sSub))
	}
	tgt, ok := sSub.SelectedTarget()
	if !ok || tgt != "Submit" {
		t.Fatalf("Submit SelectedTarget = %q (%v), want Submit", tgt, ok)
	}
}

func TestPromptSemanticReviewPage(t *testing.T) {
	revA := strings.Join([]string{
		"────────────────────────────────────────────────────────",
		"←  ✔ 远程控制  ✔ 登录安全  ✔ Submit  →",
		"",
		"Review your answers",
		"",
		" • 远程控制用哪种方式？",
		"   → 装应用 (Recommended)",
		" • 登录用哪种方式？",
		"   → 密码 + 动态码",
		"",
		"❯ 1. Submit answers",
		"  2. Cancel",
		"",
		"Enter to select · Esc to cancel",
	}, "\n")
	revCancel := strings.Replace(strings.Replace(revA, "❯ 1. Submit answers", "  1. Submit answers", 1), "  2. Cancel", "❯ 2. Cancel", 1)
	revDiffAns := strings.Replace(revA, "装应用 (Recommended)", "走调试桥", 1)

	sA, ok := ParseClaudePromptSemantic(revA)
	if !ok || sA.Kind != PromptKindClaudeReview {
		t.Fatalf("expected review page, got ok=%v sem=%+v", ok, sA)
	}
	sCancel, ok := ParseClaudePromptSemantic(revCancel)
	if !ok {
		t.Fatal("expected revCancel to parse")
	}
	sDiff, ok := ParseClaudePromptSemantic(revDiffAns)
	if !ok {
		t.Fatal("expected revDiffAns to parse")
	}
	if ComparePromptSemantic(sA, sCancel) != PromptDiffStateChanged {
		t.Fatalf("moving cursor to Cancel = %q, want state_changed", ComparePromptSemantic(sA, sCancel))
	}
	if ComparePromptSemantic(sA, sDiff) != PromptDiffContentChanged {
		t.Fatalf("changing answer summary = %q, want content_changed", ComparePromptSemantic(sA, sDiff))
	}
}

func TestPromptSemanticPermissionCardAndUnknownFooter(t *testing.T) {
	permA := strings.Join([]string{
		"● Running test",
		"────────────────────────────────────────────────────────",
		" Bash command",
		" Tip: auto mode handles these prompts for you",
		" Create empty file approved-2.txt",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" touch approved-2.txt && ls -l approved-2.txt",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" ⚠ Claude Code will automatically deny this request in 1m 48s, to avoid blocking progress on an unattended session.",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and always allow access to /work/proj from this project",
		"   3. No",
		" Esc to cancel · Tab to amend",
	}, "\n")

	permWithUnknownFooterAndCountdownTick := strings.Replace(permA, "1m 48s", "1m 41s", 1) + "\n" + strings.Join([]string{
		"────────────────────────────────────────────────────────",
		"  Opus 5.5·H | Ctx 148.0K | $3.55 (34m)",
		"  ⏵⏵ auto mode on · 3 shells · 14m 02s",
		"  [CUSTOM_UNKNOWN_WIDGET] ticker=998123",
		"  └ Tip: Press Ctrl+R to search",
	}, "\n")

	permDiffCmd := strings.Replace(permA, "touch approved-2.txt && ls -l approved-2.txt", "rm -rf /work/proj/dist", 1)
	permDiffScope := strings.Replace(permA, "always allow access to /work/proj from this project", "always allow all bash commands permanently", 1)

	sA, ok := ParseClaudePromptSemantic(permA)
	if !ok {
		t.Fatal("expected permA to parse")
	}
	if sA.Kind != PromptKindClaudePermission {
		t.Fatalf("kind = %q, want claude_permission", sA.Kind)
	}
	if sA.ToolName != "Bash command" || !strings.Contains(sA.Subject, "touch approved-2.txt") || !sA.HasCountdown {
		t.Fatalf("unexpected permA fields: tool=%q subject=%q countdown=%v", sA.ToolName, sA.Subject, sA.HasCountdown)
	}

	sFooter, ok := ParseClaudePromptSemantic(permWithUnknownFooterAndCountdownTick)
	if !ok {
		t.Fatal("expected perm with unknown footer to parse")
	}
	if ComparePromptSemantic(sA, sFooter) != PromptDiffSame {
		t.Fatalf("expected identical semantic hash despite countdown tick + unknown footer lines:\n  a=%+v\n  footer=%+v", sA, sFooter)
	}
	if strings.Contains(sFooter.RegionText, "CUSTOM_UNKNOWN_WIDGET") || strings.Contains(sFooter.RegionText, "Opus 5.5") {
		t.Fatalf("RegionText must exclude unknown footer lines:\n%s", sFooter.RegionText)
	}

	sDiffCmd, ok := ParseClaudePromptSemantic(permDiffCmd)
	if !ok {
		t.Fatal("expected permDiffCmd to parse")
	}
	if ComparePromptSemantic(sA, sDiffCmd) != PromptDiffContentChanged {
		t.Fatalf("different command must yield content_changed, got %q", ComparePromptSemantic(sA, sDiffCmd))
	}

	sDiffScope, ok := ParseClaudePromptSemantic(permDiffScope)
	if !ok {
		t.Fatal("expected permDiffScope to parse")
	}
	if ComparePromptSemantic(sA, sDiffScope) != PromptDiffContentChanged {
		t.Fatalf("different scope option must yield content_changed, got %q", ComparePromptSemantic(sA, sDiffScope))
	}

	// Also verify AskUserQuestion with completely unknown lines below the box.
	askRaw := mustReadPromptFixture(t, "synthetic-ask-footer-a.txt")
	askWithUnknown := askRaw + "\n\n??? MYSTERY_STATUS_LINE 99% (12s) ???\nAnother unknown widget line\n"
	semAskA, _ := ParseClaudePromptSemantic(askRaw)
	semAskUnk, ok := ParseClaudePromptSemantic(askWithUnknown)
	if !ok {
		t.Fatal("expected ask with unknown footer lines to parse")
	}
	if ComparePromptSemantic(semAskA, semAskUnk) != PromptDiffSame {
		t.Fatalf("expected ask with unknown footer to match base ask")
	}
	if strings.Contains(semAskUnk.RegionText, "MYSTERY_STATUS_LINE") {
		t.Fatalf("ask RegionText leaked unknown footer:\n%s", semAskUnk.RegionText)
	}
}

func TestClaudeInstanceResolutionAndVerification(t *testing.T) {
	askLogOne := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_old","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_old","content":"ok"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_ask_1","name":"AskUserQuestion","input":{"questions":[{"question":"Q?"}]}}]}}`,
	}, "\n") + "\n"

	// Unique pending AskUserQuestion -> OK
	m := FindPendingClaudeToolUse([]byte(askLogOne), PromptKindClaudeAsk, "")
	if m.Status != InstanceOK || m.ID != "toolu_ask_1" {
		t.Fatalf("FindPendingClaudeToolUse = %+v, want OK/toolu_ask_1", m)
	}
	chk := VerifyClaudeToolUsePending([]byte(askLogOne), "toolu_ask_1", PromptKindClaudeAsk, "")
	if !chk.OK() {
		t.Fatalf("VerifyClaudeToolUsePending = %+v, want OK", chk)
	}

	// Same question/options, different tool_use_id -> superseded (refused)
	askLogNewID := askLogOne +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask_1","content":"answered"}]}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_ask_2","name":"AskUserQuestion","input":{"questions":[{"question":"Q?"}]}}]}}` + "\n"
	chkOld := VerifyClaudeToolUsePending([]byte(askLogNewID), "toolu_ask_1", PromptKindClaudeAsk, "")
	if chkOld.OK() || chkOld.Status != InstanceAnswered {
		t.Fatalf("answered id check = %+v, want InstanceAnswered", chkOld)
	}
	// Even without tool_result for toolu_ask_0 (e.g. truncated before old id), asking for wrong id fails as superseded
	chkWrongID := VerifyClaudeToolUsePending([]byte(askLogOne), "toolu_ask_other", PromptKindClaudeAsk, "")
	if chkWrongID.OK() || chkWrongID.Status != InstanceSuperseded {
		t.Fatalf("wrong id check = %+v, want InstanceSuperseded", chkWrongID)
	}

	// Tool result appeared for toolu_ask_1 -> refused as InstanceAnswered
	askLogAnswered := askLogOne + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask_1","content":"done"}]}}` + "\n"
	chkAns := VerifyClaudeToolUsePending([]byte(askLogAnswered), "toolu_ask_1", PromptKindClaudeAsk, "")
	if chkAns.OK() || chkAns.Status != InstanceAnswered {
		t.Fatalf("after tool_result check = %+v, want InstanceAnswered", chkAns)
	}

	// Empty / unreadable log -> InstanceNotFound (cannot verify)
	mEmpty := FindPendingClaudeToolUse(nil, PromptKindClaudeAsk, "")
	if mEmpty.Status != InstanceNotFound {
		t.Fatalf("empty log = %+v, want InstanceNotFound", mEmpty)
	}

	// Multiple pending candidates of matching type -> InstanceAmbiguous (cannot verify)
	multiBashLog := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_bash_1","name":"Bash","input":{"command":"echo a"}},{"type":"tool_use","id":"toolu_bash_2","name":"Bash","input":{"command":"echo b"}}]}}`,
	}, "\n") + "\n"
	mMulti := FindPendingClaudeToolUse([]byte(multiBashLog), PromptKindClaudePermission, "Bash command")
	if mMulti.Status != InstanceAmbiguous || len(mMulti.Candidates) != 2 {
		t.Fatalf("multi candidates = %+v, want InstanceAmbiguous with 2 candidates", mMulti)
	}
	chkMulti := VerifyClaudeToolUsePending([]byte(multiBashLog), "toolu_bash_1", PromptKindClaudePermission, "Bash command")
	if chkMulti.OK() || chkMulti.Status != InstanceAmbiguous {
		t.Fatalf("verify with multi candidates = %+v, want InstanceAmbiguous", chkMulti)
	}
}

func TestStepSemanticKeyAndPressMenuEnterSemantic(t *testing.T) {
	origSchedule := SemanticStepPollSchedule
	origPause := MenuEnterRepaintPause
	SemanticStepPollSchedule = []time.Duration{0, 0}
	MenuEnterRepaintPause = 0
	t.Cleanup(func() {
		SemanticStepPollSchedule = origSchedule
		MenuEnterRepaintPause = origPause
	})

	screen1 := mustReadPromptFixture(t, "synthetic-ask-footer-a.txt")
	screen2 := mustReadPromptFixture(t, "synthetic-ask-cursor-2.txt")
	screenOtherTab := mustReadPromptFixture(t, "synthetic-ask-other-tab.txt")

	sem1, ok := ParseClaudePromptSemantic(screen1)
	if !ok {
		t.Fatal("parse screen1")
	}

	// Down arrow moves cursor from 1 to 2.
	sent := []string{}
	curScreen := screen1
	nextSem, err := StepSemanticKey(
		context.Background(),
		sem1,
		"down",
		func(context.Context) error { return nil },
		func(context.Context) (string, error) { return curScreen, nil },
		func(context.Context) error {
			sent = append(sent, "down")
			curScreen = screen2
			return nil
		},
	)
	if err != nil {
		t.Fatalf("StepSemanticKey(down) err = %v", err)
	}
	if nextSem.SelectedIndex != 1 {
		t.Fatalf("nextSem.SelectedIndex = %d, want 1", nextSem.SelectedIndex)
	}

	// Enter verifies instance + full semantic + target.
	wantTarget, _ := nextSem.SelectedTarget()
	enterSent := false
	_, err = PressMenuEnterSemantic(
		context.Background(),
		nextSem.ContentHash,
		nextSem.StateHash,
		wantTarget,
		true,
		func(context.Context) error { return nil },
		func(context.Context) (string, error) { return screen2, nil },
		func(context.Context) error {
			enterSent = true
			return nil
		},
	)
	if err != nil || !enterSent {
		t.Fatalf("PressMenuEnterSemantic err=%v enterSent=%v", err, enterSent)
	}

	// Tab switches to other tab within same tab set.
	curScreen = screen1
	tabSem, err := StepSemanticKey(
		context.Background(),
		sem1,
		"tab",
		func(context.Context) error { return nil },
		func(context.Context) (string, error) { return curScreen, nil },
		func(context.Context) error {
			curScreen = screenOtherTab
			return nil
		},
	)
	if err != nil {
		t.Fatalf("StepSemanticKey(tab) err = %v", err)
	}
	if tabSem.Question != "登录用哪种方式？" {
		t.Fatalf("tabSem.Question = %q", tabSem.Question)
	}

	// Prompt changed unexpectedly after pressing down -> ErrPromptChanged.
	curScreen = screen1
	_, err = StepSemanticKey(
		context.Background(),
		sem1,
		"down",
		func(context.Context) error { return nil },
		func(context.Context) (string, error) { return curScreen, nil },
		func(context.Context) error {
			curScreen = screenOtherTab
			return nil
		},
	)
	if !errors.Is(err, ErrPromptChanged) {
		t.Fatalf("expected ErrPromptChanged, got %v", err)
	}

	// Instance answered before Enter -> ErrInstanceChanged, Enter not sent.
	enterSent = false
	_, err = PressMenuEnterSemantic(
		context.Background(),
		nextSem.ContentHash,
		nextSem.StateHash,
		wantTarget,
		false,
		func(context.Context) error { return ErrInstanceChanged },
		func(context.Context) (string, error) { return screen2, nil },
		func(context.Context) error {
			enterSent = true
			return nil
		},
	)
	if !errors.Is(err, ErrInstanceChanged) || enterSent {
		t.Fatalf("expected ErrInstanceChanged without sending enter, got err=%v enterSent=%v", err, enterSent)
	}
}

func TestFindPendingClaudeToolUseIgnoresCallsBeforeTheLastHumanMessage(t *testing.T) {
	log := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"first task"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_stale","name":"Bash","input":{"command":"sleep 1"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"second task"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_now","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"<system note>"}}`,
	}, "\n")
	m := FindPendingClaudeToolUse([]byte(log), PromptKindClaudePermission, "Bash command")
	if m.Status != InstanceOK || m.ID != "toolu_now" {
		t.Fatalf("want the current turn's call only, got %+v", m)
	}
	// Without a newer human message, two unanswered calls stay ambiguous.
	two := strings.Join([]string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"Bash","input":{}}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_b","name":"Bash","input":{}}]}}`,
	}, "\n")
	if m := FindPendingClaudeToolUse([]byte(two), PromptKindClaudePermission, "Bash command"); m.Status != InstanceAmbiguous {
		t.Fatalf("want ambiguous, got %+v", m)
	}
}

func TestStepSemanticKeyRechecksLiveScreenBeforeACommittingKey(t *testing.T) {
	was, ok := ParseClaudePromptSemantic(mustReadPromptFixture(t, "synthetic-ask-footer-a.txt"))
	if !ok {
		t.Fatal("fixture a does not parse")
	}
	for _, tc := range []struct {
		name, live string
		want       error
	}{
		{"cursor moved in the terminal meanwhile", "synthetic-ask-cursor-2.txt", ErrPromptStateChanged},
		{"another tab shown meanwhile", "synthetic-ask-other-tab.txt", ErrPromptChanged},
	} {
		live := mustReadPromptFixture(t, tc.live)
		sent := false
		_, err := StepSemanticKey(context.Background(), was, "1",
			nil,
			func(context.Context) (string, error) { return live, nil },
			func(context.Context) error { sent = true; return nil })
		if !errors.Is(err, tc.want) || sent {
			t.Errorf("%s: err=%v sent=%v, want %v and no key", tc.name, err, sent, tc.want)
		}
	}
	// Unchanged (a status line ticked): the digit goes.
	sent := false
	_, err := StepSemanticKey(context.Background(), was, "1", nil,
		func(context.Context) (string, error) {
			return mustReadPromptFixture(t, "synthetic-ask-with-statusbar-a.txt"), nil
		},
		func(context.Context) error { sent = true; return nil })
	if err != nil || !sent {
		t.Fatalf("unchanged prompt: err=%v sent=%v", err, sent)
	}
}

func TestStepSemanticKeyRechecksLiveScreenBeforeMultiSelectDigit(t *testing.T) {
	origSchedule := SemanticStepPollSchedule
	SemanticStepPollSchedule = []time.Duration{0, 0}
	t.Cleanup(func() { SemanticStepPollSchedule = origSchedule })

	multiBase := mustReadPromptFixture(t, "real-2.1.341-askmulti-q2-multi.txt")
	multiOnOwn := mustReadPromptFixture(t, "real-2.1.341-askmulti-q2-own.txt")
	multiToggled := strings.Replace(multiBase, "    2. [ ] Export", "    2. [✔] Export", 1)

	was, ok := ParseClaudePromptSemantic(multiBase)
	if !ok {
		t.Fatal("multiBase does not parse")
	}

	// 1. Cursor moved onto "4. [ ] Type something else" before sendKey -> MUST refuse BEFORE sending "2".
	sent := false
	_, err := StepSemanticKey(
		context.Background(),
		was,
		"2",
		nil,
		func(context.Context) (string, error) { return multiOnOwn, nil },
		func(context.Context) error { sent = true; return nil },
	)
	if !errors.Is(err, ErrPromptStateChanged) || sent {
		t.Fatalf("multi-select digit with cursor moved to Type something: err=%v sent=%v, want (ErrPromptStateChanged, false)", err, sent)
	}

	// 2. Unchanged live screen before sendKey, then toggled after sendKey -> sends "2" once and succeeds.
	cur := multiBase
	sendCount := 0
	nextSem, err := StepSemanticKey(
		context.Background(),
		was,
		"2",
		nil,
		func(context.Context) (string, error) { return cur, nil },
		func(context.Context) error {
			sendCount++
			cur = multiToggled
			return nil
		},
	)
	if err != nil || sendCount != 1 {
		t.Fatalf("multi-select digit steady screen: err=%v sendCount=%d, want (nil, 1)", err, sendCount)
	}
	if !slices.Contains(nextSem.CheckedSet, 2) {
		t.Fatalf("multi-select digit expected option 2 checked, got CheckedSet=%v", nextSem.CheckedSet)
	}
}

func TestPromptSemanticReview1208TitledBorder(t *testing.T) {
	baseLines := []string{
		"────────────────────────────────────────────────────────────────────────────────",
		"←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →",
		"",
		"Review your answers",
		"",
		"  │ ● 讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理",
		"  │   并写处理说明」，要不要删？",
		"    → 标记已处理并写处理说明",
		"    的作用是什么，为什么我们要给作者开放这种功能，有需要吗。",
		"  ● 段落讨论（选中正文某一段后在侧边讨论）要不要保留？",
		"    → 保留 (Recommended)",
		"",
		"❯ 1. Submit answers",
		"  2. Cancel",
	}
	variants := []struct {
		name   string
		border string
	}{
		{"cjk-single-dash", "──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─"},
		{"english-session", "─────────────────────────────────────────────────────── my-feature-session ─"},
		{"thick-border", "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ Acme 团队内部博客系统 ━"},
	}

	var firstContentHash string
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			screen := strings.Join(append(append([]string(nil), baseLines...), tc.border), "\n")
			sem, ok := ParseClaudePromptSemantic(screen)
			if !ok {
				t.Fatalf("ParseClaudePromptSemantic failed for %s", tc.name)
			}
			if sem.Kind != PromptKindClaudeReview {
				t.Fatalf("Kind = %q, want %q", sem.Kind, PromptKindClaudeReview)
			}
			if len(sem.Tabs) != 2 || sem.Tabs[0].Label != "讨论功能" || sem.Tabs[1].Label != "段落讨论" || !sem.HasSubmitTab {
				t.Fatalf("Tabs = %+v HasSubmitTab=%v", sem.Tabs, sem.HasSubmitTab)
			}
			if len(sem.Options) != 2 || sem.Options[0].Label != "Submit answers" || sem.Options[1].Label != "Cancel" || sem.SelectedIndex != 0 {
				t.Fatalf("Options = %+v SelectedIndex=%d", sem.Options, sem.SelectedIndex)
			}
			if firstContentHash == "" {
				firstContentHash = sem.ContentHash
			} else if sem.ContentHash != firstContentHash {
				t.Fatalf("ContentHash differed across bottom-border variants: %s != %s", sem.ContentHash, firstContentHash)
			}

			cancelScreen := strings.Replace(strings.Replace(screen, "❯ 1. Submit answers", "  1. Submit answers", 1), "  2. Cancel", "❯ 2. Cancel", 1)
			semCancel, ok := ParseClaudePromptSemantic(cancelScreen)
			if !ok || ComparePromptSemantic(sem, semCancel) != PromptDiffStateChanged {
				t.Fatalf("moving cursor to Cancel = %v (%v), want state_changed", ok, ComparePromptSemantic(sem, semCancel))
			}
		})
	}

	// Guard: a titled border between a stale Review your answers and a later menu
	// must stop header scanning so the new menu is NOT misclassified as a review page.
	stale := strings.Join([]string{
		"Review your answers",
		"  ● Earlier question?",
		"    → Yes",
		"──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─",
		"❯ 1. Submit answers",
		"  2. Cancel",
	}, "\n")
	if sem, ok := ParseClaudePromptSemantic(stale); ok && sem.Kind == PromptKindClaudeReview {
		t.Fatalf("stale review separated by titled border must not parse as review: %+v", sem)
	}
}

func TestPromptSemanticRound2QuotedMenuAndHeredocApproval(t *testing.T) {
	// Item 1: quoted menu with cursor inside question body (with and without titled rule)
	// must be rejected across prompt_semantic, menu_enter, and ask_bounds.
	quotedWithRule := strings.Join([]string{
		"────────────────",
		"☐ Environment",
		"",
		"The earlier dialog looked like this:",
		"❯ 1. Leave unchanged",
		"  2. Dry run",
		"  3. Type something.",
		"──── End of example ────",
		"Which action should we take?",
		"",
		"❯ 1. Dry run",
		"  2. Apply changes",
		"  3. Type something.",
		"Enter to select · Tab/Arrow keys to navigate · Esc to cancel",
	}, "\n")
	quotedNoRule := strings.Replace(quotedWithRule, "──── End of example ────\n", "", 1)
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"with_rule", quotedWithRule},
		{"no_rule", quotedNoRule},
	} {
		if sem, ok := ParseClaudePromptSemantic(tc.screen); ok {
			t.Fatalf("%s: ParseClaudePromptSemantic must reject two cursor menus, got %+v", tc.name, sem)
		}
		if m, ok := ParseChoiceMenuFor("claude", tc.screen); ok {
			t.Fatalf("%s: ParseChoiceMenuFor must reject two cursor menus, got %+v", tc.name, m)
		}
		if _, _, ok := AskDialogBounds(strings.Split(tc.screen, "\n")); ok {
			t.Fatalf("%s: AskDialogBounds must reject two cursor menus", tc.name)
		}
	}

	// Item 2: Bash approval heredoc containing inner rule + "Bash command" must keep full command
	// in both SubjectBody and RawSubjectBody (and match ClaudeToolInputMatchesPrompt).
	wantCmd := "cat <<'EOF' > notes.txt\n──── Output summary ────\nBash command\necho hello\nEOF"
	heredocScreen := strings.Join([]string{
		"────────────────",
		"Bash command",
		"",
		"  cat <<'EOF' > notes.txt",
		"  ──── Output summary ────",
		"  Bash command",
		"  echo hello",
		"  EOF",
		"",
		"Do you want to proceed?",
		"",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	sem, ok := ParseClaudePromptSemantic(heredocScreen)
	if !ok || sem.Kind != PromptKindClaudePermission {
		t.Fatalf("heredocScreen: got ok=%v sem=%+v, want claude_permission", ok, sem)
	}
	if sem.ToolName != "Bash command" {
		t.Fatalf("ToolName = %q, want %q", sem.ToolName, "Bash command")
	}
	if sem.RawSubjectBody != wantCmd {
		t.Fatalf("RawSubjectBody = %q, want %q", sem.RawSubjectBody, wantCmd)
	}

	// Even a column-0 pure rule inside the heredoc must not truncate the command.
	heredocCol0 := strings.Replace(heredocScreen, "  ──── Output summary ────", "────────────────", 1)
	semCol0, ok := ParseClaudePromptSemantic(heredocCol0)
	if !ok || !strings.Contains(semCol0.RawSubjectBody, "cat <<'EOF' > notes.txt") {
		t.Fatalf("heredocCol0: expected full command preserved, got ok=%v raw=%q", ok, semCol0.RawSubjectBody)
	}
}

func TestPromptSemanticParsecheck21340Samples(t *testing.T) {
	wantCmd := strings.Join([]string{
		`for x in 1 2; do if grep -qiE "quota|429" /dev/null; then [ -z "${seen[q$x]}" ] && echo "p138$x quota";`,
		`seen[q$x]=1; else seen[q$x]=; fi; done; echo done`,
	}, "\n")
	logJSONL := `{"type":"assistant","cwd":"/tmp/proj","message":{"content":[{"type":"tool_use","id":"toolu_pc_1","name":"Bash","input":{"command":` +
		strconv.Quote(wantCmd) + `,"description":"Check reports for quota errors"}}]}}` + "\n"

	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	load := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(b), "\n")
	}

	cases := []struct {
		name       string
		countdown  bool
		topClipped bool
	}{
		{"menu-claude-parsecheck-2.1.340", false, false},
		{"menu-claude-parsecheck-2.1.340-short", false, true},
		{"menu-claude-parsecheck-auto-2.1.340", true, false},
		{"menu-claude-parsecheck-auto-short-2.1.340", true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := load(tc.name)
			sem, ok := ParseClaudePromptSemantic(raw)
			if !ok {
				t.Fatalf("ParseClaudePromptSemantic returned ok=false")
			}
			if sem.Kind != PromptKindClaudePermission {
				t.Fatalf("Kind = %q, want %q", sem.Kind, PromptKindClaudePermission)
			}
			if sem.ToolName != "Bash command" {
				t.Fatalf("ToolName = %q, want %q", sem.ToolName, "Bash command")
			}
			if sem.HasCountdown != tc.countdown {
				t.Fatalf("HasCountdown = %v, want %v", sem.HasCountdown, tc.countdown)
			}
			if sem.TopClipped != tc.topClipped {
				t.Fatalf("TopClipped = %v, want %v", sem.TopClipped, tc.topClipped)
			}
			if sem.RawSubjectBody != wantCmd {
				t.Fatalf("RawSubjectBody = %q, want %q", sem.RawSubjectBody, wantCmd)
			}
			if strings.Contains(sem.RawSubjectBody, "Claude Code can't be sure") {
				t.Fatalf("warning leaked into RawSubjectBody: %q", sem.RawSubjectBody)
			}
			if len(sem.Options) != 2 || sem.Options[0].Label != "Yes" || !sem.Options[0].Selected || sem.Options[1].Label != "No" || sem.Options[1].Selected {
				t.Fatalf("unexpected options: %+v", sem.Options)
			}
			yesTarget, err := ResolveSemanticEnterTarget(sem, []string{"enter"}, "Yes")
			if err != nil || yesTarget != "1. Yes" {
				t.Fatalf("ResolveSemanticEnterTarget(Yes) = (%q, %v), want (1. Yes, nil)", yesTarget, err)
			}
			noTarget, err := ResolveSemanticEnterTarget(sem, []string{"down", "enter"}, "No")
			if err != nil || noTarget != "2. No" {
				t.Fatalf("ResolveSemanticEnterTarget(No) = (%q, %v), want (2. No, nil)", noTarget, err)
			}
			if !tc.topClipped {
				if m, _ := ResolveClaudeCallV2([]byte(logJSONL), raw, ""); m.Status != InstanceOK || m.ID != "toolu_pc_1" {
					t.Fatalf("ResolveClaudeCallV2 = %+v, want OK/toolu_pc_1", m)
				}
			}
		})
	}

	// Countdown tick (1:26 -> 1:23) on the clipped auto-mode screen must keep
	// identical semantic hashes.
	shortA := load("menu-claude-parsecheck-auto-short-2.1.340")
	shortB := strings.Replace(shortA, "1:26", "1:23", 1)
	semA, okA := ParseClaudePromptSemantic(shortA)
	semB, okB := ParseClaudePromptSemantic(shortB)
	if !okA || !okB || ComparePromptSemantic(semA, semB) != PromptDiffSame {
		t.Fatalf("countdown tick on clipped auto prompt changed semantic hash: okA=%v okB=%v diff=%q", okA, okB, ComparePromptSemantic(semA, semB))
	}

	// User-screenshot shape: long command whose top lines are scrolled off
	// (only the trailing 3 lines remain above the single bottom dashed rule,
	// first visible line <= 64 chars, countdown wrapped across 2 lines, and
	// "↑ 12 more lines" below No).
	longCmd := strings.Join([]string{
		`while true; do done_all=1; for x in 1 2 3; do`,
		`  if grep -qiE "\(code|code 429|Quota exceeded|exhausted your" /tmp/p$x.log; then [ -z "${seen[q$x]}" ] &&`,
		`  echo "p138$x quota/error"; seen[q$x]=1; else seen[q$x]=; fi; done; [ $done_all`,
		`  = 1 ] && exit 0; sleep 20; done`,
	}, "\n")
	longLog := `{"type":"assistant","cwd":"/tmp/proj","message":{"content":[{"type":"tool_use","id":"toolu_pc_long","name":"Bash","input":{"command":` +
		strconv.Quote(longCmd) + `}}]}}` + "\n"
	// (Drawn at 90 columns as Claude Code 2.1.341 and later wrap it: the
	// rows keep the command's own indentation, and the rules span the screen.)
	clippedTailScreen := strings.Join([]string{
		` │  "${seen[q$x]}" ] &&`,
		` │   echo "p138$x quota/error"; seen[q$x]=1; else seen[q$x]=; fi; done; [ $done_all`,
		` │   = 1 ] && exit 0; sleep 20; done`,
		strings.Repeat("╌", 90),
		``,
		` │ Claude Code can't be sure it read this command the way the shell will, so it`,
		` │ can't rule out a dangerous removal. Read the command, and don't go ahead if you`,
		` │ can't tell what it does.`,
		` ⚠ Claude Code will automatically block this request in 0:08, to avoid holding up`,
		` an unattended session`,
		``,
		` Do you want to proceed?`,
		` ❯ 1. Yes`,
		`   2. No`,
		` ↑ 6 more lines`,
		` Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt`,
		strings.Repeat("─", 90),
	}, "\n")
	semTail, ok := ParseClaudePromptSemantic(clippedTailScreen)
	if !ok || semTail.Kind != PromptKindClaudePermission || !semTail.TopClipped || !semTail.HasCountdown {
		t.Fatalf("clippedTailScreen: got ok=%v sem=%+v, want clipped countdown permission", ok, semTail)
	}
	if semTail.ToolName != "Bash command" {
		t.Fatalf("clippedTailScreen ToolName = %q, want Bash command", semTail.ToolName)
	}
	if !strings.HasSuffix(semTail.RawSubjectBody, "= 1 ] && exit 0; sleep 20; done") {
		t.Fatalf("clippedTailScreen RawSubjectBody = %q", semTail.RawSubjectBody)
	}
	// Top-clipped permission prompts fail closed in V2 (never bind to main-session tool_use).
	if mTail, _ := ResolveClaudeCallV2([]byte(longLog), clippedTailScreen, ""); mTail.Status != InstanceNotFound {
		t.Fatalf("top-clipped ResolveClaudeCallV2 = %+v, want not_found", mTail)
	}
}

func TestPromptSemanticClippedRequiresClaudeCue(t *testing.T) {
	// Ordinary output + dashed rule + question + Yes/No with NO Claude Code-specific cue
	// must NOT be recognized as a command approval prompt.
	plainWithDash := strings.Join([]string{
		`Some ordinary script output`,
		`╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌`,
		`Do you want to proceed?`,
		`❯ 1. Yes`,
		`  2. No`,
	}, "\n")
	if sem, ok := ParseClaudePromptSemantic(plainWithDash); ok {
		t.Fatalf("ordinary text + dashed rule + Yes/No without Claude cues must NOT parse as permission prompt, got %+v", sem)
	}

	plainWithDashAndEsc := plainWithDash + "\nEsc to cancel"
	if sem, ok := ParseClaudePromptSemantic(plainWithDashAndEsc); ok {
		t.Fatalf("ordinary text + dashed rule + Esc to cancel without Claude cues must NOT parse as permission prompt, got %+v", sem)
	}

	// Each of the 4 Claude Code-specific cues enables clipped Bash approval recognition.
	cueCases := []struct {
		name   string
		screen string
	}{
		{
			name:   "up_scroll_hint",
			screen: plainWithDash + "\n↑ 4 more lines",
		},
		{
			name:   "tab_to_amend",
			screen: plainWithDash + "\nTab to amend · Esc to cancel",
		},
		{
			name: "parse_check_warning",
			screen: strings.Join([]string{
				` │ echo hello`,
				`╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌`,
				` │ Claude Code can't be sure it read this command the way the shell will.`,
				`Do you want to proceed?`,
				`❯ 1. Yes`,
				`  2. No`,
			}, "\n"),
		},
		{
			name: "countdown_sentence",
			screen: strings.Join([]string{
				` │ echo hello`,
				`╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌`,
				` ⚠ Claude Code will automatically block this request in 0:42, to avoid holding up an unattended session`,
				`Do you want to proceed?`,
				`❯ 1. Yes`,
				`  2. No`,
			}, "\n"),
		},
	}
	for _, tc := range cueCases {
		t.Run(tc.name, func(t *testing.T) {
			sem, ok := ParseClaudePromptSemantic(tc.screen)
			if !ok || sem.Kind != PromptKindClaudePermission || !sem.TopClipped || sem.ToolName != "Bash command" {
				t.Fatalf("%s: got ok=%v sem=%+v, want clipped Bash command permission", tc.name, ok, sem)
			}
		})
	}
}
