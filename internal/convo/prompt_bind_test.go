package convo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each value on a prompt is bound to the place Claude Code draws it: a file
// prompt to the path in its box (not the file name in the question, not one row
// of a wrapped path), a question to its rows as wrapped at the screen's width,
// each choice to its own label and description rows, a URL to the box's first
// field. Built on the real screens in testdata/prompt-wrap.

func matrixMatches(t *testing.T, tag string, input any) bool {
	t.Helper()
	c, ok := loadWrapMatrix(t)[tag]
	if !ok {
		t.Fatalf("no case %s", tag)
	}
	sem := wrapMatrixSem(t, tag)
	if sem == nil {
		t.Fatalf("%s: no prompt", tag)
	}
	var b []byte
	switch v := input.(type) {
	case json.RawMessage:
		b = v
	case string:
		b = []byte(v)
	default:
		b, _ = json.Marshal(v)
	}
	return ClaudeToolInputMatchesPromptVersion(c.Tool, b, "/home/alice/mm1211m/work", c.Version, sem)
}

func TestFilePromptBoundToTheBoxPath(t *testing.T) {
	for _, tag := range []string{"2.1.341-44x40-write-outside-long", "2.1.345-44x40-write-outside-long"} {
		if !matrixMatches(t, tag, loadWrapMatrix(t)[tag].Input) {
			t.Fatalf("%s: own input does not match", tag)
		}
		// The question says only "create notes.md?"; the box shows another directory.
		if matrixMatches(t, tag, map[string]any{"file_path": "/home/alice/mm1211m/work/notes.md", "content": "x\n"}) {
			t.Fatalf("%s: a notes.md in the working directory matches the question", tag)
		}
		// The path's last row is not a path of its own.
		if matrixMatches(t, tag, map[string]any{"file_path": "/home/alice/mm1211m/work/phone/screen/notes.md", "content": "x\n"}) {
			t.Fatalf("%s: one row of the wrapped path matches", tag)
		}
	}
	tag := "2.1.345-90x40-read-outside"
	if !matrixMatches(t, tag, loadWrapMatrix(t)[tag].Input) {
		t.Fatalf("%s: own input does not match", tag)
	}
	if matrixMatches(t, tag, map[string]any{"file_path": "/a/while/configuration/notify-channels-bark-推送.env)"}) {
		t.Fatalf("%s: the second row of Read(...) matches as a path", tag)
	}
}

func TestAskQuestionAndChoicesAsDrawn(t *testing.T) {
	for _, tag := range []string{"2.1.341-44x40-ask-longopt", "2.1.345-44x40-ask-longopt", "2.1.345-90x40-ask-longopt"} {
		own := string(loadWrapMatrix(t)[tag].Input)
		if !matrixMatches(t, tag, own) {
			t.Fatalf("%s: own input does not match", tag)
		}
		for name, ch := range map[string][2]string{
			"a space dropped where the row breaks": {"the notification", "thenotification"},
			"the label's second row changed":       {"next to the user tables", "next to the audit tables"},
			"more label after the shown rows":      {`next to the user tables"`, `next to the user tables later"`},
			"the description changed":              {"One backup covers everything", "One backup covers all"},
		} {
			if mut := strings.Replace(own, ch[0], ch[1], 1); mut != own && matrixMatches(t, tag, mut) {
				t.Errorf("%s: %s still matches", tag, name)
			}
		}
	}
}

// A choice of the agent's own named like Claude Code's free-text entry is one
// of its choices: only the entries Claude Code adds at the end are left out.
func TestAskChoiceNamedLikeTheBuiltInEntry(t *testing.T) {
	tag := "2.1.345-90x40-ask-two"
	dir := filepath.Join("testdata", "prompt-wrap")
	vis, _ := os.ReadFile(filepath.Join(dir, tag+"-visible.txt"))
	joined, _ := os.ReadFile(filepath.Join(dir, tag+"-joined.txt"))
	swap := func(s string) string { return strings.Replace(s, "❯ 1. Bark", "❯ 1. Type something else", 1) }
	v, j := swap(string(vis)), swap(string(joined))
	if v == string(vis) {
		t.Fatal("fixture changed: no first choice to rename")
	}
	uw, _ := UnwrapScreen(v, j)
	sem, ok := ParseClaudePromptSemanticWithJoined(v, uw)
	if !ok {
		t.Fatal("no prompt")
	}
	c := loadWrapMatrix(t)[tag]
	in := strings.Replace(string(c.Input), `"label": "Bark"`, `"label": "Type something else"`, 1)
	if in == string(c.Input) {
		t.Fatal("fixture changed: no Bark label")
	}
	if !ClaudeToolInputMatchesPromptVersion(c.Tool, json.RawMessage(in), "", c.Version, sem) {
		t.Fatal("a choice named like the built-in entry is refused")
	}
}

func TestURLIsTheBoxFirstField(t *testing.T) {
	real := "https://docs.example.com/a"
	other := "https://example.org/docs"
	// The prompt's text going on with a "url:" of its own.
	sem := &PromptSemantic{ToolName: "Fetch", ScreenCols: 90, SubjectScreenLines: []string{
		" │ url: " + real, " prompt: Summarize this and also", " url:", " " + other,
	}}
	if !singleValuePromptMatches(real, "url:", sem) {
		t.Fatal("the url field must match")
	}
	if singleValuePromptMatches(other, "url:", sem) {
		t.Fatal("a url: line in the prompt's text is not the field")
	}
	// The prompt label alone on its row ends the URL above it.
	sem = &PromptSemantic{ToolName: "Fetch", ScreenCols: 90, SubjectScreenLines: []string{
		" │ url:", " │ " + real, " │ prompt:", " │ Summarize",
	}}
	if !singleValuePromptMatches(real, "url:", sem) {
		t.Fatal("a URL followed by a bare prompt: label must match")
	}
}

// A box cut at the top can start on a blank "│" row of the command.
func TestClippedBoxStartingOnABlankRow(t *testing.T) {
	m := loadWrapMatrix(t)
	tag := "2.1.345-90x18-bash-multiline-indent"
	sem := wrapMatrixSem(t, tag)
	var in map[string]string
	if err := json.Unmarshal(m[tag].Input, &in); err != nil {
		t.Fatal(err)
	}
	cut := -1
	for i, l := range sem.BoxLines {
		if strings.TrimSpace(l) == "│" {
			cut = i
			break
		}
	}
	if cut < 0 {
		t.Fatal("fixture changed: no blank row in the box")
	}
	box := wrapBox{Lines: sem.BoxLines[cut:], Cols: sem.ScreenCols, TopClipped: true, HiddenAbove: sem.HiddenAbove + cut, Version: m[tag].Version}
	if !boxWrapMatches(box, in["command"]) {
		t.Fatal("the command does not match its box cut at a blank row")
	}
	if boxWrapMatches(box, strings.Replace(in["command"], "print(len(val))", "print(len(key))", 1)) {
		t.Fatal("a changed command matches the cut box")
	}
}
