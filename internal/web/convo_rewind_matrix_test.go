package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/sshx"
)

type rewindCapCase struct {
	step int
	id   string
	name string
	line []byte
}

func loadRewindFixtureLog(t *testing.T, logPath, namesPath string) ([]convo.Entry, []rewindCapCase) {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read %s: %v", logPath, err)
	}
	namesRaw, err := os.ReadFile(namesPath)
	if err != nil {
		t.Fatalf("read %s: %v", namesPath, err)
	}
	var names map[string]string
	if err := json.Unmarshal(namesRaw, &names); err != nil {
		t.Fatalf("parse %s: %v", namesPath, err)
	}
	c := convo.NewClaude()
	c.Feed(raw)
	entries := c.Since(0)

	rowByID := make(map[string][]byte)
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var meta struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal(line, &meta) == nil && meta.UUID != "" {
			rowByID[strings.ToLower(meta.UUID)] = append([]byte(nil), line...)
		}
	}

	var users []convo.Entry
	for _, e := range entries {
		if e.Role == convo.RoleUser && !e.Gone && !e.Mid && e.ID != "" {
			users = append(users, e)
		}
	}
	cases := make([]rewindCapCase, 0, len(users))
	for i, u := range users {
		step := len(users) - i
		name := names[u.ID]
		if name == "" {
			name = u.ID[:8]
		}
		cases = append(cases, rewindCapCase{
			step: step,
			id:   u.ID,
			name: name,
			line: rowByID[strings.ToLower(u.ID)],
		})
	}
	// Sort by step ascending (1..N) to match c347-01..NN / d347-01..NN.
	slices.Reverse(cases)
	return entries, cases
}

// TestClaudeRewindRealCapturesMatrix verifies all 47 real Claude Code message
// kinds across wide (kinds + odd), narrow (46 cols), and versions (2.1.333 /
// 2.1.341 / 2.1.346 / 2.1.347):
//   - Steps calculated by buildClaudeRewindPlanWithMsg match every capture step.
//   - Picker parse + selection match (+ neighbor disambiguation for duplicates)
//   - real sh/awk pickerEnter script all pass and send Enter.
//   - Confirm parse + quote match + real sh/awk commitEnter script all pass and
//     send Enter.
//   - Swapping in any adjacent capture (step-1 or step+1) is strictly rejected
//     without sending Enter.
func TestClaudeRewindRealCapturesMatrix(t *testing.T) {
	const baseDir = "testdata/claude-rewind"
	runPick, _ := setupFakePickerEnv(t, "tmux")
	runCommit, _ := setupFakeCommitEnv(t, "tmux")

	verifySuite := func(
		t *testing.T,
		entries []convo.Entry,
		cases []rewindCapCase,
		capDir, prefix string,
		maxStep int,
	) {
		t.Helper()
		byStep := make(map[int]rewindCapCase, len(cases))
		for _, tc := range cases {
			byStep[tc.step] = tc
		}

		// Pre-read all picker and confirm screens for this suite.
		pickScr := make(map[int]string, maxStep)
		confScr := make(map[int]string, maxStep)
		for step := 1; step <= maxStep; step++ {
			pb, err := os.ReadFile(filepath.Join(capDir, fmt.Sprintf("%s-%02d-pick.txt", prefix, step)))
			if err != nil {
				t.Fatalf("read pick step %02d: %v", step, err)
			}
			cb, err := os.ReadFile(filepath.Join(capDir, fmt.Sprintf("%s-%02d-conf.txt", prefix, step)))
			if err != nil {
				t.Fatalf("read conf step %02d: %v", step, err)
			}
			pickScr[step] = string(pb)
			confScr[step] = string(cb)
		}

		for step := 1; step <= maxStep; step++ {
			tc, ok := byStep[step]
			if !ok {
				t.Fatalf("missing user entry for step %d", step)
			}
			t.Run(fmt.Sprintf("%02d_%s", step, tc.name), func(t *testing.T) {
				msg, ok := convo.ClaudeRewindMessageOf(tc.line, tc.id)
				if !ok {
					t.Fatalf("ClaudeRewindMessageOf failed for %s (%s)", tc.name, tc.id)
				}
				plan, perr := buildClaudeRewindPlanWithMsg(entries, tc.id, &msg)
				if perr != nil {
					t.Fatalf("buildClaudeRewindPlanWithMsg failed: %v", perr)
				}
				if plan.Steps != step {
					t.Fatalf("Steps = %d, want %d", plan.Steps, step)
				}
				if plan.Ambiguous && !plan.CanDisambiguate {
					t.Fatalf("unexpected non-disambiguable ambiguity for %s", tc.name)
				}
				displayTexts := plan.displayTexts()

				// 1) Picker parse + Go match + real sh/awk pickerEnter.
				pk, ok := parseRewindPicker(pickScr[step])
				if !ok {
					t.Fatalf("parseRewindPicker failed on %s-%02d-pick.txt", prefix, step)
				}
				if pk.onCurrent {
					t.Fatalf("unexpected onCurrent=true on %s-%02d-pick.txt (selected=%q)", prefix, step, pk.selected)
				}
				if !matchPickerSelectionAny(pk.selected, displayTexts) {
					t.Fatalf("matchPickerSelectionAny failed: selected=%q displayTexts=%q", pk.selected, displayTexts)
				}
				if plan.Ambiguous || pk.matchCount(displayTexts...) > 1 {
					if !pickerDisambiguated(pk, plan, displayTexts) {
						t.Fatalf("pickerDisambiguated failed: prev=%q sel=%q next=%q (want prev=%q next=%q)",
							pk.prevItem, pk.selected, pk.nextItem, plan.PrevDisplay, plan.NextDisplay)
					}
				}
				pickBody, okPickBody := extractRewindPanelBody(pickScr[step])
				if !okPickBody {
					t.Fatalf("extractRewindPanelBody(pick) failed on %s-%02d-pick.txt", prefix, step)
				}
				out, code, keys := runPick(pickScr[step], pickBody, true)
				if code != 0 || strings.TrimSpace(out) != "ok" || keys == "" {
					t.Fatalf("picker sh/awk failed: code=%d out=%q keys=%q (selected=%q)", code, out, keys, pk.selected)
				}

				// 2) Confirm parse + Go match + real sh/awk commitEnter (whole panel body).
				cf, ok := parseRewindConfirm(confScr[step])
				if !ok {
					t.Fatalf("parseRewindConfirm failed on %s-%02d-conf.txt", prefix, step)
				}
				if !matchConfirmQuoteAny(cf.quoted, displayTexts) {
					t.Fatalf("matchConfirmQuoteAny failed: quoted=%q displayTexts=%q", cf.quoted, displayTexts)
				}
				selOpt, selOK := cf.selectedOption()
				if !selOK || selOpt.label != rewindConfirmOpt {
					t.Fatalf("selected option = %+v ok=%v, want %q", selOpt, selOK, rewindConfirmOpt)
				}
				confBody, okConfBody := extractRewindPanelBody(confScr[step])
				if !okConfBody {
					t.Fatalf("extractRewindPanelBody(conf) failed on %s-%02d-conf.txt", prefix, step)
				}
				out, code, keys = runCommit(confScr[step], confBody, true)
				if okCommit, _ := parseClaudeRewindCommitOut([]byte(out)); code != 0 || !okCommit || keys == "" {
					t.Fatalf("commit sh/awk failed: code=%d out=%q keys=%q (quoted0=%q)", code, out, keys, cf.quoted[0])
				}

				// 3) Adjacent-step negative checks: swapping in step-1 or step+1 MUST be rejected.
				// Never skip picker adjacent checks even when display text is identical (e.g. odd step 14 vs 15).
				for _, adj := range []int{step - 1, step + 1} {
					if adj < 1 || adj > maxStep {
						continue
					}
					adjPk, adjOK := parseRewindPicker(pickScr[adj])
					if !adjOK {
						t.Fatalf("parseRewindPicker failed on adjacent %02d", adj)
					}
					adjSelMatch := !adjPk.onCurrent && matchPickerSelectionAny(adjPk.selected, displayTexts)
					adjAccepted := adjSelMatch
					if adjAccepted && (plan.Ambiguous || adjPk.matchCount(displayTexts...) > 1) {
						adjAccepted = pickerDisambiguated(adjPk, plan, displayTexts)
					}
					if adjAccepted {
						t.Fatalf("picker FALSELY accepted adjacent step %02d (%s): adjSel=%q target=%q",
							adj, byStep[adj].name, adjPk.selected, displayTexts)
					}
					// Host picker awk MUST reject EVERY adjacent picker screen (including step 14 vs 15!).
					_, adjCode, adjKeys := runPick(pickScr[adj], pickBody, true)
					if adjCode != 39 || adjKeys != "" {
						t.Fatalf("picker sh/awk FALSELY sent Enter on adjacent step %02d: code=%d keys=%q", adj, adjCode, adjKeys)
					}
					// Host confirm awk MUST reject EVERY adjacent confirm screen whose panel body differs.
					adjCfBody, adjCfOK := extractRewindPanelBody(confScr[adj])
					if !adjCfOK {
						t.Fatalf("extractRewindPanelBody(conf) failed on adjacent %02d", adj)
					}
					if adjCfBody != confBody {
						_, adjCode, adjKeys := runCommit(confScr[adj], confBody, true)
						if adjCode != 39 || adjKeys != "" {
							t.Fatalf("commit sh/awk FALSELY sent Enter on adjacent step %02d: code=%d keys=%q", adj, adjCode, adjKeys)
						}
					}
				}
			})
		}
	}

	kindsEntries, kindsCases := loadRewindFixtureLog(
		t,
		filepath.Join(baseDir, "kinds.jsonl"),
		filepath.Join(baseDir, "kinds-names.json"),
	)
	if len(kindsCases) != 23 {
		t.Fatalf("expected 23 user messages in kinds.jsonl, got %d", len(kindsCases))
	}
	oddEntries, oddCases := loadRewindFixtureLog(
		t,
		filepath.Join(baseDir, "odd.jsonl"),
		filepath.Join(baseDir, "odd-names.json"),
	)
	if len(oddCases) != 24 {
		t.Fatalf("expected 24 user messages in odd.jsonl, got %d", len(oddCases))
	}

	t.Run("kinds_2.1.347", func(t *testing.T) {
		verifySuite(t, kindsEntries, kindsCases, filepath.Join(baseDir, "kinds"), "c347", 23)
	})
	t.Run("odd_2.1.347", func(t *testing.T) {
		verifySuite(t, oddEntries, oddCases, filepath.Join(baseDir, "odd"), "d347", 24)
	})
	t.Run("narrow_46col", func(t *testing.T) {
		verifySuite(t, kindsEntries, kindsCases, filepath.Join(baseDir, "narrow"), "narrow", 22)
	})
	for _, ver := range []string{"2.1.333", "2.1.341", "2.1.346"} {
		t.Run("version_"+ver, func(t *testing.T) {
			verifySuite(t, kindsEntries, kindsCases, filepath.Join(baseDir, "versions"), "c"+ver, 3)
		})
	}
}

func TestClaudeRewindAfterRefillRealCaptures(t *testing.T) {
	const baseDir = "testdata/claude-rewind"
	entries, cases := loadRewindFixtureLog(
		t,
		filepath.Join(baseDir, "kinds.jsonl"),
		filepath.Join(baseDir, "kinds-names.json"),
	)
	byStep := make(map[int]rewindCapCase, len(cases))
	for _, tc := range cases {
		byStep[tc.step] = tc
	}
	for _, step := range []int{7, 8, 13, 16, 17, 18, 22} {
		tc := byStep[step]
		t.Run(fmt.Sprintf("do%d_%s", step, tc.name), func(t *testing.T) {
			msg, ok := convo.ClaudeRewindMessageOf(tc.line, tc.id)
			if !ok {
				t.Fatalf("ClaudeRewindMessageOf failed for %s", tc.name)
			}
			plan, perr := buildClaudeRewindPlanWithMsg(entries, tc.id, &msg)
			if perr != nil {
				t.Fatalf("buildClaudeRewindPlanWithMsg failed: %v", perr)
			}
			afterRaw, err := os.ReadFile(filepath.Join(baseDir, "after", fmt.Sprintf("do%d-after.txt", step)))
			if err != nil {
				t.Fatalf("read after capture: %v", err)
			}
			_, box, hasBox := screenAboveAndBox(string(afterRaw))
			if !hasBox {
				t.Fatalf("screenAboveAndBox found no box in do%d-after.txt", step)
			}
			if !matchInputRefillAny(box, plan.refillMatchCandidates()) {
				t.Fatalf("matchInputRefillAny failed for do%d (%s): box=%q cands=%q",
					step, tc.name, box, plan.refillMatchCandidates())
			}
			// Negative check: must NOT match an unrelated adjacent message's refill candidates.
			adj := byStep[step+1]
			if step == 22 {
				adj = byStep[step-1]
			}
			adjMsg, _ := convo.ClaudeRewindMessageOf(adj.line, adj.id)
			adjPlan, _ := buildClaudeRewindPlanWithMsg(entries, adj.id, &adjMsg)
			if matchInputRefillAny(box, adjPlan.refillMatchCandidates()) {
				t.Fatalf("do%d (%s) box=%q falsely matched adjacent %s", step, tc.name, box, adj.name)
			}
		})
	}
}

func TestClaudeRewindImageOnlyEndToEnd(t *testing.T) {
	fastRewindTimings(t)
	const baseDir = "testdata/claude-rewind"
	entries, cases := loadRewindFixtureLog(
		t,
		filepath.Join(baseDir, "kinds.jsonl"),
		filepath.Join(baseDir, "kinds-names.json"),
	)
	var tc rewindCapCase
	for _, c := range cases {
		if c.name == "img-only" {
			tc = c
			break
		}
	}
	if tc.id == "" {
		t.Fatal("img-only case not found")
	}
	msg, ok := convo.ClaudeRewindMessageOf(tc.line, tc.id)
	if !ok {
		t.Fatal("ClaudeRewindMessageOf failed on img-only")
	}
	if msg.RefillText != "" || msg.ImageCount != 1 {
		t.Fatalf("unexpected img-only msg: %+v", msg)
	}
	plan, perr := buildClaudeRewindPlanWithMsg(entries, tc.id, &msg)
	if perr != nil {
		t.Fatalf("buildClaudeRewindPlanWithMsg failed on img-only: %v", perr)
	}

	pickRaw, err := os.ReadFile(filepath.Join(baseDir, "kinds", "c347-17-pick.txt"))
	if err != nil {
		t.Fatal(err)
	}
	confRaw, err := os.ReadFile(filepath.Join(baseDir, "kinds", "c347-17-conf.txt"))
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := os.ReadFile(filepath.Join(baseDir, "after", "do17-after.txt"))
	if err != nil {
		t.Fatal(err)
	}

	// Build a realistic flow: open picker -> up N times -> land on c347-17-pick ->
	// pickerEnter -> c347-17-conf -> commitEnter -> do17-after (refilled [Image #22]) ->
	// ctrl+c -> empty idle input!
	upCount := 0
	var gotPickerTarget, gotCommitTarget string
	fp := &fakeClaudeRewindPane{
		curScreen: ccNormalScreen("❯ [Image #18]\n● reply 06", ""),
	}
	fp.onPress = func(_ context.Context, p *fakeClaudeRewindPane, keys []string) error {
		switch strings.Join(keys, "+") {
		case "esc+esc":
			p.curScreen = ccPickerScreen("● reply 27", []string{"[Image #18]", "the last message", "(current)"}, 2)
		case "up":
			upCount++
			if upCount >= plan.Steps {
				p.curScreen = string(pickRaw)
			}
		case "ctrl+c":
			p.curScreen = ccNormalScreen("● reply 05", "")
		}
		return nil
	}
	fp.onPickerEnter = func(_ context.Context, p *fakeClaudeRewindPane, targetLine string) error {
		gotPickerTarget = targetLine
		p.curScreen = string(confRaw)
		return nil
	}
	fp.onCommitEnter = func(_ context.Context, p *fakeClaudeRewindPane, targetLine string) (claudeRewindCommit, error) {
		gotCommitTarget = targetLine
		p.curScreen = string(afterRaw)
		return claudeRewindCommit{started: true}, nil
	}

	res, rwerr := claudeRewind(context.Background(), fp, plan)
	if rwerr != nil {
		t.Fatalf("claudeRewind failed on img-only: %v", rwerr)
	}
	if !res.OK || res.Text != "" || res.Warning != "" {
		t.Fatalf("unexpected img-only result: %+v", res)
	}
	wantPickBody, ok1 := extractRewindPanelBody(string(pickRaw))
	wantConfBody, ok2 := extractRewindPanelBody(string(confRaw))
	if !ok1 || !ok2 || gotPickerTarget != wantPickBody || gotCommitTarget != wantConfBody {
		t.Fatalf("exact verified panel bodies not passed: pickerMatch=%v commitMatch=%v", gotPickerTarget == wantPickBody, gotCommitTarget == wantConfBody)
	}
	if keys := fp.recordedKeys(); len(keys) == 0 || keys[len(keys)-1] != "ctrl+c" {
		t.Fatalf("expected ctrl+c to clear refilled [Image #22], keys=%v", keys)
	}
}

func TestClaudeRewindPickerNonMessageLinesAndPreviousSession(t *testing.T) {
	scr := strings.Join([]string{
		"● reply",
		ccOverline,
		"  Rewind",
		"",
		"  Restore the conversation to the point before…",
		"",
		"    ↑ 13 more",
		"    first msg (previous session)",
		"    ⚠ No code restore",
		"    second msg",
		"    ⚠ Can't restore",
		"    third msg",
		"    Code changes unknown",
		"    fourth msg",
		"    No code changes",
		"    fifth msg",
		"    5 files changed +12 -3",
		"    sixth msg",
		"    more than 500 files changed, can't restore",
		"  ❯ target msg (previous session)",
		"    Checking for code changes…",
		"    ↓ 1 more",
		"",
		"  ↑/↓ to navigate · enter to continue · esc to cancel",
	}, "\n")
	pk, ok := parseRewindPicker(scr)
	if !ok {
		t.Fatal("parseRewindPicker failed on picker with non-message lines")
	}
	if pk.selected != "target msg (previous session)" {
		t.Fatalf("selected = %q", pk.selected)
	}
	if !pk.selectedCheckingCode {
		t.Fatal("expected selectedCheckingCode=true")
	}
	wantItems := []string{
		"first msg (previous session)",
		"second msg",
		"third msg",
		"fourth msg",
		"fifth msg",
		"sixth msg",
		"target msg (previous session)",
	}
	if !slices.Equal(pk.items, wantItems) {
		t.Fatalf("items = %q, want %q", pk.items, wantItems)
	}
	if !matchPickerSelection(pk.selected, "target msg") {
		t.Fatal("expected (previous session) suffix to match target msg")
	}
	if pk.matchCount("target msg") != 1 {
		t.Fatalf("matchCount = %d, want 1", pk.matchCount("target msg"))
	}
}

func TestClaudeRewindCheckingCodeChangesWaits(t *testing.T) {
	fastRewindTimings(t)
	checkingConfirm := strings.Join([]string{
		"● reply",
		ccOverline,
		"  Rewind",
		"",
		"  Restore to the point before you sent this message:",
		"",
		"  │ fix login",
		"  │ (5s ago)",
		"",
		"  Checking for code changes…",
		"",
		"  ❯ 1. Restore conversation",
		"    2. Never mind",
		"",
		"  enter to confirm · esc to go back",
	}, "\n")
	if _, ok := parseRewindConfirm(checkingConfirm); ok {
		t.Fatal("parseRewindConfirm must return false while Checking for code changes… is shown")
	}
	if !isRewindPanelOpen(checkingConfirm) {
		t.Fatal("isRewindPanelOpen must still return true while Checking for code changes… is shown")
	}

	readyConfirm := realCCConfirmScreen(
		realCCAboveThreeTurns,
		"fix login",
		"The code will be restored +1 -1 in a.txt.",
		true,
		0,
	)

	reads := 0
	fp := &fakeClaudeRewindPane{curScreen: ccNormalScreen(realCCAboveThreeTurns, "")}
	fp.onPress = func(_ context.Context, p *fakeClaudeRewindPane, keys []string) error {
		switch strings.Join(keys, "+") {
		case "esc+esc":
			p.curScreen = ccPickerScreen(realCCAboveThreeTurns, []string{"fix login", "(current)"}, 1)
		case "up":
			p.curScreen = ccPickerScreen(realCCAboveThreeTurns, []string{"fix login", "(current)"}, 0)
		case "ctrl+c":
			p.curScreen = ccNormalScreen("● earlier", "")
		}
		return nil
	}
	fp.onPickerEnter = func(_ context.Context, p *fakeClaudeRewindPane, _ string) error {
		p.curScreen = checkingConfirm
		return nil
	}
	fp.onScreen = func(_ context.Context, p *fakeClaudeRewindPane) (string, error) {
		if p.curScreen == checkingConfirm {
			reads++
			if reads >= 2 {
				p.curScreen = readyConfirm
			}
		}
		return p.curScreen, nil
	}
	fp.onCommitEnterOpt = func(_ context.Context, p *fakeClaudeRewindPane, _ string, restoreCode bool, files []string) (claudeRewindCommit, error) {
		if !restoreCode || !slices.Equal(files, []string{"a.txt"}) {
			t.Fatalf("unexpected commit args: restoreCode=%v files=%q", restoreCode, files)
		}
		p.curScreen = ccNormalScreen("● earlier", "fix login")
		return claudeRewindCommit{started: true}, nil
	}

	plan := claudeRewindPlan{
		Steps:         1,
		TargetText:    "fix login",
		RestoreCode:   true,
		ExpectedFiles: []string{"a.txt"},
	}
	res, err := claudeRewind(context.Background(), fp, plan)
	if err != nil {
		t.Fatalf("expected rewind to wait for Checking for code changes and succeed, got %v", err)
	}
	if !res.OK || !res.RestoredCode {
		t.Fatalf("unexpected result: %+v", res)
	}
	if reads < 2 {
		t.Fatalf("expected at least 2 reads while waiting, got %d", reads)
	}
}

func TestClaudeRewindImageCheckScriptAndOrder(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "01 first shot.png")
	f2 := filepath.Join(dir, "02 missing.png")
	f3 := filepath.Join(dir, "03 'quoted'.webp")
	f4 := filepath.Join(dir, "04 overwritten.png")
	if err := os.WriteFile(f1, []byte("png1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f3, []byte("webp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f4, []byte("png4-replaced"), 0o644); err != nil {
		t.Fatal(err)
	}
	msgTime := time.Now().UTC().Truncate(time.Second)
	if err := os.Chtimes(f1, msgTime.Add(-30*time.Second), msgTime.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f3, msgTime.Add(5*time.Second), msgTime.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f4, msgTime.Add(30*time.Second), msgTime.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	paths := []string{f1, f2, f3, f4}
	sh := claudeRewindCheckImagesSh(paths)
	out, err := exec.Command("sh", "-c", sh).Output()
	if err != nil {
		t.Fatalf("sh check images failed: %v", err)
	}
	existing := parseRewindCheckImagesOut(out, paths, msgTime)
	want := []string{f1, f3}
	if !slices.Equal(existing, want) {
		t.Fatalf("existing = %q, want %q (raw out=%q)", existing, want, string(out))
	}
	if got := parseRewindCheckImagesOut(out, paths, time.Time{}); len(got) != 0 {
		t.Fatalf("zero msgTime should return no images, got %q", got)
	}
	if isValidRewindImagePath("relative.png") || isValidRewindImagePath("/bad\npath.png") || isValidRewindImagePath("/bad\x00path.png") {
		t.Fatal("invalid image paths accepted")
	}
	_ = sshx.QuoteShell(f3)
}

func TestClaudeRewindMismatchLogRedactsBody(t *testing.T) {
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(orig) })

	secretSel := "[Image #12] SUPER_SECRET_SELECTED_BODY"
	secretTarget := "SUPER_SECRET_TARGET_BODY"
	logRewindMismatch("target_mismatch", "picker_verify", secretSel, claudeRewindPlan{
		Steps:        3,
		TargetText:   secretTarget,
		DisplayTexts: []string{secretTarget},
	})
	logged := buf.String()
	if strings.Contains(logged, "SUPER_SECRET") {
		t.Fatalf("mismatch log leaked message body: %s", logged)
	}
	if !strings.Contains(logged, "selected_runes=38") || !strings.Contains(logged, "selected_has_image_token=true") {
		t.Fatalf("expected length and image token flag in log, got: %s", logged)
	}
}
