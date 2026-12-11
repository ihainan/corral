package convo

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// Claude Code draws a prompt's command, path, URL, query or question inside
// its own box and word-wraps it there with real line breaks, so a long value
// comes back from the screen split over several lines that tmux cannot join.
// The lines are matched by redrawing the value the way Claude Code does and
// comparing row by row: every row must be exactly the row Claude Code would
// draw, so a box can only stand for the value it was drawn from (up to the
// whitespace Claude Code itself does not show).
//
// Three wrap rules have been measured on real screens (2.1.334 to 2.1.345,
// widths 44 to 140):
//
//   - wrapKeep, Bash boxes from about 2.1.340: words are split at single
//     spaces; a space goes on the current row unless the word after it would
//     not fit (or the row is full), in which case the new row starts with that
//     space. A word wider than a row starts on the current row when there is
//     room after the space and is broken at the row's edge.
//   - wrapAnsi, Bash boxes before that: wrap-ansi with trim off and hard
//     wrapping. A space stays at the end of the row when the next word moves
//     down; a row that is already full starts the next row with the space,
//     which counts toward that row's width but is not drawn.
//   - wrapTrim, question and search text: wrap-ansi with trim on and hard
//     wrapping, so spaces at a break are dropped.
//
// Tabs are drawn as spaces up to the next multiple of 8 cells of the value's
// own line, and rows are as wide as the screen less one cell less the box's
// margin or gutter (a question box before 2.1.340 uses the full width).

type wrapRule int

const (
	wrapKeep wrapRule = iota
	wrapAnsi
	wrapTrim
)

// wrapKind is what a value is, which decides the rules and widths it can be
// drawn with.
type wrapKind int

const (
	wrapKindCommand wrapKind = iota // a Bash command in its box
	wrapKindText                    // a path, URL, query or question
)

// rules are the wrap rules Claude Code version draws a value of this kind
// with: both of a kind's rules when the version is unknown or between the
// builds that were measured.
func (k wrapKind) rules(version string) []wrapRule {
	era := claudeWrapEra(version)
	if k == wrapKindCommand {
		switch era {
		case wrapEraOld:
			return []wrapRule{wrapAnsi}
		case wrapEraNew:
			return []wrapRule{wrapKeep}
		}
		return []wrapRule{wrapKeep, wrapAnsi}
	}
	return []wrapRule{wrapTrim, wrapAnsi}
}

type wrapEra int

const (
	wrapEraUnknown wrapEra = iota
	wrapEraOld             // 2.1.334 and before: wrap-ansi for commands
	wrapEraNew             // 2.1.341 and after: word-keep wrapping for commands
)

// claudeWrapEra places a Claude Code version ("2.1.345") among the builds
// whose wrapping was measured. Builds between 2.1.334 and 2.1.341 were not
// seen, so they get both rules.
func claudeWrapEra(version string) wrapEra {
	v := strings.TrimSpace(version)
	if v == "" {
		return wrapEraUnknown
	}
	var a, b, c int
	if n, _ := fmt.Sscanf(v, "%d.%d.%d", &a, &b, &c); n != 3 {
		return wrapEraUnknown
	}
	key := a*1_000_000 + b*1_000 + c
	switch {
	case key <= 2_001_334:
		return wrapEraOld
	case key >= 2_001_341:
		return wrapEraNew
	}
	return wrapEraUnknown
}

// rowWidths are the row widths a value with this margin may be drawn at.
func (k wrapKind) rowWidths(cols, margin int) []int {
	if k == wrapKindCommand {
		return []int{cols - 1 - margin}
	}
	return []int{cols - 1 - margin, cols - margin}
}

// wrapClippedMinCover is how many non-space characters of the value a box
// whose start scrolled off must still show.
const wrapClippedMinCover = 12

// wrapRuneWidth is the cells Claude Code counts for r (string-width rules:
// combining marks and joiners are zero, East Asian wide characters and
// emoji are two).
func wrapRuneWidth(r rune) int {
	if r == 0x200D || (r >= 0xFE00 && r <= 0xFE0F) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
		return 0
	}
	if wrapEmojiWide(r) {
		return 2
	}
	return devinRuneWidth(r)
}

// wrapEmojiWide reports the emoji below U+10000 that are drawn two cells wide.
func wrapEmojiWide(r rune) bool {
	switch {
	case r == 0x231A, r == 0x231B, r >= 0x23E9 && r <= 0x23EC, r == 0x23F0, r == 0x23F3,
		r == 0x25FD, r == 0x25FE, r == 0x2614, r == 0x2615, r >= 0x2648 && r <= 0x2653,
		r == 0x267F, r == 0x2693, r == 0x26A1, r == 0x26AA, r == 0x26AB, r == 0x26BD,
		r == 0x26BE, r == 0x26C4, r == 0x26C5, r == 0x26CE, r == 0x26D4, r == 0x26EA,
		r == 0x26F2, r == 0x26F3, r == 0x26F5, r == 0x26FA, r == 0x26FD, r == 0x2705,
		r == 0x270A, r == 0x270B, r == 0x2728, r == 0x274C, r == 0x274E,
		r >= 0x2753 && r <= 0x2755, r == 0x2757, r >= 0x2795 && r <= 0x2797,
		r == 0x27B0, r == 0x27BF, r == 0x2B1B, r == 0x2B1C, r == 0x2B50, r == 0x2B55:
		return true
	}
	return false
}

// wrapUncertain reports characters whose width Claude Code and the terminal
// may count differently (flags, joined emoji, skin tones, zero-width spaces
// and the like). Where a value holding one breaks across rows, the break
// cannot be redrawn reliably, so it is not matched.
func wrapUncertain(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F, r >= 0x2028 && r <= 0x202E, r >= 0x2060 && r <= 0x2064,
		r == 0xFEFF, r == 0x200D, r >= 0xFE00 && r <= 0xFE0F, r == 0x20E3,
		r >= 0x1F1E6 && r <= 0x1F1FF, r >= 0x1F3FB && r <= 0x1F3FF,
		r >= 0xE0000 && r <= 0xE007F, r >= 0xE0100 && r <= 0xE01EF:
		return true
	}
	return unicode.Is(unicode.Cf, r)
}

func wrapHasUncertain(s string) bool {
	for _, r := range s {
		if wrapUncertain(r) {
			return true
		}
	}
	return false
}

func wrapWidth(s string) int {
	w := 0
	for _, r := range s {
		w += wrapRuneWidth(r)
	}
	return w
}

// wrapExpandTabs draws each tab of one value line as spaces up to the next
// multiple of 8 cells.
func wrapExpandTabs(line string) string {
	if !strings.Contains(line, "\t") {
		return line
	}
	var b strings.Builder
	col := 0
	for _, r := range line {
		if r == '\t' {
			n := 8 - col%8
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		}
		b.WriteRune(r)
		col += wrapRuneWidth(r)
	}
	return b.String()
}

// wrapRows is want as Claude Code draws it in rows of limit cells under rule,
// with trailing spaces of each row trimmed (the screen does not keep them).
func wrapRows(want string, limit int, rule wrapRule) []string {
	if limit < 2 {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(want, "\r\n", "\n"), "\n") {
		line = wrapExpandTabs(line)
		var rows []string
		switch rule {
		case wrapKeep:
			rows = wrapLineKeep(line, limit)
		case wrapAnsi:
			rows = wrapLineAnsi(line, limit, false)
		default:
			rows = wrapLineAnsi(line, limit, true)
		}
		for _, r := range rows {
			out = append(out, strings.TrimRight(r, " "))
		}
	}
	return out
}

// wrapHard appends word to rows, breaking it at the row's edge; a character
// that does not fit in what is left of the row starts the next one.
func wrapHard(rows []string, word string, limit int) []string {
	w := wrapWidth(rows[len(rows)-1])
	for _, r := range word {
		cw := wrapRuneWidth(r)
		if w+cw > limit && w > 0 {
			rows = append(rows, "")
			w = 0
		}
		rows[len(rows)-1] += string(r)
		w += cw
	}
	return rows
}

func wrapLineKeep(line string, limit int) []string {
	rows := []string{""}
	for i, word := range strings.Split(line, " ") {
		ww := wrapWidth(word)
		if i > 0 {
			rl := wrapWidth(rows[len(rows)-1])
			startsHere := ww > 0 && ww+1 > limit && rl+1 < limit
			if rl+1+ww > limit && !startsHere {
				rows = append(rows, " ")
			} else {
				rows[len(rows)-1] += " "
			}
		}
		if wrapWidth(rows[len(rows)-1])+ww > limit {
			rows = wrapHard(rows, word, limit)
		} else {
			rows[len(rows)-1] += word
		}
	}
	return rows
}

// wrapLineAnsi is wrap-ansi's word wrap with hard wrapping, trim on or off.
func wrapLineAnsi(line string, limit int, trim bool) []string {
	words := strings.Split(line, " ")
	rows := []string{""}
	hidden := map[int]bool{} // rows that start with a space that is not drawn
	for i, word := range words {
		if trim {
			rows[len(rows)-1] = strings.TrimLeft(rows[len(rows)-1], " ")
		}
		rl := wrapWidth(rows[len(rows)-1])
		if i > 0 {
			if rl >= limit && !trim {
				rows = append(rows, "")
				rl = 0
				hidden[len(rows)-1] = true
			}
			if rl > 0 || !trim {
				rows[len(rows)-1] += " "
				rl++
			}
		}
		ww := wrapWidth(word)
		if ww > limit {
			remaining := limit - rl
			breaksHere := 1 + (ww-remaining-1)/limit
			breaksNext := (ww - 1) / limit
			if breaksNext < breaksHere {
				rows = append(rows, "")
			}
			rows = wrapAnsiWord(rows, word, limit)
			continue
		}
		if rl+ww > limit && rl > 0 && ww > 0 {
			rows = append(rows, "")
		}
		rows[len(rows)-1] += word
	}
	for k := range rows {
		if hidden[k] {
			rows[k] = strings.TrimPrefix(rows[k], " ")
		}
		if trim {
			rows[k] = strings.TrimRight(rows[k], " ")
		}
	}
	return rows
}

// wrapAnsiWord is wrap-ansi's wrapWord: fill the row, then start new ones.
func wrapAnsiWord(rows []string, word string, limit int) []string {
	visible := wrapWidth(rows[len(rows)-1])
	runes := []rune(word)
	for i, r := range runes {
		cw := wrapRuneWidth(r)
		if visible+cw <= limit {
			rows[len(rows)-1] += string(r)
		} else {
			rows = append(rows, string(r))
			visible = 0
		}
		visible += cw
		if visible == limit && i < len(runes)-1 {
			rows = append(rows, "")
			visible = 0
		}
	}
	if visible == 0 && rows[len(rows)-1] != "" && len(rows) > 1 {
		last := rows[len(rows)-1]
		rows = rows[:len(rows)-1]
		rows[len(rows)-1] += last
	}
	return rows
}

// wrapLineMargin splits a drawn line into its margin (a "│" gutter with the
// space after it, or leading spaces) and its content. gutter tells which.
func wrapLineMargin(line string) (cells int, content string, gutter bool) {
	if loc := semGutterRe.FindStringIndex(line); loc != nil {
		return wrapWidth(line[:loc[1]]), line[loc[1]:], true
	}
	n := len(line) - len(strings.TrimLeft(line, " "))
	return n, line[n:], false
}

// wrapBlankLine reports a line with nothing drawn on it, or only a box's
// "│" gutter (a blank row inside a box that has one).
func wrapBlankLine(l string) bool {
	t := strings.TrimSpace(l)
	return t == "" || t == "│"
}

// wrapEmptyLine reports a line with nothing drawn on it at all.
func wrapEmptyLine(l string) bool {
	return strings.TrimSpace(l) == ""
}

// wrapContent strips the margin of lines, which must all share the first
// non-blank line's margin. Blank lines are kept as empty rows. In a box
// without a "│" gutter a lone "│" is part of the value, not a blank row.
func wrapContent(lines []string) (content []string, margin int, ok bool) {
	first := -1
	var gutter bool
	// The margin comes from the first row with something on it. A box cut
	// at the top can start on a blank "│" row, which says only that the box
	// has a gutter; a "│" above a row without one is part of the value.
	for i, l := range lines {
		if wrapBlankLine(l) {
			continue
		}
		if m, _, g := wrapLineMargin(strings.TrimRight(l, " \t")); g {
			first, margin, gutter = i, m, true
		}
		break
	}
	if first < 0 {
		for i, l := range lines {
			if !wrapEmptyLine(l) {
				first = i
				margin, _, gutter = wrapLineMargin(strings.TrimRight(l, " \t"))
				break
			}
		}
	}
	if first < 0 {
		return nil, 0, false
	}
	blank := func(l string) bool {
		if gutter {
			return wrapBlankLine(l)
		}
		return wrapEmptyLine(l)
	}
	if blank(lines[first]) {
		return nil, 0, false
	}
	content = make([]string, len(lines))
	for i, l := range lines {
		if blank(l) {
			continue
		}
		l = strings.TrimRight(l, " \t")
		m, c, g := wrapLineMargin(l)
		if g != gutter {
			return nil, 0, false
		}
		if gutter {
			if m != margin {
				return nil, 0, false
			}
			content[i] = c
			continue
		}
		if m < margin {
			return nil, 0, false
		}
		content[i] = l[margin:]
	}
	return content, margin, true
}

func wrapTrimBlankRows(rows []string) []string {
	for len(rows) > 0 && rows[0] == "" {
		rows = rows[1:]
	}
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	return rows
}

func wrapTrimTrailingBlankRows(rows []string) []string {
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	return rows
}

func wrapRowsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// wrapBox is one box of a prompt as drawn on the screen.
type wrapBox struct {
	Lines      []string // the box's lines as drawn, gutter and margin included, blank lines kept
	Cols       int      // terminal width (the width of the prompt's rules); 0 when unknown
	TopClipped bool     // the start of the box scrolled off the top of the pane
	// HiddenAbove is N of the prompt's "↑ N more lines", 0 when not shown.
	HiddenAbove int
	Version     string // Claude Code version that drew the box; "" when unknown
}

// wrapClippedMaxHeader is how many lines of a prompt's header (its title,
// tool line, description and rules) "↑ N more lines" may count on top of the
// hidden rows of the value.
const wrapClippedMaxHeader = 8

// boxWrapMatches reports whether box is exactly want, a Bash command, as
// Claude Code draws it. With the start of the box scrolled off, the visible
// rows must be the last rows of the drawing.
func boxWrapMatches(box wrapBox, want string) bool {
	if box.Cols <= 0 || strings.TrimSpace(want) == "" {
		return false
	}
	content, margin, ok := wrapContent(box.Lines)
	if !ok {
		return false
	}
	// With the top scrolled off, a blank first row is a row of the command
	// (the line after a "break"), not padding: it is compared and counted.
	// Only with the whole command in view is it the space above it.
	whole := wrapTrimBlankRows(content)
	if len(whole) == 0 {
		return false
	}
	if box.TopClipped {
		content = wrapTrimTrailingBlankRows(content)
	} else {
		content = whole
	}
	k := wrapKindCommand
	for _, rule := range k.rules(box.Version) {
		for _, limit := range k.rowWidths(box.Cols, margin) {
			rows := wrapTrimBlankRows(wrapRows(want, limit, rule))
			if len(rows) > 1 && wrapHasUncertain(want) {
				continue
			}
			if !box.TopClipped {
				if wrapRowsEqual(rows, content) {
					return true
				}
				continue
			}
			if len(content) > len(rows) || !wrapRowsEqual(rows[len(rows)-len(content):], content) {
				continue
			}
			// "↑ N more lines" counts the prompt's lines above the screen:
			// the hidden rows of the value and at most the prompt's header.
			if hidden := len(rows) - len(content); box.HiddenAbove > 0 && (hidden > box.HiddenAbove || box.HiddenAbove-hidden > wrapClippedMaxHeader) {
				continue
			}
			cover := 0
			for _, c := range content {
				cover += wrapNonSpace(c)
			}
			if cover >= wrapClippedMinCover || cover >= wrapNonSpace(want) {
				return true
			}
		}
	}
	return false
}

// wrappedRunMatches reports whether some run of consecutive lines is exactly
// one of wants (each one line) as Claude Code draws a value of kind, and
// nothing else: the run must be the whole block it sits in, so a value
// cannot match the first rows of a longer one or one row of something else.
// Without the screen width nothing can be redrawn, so only a value shown
// whole on one line matches.
func wrappedRunMatches(lines []string, cols int, kind wrapKind, version string, wants []string) bool {
	for i := range lines {
		for _, w := range wants {
			if wrappedRunAt(lines, i, cols, kind, version, w, false) {
				return true
			}
		}
	}
	return false
}

// wrappedRunAt reports whether the block starting at lines[start] is
// exactly want as Claude Code draws a value of kind. fields is set for a
// value drawn as a labelled field of a WebFetch box (see wrapRunBounded).
func wrappedRunAt(lines []string, start, cols int, kind wrapKind, version, want string, fields bool) bool {
	w := strings.TrimSpace(want)
	if start < 0 || start >= len(lines) || wrapBlankLine(lines[start]) || w == "" || strings.Contains(w, "\n") {
		return false
	}
	margin, c, _ := wrapLineMargin(strings.TrimRight(lines[start], " \t"))
	if cols <= 0 {
		return c == w && wrapRunBounded(lines, start, start+1, fields)
	}
	for _, rule := range kind.rules(version) {
		for _, limit := range kind.rowWidths(cols, margin) {
			rows := wrapTrimBlankRows(wrapRows(w, limit, rule))
			if len(rows) == 0 || start+len(rows) > len(lines) || (len(rows) > 1 && wrapHasUncertain(w)) {
				continue
			}
			content, m, ok := wrapContent(lines[start : start+len(rows)])
			if ok && m == margin && wrapRowsEqual(rows, content) && wrapRunBounded(lines, start, start+len(rows), fields) {
				return true
			}
		}
	}
	return false
}

// labelledRunAt reports a value drawn under its label, the label alone on
// lines[at] ("│ url:") and the value's rows below it.
func labelledRunAt(lines []string, at, cols int, version, label, want string) bool {
	if at < 0 || at+1 >= len(lines) {
		return false
	}
	_, c, _ := wrapLineMargin(strings.TrimRight(lines[at], " \t"))
	return strings.TrimSpace(c) == label && wrappedRunAt(lines, at+1, cols, wrapKindText, version, want, true)
}

// wrapLabelRe is a label drawn alone on the row above its value ("url:").
var wrapLabelRe = regexp.MustCompile(`^[a-z][a-z_ ]*:$`)

// wrapRunBounded reports whether lines[from:to] is a whole block: the lines
// around it are blank or drawn with another margin. A line with the same
// margin next to the run would be more of the same text. With fields (a
// WebFetch box, whose fields share one margin) a label alone on the row above
// ("url:") and the next field below ("prompt: …") end the run too; for any
// other value such rows are more of it (a path's second row can start
// "prompt:").
func wrapRunBounded(lines []string, from, to int, fields bool) bool {
	margin, _, gutter := wrapLineMargin(strings.TrimRight(lines[from], " \t"))
	same := func(l string) bool {
		if wrapEmptyLine(l) || (gutter && wrapBlankLine(l)) {
			return false
		}
		m, _, g := wrapLineMargin(strings.TrimRight(l, " \t"))
		if g != gutter {
			return false
		}
		if gutter {
			return m == margin
		}
		return m >= margin
	}
	if from > 0 && same(lines[from-1]) {
		_, c, _ := wrapLineMargin(strings.TrimRight(lines[from-1], " \t"))
		if !fields || !wrapLabelRe.MatchString(strings.TrimSpace(c)) {
			return false
		}
	}
	if to < len(lines) && same(lines[to]) {
		_, c, _ := wrapLineMargin(strings.TrimRight(lines[to], " \t"))
		if !fields || !wrapFieldRe.MatchString(c) {
			return false
		}
	}
	return true
}

// wrapFieldRe is a line that starts the next labelled field of a box: the
// only one Claude Code draws under another value is WebFetch's "prompt:"
// under its URL ("prompt: …", or "prompt:" alone when its text starts on the
// row below). Any other "word:" row is more of the value: a URL's row that
// happens to start "data:" is not the end of the URL.
var wrapFieldRe = regexp.MustCompile(`^prompt:( |$)`)

// wrapNonSpace counts the characters of s that are not spaces or tabs.
func wrapNonSpace(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' && r != '\t' {
			n++
		}
	}
	return n
}

// boxBodyLines is the box's content with its gutter or margin stripped and
// blank lines inside it kept, for comparing an unwrapped command line by line.
func boxBodyLines(lines []string) []string {
	content, _, ok := wrapContent(lines)
	if !ok {
		return nil
	}
	return wrapTrimBlankRows(content)
}

// boxHasBlankRow reports a blank row between rows of content.
func boxHasBlankRow(rows []string) bool {
	for _, r := range rows {
		if r == "" {
			return true
		}
	}
	return false
}

// promptValueLines is every line of a prompt that can carry the tool's value:
// the subject lines above the box and the box lines themselves.
func promptValueLines(sem *PromptSemantic) [][]string {
	var out [][]string
	if len(sem.SubjectScreenLines) > 0 {
		out = append(out, sem.SubjectScreenLines)
	} else if len(sem.RawSubjectLines) > 0 {
		out = append(out, sem.RawSubjectLines)
	} else if sem.Subject != "" {
		out = append(out, strings.Split(sem.Subject, "\n"))
	}
	if len(sem.BoxLines) > 0 {
		out = append(out, sem.BoxLines)
	}
	return out
}
