package web

import "github.com/ihainan/corral/internal/convo"

// A screen the terminal wrapped again on a resize, before the program drew
// it anew, has a line's words cut in two, the rest at the next row's start:
// a choice of Claude Code's then read as no choice at all, and its prompt
// as none (10-31). What is shown is the screen with such rows joined again;
// what an answer is checked against stays the screen as shown (its digest:
// the host reads it so too).

// unwrapMax: how much of the joined read is gone by (its end): the screen
// is at its end, and herdr's goes back further.
const unwrapMax = 256 << 10

// unwrapScreen delegates to convo.UnwrapScreen so gateway and corrald share
// identical terminal soft-wrap restoration.
func unwrapScreen(visible, joined string) (string, bool) {
	return convo.UnwrapScreen(visible, joined)
}
