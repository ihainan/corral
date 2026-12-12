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
	cwd := c.Cwd
	if cwd == "" {
		cwd = "/home/alice/mm1211m/work"
	}
	return ClaudeToolInputMatchesPromptVersion(c.Tool, b, cwd, c.Version, sem)
}

func TestFilePromptBoundToTheBoxPath(t *testing.T) {
	for _, tag := range []string{"2.1.334-44x40-write-outside-long", "2.1.341-44x40-write-outside-long", "2.1.345-44x40-write-outside-long"} {
		if !matrixMatches(t, tag, loadWrapMatrix(t)[tag].Input) {
			t.Fatalf("%s: own input does not match", tag)
		}
		// The question says only "create notes.md?"; the box shows another directory.
		if matrixMatches(t, tag, map[string]any{"file_path": "/home/alice/mm1211m/work/notes.md", "content": "x\n"}) {
			t.Fatalf("%s: a notes.md in the working directory matches the question", tag)
		}
		// The new file's contents ("1 x") are not the path.
		if matrixMatches(t, tag, map[string]any{"file_path": "/home/alice/mm1211m/work/1 x", "content": "x\n"}) {
			t.Fatalf("%s: a line of the file's contents matches as the path", tag)
		}
		// The path's last row is not a path of its own.
		if matrixMatches(t, tag, map[string]any{"file_path": "/home/alice/mm1211m/work/phone/screen/notes.md", "content": "x\n"}) {
			t.Fatalf("%s: one row of the wrapped path matches", tag)
		}
	}
	// With the top scrolled off and both rules still on screen, the box
	// between them is the file's contents, not the path.
	{
		tag := "2.1.345-44x40-write-outside-long"
		sem := wrapMatrixSem(t, tag)
		cut := -1
		for i, l := range sem.SubjectScreenLines {
			if IsDashedRule(strings.TrimSpace(l)) || (i > 0 && len(sem.SubjectRuleRows) > 0 && i == sem.SubjectRuleRows[0]) {
				cut = i
				break
			}
		}
		if cut < 0 {
			t.Fatal("fixture changed: no rule in the subject")
		}
		clipped := *sem
		clipped.TopClipped = true
		clipped.SubjectScreenLines = sem.SubjectScreenLines[cut:]
		clipped.RawSubjectLines = nil
		clipped.BoxLines = nil
		var rules []int
		for _, r := range sem.SubjectRuleRows {
			rules = append(rules, r-cut)
		}
		clipped.SubjectRuleRows = rules
		if filePromptMatchesPath("/home/alice/mm1211m/work/1 x", "/home/alice/mm1211m/work", &clipped) {
			t.Fatal("a line of the file's contents matches as the path once the top scrolled off")
		}
	}
	// A path's second row that starts "prompt:" is more of the path, not a field.
	{
		p := "docs/" + strings.Repeat("a", 35)
		sem := &PromptSemantic{ToolName: "Create file", ScreenCols: 44, SubjectScreenLines: []string{
			" │ " + p, " │ prompt: notes.md",
		}}
		if filePromptMatchesPath("/home/alice/mm1211m/work/"+p, "/home/alice/mm1211m/work", sem) {
			t.Fatal("the path cut before its prompt: row matches")
		}
		if !filePromptMatchesPath("/home/alice/mm1211m/work/"+p+"prompt: notes.md", "/home/alice/mm1211m/work", sem) {
			t.Fatal("the whole path must match")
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
	for _, tag := range []string{"2.1.341-44x40-ask-longopt", "2.1.345-40x40-ask-longopt", "2.1.345-44x40-ask-longopt", "2.1.345-90x40-ask-longopt"} {
		own := string(loadWrapMatrix(t)[tag].Input)
		if !matrixMatches(t, tag, own) {
			t.Fatalf("%s: own input does not match", tag)
		}
		for name, ch := range map[string][2]string{
			"a punctuation mark changed":      {"history?", "history!"},
			"a digit changed":                 {"2 MB", "3 MB"},
			"the label's second row changed":  {"next to the user tables", "next to the audit tables"},
			"more label after the shown rows": {`next to the user tables"`, `next to the user tables later"`},
			"the description changed":         {"One backup covers everything", "One backup covers all"},
		} {
			if mut := strings.Replace(own, ch[0], ch[1], 1); mut != own && matrixMatches(t, tag, mut) {
				t.Errorf("%s: %s still matches", tag, name)
			}
		}
	}
}

// Regression for review issue #2: the boundary between an option's label and
// description must stay fixed on the screen row where the label actually ends
// (using indent columns when they differ, and wrap-fullness when they share a
// column).
func TestAskOptionLabelDescriptionBoundaryCannotSlide(t *testing.T) {
	tag := "2.1.345-40x40-ask-longopt"
	own := loadWrapMatrix(t)[tag].Input
	if !matrixMatches(t, tag, own) {
		t.Fatalf("%s: own input does not match", tag)
	}
	mutateOpt1 := func(newLabel, newDesc string) json.RawMessage {
		var in map[string]any
		if err := json.Unmarshal(own, &in); err != nil {
			t.Fatal(err)
		}
		qs := in["questions"].([]any)
		q0 := qs[0].(map[string]any)
		opts := q0["options"].([]any)
		o0 := opts[0].(map[string]any)
		o0["label"] = newLabel
		o0["description"] = newDesc
		b, _ := json.Marshal(in)
		return b
	}
	for name, pair := range map[string][2]string{
		"shifted to row 1": {
			"In the existing PostgreSQL",
			"database next to the user tables One backup covers everything",
		},
		"shifted to row 2": {
			"In the existing PostgreSQL database next to the user",
			"tables One backup covers everything",
		},
		"merged into label": {
			"In the existing PostgreSQL database next to the user tables One backup covers everything",
			"",
		},
		"mid-line split": {
			"In the existing PostgreSQL database next to the user tables One",
			"backup covers everything",
		},
	} {
		if matrixMatches(t, tag, mutateOpt1(pair[0], pair[1])) {
			t.Errorf("%s (%s): boundary-shifted label/description still matches", tag, name)
		}
	}

	// When indent columns distinguish label continuation (col 7) from
	// description (col 9), only the indent transition may serve as the split.
	indentedOpt := PromptOption{
		Rows:       []string{"Alpha bravo charlie delta echo", "foxtrot golf hotel india juliet", "Kilo lima mike november oscar"},
		RowIndents: []int{7, 7, 9},
	}
	if !askOptionMatches(indentedOpt, askToolOption{
		Label:       "Alpha bravo charlie delta echo foxtrot golf hotel india juliet",
		Description: "Kilo lima mike november oscar",
	}, 40) {
		t.Fatal("indent-aligned split must match")
	}
	if askOptionMatches(indentedOpt, askToolOption{
		Label:       "Alpha bravo charlie delta echo",
		Description: "foxtrot golf hotel india juliet Kilo lima mike november oscar",
	}, 40) {
		t.Fatal("split ignoring indent transition must not match")
	}
}

// AskUserQuestion matches intra-line characters (including space counts)
// verbatim, allowing whitespace differences only at screen row breaks, while
// keeping the truncation rules for questions cut with "…" / "...".
func TestAskQuestionWhitespaceAndTruncation(t *testing.T) {
	sem := &PromptSemantic{
		ScreenCols:         90,
		Question:           "Use PostgreSQL or SQLite?",
		QuestionLines:      []string{"Use PostgreSQL or SQLite?"},
		QuestionScreenRows: []string{" Use PostgreSQL or SQLite?"},
	}
	if !askQuestionShown(sem, "Use PostgreSQL or SQLite?") {
		t.Fatal("the question as drawn must match")
	}
	if askQuestionShown(sem, "Use PostgreSQL\nor SQLite?") {
		t.Fatal("a question with a line break must not match a single screen row")
	}
	if askQuestionShown(sem, "Use  PostgreSQL or SQLite?") {
		t.Fatal("extra intra-line space must not match")
	}
	if askQuestionShown(sem, "Use PostgreSQL or SQLite!") {
		t.Fatal("a changed punctuation mark must not match")
	}
	// A question with a line break matches when drawn on two rows.
	semTwo := &PromptSemantic{
		ScreenCols:         90,
		Question:           "Use PostgreSQL or SQLite?",
		QuestionLines:      []string{"Use PostgreSQL", "or SQLite?"},
		QuestionScreenRows: []string{" Use PostgreSQL", " or SQLite?"},
	}
	if !askQuestionShown(semTwo, "Use PostgreSQL\nor SQLite?") {
		t.Fatal("a question with a line break must match across two screen rows")
	}
	// Intra-line "Use a part?" must never match "Use apart?".
	semPart := &PromptSemantic{
		ScreenCols:         90,
		Question:           "Use a part?",
		QuestionLines:      []string{"Use a part?"},
		QuestionScreenRows: []string{" Use a part?"},
	}
	if askQuestionShown(semPart, "Use apart?") {
		t.Fatal(`"Use a part?" must not match "Use apart?"`)
	}
	// A question cut short (its row full) matches by the part it shows.
	sem = &PromptSemantic{
		ScreenCols:         36,
		Question:           "Use PostgreSQL or SQLite for the…",
		QuestionLines:      []string{"Use PostgreSQL or SQLite for the…"},
		QuestionScreenRows: []string{" Use PostgreSQL or SQLite for the…"},
	}
	if !askQuestionShown(sem, "Use PostgreSQL or SQLite for the notification history?") {
		t.Fatal("a question cut short with … must match by its shown part")
	}
	// A short row ending in "..." with room to spare is the whole question.
	sem = &PromptSemantic{
		ScreenCols:         44,
		Question:           "Which mode...",
		QuestionLines:      []string{"Which mode..."},
		QuestionScreenRows: []string{" Which mode..."},
	}
	if askQuestionShown(sem, "Which mode should we use?") {
		t.Fatal("a question ending in ... with room on its row matches a longer one")
	}
}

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
	// The same for the last choice, drawn right above the built-in entry.
	swapLast := func(s string) string { return strings.Replace(s, "2. 邮件", "2. Type something else", 1) }
	v, j = swapLast(string(vis)), swapLast(string(joined))
	if v == string(vis) {
		t.Fatal("fixture changed: no second choice to rename")
	}
	uw, _ = UnwrapScreen(v, j)
	sem, ok = ParseClaudePromptSemanticWithJoined(v, uw)
	if !ok {
		t.Fatal("no prompt")
	}
	in = strings.Replace(string(c.Input), `"label": "邮件"`, `"label": "Type something else"`, 1)
	if in == string(c.Input) {
		t.Fatal("fixture changed: no 邮件 label")
	}
	if !ClaudeToolInputMatchesPromptVersion(c.Tool, json.RawMessage(in), "", c.Version, sem) {
		t.Fatal("a last choice named like the built-in entry is refused")
	}
	// A choice with a description is the agent's, whatever it is called: a
	// call without it is not the one on screen (here the built-in entry
	// after it is "Chat about this").
	chat := func(s string) string {
		return strings.Replace(swapLast(s), "3. Type something else", "3. Chat about this", 1)
	}
	v, j = chat(string(vis)), chat(string(joined))
	if !strings.Contains(v, "3. Chat about this") {
		t.Fatal("fixture changed: no built-in entry to rename")
	}
	uw, _ = UnwrapScreen(v, j)
	sem, ok = ParseClaudePromptSemanticWithJoined(v, uw)
	if !ok {
		t.Fatal("no prompt")
	}
	without := strings.Replace(string(c.Input), `, {"label": "邮件", "description": "发到登记的邮箱"}`, "", 1)
	if without == string(c.Input) {
		t.Fatal("fixture changed: no 邮件 option to drop")
	}
	if ClaudeToolInputMatchesPromptVersion(c.Tool, json.RawMessage(without), "", c.Version, sem) {
		t.Fatal("a shown choice with a description is dropped as a built-in entry")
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
	// A URL's next row that starts with another word and a colon is more of
	// the URL, not a field: the URL without it is not the one shown.
	long := "https://example.com/" + strings.Repeat("x", 20)
	sem = &PromptSemantic{ToolName: "Fetch", ScreenCols: 44, SubjectScreenLines: []string{
		" │ url:", " │ " + long, " │ data:", " │ prompt: Summarize",
	}}
	if singleValuePromptMatches(long, "url:", sem) {
		t.Fatal("a URL cut before its data: row matches")
	}
	if !singleValuePromptMatches(long+"data:", "url:", sem) {
		t.Fatal("the whole URL must match")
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
	// The blank row the box starts on is part of the command: without that
	// line the command is not the one shown.
	lines := strings.Split(in["command"], "\n")
	var drop []string
	removed := false
	for i, l := range lines {
		if !removed && strings.TrimSpace(l) == "" && i > 0 {
			removed = true
			continue
		}
		drop = append(drop, l)
	}
	if !removed {
		t.Fatal("fixture changed: no blank line in the command")
	}
	short := wrapBox{Lines: box.Lines, Cols: box.Cols, TopClipped: true, HiddenAbove: box.HiddenAbove - 1, Version: box.Version}
	if boxWrapMatches(short, strings.Join(drop, "\n")) {
		t.Fatal("the command without the blank line the box starts on matches")
	}
}

// A Review answer that wraps goes on below its "→" row without one; the rows
// after it are more of that answer, not another question.
func TestReviewWrappedAnswerIsNotAQuestion(t *testing.T) {
	screen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────────",
		"←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →",
		"",
		"Review your answers",
		"",
		"  │ ● 讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理",
		"  │   并写处理说明」，要不要删？",
		"    → 标记已处理并写处理说明",
		"    的作用是什么，为什么我们要给作者开放这种功能，有需要吗。",
		"  ● 段落讨论（选中正文某一段后在侧边讨论）要不要保留？",
		"    → 保留 (Recommended)",
		"",
		"❯ 1. Submit answers",
		"  2. Cancel",
		"────────────────────────────────────────────────────────────────────────────────",
	}, "\n")
	sem, ok := ParseClaudePromptSemantic(screen)
	if !ok || sem.Kind != PromptKindClaudeReview {
		t.Fatalf("no review page: ok=%v", ok)
	}
	q1 := "讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理并写处理说明」，要不要删？"
	q2 := "段落讨论（选中正文某一段后在侧边讨论）要不要保留？"
	in := func(qs ...string) json.RawMessage {
		var list []map[string]any
		for i, q := range qs {
			list = append(list, map[string]any{"header": []string{"讨论功能", "段落讨论", "其他"}[i], "question": q, "multiSelect": false,
				"options": []map[string]string{{"label": "保留", "description": "a"}, {"label": "删掉", "description": "b"}}})
		}
		b, _ := json.Marshal(map[string]any{"questions": list})
		return b
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", in(q1, q2), "", sem) {
		t.Fatal("the two questions the page lists are refused")
	}
	if ClaudeToolInputMatchesPrompt("AskUserQuestion", in(q1, q2, "的作用是什么，为什么我们要给作者开放这种功能，有需要吗。"), "", sem) {
		t.Fatal("the wrapped answer row matches as a third question")
	}
	// An answer row that starts with another bullet ("- ") is more of the answer.
	dash := strings.Replace(screen, "    的作用是什么", "    - 的作用是什么", 1)
	semDash, ok := ParseClaudePromptSemantic(dash)
	if !ok || semDash.Kind != PromptKindClaudeReview {
		t.Fatal("no review page with a dash row")
	}
	if !ClaudeToolInputMatchesPrompt("AskUserQuestion", in(q1, q2), "", semDash) {
		t.Fatal("an answer row starting with - is taken for another question")
	}
}
