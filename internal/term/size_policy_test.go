package term

import (
	"reflect"
	"sync"
	"testing"
)

func newSizeTestSession(cols, rows int) (*Session, *[][2]int) {
	var mu sync.Mutex
	var calls [][2]int
	s := &Session{
		buf:      newRing(4096),
		subs:     map[*Sub]struct{}{},
		state:    StateRunning,
		cols:     cols,
		rows:     rows,
		ptySize:  [2]int{cols, rows},
		finished: make(chan struct{}),
		winch: func(r, c int) error {
			mu.Lock()
			calls = append(calls, [2]int{c, r})
			mu.Unlock()
			return nil
		},
	}
	return s, &calls
}

func drainSize(sub *Sub) (SizeNote, bool) {
	select {
	case n := <-sub.Size:
		return n, true
	default:
		return SizeNote{}, false
	}
}

func TestViewerOpenWithoutInputKeepsSize(t *testing.T) {
	s, calls := newSizeTestSession(80, 24)

	// 1. First viewer (desktop) opens when nobody is in charge -> becomes controller.
	desktop, _, _, _, _, err := s.AttachAs("desktop", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	drainSize(desktop) // initial attach note
	if err := s.ResizeFrom(desktop, 1, false, 111, 28); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(desktop); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: true, Ack: 1}) {
		t.Fatalf("desktop initial control: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}}) {
		t.Fatalf("winch calls after desktop open: %v", *calls)
	}

	// 2. Phone opens without input (take=false) -> does NOT change size or controller.
	phone, _, _, _, _, err := s.AttachAs("phone", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	drainSize(phone)
	if err := s.ResizeFrom(phone, 1, false, 30, 27); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(phone); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: false, Ack: 1}) {
		t.Fatalf("phone passive open: ok=%v got=%+v", ok, got)
	}
	if got, ok := drainSize(desktop); ok {
		t.Fatalf("desktop unexpectedly notified on phone open: %+v", got)
	}
	if len(*calls) != 1 {
		t.Fatalf("winch unexpectedly called on phone open: %v", *calls)
	}

	// 3. Second desktop opens without input -> still keeps first desktop's size.
	desk2, _, _, _, _, err := s.AttachAs("desk2", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	drainSize(desk2)
	if err := s.ResizeFrom(desk2, 1, false, 75, 20); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(desk2); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: false, Ack: 1}) {
		t.Fatalf("desk2 passive open: ok=%v got=%+v", ok, got)
	}
	if len(*calls) != 1 {
		t.Fatalf("winch unexpectedly called on desk2 open: %v", *calls)
	}

	// 4. Phone resizes its own window without acting -> still does not take over.
	if err := s.ResizeFrom(phone, 2, false, 34, 26); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(phone); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: false, Ack: 2}) {
		t.Fatalf("phone passive resize: ok=%v got=%+v", ok, got)
	}
	if len(*calls) != 1 {
		t.Fatalf("winch unexpectedly called on phone resize: %v", *calls)
	}

	// 5. Controller's own window resize still resizes PTY normally.
	if err := s.ResizeFrom(desktop, 2, false, 120, 32); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(desktop); !ok || got != (SizeNote{Cols: 120, Rows: 32, Own: true, Ack: 2}) {
		t.Fatalf("desktop own resize: ok=%v got=%+v", ok, got)
	}
	if got, ok := drainSize(phone); !ok || got != (SizeNote{Cols: 120, Rows: 32, Own: false, Ack: 2}) {
		t.Fatalf("phone follow desktop resize: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}, {120, 32}}) {
		t.Fatalf("winch calls after desktop resize: %v", *calls)
	}
}

func TestViewerTakeoverAndHandoverOnDisconnect(t *testing.T) {
	s, calls := newSizeTestSession(80, 24)

	desktop, _, _, _, _, _ := s.AttachAs("desktop", 0, false)
	drainSize(desktop)
	_ = s.ResizeFrom(desktop, 1, false, 111, 28)
	drainSize(desktop)

	desk2, _, _, _, _, _ := s.AttachAs("desk2", 0, false)
	drainSize(desk2)
	_ = s.ResizeFrom(desk2, 1, false, 75, 20)
	drainSize(desk2)

	phone, _, _, _, _, _ := s.AttachAs("phone", 0, false)
	drainSize(phone)
	_ = s.ResizeFrom(phone, 1, false, 30, 27)
	drainSize(phone)

	// Phone produces input / clicks "use this device's size" -> takes over.
	if err := s.ResizeFrom(phone, 2, true, 30, 27); err != nil {
		t.Fatal(err)
	}
	if got, ok := drainSize(phone); !ok || got != (SizeNote{Cols: 30, Rows: 27, Own: true, Ack: 2}) {
		t.Fatalf("phone takeover: ok=%v got=%+v", ok, got)
	}
	if got, ok := drainSize(desktop); !ok || got != (SizeNote{Cols: 30, Rows: 27, Own: false, Ack: 1}) {
		t.Fatalf("desktop notified of phone takeover: ok=%v got=%+v", ok, got)
	}
	if got, ok := drainSize(desk2); !ok || got != (SizeNote{Cols: 30, Rows: 27, Own: false, Ack: 1}) {
		t.Fatalf("desk2 notified of phone takeover: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}, {30, 27}}) {
		t.Fatalf("winch calls after phone takeover: %v", *calls)
	}

	// Phone disconnects -> control immediately returns to desktop (the most recent
	// previous controller, ahead of desk2 which never controlled or typed), and
	// PTY immediately resizes back to 111x28.
	s.Detach(phone)
	if s.sizeBy != "desktop" || s.cols != 111 || s.rows != 28 {
		t.Fatalf("after phone disconnect: sizeBy=%q %dx%d", s.sizeBy, s.cols, s.rows)
	}
	if got, ok := drainSize(desktop); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: true, Ack: 1}) {
		t.Fatalf("desktop handover note: ok=%v got=%+v", ok, got)
	}
	if got, ok := drainSize(desk2); !ok || got != (SizeNote{Cols: 111, Rows: 28, Own: false, Ack: 1}) {
		t.Fatalf("desk2 notified of handover: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}, {30, 27}, {111, 28}}) {
		t.Fatalf("winch calls after phone disconnect: %v", *calls)
	}

	// Desktop disconnects -> control hands over to the remaining viewer desk2 (75x20).
	s.Detach(desktop)
	if s.sizeBy != "desk2" || s.cols != 75 || s.rows != 20 {
		t.Fatalf("after desktop disconnect: sizeBy=%q %dx%d", s.sizeBy, s.cols, s.rows)
	}
	if got, ok := drainSize(desk2); !ok || got != (SizeNote{Cols: 75, Rows: 20, Own: true, Ack: 1}) {
		t.Fatalf("desk2 handover note: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}, {30, 27}, {111, 28}, {75, 20}}) {
		t.Fatalf("winch calls after desktop disconnect: %v", *calls)
	}
}

func TestViewerHandoverPrefersRecentInput(t *testing.T) {
	s, calls := newSizeTestSession(80, 24)

	a, _, _, _, _, _ := s.AttachAs("a", 0, false)
	drainSize(a)
	_ = s.ResizeFrom(a, 1, false, 111, 28)
	drainSize(a)

	b, _, _, _, _, _ := s.AttachAs("b", 0, false)
	drainSize(b)
	_ = s.ResizeFrom(b, 1, false, 90, 25)
	drainSize(b)

	// Viewer b had input more recently than a's initial control.
	s.NoteInput(b)

	c, _, _, _, _, _ := s.AttachAs("c", 0, false)
	drainSize(c)
	_ = s.ResizeFrom(c, 1, true, 40, 20)
	drainSize(a)
	drainSize(b)
	drainSize(c)

	// When c disconnects, b wins over a because b had more recent input.
	s.Detach(c)
	if s.sizeBy != "b" || s.cols != 90 || s.rows != 25 {
		t.Fatalf("expected handover to b (90x25), got %q (%dx%d)", s.sizeBy, s.cols, s.rows)
	}
	if got, ok := drainSize(b); !ok || got != (SizeNote{Cols: 90, Rows: 25, Own: true, Ack: 1}) {
		t.Fatalf("b handover note: ok=%v got=%+v", ok, got)
	}
	if (*calls)[len(*calls)-1] != ([2]int{90, 25}) {
		t.Fatalf("last winch call: %v", *calls)
	}
}

func TestViewerNoControllerGrantsNewViewerAndIgnoresWatchers(t *testing.T) {
	s, calls := newSizeTestSession(80, 24)
	s.Grant(42)

	a, _, _, _, _, _ := s.AttachAs("a", 0, false)
	drainSize(a)
	_ = s.ResizeFrom(a, 1, false, 111, 28)
	drainSize(a)

	w, _, _, _, _, err := s.AttachWatcher(42, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	drainSize(w)

	// Watcher cannot take control even with take=true.
	_ = s.ResizeFrom(w, 1, true, 50, 15)
	if s.sizeBy != "a" || s.cols != 111 || s.rows != 28 {
		t.Fatalf("watcher changed size: sizeBy=%q %dx%d", s.sizeBy, s.cols, s.rows)
	}

	// When owner viewer a disconnects, only watcher w remains -> sizeBy becomes "".
	s.Detach(a)
	if s.sizeBy != "" {
		t.Fatalf("expected empty sizeBy when only watcher remains, got %q", s.sizeBy)
	}

	// Next owner viewer opening with take=false becomes controller immediately.
	b, _, _, _, _, _ := s.AttachAs("b", 0, false)
	drainSize(b)
	_ = s.ResizeFrom(b, 1, false, 100, 30)
	if got, ok := drainSize(b); !ok || got != (SizeNote{Cols: 100, Rows: 30, Own: true, Ack: 1}) {
		t.Fatalf("new owner viewer when no controller: ok=%v got=%+v", ok, got)
	}
	if !reflect.DeepEqual(*calls, [][2]int{{111, 28}, {100, 30}}) {
		t.Fatalf("winch calls: %v", *calls)
	}
}

func TestLegacyResizeProtocolCompatibility(t *testing.T) {
	s, _ := newSizeTestSession(80, 24)

	a, _, _, _, _, _ := s.AttachAs("a", 0, false)
	drainSize(a)
	_ = s.ResizeFrom(a, 1, false, 111, 28)
	drainSize(a)

	// Legacy frontend opening with take=true still takes over as before.
	legacy, _, _, _, _, _ := s.AttachAs("legacy", 0, false)
	drainSize(legacy)
	if err := s.ResizeFrom(legacy, 1, true, 75, 20); err != nil {
		t.Fatal(err)
	}
	if s.sizeBy != "legacy" || s.cols != 75 || s.rows != 20 {
		t.Fatalf("legacy take=true failed: sizeBy=%q %dx%d", s.sizeBy, s.cols, s.rows)
	}

	// Session.Resize (no viewer) remains supported.
	if err := s.Resize(88, 26); err != nil {
		t.Fatal(err)
	}
	if s.sizeBy != "" || s.cols != 88 || s.rows != 26 {
		t.Fatalf("Session.Resize failed: sizeBy=%q %dx%d", s.sizeBy, s.cols, s.rows)
	}
}
