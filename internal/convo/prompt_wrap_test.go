package convo

import (
	"strings"
	"testing"
)

func TestBoxWrapRejectsShortLineJoin(t *testing.T) {
	// "make deploy" split after a line that stops well short of the edge is two
	// lines on screen, not one wrapped command.
	box := wrapBox{Lines: []string{"│ make", "│ deploy"}, Cols: 60}
	if boxWrapMatches(box, "make deploy") {
		t.Fatal("a short first line must not be read as a wrap")
	}
	if !boxWrapMatches(box, "make\ndeploy") {
		t.Fatal("two lines are a two-line command")
	}
}

// fullRow is "echo " padded with a's to exactly the content width of a
// "│ " box at cols columns (cols - 1 - 2 cells).
func fullRow(cols int) string {
	return "echo " + strings.Repeat("a", cols-3-len("echo "))
}

func TestBoxWrapBreakSpaceIsExact(t *testing.T) {
	row := fullRow(60)
	// 2.1.340 and later draw the space a wrap broke at at the start of the
	// next row.
	keep := wrapBox{Lines: []string{"│ " + row, "│  bbb"}, Cols: 60}
	if !boxWrapMatches(keep, row+" bbb") {
		t.Fatal("a full row and the next word after its space is a wrap")
	}
	if boxWrapMatches(keep, row+"\nbbb") {
		t.Fatal("a real newline is not drawn with a leading space")
	}
	if boxWrapMatches(keep, row+" bbq") {
		t.Fatal("a changed character must not match")
	}
	// Two spaces at the break draw the same in 2.1.334 (the row is full, so
	// the next row starts with a space that is not drawn), so only three or
	// more spaces are told apart.
	if boxWrapMatches(keep, row+"   bbb") {
		t.Fatal("three spaces are drawn differently from one")
	}
	// One cell short of the edge, the next word would have fitted after the
	// space only if it were shorter: "b" fits, so a row ending there is no wrap.
	short := wrapBox{Lines: []string{"│ " + row[:len(row)-2], "│  b"}, Cols: 60}
	if boxWrapMatches(short, row[:len(row)-2]+" b") {
		t.Fatal("a word that fits on the row must not be drawn on the next one")
	}
}

func TestBoxWrapTabsAreExact(t *testing.T) {
	box := wrapBox{Lines: []string{"│ printf 'a       b'"}, Cols: 60}
	if !boxWrapMatches(box, "printf 'a\tb'") {
		t.Fatal("a tab is drawn up to the next multiple of 8 cells")
	}
	two := wrapBox{Lines: []string{"│ printf 'a  b'"}, Cols: 60}
	if boxWrapMatches(two, "printf 'a\tb'") {
		t.Fatal("a tab drawn as two spaces is not that tab")
	}
}

func TestBoxWrapClippedShowsTheEnd(t *testing.T) {
	want := "echo one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen"
	rows := wrapRows(want, 21, wrapKeep)
	if len(rows) < 4 {
		t.Fatalf("expected several rows, got %q", rows)
	}
	box := func(rs []string) wrapBox {
		var ls []string
		for _, r := range rs {
			ls = append(ls, "│ "+r)
		}
		return wrapBox{Lines: ls, Cols: 24, TopClipped: true}
	}
	if !boxWrapMatches(box(rows[len(rows)-3:]), want) {
		t.Fatal("the last rows of a box whose start scrolled off must match")
	}
	if boxWrapMatches(box(rows[1:3]), want) {
		t.Fatal("rows from the middle of the drawing are not its end")
	}
}

func TestWrappedRunNeedsExactWidth(t *testing.T) {
	lines := []string{"│ /srv/app/very/long/directory/na", "│ me/config.yaml"}
	want := []string{"/srv/app/very/long/directory/name/config.yaml"}
	edge := wrapWidth(lines[0]) + 1 // the row reaches the screen's last cell but one
	if wrappedRunMatches(lines, 0, wrapKindText, "", want) {
		t.Fatal("without the screen width two lines must not be joined")
	}
	if wrappedRunMatches(lines, 120, wrapKindText, "", want) {
		t.Fatal("a line far short of a 120-column box is not a wrap")
	}
	if wrappedRunMatches(lines, edge+2, wrapKindText, "", want) {
		t.Fatal("a line two cells short of the edge is not a wrap")
	}
	if !wrappedRunMatches(lines, edge, wrapKindText, "", want) {
		t.Fatal("a full-width first line is a mid-word wrap")
	}
}

func TestReadWrapperOnlyForRead(t *testing.T) {
	path := "/home/alice/work/docs/a-rather-long-directory-name/and-a-long-file-name.md"
	drawn := "Read(" + path + ")"
	cols := 40
	rows := wrapRows(drawn, cols-2, wrapTrim)
	var lines []string
	for _, r := range rows {
		lines = append(lines, " "+r)
	}
	read := &PromptSemantic{ToolName: "Read", BoxLines: lines, ScreenCols: cols}
	if !filePromptMatchesPath(path, "/srv", read) {
		t.Fatal("a Read prompt draws its path as Read(<path>)")
	}
	write := &PromptSemantic{ToolName: "Write", BoxLines: lines, ScreenCols: cols}
	if filePromptMatchesPath(path, "/srv", write) {
		t.Fatal("only the Read prompt may be matched through Read(<path>)")
	}
}

func TestFilePromptTruncatedTail(t *testing.T) {
	want := "/home/alice/work/docs/very/long/path/configuration-reference.md"
	line := " …ong/path/configuration-reference.md"
	cols := wrapWidth(line) + 1 // the cut line fills its row
	at := func(l string, c int) *PromptSemantic {
		return &PromptSemantic{RawSubjectLines: []string{strings.TrimSpace(l)}, SubjectScreenLines: []string{l}, ScreenCols: c}
	}
	if !filePromptMatchesPath(want, "/home/alice/work", at(line, cols)) {
		t.Fatal("a cut-off path filling its row, whose tail is the real path, must match")
	}
	if filePromptMatchesPath(want, "/home/alice/work", at(line, 0)) {
		t.Fatal("without the screen width a cut cannot be told from a short path")
	}
	if filePromptMatchesPath(want, "/home/alice/work", at(line, cols+10)) {
		t.Fatal("Claude Code cuts a path only to fit its row: a short cut line is not one")
	}
	short := " …/a.md"
	if filePromptMatchesPath("/etc/x/a.md", "/home/alice/work", at(short, wrapWidth(short)+1)) {
		t.Fatal("a tail of a few characters says too little to match")
	}
	other := " …ong/path/configuration-referencf.md"
	if filePromptMatchesPath(want, "/home/alice/work", at(other, cols)) {
		t.Fatal("a different tail must not match")
	}
}

func TestFilePromptParentRelative(t *testing.T) {
	sem := &PromptSemantic{RawSubjectLines: []string{"│ ../outside/notes.md"}}
	if !filePromptMatchesPath("/home/alice/outside/notes.md", "/home/alice/work", sem) {
		t.Fatal("a path shown relative to the working directory with ../ must match")
	}
	if filePromptMatchesPath("/home/alice/elsewhere/notes.md", "/home/alice/work", sem) {
		t.Fatal("a different file must not match")
	}
}

// A box cut at the top that starts on a blank row shows that blank line: a
// command without it is not the one drawn, even if the rest is a whole command.
func TestClippedBoxKeepsItsLeadingBlankRow(t *testing.T) {
	box := wrapBox{Lines: []string{"│", "│ echo hello", "│ printf 'done\\n'"}, Cols: 44, TopClipped: true, HiddenAbove: 5, Version: "2.1.345"}
	if boxWrapMatches(box, "echo hello\nprintf 'done\\n'") {
		t.Fatal("a command without the shown blank line matches the cut box")
	}
	if !boxWrapMatches(box, "a\nb\nc\nd\ne\n\necho hello\nprintf 'done\\n'") {
		t.Fatal("the command with the blank line does not match the cut box")
	}
}
