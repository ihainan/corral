package convo

import "strings"

// UnwrapScreen reconstructs the rows of visible (the screen as shown, row by
// row) with terminal soft-wrapped rows rejoined according to joined (the same
// buffer unwrapped by the terminal: tmux `capture-pane -J` or herdr
// `recent-unwrapped`). Real newlines remain intact.
//
// From the bottom up, each line of joined is matched to the contiguous screen
// rows it was wrapped into (accounting for spaces lost at row ends); top rows
// that are the tail of a line begun above the viewport are kept as shown.
// Returns (visible, false) if any line does not align.
func UnwrapScreen(visible, joined string) (string, bool) {
	rows := unwrapScreenLines(visible)
	lines := unwrapScreenLines(joined)
	if len(rows) == 0 {
		return visible, false
	}
	out := make([]string, 0, len(rows))
	i, j := len(rows)-1, len(lines)-1
	for i >= 0 {
		if j < 0 {
			return visible, false
		}
		k := unwrapRowsOf(lines[j], rows[:i+1])
		switch {
		case k > 0:
			out = append(out, lines[j])
			i -= k
			j--
		case unwrapEndsLine(lines[j], rows[:i+1]):
			for r := i; r >= 0; r-- {
				out = append(out, rows[r])
			}
			i = -1
		default:
			return visible, false
		}
	}
	for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
		out[l], out[r] = out[r], out[l]
	}
	return strings.Join(out, "\n"), true
}

func unwrapRowsOf(line string, rows []string) int {
	for k := 1; k <= len(rows) && k <= 400; k++ {
		if unwrapCutInto(line, rows[len(rows)-k:]) {
			return k
		}
	}
	return 0
}

func unwrapCutInto(line string, rows []string) bool {
	if len(rows) > 1 {
		for _, r := range rows {
			if r == "" {
				return false
			}
		}
	}
	pos := 0
	for n, r := range rows {
		if n > 0 {
			for pos < len(line) && line[pos] == ' ' && !strings.HasPrefix(line[pos:], r) {
				pos++
			}
		}
		if !strings.HasPrefix(line[pos:], r) {
			return false
		}
		pos += len(r)
	}
	return pos == len(line)
}

func unwrapEndsLine(line string, rows []string) bool {
	pos := len(line)
	for n := len(rows) - 1; n >= 0; n-- {
		r := rows[n]
		if r == "" || !strings.HasSuffix(line[:pos], r) {
			return false
		}
		pos -= len(r)
		if n > 0 {
			for pos > 0 && line[pos-1] == ' ' && !strings.HasSuffix(line[:pos], rows[n-1]) {
				pos--
			}
		}
	}
	return true
}

func unwrapScreenLines(text string) []string {
	ls := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for k := range ls {
		ls[k] = strings.TrimRight(ls[k], " \t")
	}
	for len(ls) > 0 && ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}
