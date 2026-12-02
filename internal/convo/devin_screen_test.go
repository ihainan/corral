package convo

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readDevinScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "devin-screens", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func TestParseDevinScreenFixtures(t *testing.T) {
	idleFiles := []string{
		"01-start.txt", "01-start.ansi",
		"06-done.txt", "06-done.ansi",
		"08-after-deny.txt", "08-after-deny.ansi",
		"11-after-esc-picker.txt", "11-after-esc-picker.ansi",
	}
	for _, f := range idleFiles {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateIdle || s.Interrupted || s.Draft != "" || s.Approval != nil {
			t.Errorf("%s: got %+v, want idle", f, s)
		}
	}

	draftFiles := []struct {
		file string
		want string
	}{
		{"02-draft.txt", "用 shell 运行 echo hello > a.txt，然后告诉我结果"},
		{"02-draft.ansi", "用 shell 运行 echo hello > a.txt，然后告诉我结果"},
		{"09-slash-model-typed.txt", "/model"},
		{"09-slash-model-typed.ansi", "/model"},
	}
	for _, tc := range draftFiles {
		s := ParseDevinScreen(readDevinScreen(t, tc.file))
		if s.State != DevinStateDraft || s.Draft != tc.want {
			t.Errorf("%s: got state=%q draft=%q, want draft=%q", tc.file, s.State, s.Draft, tc.want)
		}
	}

	workingFiles := []struct {
		file    string
		escOnce bool
	}{
		{"03-working.txt", false},
		{"03-working.ansi", false},
		{"05-after-exec.txt", false},
		{"12-working-long.txt", false},
		{"12-working-long.ansi", false},
		{"12b-esc-once.txt", true},
		{"12b-esc-once.ansi", true},
	}
	for _, tc := range workingFiles {
		s := ParseDevinScreen(readDevinScreen(t, tc.file))
		if s.State != DevinStateWorking || s.EscOnce != tc.escOnce {
			t.Errorf("%s: got state=%q escOnce=%v, want working escOnce=%v", tc.file, s.State, s.EscOnce, tc.escOnce)
		}
	}

	for _, f := range []string{"13-interrupted.txt", "13-interrupted.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateIdle || !s.Interrupted {
			t.Errorf("%s: got %+v, want idle + interrupted=true", f, s)
		}
	}

	for _, f := range []string{"10-model-picker.txt", "10-model-picker.ansi", "10b-model-picker-narrow.txt", "10b-model-picker-narrow.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStatePicker || s.Approval != nil {
			t.Errorf("%s: got %+v, want picker (not approval)", f, s)
		}
	}
}

func TestParseDevinScreenApprovalsWideAndNarrow(t *testing.T) {
	wantLabels := []string{"Allow", "Accept edits mode", "Bypass mode", "Deny"}

	// Wide exec approval.
	for _, f := range []string{"04-approve-exec.txt", "04-approve-exec.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateApproval || s.Approval == nil {
			t.Fatalf("%s: got %+v, want approval", f, s)
		}
		a := s.Approval
		if a.Kind != "exec" || a.Title != "Running command" || !a.CanEdit {
			t.Errorf("%s: kind=%q title=%q canEdit=%v", f, a.Kind, a.Title, a.CanEdit)
		}
		if a.Body != "$ echo hello > a.txt && cat a.txt && ls -l a.txt" {
			t.Errorf("%s: body=%q", f, a.Body)
		}
		if a.Selected != 0 || len(a.Options) != 4 || a.Options[0].Scope != "Write(~/projects/demo)" {
			t.Errorf("%s: selected=%d opts=%+v", f, a.Selected, a.Options)
		}
		for i, want := range wantLabels {
			if a.Options[i].Label != want {
				t.Errorf("%s: opt[%d]=%q, want %q", f, i, a.Options[i].Label, want)
			}
		}
	}

	// Narrow (44-column) exec approval with wrapped command across │ and └.
	for _, f := range []string{"04b-approve-exec-narrow.txt", "04b-approve-exec-narrow.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateApproval || s.Approval == nil {
			t.Fatalf("%s: got %+v, want approval", f, s)
		}
		a := s.Approval
		if a.Kind != "exec" || a.Title != "Running command" || a.Selected != 0 || !a.CanEdit {
			t.Errorf("%s: got %+v", f, a)
		}
		if len(a.Lines) != 2 || !strings.Contains(a.Body, "echo hello > a.txt") || !strings.Contains(a.Body, "l a.txt") {
			t.Errorf("%s: wrapped lines=%q body=%q", f, a.Lines, a.Body)
		}
		if len(a.Options) != 4 || a.Options[0].Label != "Allow" || a.Options[3].Label != "Deny" {
			t.Errorf("%s: opts=%+v", f, a.Options)
		}
	}

	// Edit approval with diff (cursor on Allow).
	for _, f := range []string{"07-approve-edit.txt", "07-approve-edit.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateApproval || s.Approval == nil {
			t.Fatalf("%s: got %+v, want approval", f, s)
		}
		a := s.Approval
		if a.Kind != "edit" || a.Title != "Editing ./a.txt" || a.Selected != 0 || a.CanEdit {
			t.Errorf("%s: got %+v", f, a)
		}
		if len(a.Lines) != 2 || !strings.Contains(a.Lines[0], "1 -  hello") || !strings.Contains(a.Lines[1], "1 +  world") {
			t.Errorf("%s: diff lines=%q", f, a.Lines)
		}
	}

	// Edit approval with cursor moved to Deny.
	for _, f := range []string{"07b-approve-edit-deny-selected.txt", "07b-approve-edit-deny-selected.ansi"} {
		s := ParseDevinScreen(readDevinScreen(t, f))
		if s.State != DevinStateApproval || s.Approval == nil {
			t.Fatalf("%s: got %+v, want approval", f, s)
		}
		a := s.Approval
		if a.Kind != "edit" || a.Title != "Editing ./a.txt" || a.Selected != 3 || !a.Options[3].Selected || a.Options[0].Selected {
			t.Errorf("%s: got selected=%d opts=%+v", f, a.Selected, a.Options)
		}
	}
}

func TestDevinApprovalKeysAndDigest(t *testing.T) {
	execApprove := ParseDevinScreen(readDevinScreen(t, "04-approve-exec.txt")).Approval
	editAllow := ParseDevinScreen(readDevinScreen(t, "07-approve-edit.txt")).Approval
	editDeny := ParseDevinScreen(readDevinScreen(t, "07b-approve-edit-deny-selected.txt")).Approval

	cases := []struct {
		name   string
		app    *DevinApproval
		target int
		want   []string
	}{
		{"Allow->Allow", execApprove, 0, []string{"enter"}},
		{"Allow->AcceptEdits", execApprove, 1, []string{"down", "enter"}},
		{"Allow->Bypass", execApprove, 2, []string{"down", "down", "enter"}},
		{"Allow->Deny", execApprove, 3, []string{"down", "down", "down", "enter"}},
		{"Deny->Allow", editDeny, 0, []string{"up", "up", "up", "enter"}},
		{"Deny->Bypass", editDeny, 2, []string{"up", "enter"}},
		{"Deny->Deny", editDeny, 3, []string{"enter"}},
	}
	for _, tc := range cases {
		got, ok := DevinApprovalKeys(tc.app, tc.target)
		if !ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got (%v, %v), want (%v, true)", tc.name, got, ok, tc.want)
		}
	}
	if _, ok := DevinApprovalKeys(execApprove, -1); ok {
		t.Error("expected out-of-range -1 to fail")
	}
	if _, ok := DevinApprovalKeys(execApprove, 4); ok {
		t.Error("expected out-of-range 4 to fail")
	}

	// Digest must change when command/diff or cursor selection changes.
	dExec := DevinApprovalDigest(execApprove)
	dEditAllow := DevinApprovalDigest(editAllow)
	dEditDeny := DevinApprovalDigest(editDeny)
	if dExec == "" || dEditAllow == "" || dEditDeny == "" {
		t.Fatalf("empty digests: %q %q %q", dExec, dEditAllow, dEditDeny)
	}
	if dExec == dEditAllow || dEditAllow == dEditDeny {
		t.Errorf("digests should differ: exec=%s editAllow=%s editDeny=%s", dExec, dEditAllow, dEditDeny)
	}

	// Selected label extraction (stripped of scope, by option text).
	if got, ok := DevinApprovalSelectedLabel(readDevinScreen(t, "04-approve-exec.txt")); !ok || got != "Allow" {
		t.Errorf("04-approve-exec selected = (%q, %v), want (Allow, true)", got, ok)
	}
	if got, ok := DevinApprovalSelectedLabel(readDevinScreen(t, "07b-approve-edit-deny-selected.txt")); !ok || got != "Deny" {
		t.Errorf("07b selected = (%q, %v), want (Deny, true)", got, ok)
	}
	bypassScreen := strings.Replace(
		strings.Replace(readDevinScreen(t, "07b-approve-edit-deny-selected.txt"), "  Bypass mode", "❭ Bypass mode", 1),
		"❭ Deny", "  Deny", 1,
	)
	if got, ok := DevinApprovalSelectedLabel(bypassScreen); !ok || got != "Bypass mode" {
		t.Errorf("bypass selected = (%q, %v), want (Bypass mode, true)", got, ok)
	}
	if got, ok := DevinApprovalSelectedLabel(readDevinScreen(t, "01-start.txt")); ok || got != "" {
		t.Errorf("non-approval selected = (%q, %v), want ('', false)", got, ok)
	}
}

func TestDevinMultiLineDraftSeparatorAndBorderRules(t *testing.T) {
	// Exact review trigger screen: separator line inside a multi-line draft must
	// never be mistaken for the input box's bottom border.
	reviewScreen := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"  ──────────────────",
		"  existing unsent draft",
		"──────────────────────────────",
		"SWE-2 High",
	}, "\n") + "\n"
	box, ok := DevinBox([]byte(reviewScreen))
	if !ok || len(box) != 5 {
		t.Fatalf("reviewScreen DevinBox = (%v, %v), want 5-line box", box, ok)
	}
	parsed := ParseDevinScreen(reviewScreen)
	if parsed.State != DevinStateDraft || !strings.Contains(parsed.Draft, "existing unsent draft") {
		t.Fatalf("reviewScreen parsed = %+v, want draft containing 'existing unsent draft'", parsed)
	}

	// Missing bottom border / status bar: must be unknown, never fall back to inner rule.
	missingBottom := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"  ──────────────────",
		"  existing unsent draft",
	}, "\n") + "\n"
	if _, ok := DevinBox([]byte(missingBottom)); ok {
		t.Fatal("missingBottom must not match a box")
	}
	if s := ParseDevinScreen(missingBottom); s.State != DevinStateUnknown {
		t.Fatalf("missingBottom parsed = %+v, want unknown", s)
	}

	// Mismatched top/bottom rule widths: must be unknown.
	widthMismatch := strings.Join([]string{
		"──────────────────────────────",
		"❭",
		"──────────────────",
		"SWE-2 High",
	}, "\n") + "\n"
	if _, ok := DevinBox([]byte(widthMismatch)); ok {
		t.Fatal("widthMismatch must not match a box")
	}
	if s := ParseDevinScreen(widthMismatch); s.State != DevinStateUnknown {
		t.Fatalf("widthMismatch parsed = %+v, want unknown", s)
	}

	// Full-width horizontal rule inside a multi-line draft: full box captured as draft.
	innerFullRule := strings.Join([]string{
		"──────────────────────────────",
		"❭ first line",
		"──────────────────────────────",
		"second line",
		"──────────────────────────────",
		"SWE-2 High",
	}, "\n") + "\n"
	if s := ParseDevinScreen(innerFullRule); s.State != DevinStateDraft || !strings.Contains(s.Draft, "second line") {
		t.Fatalf("innerFullRule parsed = %+v, want draft with second line", s)
	}
}

func TestDevinAskDevinDraftNotPlaceholder(t *testing.T) {
	rule := strings.Repeat("─", 50)
	// Plain-text real draft starting with "Ask Devin" must be classified as draft.
	draftPlain := strings.Join([]string{
		rule,
		"❭ Ask Devin to review README",
		rule,
		"SWE-2 High",
	}, "\n") + "\n"
	if s := ParseDevinScreen(draftPlain); s.State != DevinStateDraft || s.Draft != "Ask Devin to review README" {
		t.Fatalf("draftPlain = %+v, want draft 'Ask Devin to review README'", s)
	}

	// ANSI non-grey real draft starting with "Ask Devin" (or even matching the
	// full placeholder text) must be classified as draft.
	draftANSI := strings.Join([]string{
		rule,
		"\x1b[38;2;255;255;255m❭ Ask Devin to review README\x1b[0m",
		rule,
		"SWE-2 High",
	}, "\n") + "\n"
	if s := ParseDevinScreen(draftANSI); s.State != DevinStateDraft || s.Draft != "Ask Devin to review README" {
		t.Fatalf("draftANSI = %+v, want draft 'Ask Devin to review README'", s)
	}

	exactTextNonGreyANSI := strings.Join([]string{
		rule,
		"\x1b[38;2;255;255;255m❭ Ask Devin to build features, fix bugs, or work on your code\x1b[0m",
		rule,
		"SWE-2 High",
	}, "\n") + "\n"
	if s := ParseDevinScreen(exactTextNonGreyANSI); s.State != DevinStateDraft {
		t.Fatalf("exactTextNonGreyANSI = %+v, want draft when non-grey", s)
	}

	exactTextGreyANSI := strings.Join([]string{
		rule,
		"❭ \x1b[38;2;124;124;124mAsk Devin to build features, fix bugs, or work on your code\x1b[0m",
		rule,
		"SWE-2 High",
	}, "\n") + "\n"
	if s := ParseDevinScreen(exactTextGreyANSI); s.State != DevinStateIdle || s.Draft != "" {
		t.Fatalf("exactTextGreyANSI = %+v, want idle", s)
	}

	// All-grey text that does NOT equal a sampled placeholder (e.g. grey
	// "Ask Devin to review README") must be classified as unknown (refuse
	// sending), neither idle nor draft.
	for _, seq := range []string{"\x1b[90m", "\x1b[38;2;124;124;124m"} {
		greyNonPlaceholder := strings.Join([]string{
			rule,
			"❭ " + seq + "Ask Devin to review README\x1b[0m",
			rule,
			"SWE-2 High",
		}, "\n") + "\n"
		if s := ParseDevinScreen(greyNonPlaceholder); s.State != DevinStateUnknown || s.Draft != "" {
			t.Fatalf("greyNonPlaceholder (%q) = %+v, want unknown", seq, s)
		}
	}
}

func TestDevinBoxDigest(t *testing.T) {
	d1, ok1 := DevinBoxDigest([]byte(readDevinScreen(t, "01-start.txt")))
	d2, ok2 := DevinBoxDigest([]byte(readDevinScreen(t, "02-draft.txt")))
	if !ok1 || !ok2 || d1 == "" || d2 == "" || d1 == d2 {
		t.Fatalf("expected distinct box digests for start vs draft: (%q,%v) vs (%q,%v)", d1, ok1, d2, ok2)
	}
	if _, ok := DevinBoxDigest([]byte(readDevinScreen(t, "04-approve-exec.txt"))); ok {
		t.Error("approval screen should not report an input box")
	}
	if _, ok := DevinBoxDigest([]byte(readDevinScreen(t, "10-model-picker.txt"))); ok {
		t.Error("model picker screen should not report an input box")
	}
}

func TestParseDevinModelPickerWideAndNarrow(t *testing.T) {
	wantNames := []string{
		"Adaptive",
		"Fusion",
		"SWE-2",
		"SWE-2.1",
		"Gemini 4 Argon",
		"SWE-2 Flash",
		"Claude Fable 5.2",
		"Claude Opus 5.5",
	}
	wantEfforts := []string{"", "medium", "high", "medium", "medium", "medium", "medium", "medium"}
	wantTotals := []int{0, 5, 3, 5, 3, 3, 5, 5}

	for _, tc := range []struct {
		file       string
		hasSessKey bool
		ansi       bool
	}{
		{"10-model-picker.txt", true, false},
		{"10-model-picker.ansi", true, true},
		{"10b-model-picker-narrow.txt", false, false},
		{"10b-model-picker-narrow.ansi", false, true},
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw := readDevinScreen(t, tc.file)
			pk := ParseDevinModelPicker(raw)
			if !pk.Open {
				t.Fatalf("Open = false, want true")
			}
			if pk.Query != "" {
				t.Errorf("Query = %q, want empty", pk.Query)
			}
			if pk.HasSessionKey != tc.hasSessKey {
				t.Errorf("HasSessionKey = %v, want %v", pk.HasSessionKey, tc.hasSessKey)
			}
			if !pk.MoreBelow {
				t.Errorf("MoreBelow = false, want true")
			}
			if len(pk.Rows) != len(wantNames) {
				t.Fatalf("len(Rows) = %d (%+v), want %d", len(pk.Rows), pk.Rows, len(wantNames))
			}
			if pk.Selected != 2 {
				t.Errorf("Selected = %d, want 2 (SWE-2)", pk.Selected)
			}
			for i, r := range pk.Rows {
				if r.Name != wantNames[i] {
					t.Errorf("row[%d].Name = %q, want %q", i, r.Name, wantNames[i])
				}
				if r.Effort != wantEfforts[i] {
					t.Errorf("row[%d].Effort = %q, want %q", i, r.Effort, wantEfforts[i])
				}
				if r.EffortTotal != wantTotals[i] {
					t.Errorf("row[%d].EffortTotal = %d, want %d", i, r.EffortTotal, wantTotals[i])
				}
				if r.Selected != (i == 2) {
					t.Errorf("row[%d].Selected = %v, want %v", i, r.Selected, i == 2)
				}
			}
			if !pk.Rows[2].HasEffortArrows {
				t.Errorf("selected SWE-2 row should report HasEffortArrows = true")
			}
			if tc.ansi {
				if pk.Rows[2].EffortFilled != 2 {
					t.Errorf("ANSI SWE-2 EffortFilled = %d, want 2", pk.Rows[2].EffortFilled)
				}
				if pk.Rows[5].EffortFilled != 1 {
					t.Errorf("ANSI SWE-2 Flash EffortFilled = %d, want 1", pk.Rows[5].EffortFilled)
				}
				if pk.Rows[6].EffortFilled != 2 {
					t.Errorf("ANSI Claude Fable 5.2 EffortFilled = %d, want 2", pk.Rows[6].EffortFilled)
				}
			}
			// ParseDevinScreen should also classify it as DevinStatePicker with populated Picker.
			scr := ParseDevinScreen(raw)
			if scr.State != DevinStatePicker || scr.Picker == nil || !scr.Picker.Open || scr.Picker.Selected != 2 {
				t.Errorf("ParseDevinScreen = %+v, want DevinStatePicker with Selected=2", scr)
			}
		})
	}
}

func TestParseDevinModelPickerFilteredAndEdgeCases(t *testing.T) {
	ruleW := strings.Repeat("─", 80)
	filteredWide := strings.Join([]string{
		ruleW,
		"/ Gemini 4 Argon",
		ruleW,
		"❭ Gemini 4 Argon         ✱ ← ◼◼◼    → High",
		"",
		"↑↓ select · tab fast mode · ←→ reasoning effort · alt+p pin · ↵ confirm · alt+↵ this session only · esc cancel",
	}, "\n") + "\n"
	pk := ParseDevinModelPicker(filteredWide)
	if !pk.Open || pk.Query != "Gemini 4 Argon" || len(pk.Rows) != 1 || pk.Selected != 0 {
		t.Fatalf("filteredWide = %+v", pk)
	}
	if pk.Rows[0].Name != "Gemini 4 Argon" || pk.Rows[0].Effort != "high" || pk.Rows[0].EffortTotal != 3 || !pk.Rows[0].HasEffortArrows {
		t.Errorf("filteredWide row[0] = %+v", pk.Rows[0])
	}

	ruleN := strings.Repeat("─", 44)
	filteredNarrow := strings.Join([]string{
		ruleN,
		"/ SWE-2",
		ruleN,
		"  SWE-2                 ◼◼◼      High",
		"❭ SWE-2.1           ✱ ← ◼◼◼◼◼  → XHigh",
		"  SWE-2 Flash       ✱   ◼◼◼      Medium",
		"",
		"    Fast Mode Off",
		"",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	pkn := ParseDevinModelPicker(filteredNarrow)
	if !pkn.Open || pkn.Query != "SWE-2" || len(pkn.Rows) != 3 || pkn.Selected != 1 {
		t.Fatalf("filteredNarrow = %+v", pkn)
	}
	if pkn.Rows[1].Name != "SWE-2.1" || pkn.Rows[1].Effort != "xhigh" || pkn.Rows[1].EffortTotal != 5 {
		t.Errorf("filteredNarrow row[1] = %+v", pkn.Rows[1])
	}
	if scr := ParseDevinScreen(filteredNarrow); scr.State != DevinStatePicker {
		t.Errorf("ParseDevinScreen(filteredNarrow).State = %q, want picker", scr.State)
	}

	// Empty filtered results: still Open=true (so Esc closes it) with Selected=-1.
	emptyFiltered := strings.Join([]string{
		ruleN,
		"/ nonexistent-model",
		ruleN,
		"  No matching models",
		"",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	pke := ParseDevinModelPicker(emptyFiltered)
	if !pke.Open || pke.Query != "nonexistent-model" || len(pke.Rows) != 0 || pke.Selected != -1 {
		t.Fatalf("emptyFiltered = %+v", pke)
	}

	// Two cursors -> Selected must be -1 (refuse ambiguous cursor).
	twoCursors := strings.Join([]string{
		ruleN,
		"/ SWE-2",
		ruleN,
		"❭ SWE-2                 ◼◼◼      High",
		"❭ SWE-2.1           ✱   ◼◼◼◼◼    Medium",
		"",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n") + "\n"
	if pkt := ParseDevinModelPicker(twoCursors); !pkt.Open || pkt.Selected != -1 {
		t.Fatalf("twoCursors = %+v, want Open=true Selected=-1", pkt)
	}

	// Real Devin 3000.16.11 filtered picker fixture: footer reads "esc clear search"
	// instead of "esc cancel" while a search query is active.
	real300016 := ParseDevinModelPicker(readDevinScreen(t, "14-model-picker-filtered-3000-16.txt"))
	if !real300016.Open || real300016.Query != "SWE-2.1" || !real300016.HasSessionKey {
		t.Fatalf("14-model-picker-filtered-3000-16 parse failed: %+v", real300016)
	}
	if real300016.Selected != 1 || len(real300016.Rows) != 2 || real300016.Rows[1].Name != "SWE-2.1" || real300016.Rows[1].Effort != "medium" {
		t.Fatalf("14-model-picker-filtered-3000-16 rows/selected = %+v", real300016)
	}
}

func TestParseDevinModelPickerRejectsNonPickerScreens(t *testing.T) {
	nonPickers := []string{
		"01-start.txt", "01-start.ansi",
		"02-draft.txt", "02-draft.ansi",
		"03-working.txt", "03-working.ansi",
		"04-approve-exec.txt", "04-approve-exec.ansi",
		"04b-approve-exec-narrow.txt", "04b-approve-exec-narrow.ansi",
		"06-done.txt", "06-done.ansi",
		"07-approve-edit.txt", "07-approve-edit.ansi",
		"07b-approve-edit-deny-selected.txt", "07b-approve-edit-deny-selected.ansi",
		"08-after-deny.txt", "08-after-deny.ansi",
		"09-slash-model-typed.txt", "09-slash-model-typed.ansi",
		"11-after-esc-picker.txt", "11-after-esc-picker.ansi",
		"12-working-long.txt", "12-working-long.ansi",
		"12b-esc-once.txt", "12b-esc-once.ansi",
		"13-interrupted.txt", "13-interrupted.ansi",
	}
	for _, f := range nonPickers {
		if pk := ParseDevinModelPicker(readDevinScreen(t, f)); pk.Open {
			t.Errorf("%s wrongly parsed as open model picker: %+v", f, pk)
		}
	}
}

func TestDevinPermissionModeMapping(t *testing.T) {
	cases := map[string]string{
		"":                   "",
		"normal":             "default",
		"NORMAL":             "default",
		"default":            "default",
		"accept-edits":       "acceptEdits",
		"accept_edits":       "acceptEdits",
		"acceptEdits":        "acceptEdits",
		"smart":              "auto",
		"auto":               "auto",
		"autonomous":         "bypassPermissions",
		"dangerous":          "bypassPermissions",
		"bypass":             "bypassPermissions",
		"bypass-permissions": "bypassPermissions",
		"plan":               "plan",
		"custom-mode":        "custom-mode",
	}
	for in, want := range cases {
		if got := DevinPermissionMode(in); got != want {
			t.Errorf("DevinPermissionMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDevinSessionModelAuthorityAndEffort(t *testing.T) {
	d := NewDevin()
	d.Feed([]byte(strings.Join([]string{
		`{"k":"s","tip":2,"title":"Demo","model":"gemini-4-argon-high","mode":"accept-edits"}`,
		`{"k":"u","n":1,"id":"u1","c":"hi"}`,
		`{"k":"a","n":2,"id":"a1","c":"hello","model":"swe-2-medium","fin":"stop"}`,
	}, "\n") + "\n"))
	m := d.Meta()
	if m.Model != "gemini-4-argon-high" || m.Effort != "high" || m.Mode != "acceptEdits" {
		t.Fatalf("after initial feed: meta = %+v, want gemini-4-argon-high / high / acceptEdits", m)
	}
	// Subsequent "s" row reflecting a /model switch updates model, effort, and mode immediately.
	d.Feed([]byte(`{"k":"s","tip":2,"model":"swe-2-medium","mode":"autonomous"}` + "\n"))
	m = d.Meta()
	if m.Model != "swe-2-medium" || m.Effort != "medium" || m.Mode != "bypassPermissions" {
		t.Fatalf("after switch feed: meta = %+v, want swe-2-medium / medium / bypassPermissions", m)
	}
	// Switching to a model with no effort clears Effort.
	d.Feed([]byte(`{"k":"s","tip":2,"model":"adaptive","mode":"normal"}` + "\n"))
	m = d.Meta()
	if m.Model != "adaptive" || m.Effort != "" || m.Mode != "default" {
		t.Fatalf("after adaptive feed: meta = %+v, want adaptive / '' / default", m)
	}
	// DevinEffortOfModel handles fast-mode and fusion suffixes.
	for slug, want := range map[string]string{
		"swe-2-high":                                         "high",
		"swe-2-high-lightning":                               "high",
		"claude-opus-5-5-xhigh-fast":                         "xhigh",
		"gpt-6-sol-none-priority":                            "none",
		"muse-wonder-1-0-minimal":                            "minimal",
		"fusion-claude-opus-5-5-medium-sidekick-swe-2-high":  "medium",
		"adaptive":                                           "",
	} {
		if got := DevinEffortOfModel(slug); got != want {
			t.Errorf("DevinEffortOfModel(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestParseDevinApproval3000_16_11WideAndNarrow(t *testing.T) {
	raw := readDevinScreen(t, "10-approve-exec-3000.16.11.txt")
	s := ParseDevinScreen(raw)
	if s.State != DevinStateApproval || s.Approval == nil {
		t.Fatalf("3000.16.11 wide: got %+v, want approval", s)
	}
	a := s.Approval
	if a.Kind != "exec" || a.Title != "Running command" || !a.CanEdit || !a.HasScopeSelector {
		t.Fatalf("3000.16.11 meta: kind=%q title=%q canEdit=%v hasScope=%v", a.Kind, a.Title, a.CanEdit, a.HasScopeSelector)
	}
	if a.Body != "$ touch approved-by-devin.txt && ls -la approved-by-devin.txt" {
		t.Errorf("3000.16.11 body = %q", a.Body)
	}
	wantLabels := []string{"Allow", "Bypass mode", "Deny"}
	if len(a.Options) != len(wantLabels) || a.Selected != 0 {
		t.Fatalf("3000.16.11 options = %+v selected=%d", a.Options, a.Selected)
	}
	for i, w := range wantLabels {
		if a.Options[i].Label != w {
			t.Errorf("opt[%d].Label = %q, want %q", i, a.Options[i].Label, w)
		}
	}
	if a.Options[0].ScopeLevel != "Once" || a.Options[0].ScopeRule != "Exec(touch)" {
		t.Errorf("opt[0] scope = (%q, %q), want (Once, Exec(touch))", a.Options[0].ScopeLevel, a.Options[0].ScopeRule)
	}
	if lbl, ok := DevinApprovalSelectedLabel(raw); !ok || lbl != "Allow" {
		t.Errorf("selected label = (%q, %v), want (Allow, true)", lbl, ok)
	}

	// Narrow pane: 58-col footer wraps to 2 lines, single space before ←, and Exec(...) wraps onto an indented continuation line.
	narrow := strings.Join([]string{
		" ● Running command",
		" │ $ touch approved-by-devin.txt && ls -la",
		" └ approved-by-devin.txt",
		"",
		"❭ Allow ← ◼◼◼◼ → Once",
		"    Exec(touch)",
		"  Bypass mode",
		"  Deny",
		"",
		"↑↓ select · ←→ 1-4 scope · e edit · ↵ confirm",
		"· esc cancel",
	}, "\n") + "\n"
	ns := ParseDevinScreen(narrow)
	if ns.State != DevinStateApproval || ns.Approval == nil {
		t.Fatalf("3000.16.11 narrow: got %+v, want approval", ns)
	}
	na := ns.Approval
	if len(na.Options) != 3 || na.Selected != 0 || na.Options[0].Label != "Allow" || na.Options[0].ScopeLevel != "Once" || na.Options[0].ScopeRule != "Exec(touch)" {
		t.Fatalf("3000.16.11 narrow opts = %+v selected=%d", na.Options, na.Selected)
	}
	if na.Options[1].Label != "Bypass mode" || na.Options[2].Label != "Deny" {
		t.Fatalf("3000.16.11 narrow other opts = %+v", na.Options)
	}
	// Scope level change (Once -> Always) must change digest AND canonical target so stale clicks cannot widen scope.
	widerScope := strings.Replace(raw, "→ Once", "→ Always", 1)
	ws := ParseDevinScreen(widerScope)
	if ws.State != DevinStateApproval || ws.Approval == nil {
		t.Fatalf("widerScope parse failed: %+v", ws)
	}
	if DevinApprovalDigest(a) == DevinApprovalDigest(ws.Approval) {
		t.Fatal("DevinApprovalDigest must differ when Allow scope changes from Once to Always")
	}
	wantOnceTarget := "Allow\t← ◼◼◼◼ → Once Exec(touch)"
	if got, ok := DevinApprovalSelectedTarget(raw); !ok || got != wantOnceTarget {
		t.Fatalf("selected target wide = (%q, %v), want (%q, true)", got, ok, wantOnceTarget)
	}
	if got, ok := DevinApprovalSelectedTarget(narrow); !ok || got != wantOnceTarget {
		t.Fatalf("selected target narrow = (%q, %v), want (%q, true)", got, ok, wantOnceTarget)
	}
	if got, ok := DevinApprovalSelectedTarget(widerScope); !ok || got == wantOnceTarget || !strings.Contains(got, "Always") {
		t.Fatalf("selected target widerScope = (%q, %v), want Always target != Once", got, ok)
	}

	// Real-test round-2 fixture (11-approve-exec-r2.txt).
	r2 := readDevinScreen(t, "11-approve-exec-r2.txt")
	s2 := ParseDevinScreen(r2)
	if s2.State != DevinStateApproval || s2.Approval == nil || len(s2.Approval.Options) != 3 {
		t.Fatalf("r2 approval parse failed: %+v", s2)
	}
	if got, ok := DevinApprovalSelectedTarget(r2); !ok || got != wantOnceTarget {
		t.Fatalf("r2 selected target = (%q, %v), want (%q, true)", got, ok, wantOnceTarget)
	}
}
