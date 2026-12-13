package convo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

// Real permission and question prompts drawn by Claude Code 2.1.341 and
// 2.1.345 (against the stand-in API, no model behind) for every tool whose
// card is checked against its tool_use input, each content shape that wraps
// differently inside Claude Code's own box (long single line, a break inside a
// word, real lines with indentation, CJK and emoji, runs of spaces, tabs, a
// literal │ in the content, very tall commands, long paths, URLs, queries,
// questions), at phone, narrow, wide and short terminals. Claude Code wraps
// these boxes itself with real line breaks and a │ gutter, so they cannot be
// unwrapped from the terminal: on 12-11 a long one-line Bash command was
// refused as prompt_content_mismatch on every card.
//
// Each case must match its own input, and must not match the same input with
// one character changed in the middle (the check must still tell commands
// apart).

type wrapMatrixCase struct {
	Tool    string          `json:"tool"`
	Input   json.RawMessage `json:"input"`
	Cols    int             `json:"cols"`
	Rows    int             `json:"rows"`
	Version string          `json:"version"`
	Cwd     string          `json:"cwd,omitempty"`
	Screen  string          `json:"screen,omitempty"`
	Agent   string          `json:"agent,omitempty"`
	Reason  string          `json:"reason,omitempty"`
}

func loadWrapMatrix(t *testing.T) map[string]wrapMatrixCase {
	t.Helper()
	dir := filepath.Join("testdata", "prompt-wrap")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]wrapMatrixCase{}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, "-input.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var c wrapMatrixCase
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[strings.TrimSuffix(name, "-input.json")] = c
	}
	if len(out) == 0 {
		t.Fatal("no prompt-wrap cases")
	}
	return out
}

func wrapMatrixSemForCase(t *testing.T, tag string, c wrapMatrixCase) *PromptSemantic {
	t.Helper()
	if strings.TrimSpace(c.Screen) != "" {
		sem, ok := ParseClaudePromptSemantic(c.Screen)
		if !ok {
			return nil
		}
		return sem
	}
	return wrapMatrixSem(t, tag)
}

func wrapMatrixSem(t *testing.T, tag string) *PromptSemantic {
	t.Helper()
	dir := filepath.Join("testdata", "prompt-wrap")
	vis, err := os.ReadFile(filepath.Join(dir, tag+"-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	joined, err := os.ReadFile(filepath.Join(dir, tag+"-joined.txt"))
	if err != nil {
		t.Fatal(err)
	}
	uw, _ := UnwrapScreen(string(vis), string(joined))
	sem, ok := ParseClaudePromptSemanticWithJoined(string(vis), uw)
	if !ok {
		return nil
	}
	return sem
}

// mutateAt changes one non-space character of the field the card is checked
// on, near the given fraction of its length.
func mutateAt(tool string, input json.RawMessage, frac float64) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return input
	}
	field := map[string]string{"Bash": "command", "Write": "file_path", "Edit": "file_path", "MultiEdit": "file_path", "Read": "file_path", "NotebookEdit": "notebook_path", "WebFetch": "url", "WebSearch": "query", "Grep": "pattern"}[tool]
	flip := func(s string) string {
		rs := []rune(s)
		at := int(float64(len(rs)) * frac)
		for d := 0; d < len(rs); d++ {
			for _, i := range []int{at + d, at - d} {
				if i >= 0 && i < len(rs) && rs[i] != ' ' && rs[i] != '\n' && rs[i] != '\t' {
					if rs[i] == 'q' {
						rs[i] = 'z'
					} else {
						rs[i] = 'q'
					}
					return string(rs)
				}
			}
		}
		return s
	}
	if tool == "AskUserQuestion" {
		if qs, ok := m["questions"].([]any); ok && len(qs) > 0 {
			if q, ok := qs[0].(map[string]any); ok {
				q["question"] = flip(q["question"].(string))
			}
		}
	} else if field != "" {
		if s, ok := m[field].(string); ok {
			m[field] = flip(s)
		}
	}
	b, _ := json.Marshal(m)
	return b
}

// mutateAskOption changes one non-space character of the first option's label
// (or description when desc is true) of the first question in an AskUserQuestion input.
func mutateAskOption(input json.RawMessage, desc bool) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return input
	}
	qs, ok := m["questions"].([]any)
	if !ok || len(qs) == 0 {
		return input
	}
	q, ok := qs[0].(map[string]any)
	if !ok {
		return input
	}
	opts, ok := q["options"].([]any)
	if !ok || len(opts) == 0 {
		return input
	}
	o, ok := opts[0].(map[string]any)
	if !ok {
		return input
	}
	key := "label"
	if desc {
		key = "description"
	}
	s, ok := o[key].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return input
	}
	rs := []rune(s)
	for i := len(rs) / 2; i < len(rs); i++ {
		if rs[i] != ' ' && rs[i] != '\n' && rs[i] != '\t' {
			if rs[i] == 'q' {
				rs[i] = 'z'
			} else {
				rs[i] = 'q'
			}
			o[key] = string(rs)
			b, _ := json.Marshal(m)
			return b
		}
	}
	return input
}

func TestClaudeBoxWrapMatrix(t *testing.T) {
	cases := loadWrapMatrix(t)
	tags := make([]string, 0, len(cases))
	for k := range cases {
		tags = append(tags, k)
	}
	sort.Strings(tags)
	const defaultCwd = "/home/alice/mm1211m/work"
	var bad []string
	for _, tag := range tags {
		c := cases[tag]
		cwd := c.Cwd
		if cwd == "" {
			cwd = defaultCwd
		}
		sem := wrapMatrixSemForCase(t, tag, c)
		if sem == nil {
			bad = append(bad, tag+": not parsed")
			continue
		}
		if !ClaudeToolInputMatchesPromptVersion(c.Tool, c.Input, cwd, c.Version, sem) {
			bad = append(bad, tag+": its own input does not match")
			continue
		}
		// (A box whose top scrolled off can only be checked on what shows: its end.)
		fracs := []float64{0.5, 0.92}
		if sem.TopClipped || pathShownCut(sem) {
			fracs = []float64{0.92}
		}
		checkedMut := 0
		for _, f := range fracs {
			if mut := mutateAt(c.Tool, c.Input, f); string(mut) != string(c.Input) && utf8.Valid(mut) {
				checkedMut++
				if ClaudeToolInputMatchesPromptVersion(c.Tool, mut, cwd, c.Version, sem) {
					bad = append(bad, fmt.Sprintf("%s: input changed at %.0f%% still matches", tag, f*100))
				}
			}
		}
		if checkedMut == 0 {
			bad = append(bad, tag+": no mutation check executed")
		}
		if c.Tool == "AskUserQuestion" {
			for _, desc := range []bool{false, true} {
				if mut := mutateAskOption(c.Input, desc); string(mut) != string(c.Input) && utf8.Valid(mut) {
					if ClaudeToolInputMatchesPromptVersion(c.Tool, mut, cwd, c.Version, sem) {
						kind := "option label"
						if desc {
							kind = "option description"
						}
						bad = append(bad, fmt.Sprintf("%s: %s changed still matches", tag, kind))
					}
				}
			}
		}
	}
	if len(bad) > 0 {
		t.Errorf("%d of %d cases wrong:\n  %s", len(bad), len(tags), strings.Join(bad, "\n  "))
	}
}

// pathShownCut: a file prompt that shows its path with the start cut off
// ("…/notes.md"), so only the visible end can be checked.
func pathShownCut(sem *PromptSemantic) bool {
	for _, l := range sem.RawSubjectLines {
		if strings.HasPrefix(strings.TrimSpace(l), "…") {
			return true
		}
	}
	return false
}
