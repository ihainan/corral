//go:build linux

package agent

import (
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/testutil"
)

func TestScreenFixturesScreenHelpers(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := testutil.LoadScreenFixtures(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) < 40 {
		t.Fatalf("expected >= 40 fixtures, got %d", len(fixtures))
	}

	for _, fx := range fixtures {
		t.Run(fx.ID, func(t *testing.T) {
			if fx.ShouldSkip("screen_helpers") {
				return
			}
			lines := strings.Split(fx.Text, "\n")
			top, end, ok := askDialogBounds(lines)
			wantBounded := fx.Expect.Kind == "review" || fx.Expect.Kind == "question"
			if ok != wantBounded {
				t.Fatalf("screen_helpers askDialogBounds = (%d, %d, %v), want ok=%v for kind=%s", top, end, ok, wantBounded, fx.Expect.Kind)
			}
			if ok && (top < 0 || end < top || end >= len(lines)) {
				t.Fatalf("screen_helpers invalid bounds (%d, %d) for %d lines", top, end, len(lines))
			}
		})
	}
}
