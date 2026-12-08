package testutil

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// KnownScreenImpls lists every parser implementation that participates in the
// shared screen fixture suite. Any skip entry in a fixture JSON must be one of
// these names and must carry a non-empty skip_reasons entry.
var KnownScreenImpls = []string{
	"ask_screen",
	"menu_ts",
	"notice_dialog",
	"menu_enter",
	"prompt_semantic",
	"convo_panel_go",
	"convo_panel_awk",
	"screen_helpers",
	"notify_text",
}

// ScreenTab describes one tab entry in an AskUserQuestion / Review tab bar.
type ScreenTab struct {
	Label    string `json:"label"`
	Answered bool   `json:"answered"`
}

// ScreenQA describes one question/answer pair on a Review your answers page.
type ScreenQA struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// ScreenOption describes one selectable option in a menu/question/review/plan.
type ScreenOption struct {
	N        int    `json:"n"`
	Label    string `json:"label"`
	Cursor   bool   `json:"cursor"`
	Ticked   *bool  `json:"ticked,omitempty"`
	Desc     string `json:"desc,omitempty"`
	IsSubmit bool   `json:"is_submit,omitempty"`
}

// ScreenNoticeAction describes one key action on a notice dialog.
type ScreenNoticeAction struct {
	Key      string `json:"key"`
	Hint     string `json:"hint"`
	Disabled bool   `json:"disabled,omitempty"`
}

// ScreenNotice describes the expected parsed NoticeDialog.
type ScreenNotice struct {
	Title   string               `json:"title"`
	Actions []ScreenNoticeAction `json:"actions"`
	Clipped bool                 `json:"clipped,omitempty"`
}

// ScreenExpect is the expected parse outcome stored in testdata/screens/<name>.json.
type ScreenExpect struct {
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Agent         string            `json:"agent,omitempty"`
	Kind          string            `json:"kind"` // review | question | menu | plan | notice | unknown
	Incomplete    bool              `json:"incomplete,omitempty"`
	Question      string            `json:"question,omitempty"`
	PromptHead    string            `json:"prompt_head,omitempty"`
	PromptBody    string            `json:"prompt_body,omitempty"`
	Tabs          []ScreenTab       `json:"tabs,omitempty"`
	Answers       []ScreenQA        `json:"answers,omitempty"`
	Options       []ScreenOption    `json:"options,omitempty"`
	Cursor        int               `json:"cursor"` // 1-based option number, 0 if cursor on Submit, -1 if none
	SubmitCursor  bool              `json:"submit_cursor,omitempty"`
	Multi         bool              `json:"multi,omitempty"`
	Beside        bool              `json:"beside,omitempty"`
	Partial       bool              `json:"partial,omitempty"`
	Notice        *ScreenNotice     `json:"notice,omitempty"`
	NotifyKind    string            `json:"notify_kind,omitempty"` // expected waitKind for notify_text
	Notes         string            `json:"notes,omitempty"`
	Skip          []string          `json:"skip,omitempty"`
	SkipReasons   map[string]string `json:"skip_reasons,omitempty"`
	GeneratedFrom string            `json:"generated_from,omitempty"`
}

// ScreenFixture bundles a loaded .txt screen and its .json expectation.
type ScreenFixture struct {
	ID       string // relative path without extension (e.g. "review-1208" or "generated/review-zh-w40-...")
	TextPath string
	JSONPath string
	Text     string
	Expect   ScreenExpect
}

// ShouldSkip reports whether impl is explicitly listed in f.Expect.Skip.
func (f ScreenFixture) ShouldSkip(impl string) bool {
	for _, s := range f.Expect.Skip {
		if s == impl {
			return true
		}
	}
	return false
}

// ScreenFixturesDir locates testdata/screens from any package inside the repo.
func ScreenFixturesDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		cand := filepath.Join(dir, "testdata", "screens")
		if info, statErr := os.Stat(cand); statErr == nil && info.IsDir() {
			return cand, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("testdata/screens not found above %s", dir)
		}
		dir = parent
	}
}

// LoadScreenFixtures loads all <name>.txt + <name>.json fixture pairs under root
// (including root/generated/) and validates skip declarations.
func LoadScreenFixtures(root string) ([]ScreenFixture, error) {
	knownSet := make(map[string]bool, len(KnownScreenImpls))
	for _, k := range KnownScreenImpls {
		knownSet[k] = true
	}

	var jsonFiles []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".json") {
			jsonFiles = append(jsonFiles, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(jsonFiles)

	out := make([]ScreenFixture, 0, len(jsonFiles))
	for _, jp := range jsonFiles {
		tp := strings.TrimSuffix(jp, ".json") + ".txt"
		txtBytes, err := os.ReadFile(tp)
		if err != nil {
			return nil, fmt.Errorf("missing matching .txt for %s: %w", jp, err)
		}
		jsonBytes, err := os.ReadFile(jp)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", jp, err)
		}
		var exp ScreenExpect
		if err := json.Unmarshal(jsonBytes, &exp); err != nil {
			return nil, fmt.Errorf("parse %s: %w", jp, err)
		}
		rel, err := filepath.Rel(root, strings.TrimSuffix(jp, ".json"))
		if err != nil {
			return nil, err
		}
		id := filepath.ToSlash(rel)
		if exp.Name == "" {
			return nil, fmt.Errorf("%s: missing name", id)
		}
		switch exp.Kind {
		case "review", "question", "menu", "plan", "notice", "unknown":
		default:
			return nil, fmt.Errorf("%s: invalid kind %q", id, exp.Kind)
		}
		for _, s := range exp.Skip {
			if !knownSet[s] {
				return nil, fmt.Errorf("%s: unknown skip implementation %q", id, s)
			}
			if strings.TrimSpace(exp.SkipReasons[s]) == "" {
				return nil, fmt.Errorf("%s: skip %q must have a non-empty skip_reasons entry", id, s)
			}
		}
		out = append(out, ScreenFixture{
			ID:       id,
			TextPath: tp,
			JSONPath: jp,
			Text:     strings.TrimRight(string(txtBytes), "\n"),
			Expect:   exp,
		})
	}
	return out, nil
}
