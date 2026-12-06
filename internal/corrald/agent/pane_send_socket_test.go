package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A gated run talks to the tmux server its request names (r.tmux, bound by
// WithSocket); the sender's shared executor (r.ps.tmux) is the default
// server. A key or screen read through the shared one would reach another
// server's pane of the same id.
func TestGatedRunUsesItsOwnTmuxServer(t *testing.T) {
	files, err := filepath.Glob("pane_send*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "r.ps.tmux.") {
				t.Errorf("%s:%d: a gated run uses the shared tmux executor: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
