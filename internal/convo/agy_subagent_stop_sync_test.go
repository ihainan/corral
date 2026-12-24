package convo

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAgySubagentSystemMessageEmitsTaskID(t *testing.T) {
	subID := "5357029e-1fae-4207-8283-91c35bcf3e50"
	p := NewAgy()
	feed := strings.Join([]string{
		fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:00Z","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Multi-Protocol Core & Migration","TypeName":"self","Prompt":"Implement"}}]}`,),
		fmt.Sprintf(`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:01Z","content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, subID),
		fmt.Sprintf(`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-24T07:05:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-24T07:05:00Z sender=%s priority=MESSAGE_PRIORITY_NORMAL content=Done\n</SYSTEM_MESSAGE>"}`, subID),
	}, "\n") + "\n"
	p.Feed([]byte(feed))

	if len(p.Running()) != 0 {
		t.Fatalf("expected completed subagent removed from Running(), got %+v", p.Running())
	}
	var gotEv *Event
	for _, e := range p.Since(0) {
		for _, pt := range e.Parts {
			if pt.Kind == KindEvent && pt.Event != nil && pt.Event.Kind == EventTask && pt.Event.Task == "agent" {
				gotEv = pt.Event
			}
		}
	}
	if gotEv == nil {
		t.Fatalf("expected agent completion EventTask entry, got entries=%+v", p.Since(0))
	}
	if gotEv.TaskID != subID {
		t.Fatalf("TaskID = %q, want %q", gotEv.TaskID, subID)
	}
	if gotEv.Status != "completed" {
		t.Fatalf("Status = %q, want %q", gotEv.Status, "completed")
	}
	if gotEv.Text != "Multi-Protocol Core & Migration" {
		t.Fatalf("Text = %q, want role title", gotEv.Text)
	}
}

func TestAgyReconcileScreenStoppedInterruptedAndIdempotent(t *testing.T) {
	p := NewAgy()
	// Before any row is read, ReconcileScreenStopped is a no-op.
	if p.ReconcileScreenStopped(true, time.Now()) {
		t.Fatalf("expected false when parser is not known")
	}

	// Step 1-2: confirmed update_steps checklist.
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Check status</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"update_steps","args":{"Steps":[{"Title":"Confirmed step","Status":"COMPLETED"}]}}]}`,
		`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:02Z","content":"Updated steps"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:03Z","tool_calls":[{"name":"update_steps","args":{"Steps":[{"Title":"Optimistic step","Status":"IN_PROGRESS"}]}},{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
	}, "\n") + "\n"))

	if p.Status() != "busy" {
		t.Fatalf("Status() = %q, want busy", p.Status())
	}
	if len(p.Tasks()) != 1 || p.Tasks()[0].Subject != "Optimistic step" {
		t.Fatalf("expected optimistic task before stop, got %+v", p.Tasks())
	}
	prevRev := p.Rev()
	stopAt := time.Date(2026, 12, 24, 7, 1, 0, 0, time.UTC)

	if !p.ReconcileScreenStopped(true, stopAt) {
		t.Fatalf("expected ReconcileScreenStopped to return true")
	}
	if p.Status() != "idle" {
		t.Fatalf("Status() = %q, want idle", p.Status())
	}
	if p.Rev() <= prevRev {
		t.Fatalf("Rev() = %d, want > %d", p.Rev(), prevRev)
	}
	// Optimistic update_steps rolled back to confirmedTasks.
	if len(p.Tasks()) != 1 || p.Tasks()[0].Subject != "Confirmed step" {
		t.Fatalf("Tasks() after rollback = %+v, want Confirmed step", p.Tasks())
	}

	// Incremental Since(prevRev) must deliver BOTH updated assistant entry (Done+Rejected) and interrupt note.
	delta := p.Since(prevRev)
	var sawToolDone, sawInterruptNote bool
	for _, e := range delta {
		if e.Role == RoleAssistant {
			for _, pt := range e.Parts {
				if pt.Kind == KindTool && pt.Tool != nil && pt.Tool.Name == "Bash" {
					if !pt.Tool.Done || !pt.Tool.Rejected {
						t.Fatalf("expected pending tool marked Done=true Rejected=true, got %+v", pt.Tool)
					}
					sawToolDone = true
				}
			}
		}
		if e.Role == RoleNote {
			for _, pt := range e.Parts {
				if pt.Kind == KindText && pt.Text == "[Request interrupted by user]" {
					sawInterruptNote = true
				}
			}
		}
	}
	if !sawToolDone {
		t.Fatalf("incremental delta missing updated assistant tool entry: %+v", delta)
	}
	if !sawInterruptNote {
		t.Fatalf("incremental delta missing [Request interrupted by user] note: %+v", delta)
	}

	// Repeated calls must be no-op and never duplicate the interrupt note.
	if p.ReconcileScreenStopped(true, stopAt.Add(2*time.Second)) {
		t.Fatalf("expected second ReconcileScreenStopped to return false")
	}
	noteCount := 0
	for _, e := range p.Since(0) {
		if e.Role == RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
			noteCount++
		}
	}
	if noteCount != 1 {
		t.Fatalf("interrupt note count = %d, want 1", noteCount)
	}
}

func TestAgyReconcileScreenStoppedNonInterruptedAndUnmatchedGeneric(t *testing.T) {
	p := NewAgy()
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Run build</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"make build"}}]}`,
	}, "\n") + "\n"))

	prevRev := p.Rev()
	if !p.ReconcileScreenStopped(false, time.Now()) {
		t.Fatalf("expected ReconcileScreenStopped(false) to return true")
	}
	if p.Status() != "idle" {
		t.Fatalf("Status() = %q, want idle", p.Status())
	}
	for _, e := range p.Since(prevRev) {
		if e.Role == RoleNote {
			t.Fatalf("non-interrupted stop should not append interrupt note, got %+v", e)
		}
		if e.Role == RoleAssistant {
			for _, pt := range e.Parts {
				if pt.Kind == KindTool && pt.Tool != nil {
					if !pt.Tool.Done || pt.Tool.Rejected {
						t.Fatalf("non-interrupted stop: want Done=true Rejected=false, got %+v", pt.Tool)
					}
				}
			}
		}
	}

	// Late GENERIC for the single reconciled pending tool recovers its real output
	// while keeping Status() idle (no phantom working flip or orphan pollution).
	prevRev2 := p.Rev()
	p.Feed([]byte(`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:05Z","content":"build ok"}` + "\n"))
	if p.Status() != "idle" {
		t.Fatalf("late GENERIC after ReconcileScreenStopped flipped Status() to %q, want idle", p.Status())
	}
	if len(p.orphans) != 0 {
		t.Fatalf("late GENERIC after ReconcileScreenStopped polluted orphans: len=%d", len(p.orphans))
	}
	var gotRecoveredOutput string
	for _, e := range p.Since(prevRev2) {
		for _, pt := range e.Parts {
			if pt.Kind == KindTool && pt.Tool != nil {
				gotRecoveredOutput = pt.Tool.Result
			}
		}
	}
	if gotRecoveredOutput != "build ok" {
		t.Fatalf("late GENERIC recovered output = %q, want %q", gotRecoveredOutput, "build ok")
	}

	// A subsequent truly unmatched GENERIC (after reconciledPending is exhausted)
	// must NOT flip Status() back to "busy" or add Prepend orphans.
	p.Feed([]byte(`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:06Z","content":"extra unmatched output"}` + "\n"))
	if p.Status() != "idle" {
		t.Fatalf("unmatched GENERIC after sawRealTurn flipped Status() to %q, want idle", p.Status())
	}
	if len(p.orphans) != 0 {
		t.Fatalf("unmatched GENERIC after sawRealTurn polluted orphans: len=%d", len(p.orphans))
	}

	// Contrast: tail-sliced GENERIC BEFORE any real turn still marks busy and records orphan.
	tail := NewAgy()
	tail.Feed([]byte(`{"step_index":50,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:10Z","content":"tail orphan output"}` + "\n"))
	if tail.Status() != "busy" {
		t.Fatalf("tail-sliced GENERIC before sawRealTurn: Status() = %q, want busy", tail.Status())
	}
	if len(tail.orphans) != 1 {
		t.Fatalf("tail-sliced GENERIC before sawRealTurn: len(orphans) = %d, want 1", len(tail.orphans))
	}
}

func TestAgyReconcileScreenStoppedLateGenericRecovery(t *testing.T) {
	subID := "5357029e-1fae-4207-8283-91c35bcf3e51"
	p := NewAgy()
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Run build and spawn worker</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"update_steps","args":{"Steps":[{"Title":"Build project","Status":"IN_PROGRESS"}]}},{"name":"run_command","args":{"CommandLine":"go test ./..."}},{"name":"invoke_subagent","args":{"Role":"Late Worker","TypeName":"self","Prompt":"Work"}}]}`,
	}, "\n") + "\n"))

	if !p.ReconcileScreenStopped(true, time.Date(2026, 12, 24, 7, 0, 5, 0, time.UTC)) {
		t.Fatalf("expected ReconcileScreenStopped(true) to return true")
	}
	if p.Status() != "idle" {
		t.Fatalf("Status() = %q, want idle", p.Status())
	}
	if len(p.Tasks()) != 0 {
		t.Fatalf("expected optimistic tasks rolled back, got %+v", p.Tasks())
	}

	// 1. Late GENERIC for update_steps succeeds: restores confirmedTasks AND
	//    marks the synthetic [Request interrupted by user] note Gone=true on delta.
	revBeforeRecovery := p.Rev()
	p.Feed([]byte(strings.Join([]string{
		`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:06Z","content":"Updated steps"}`,
		`{"step_index":4,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:07Z","content":"ok 42 tests passed"}`,
		fmt.Sprintf(`{"step_index":5,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:08Z","content":"Created the following subagent:\n{\"conversationId\":\"%s\"}"}`, subID),
	}, "\n") + "\n"))

	if p.Status() != "idle" {
		t.Fatalf("Status() after late GENERIC recovery = %q, want idle", p.Status())
	}
	if len(p.Tasks()) != 1 || p.Tasks()[0].Subject != "Build project" {
		t.Fatalf("Tasks() after late GENERIC recovery = %+v, want [Build project]", p.Tasks())
	}
	if len(p.Running()) != 1 || p.Running()[0].ID != subID || p.Running()[0].Kind != "agent" {
		t.Fatalf("Running() after late invoke_subagent GENERIC = %+v, want [%s]", p.Running(), subID)
	}
	if subs := p.Subagents(); len(subs) != 1 || subs[0].ID != subID || !subs[0].Alive {
		t.Fatalf("Subagents() after late invoke_subagent GENERIC = %+v, want alive %s", subs, subID)
	}

	var sawBashRecovered, sawIntNoteGone bool
	for _, e := range p.Since(revBeforeRecovery) {
		if e.Role == RoleAssistant {
			for _, pt := range e.Parts {
				if pt.Kind == KindTool && pt.Tool != nil && pt.Tool.Name == "Bash" {
					if !pt.Tool.Done || pt.Tool.Rejected || pt.Tool.Error || pt.Tool.Result != "ok 42 tests passed" {
						t.Fatalf("recovered Bash tool = %+v, want Done=true Rejected=false Error=false Result='ok 42 tests passed'", pt.Tool)
					}
					sawBashRecovered = true
				}
			}
		}
		if e.Role == RoleNote && e.ID == "step-2-int" && e.Gone {
			sawIntNoteGone = true
		}
	}
	if !sawBashRecovered {
		t.Fatalf("expected recovered Bash tool in incremental delta")
	}
	if !sawIntNoteGone {
		t.Fatalf("expected synthetic interrupt note marked Gone=true in incremental delta")
	}

	// 2. Verify a new USER_INPUT / PLANNER_RESPONSE / ERROR_MESSAGE / MergeDBErrors
	//    clears reconciledPending so stale tools cannot pair across turns.
	p2 := NewAgy()
	p2.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Turn 1</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 10"}}]}`,
	}, "\n") + "\n"))
	p2.ReconcileScreenStopped(true, time.Now())
	if len(p2.reconciledPending) != 1 {
		t.Fatalf("expected 1 reconciledPending, got %d", len(p2.reconciledPending))
	}
	p2.Feed([]byte(`{"step_index":3,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:10Z","content":"<USER_REQUEST>Turn 2</USER_REQUEST>"}` + "\n"))
	if len(p2.reconciledPending) != 0 || p2.reconciledIntEntry != nil {
		t.Fatalf("USER_INPUT did not clear reconciled state: pending=%d intEntry=%v", len(p2.reconciledPending), p2.reconciledIntEntry)
	}
}
