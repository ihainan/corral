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
