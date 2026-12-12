package web

import "testing"

func TestStripShellCommentLines(t *testing.T) {
	in := "a=1\n  # note with it'\\''s quote\nb=2 # trailing stays\n  while read l; do :; done <<EOT\n# body line\nEOT\n# gone\nawk '{ print }\n    # awk comment\n  '\n"
	want := "a=1\nb=2 # trailing stays\n  while read l; do :; done <<EOT\n# body line\nEOT\nawk '{ print }\n  '\n"
	if got := stripShellCommentLines(in); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
