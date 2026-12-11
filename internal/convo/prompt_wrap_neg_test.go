package convo

import (
	"strings"
	"testing"
)

// Each case is a screen a looser check once accepted for a different value.

func gutterRows(rows []string) []string {
	var ls []string
	for _, r := range rows {
		ls = append(ls, "│ "+r)
	}
	return ls
}

func TestWrappedRunNotPartOfALongerValue(t *testing.T) {
	long := "/srv/app/very/long/directory/name/config.yaml.backup-before-the-upgrade"
	cols := 24
	rows := wrapRows(long, cols-1-2, wrapTrim)
	if len(rows) < 3 {
		t.Fatalf("want several rows, got %q", rows)
	}
	lines := gutterRows(rows)
	if !wrappedRunMatches(lines, cols, wrapKindText, "", []string{long}) {
		t.Fatal("the whole value must match")
	}
	head := strings.Join(rows[:2], "")
	if wrappedRunMatches(lines, cols, wrapKindText, "", []string{head}) {
		t.Fatal("the first rows of a longer value are not a value of their own")
	}
	if wrappedRunMatches(lines, 0, wrapKindText, "", []string{rows[0]}) {
		t.Fatal("without the width, one row of a longer value must not match")
	}
}

func TestURLOnlyInItsOwnField(t *testing.T) {
	url := "https://example.com/docs/notifications"
	// The URL as the continuation of the prompt field, not the url field.
	sem := &PromptSemantic{ToolName: "WebFetch", ScreenCols: 90, SubjectScreenLines: []string{
		"  url: https://example.com/",
		"  prompt: Summarize the page and compare it with",
		"  " + url,
	}}
	if singleValuePromptMatches(url, "url:", sem) {
		t.Fatal("a URL in the prompt text is not the URL being fetched")
	}
	sem.SubjectScreenLines[0] = "  url: " + url
	if !singleValuePromptMatches(url, "url:", sem) {
		t.Fatal("the url field must match")
	}
}

func TestWebSearchSpacesAreExact(t *testing.T) {
	sem := &PromptSemantic{ToolName: "WebSearch", ScreenCols: 90, SubjectScreenLines: []string{`  Web Search("bark  push")`}}
	if !singleValuePromptMatches("bark  push", "query:", sem) {
		t.Fatal("the query as drawn must match")
	}
	if singleValuePromptMatches("bark push", "query:", sem) {
		t.Fatal("a query with one space is not one with two")
	}
	if singleValuePromptMatches(" bark  push", "query:", sem) {
		t.Fatal("a leading space changes the query")
	}
}

func TestQuestionPathIsBounded(t *testing.T) {
	if containsBoundedPath("Do you want to create /srv/a.yaml:backup?", "/srv/a.yaml") {
		t.Fatal("/srv/a.yaml:backup is not /srv/a.yaml")
	}
	if !containsBoundedPath("Do you want to create /srv/a.yaml?", "/srv/a.yaml") {
		t.Fatal("the path before the question mark must match")
	}
	if containsBoundedPath("Do you want to create x/srv/a.yaml?", "/srv/a.yaml") {
		t.Fatal("a path inside another is not that path")
	}
}

func TestBoxWrapRuleFollowsVersion(t *testing.T) {
	row := fullRow(60)
	keep := wrapBox{Lines: []string{"│ " + row, "│  bbb"}, Cols: 60}
	want := row + " bbb"
	keep.Version = "2.1.345"
	if !boxWrapMatches(keep, want) {
		t.Fatal("2.1.345 draws the break space at the start of the next row")
	}
	keep.Version = "2.1.334"
	if boxWrapMatches(keep, want) {
		t.Fatal("2.1.334 never draws a row like that, so it is not this command")
	}
}

func TestUncertainWidthNeverWrapped(t *testing.T) {
	want := "echo 🇯🇵 " + strings.Repeat("a", 80)
	rows := wrapRows(want, 60-1-2, wrapKeep)
	if len(rows) < 2 {
		t.Fatalf("want a wrapped value, got %q", rows)
	}
	box := wrapBox{Lines: gutterRows(rows), Cols: 60, Version: "2.1.345"}
	if boxWrapMatches(box, want) {
		t.Fatal("a flag's width differs between terminals, so its wrap cannot be redrawn")
	}
	one := wrapBox{Lines: gutterRows([]string{"echo 🇯🇵 ok"}), Cols: 60, Version: "2.1.345"}
	if !boxWrapMatches(one, "echo 🇯🇵 ok") {
		t.Fatal("on one row the value is compared as is")
	}
	zw := "echo a\u200b" + strings.Repeat("b", 80)
	box = wrapBox{Lines: gutterRows(wrapRows(zw, 57, wrapKeep)), Cols: 60, Version: "2.1.345"}
	if boxWrapMatches(box, zw) {
		t.Fatal("a zero-width character's width differs between terminals")
	}
}

func TestBarLineInGutterlessBoxIsText(t *testing.T) {
	// Without a gutter a lone "│" is the command's own text, not a blank row.
	box := wrapBox{Lines: []string{"  echo a", "  │", "  echo b"}, Cols: 60}
	if boxWrapMatches(box, "echo a\n\necho b") {
		t.Fatal("a drawn │ is not an empty line")
	}
	// (Such a line reads like a gutter, so the box is refused rather than
	// guessed at.) In a box with a gutter a "│" after it is the command's text.
	g := wrapBox{Lines: []string{"│ echo a", "│ │", "│ echo b"}, Cols: 60}
	if !boxWrapMatches(g, "echo a\n│\necho b") {
		t.Fatal("the │ line is part of the command")
	}
	if boxWrapMatches(g, "echo a\n\necho b") {
		t.Fatal("a drawn │ after the gutter is not an empty line")
	}
}

func TestClippedHiddenCountMustAgree(t *testing.T) {
	want := "echo one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen"
	rows := wrapRows(want, 21, wrapKeep)
	vis := rows[len(rows)-3:]
	hidden := len(rows) - 3
	box := wrapBox{Lines: gutterRows(vis), Cols: 24, TopClipped: true}
	box.HiddenAbove = hidden + 3
	if !boxWrapMatches(box, want) {
		t.Fatal("hidden rows plus a few header lines must match")
	}
	box.HiddenAbove = hidden - 1
	if boxWrapMatches(box, want) {
		t.Fatal("fewer hidden lines than hidden rows is a shorter command")
	}
	box.HiddenAbove = hidden + wrapClippedMaxHeader + 1
	if boxWrapMatches(box, want) {
		t.Fatal("far more hidden lines than rows is a longer command")
	}
}
