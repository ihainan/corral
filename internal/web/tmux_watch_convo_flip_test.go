package web

import (
	"testing"
	"time"

	"github.com/ihainan/corral/internal/term"
)

// A conversation that begins or stops waiting for the person asks for a scan
// now; a turn going busy and idle does not.
func TestTmuxNoteConvoStatusFlip(t *testing.T) {
	tr := newTmuxSessionTracker()
	tr.panes["%0"] = &tmuxPaneState{pid: 501, start: 10}
	now := time.Unix(1700000000, 0)
	steps := []struct {
		status string
		want   bool
	}{
		{"busy", false},
		{"waiting", true},
		{"waiting", false},
		{"idle", true},
		{"busy", false},
		{"idle", false},
		{"waiting", true},
		{"busy", true},
	}
	for i, s := range steps {
		if got := tr.noteConvoStatus("%0", 501, 10, s.status, "input needed", now); got != s.want {
			t.Fatalf("step %d (%s): got %v, want %v", i, s.status, got, s.want)
		}
	}
	// (Another process in the pane, or one not tracked: nothing.)
	if tr.noteConvoStatus("%0", 502, 10, "waiting", "", now) {
		t.Fatal("other pid flipped")
	}
	if tr.noteConvoStatus("%9", 501, 10, "waiting", "", now) {
		t.Fatal("untracked pane flipped")
	}
	// (A new process's first word is measured against nothing, not the last one's.)
	tr.panes["%0"] = &tmuxPaneState{pid: 600, start: 20, convoStatus: "waiting", convoPID: 501, convoStart: 10}
	if tr.noteConvoStatus("%0", 600, 20, "waiting", "", now) != true {
		t.Fatal("new process waiting should flip")
	}
}

func TestTmuxWatchNoteConvoStatusNudges(t *testing.T) {
	sess := &term.Session{ID: "s1"}
	tr := newTmuxSessionTracker()
	tr.panes["%0"] = &tmuxPaneState{pid: 501, start: 10}
	w := &tmuxHostWatcher{
		sessions: map[string]*tmuxWatchedSession{"s1": {sess: sess, tracker: tr}},
		nudgeCh:  make(chan struct{}, 1),
	}
	m := &tmuxWatchManager{sessToHost: map[string]*tmuxHostWatcher{"s1": w}}
	nudged := func() bool {
		select {
		case <-w.nudgeCh:
			return true
		default:
			return false
		}
	}
	m.noteConvoStatus(sess, "%0", 501, 10, "busy", "")
	if nudged() {
		t.Fatal("busy nudged")
	}
	m.noteConvoStatus(sess, "%0", 501, 10, "waiting", "input needed")
	if !nudged() {
		t.Fatal("waiting did not nudge")
	}
	m.noteConvoStatus(sess, "%0", 501, 10, "idle", "")
	if !nudged() {
		t.Fatal("answered did not nudge")
	}
	m.noteConvoStatus(sess, "%0", 501, 10, "idle", "")
	if nudged() {
		t.Fatal("same status nudged again")
	}
}
