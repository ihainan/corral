package web

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/testutil"
)

var fixtureCheckboxRe = regexp.MustCompile(`^\[[ ✔✓xX]\]\s+`)

func stripWebFixtureCheckbox(s string) string {
	return strings.TrimSpace(fixtureCheckboxRe.ReplaceAllString(s, ""))
}

func runSteadyAwk(awkCmd, screen string) ([]byte, error) {
	fields := strings.Fields(awkCmd)
	args := append(fields[1:], steadyAwk)
	cmd := exec.Command(fields[0], args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(screen, "\x00", "") + "\n")
	return cmd.Output()
}

func availableAwkEngines() []string {
	var engines []string
	for _, awk := range []string{"awk", "mawk", "gawk", "busybox awk", "original-awk"} {
		if _, err := exec.LookPath(strings.Fields(awk)[0]); err == nil {
			engines = append(engines, awk)
		}
	}
	return engines
}

func findNode22Binary() string {
	var candidates []string
	if p, err := exec.LookPath("node"); err == nil {
		candidates = append(candidates, p)
	}
	for _, bin := range candidates {
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		out, err := exec.Command(bin, "-v").Output()
		if err != nil {
			continue
		}
		ver := strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
		majorStr, _, _ := strings.Cut(ver, ".")
		if major, err := strconv.Atoi(majorStr); err == nil && major >= 22 {
			return bin
		}
	}
	return ""
}

func TestScreenFixturesConvoPanelAndNotify(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := testutil.LoadScreenFixtures(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) < 40 {
		t.Fatalf("expected >= 40 fixtures, got %d", len(fixtures))
	}

	awkEngines := availableAwkEngines()
	if len(awkEngines) == 0 {
		t.Fatal("no awk binary found on host")
	}

	// Write steadyAwk to a temp file in t.TempDir() (which respects GOTMPDIR)
	// so we also verify `awk -f` works cleanly with zero shell-quoting issues.
	awkFile := filepath.Join(t.TempDir(), "steady.awk")
	if err := os.WriteFile(awkFile, []byte(steadyAwk), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, fx := range fixtures {
		t.Run(fx.ID, func(t *testing.T) {
			exp := fx.Expect
			lines := strings.Split(fx.Text, "\n")
			wantBounded := exp.Kind == "review" || exp.Kind == "question"

			// 1. convo_panel_go
			var goSteady []byte
			if !fx.ShouldSkip("convo_panel_go") {
				top, end, ok := askDialogBounds(lines)
				if ok != wantBounded {
					t.Fatalf("convo_panel_go askDialogBounds = (%d, %d, %v), want ok=%v for kind=%s", top, end, ok, wantBounded, exp.Kind)
				}
				goSteady = steadyScreen([]byte(fx.Text + "\n"))
			}

			// 2. convo_panel_awk (verify byte-for-byte parity with Go steadyScreen across local awk engines)
			if !fx.ShouldSkip("convo_panel_awk") {
				if goSteady == nil {
					goSteady = steadyScreen([]byte(fx.Text + "\n"))
				}
				// Primary test via `awk -f <file>` on default awk.
				cmd := exec.Command("awk", "-f", awkFile)
				cmd.Env = append(os.Environ(), "LC_ALL=C")
				cmd.Stdin = strings.NewReader(strings.ReplaceAll(fx.Text, "\x00", "") + "\n")
				awkOut, err := cmd.Output()
				if err != nil {
					t.Fatalf("awk -f failed: %v", err)
				}
				if !bytes.Equal(awkOut, goSteady) {
					t.Fatalf("convo_panel_awk (awk -f) mismatch with Go steadyScreen:\n--- awk ---\n%s\n--- go ---\n%s", awkOut, goSteady)
				}
				// Cross-check handcrafted fixtures across all installed awk engines (mawk, gawk, busybox awk).
				if !strings.HasPrefix(fx.ID, "generated/") {
					for _, eng := range awkEngines {
						if eng == "awk" {
							continue
						}
						out, err := runSteadyAwk(eng, fx.Text)
						if err != nil {
							t.Fatalf("%s failed: %v", eng, err)
						}
						if !bytes.Equal(out, goSteady) {
							t.Fatalf("convo_panel_awk (%s) mismatch with Go steadyScreen:\n--- %s ---\n%s\n--- go ---\n%s", eng, eng, out, goSteady)
						}
					}
				}
			}

			// 3. notify_text (waitQuestionFor)
			if !fx.ShouldSkip("notify_text") {
				w := waitQuestionFor(exp.Agent, fx.Text)
				wantKind := waitKind(exp.NotifyKind)
				if wantKind == "" {
					switch exp.Kind {
					case "review", "question":
						wantKind = waitKindQuestion
					case "plan":
						wantKind = waitKindPlan
					case "menu":
						wantKind = waitKindApprove
					default:
						wantKind = waitKindUnknown
					}
				}
				if w.kind != wantKind {
					t.Fatalf("notify_text waitQuestionFor(%q).kind = %q, want %q (full=%+v)", exp.Agent, w.kind, wantKind, w)
				}
				if exp.Kind == "review" {
					if w.question != "Review your answers before submitting" || w.questionZh != "请确认并提交你的回答" {
						t.Fatalf("notify_text review summary = (%q, %q)", w.question, w.questionZh)
					}
				}
				if exp.Kind == "review" || exp.Kind == "question" || exp.Kind == "plan" || (exp.Kind == "menu" && exp.Agent != "devin") {
					// Verify menu option labels when notify_text parsed numbered options.
					gotMenu := w.menu
					expHasChat := false
					for _, o := range exp.Options {
						if strings.EqualFold(o.Label, "Chat about this") {
							expHasChat = true
						}
					}
					if !expHasChat && len(gotMenu) > len(exp.Options) && strings.EqualFold(strings.TrimSpace(gotMenu[len(gotMenu)-1].label), "Chat about this") {
						gotMenu = gotMenu[:len(gotMenu)-1]
					}
					if len(gotMenu) != len(exp.Options) {
						t.Fatalf("notify_text menu count = %d, want %d (%+v)", len(gotMenu), len(exp.Options), gotMenu)
					}
					for i, eo := range exp.Options {
						gotLbl := normalizeSpace(stripWebFixtureCheckbox(gotMenu[i].label))
						wantLbl := normalizeSpace(eo.Label)
						if exp.Kind == "plan" && exp.Agent == "codex" && eo.Desc != "" {
							wantLbl = normalizeSpace(eo.Label + " " + eo.Desc)
						}
						if gotLbl != wantLbl {
							t.Fatalf("notify_text menu[%d].label = %q, want %q", i, gotLbl, wantLbl)
						}
					}
				}
			}
		})
	}
}

type frontendFixtureResult struct {
	AskScreen struct {
		Kind       string               `json:"kind"`
		Question   string               `json:"question"`
		Answers    []testutil.ScreenQA  `json:"answers"`
		Incomplete bool                 `json:"incomplete"`
		Options    []frontendOptionDump `json:"options"`
		Cursor     int                  `json:"cursor"`
	} `json:"ask_screen"`
	MenuTS struct {
		OK         bool                 `json:"ok"`
		Options    []frontendOptionDump `json:"options"`
		Cursor     int                  `json:"cursor"`
		PromptHead string               `json:"prompt_head"`
		PromptBody string               `json:"prompt_body"`
	} `json:"menu_ts"`
	NoticeDialog struct {
		OK      bool   `json:"ok"`
		Title   string `json:"title"`
		Clipped bool   `json:"clipped"`
	} `json:"notice_dialog"`
}

type frontendOptionDump struct {
	N        int    `json:"n"`
	Label    string `json:"label"`
	Cursor   bool   `json:"cursor"`
	IsSubmit bool   `json:"is_submit"`
}

// TestScreenFixturesConsistency runs EVERY non-skipped implementation (frontend
// ask_screen, menu_ts, notice_dialog via Node 22 + Go prompt_semantic,
// menu_enter, convo_panel_go, convo_panel_awk, notify_text) on the exact same
// fixture and asserts their conclusions (kind, question/answers, options,
// cursor, and steady bounds) agree with each other.
func TestScreenFixturesConsistency(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := testutil.LoadScreenFixtures(root)
	if err != nil {
		t.Fatal(err)
	}

	nodeBin := findNode22Binary()
	if nodeBin == "" {
		t.Skip("Node >= 22 not found for frontend consistency check")
	}
	repoRoot := filepath.Dir(filepath.Dir(root))
	if _, err := os.Stat(filepath.Join(repoRoot, "web", "node_modules", "typescript-api")); err != nil {
		t.Skip("web dependencies not installed (pnpm install in web/) for frontend consistency check")
	}
	script := filepath.Join(repoRoot, "web", "scripts", "test-screen-fixtures.mjs")
	cmd := exec.Command(nodeBin, script, "--dump-json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("frontend test-screen-fixtures.mjs --dump-json failed: %v\nstderr:\n%s", err, stderr.String())
	}
	var feMap map[string]frontendFixtureResult
	if err := json.Unmarshal(out, &feMap); err != nil {
		t.Fatalf("decode frontend fixture dump: %v", err)
	}

	awkFile := filepath.Join(t.TempDir(), "steady.awk")
	if err := os.WriteFile(awkFile, []byte(steadyAwk), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, fx := range fixtures {
		t.Run(fx.ID, func(t *testing.T) {
			fe, ok := feMap[fx.ID]
			if !ok {
				t.Fatalf("missing frontend dump entry for %s", fx.ID)
			}
			exp := fx.Expect

			// 1. menu_ts vs menu_enter exact parity (options + cursor)
			if !fx.ShouldSkip("menu_ts") && !fx.ShouldSkip("menu_enter") {
				m, mOK := convo.ParseChoiceMenuFor(exp.Agent, fx.Text)
				if fe.MenuTS.OK != mOK {
					t.Fatalf("menu_ts.ok (%v) != menu_enter.ok (%v)", fe.MenuTS.OK, mOK)
				}
				if mOK {
					goOpts := m.Options
					expHasChat := false
					for _, o := range exp.Options {
						if strings.EqualFold(o.Label, "Chat about this") {
							expHasChat = true
						}
					}
					if !expHasChat && len(goOpts) > len(exp.Options) && strings.EqualFold(goOpts[len(goOpts)-1].Label, "Chat about this") {
						goOpts = goOpts[:len(goOpts)-1]
					}
					if len(fe.MenuTS.Options) != len(goOpts) {
						t.Fatalf("menu_ts options (%d) != menu_enter options (%d)", len(fe.MenuTS.Options), len(goOpts))
					}
					goCursor := -1
					for i := range goOpts {
						gotGoLbl := stripWebFixtureCheckbox(goOpts[i].Label)
						if fe.MenuTS.Options[i].Label != gotGoLbl {
							t.Fatalf("option[%d] label mismatch: menu_ts=%q menu_enter=%q", i, fe.MenuTS.Options[i].Label, gotGoLbl)
						}
						if goOpts[i].Selected {
							if goOpts[i].Target == "Submit" || goOpts[i].Target == "Next" {
								goCursor = 0
							} else {
								goCursor = i + 1
							}
						}
					}
					if fe.MenuTS.Cursor != goCursor {
						t.Fatalf("cursor mismatch: menu_ts=%d menu_enter=%d", fe.MenuTS.Cursor, goCursor)
					}
				}
			}

			// 2. ask_screen vs prompt_semantic exact parity (kind, question, options, cursor)
			if !fx.ShouldSkip("ask_screen") && !fx.ShouldSkip("prompt_semantic") {
				sem, semOK := convo.ParseClaudePromptSemantic(fx.Text)
				switch fe.AskScreen.Kind {
				case "review":
					if !semOK || sem.Kind != convo.PromptKindClaudeReview {
						t.Fatalf("kind mismatch: ask_screen=review, prompt_semantic ok=%v (%+v)", semOK, sem)
					}
				case "question":
					if !semOK || sem.Kind != convo.PromptKindClaudeAsk {
						t.Fatalf("kind mismatch: ask_screen=question, prompt_semantic ok=%v (%+v)", semOK, sem)
					}
					if fe.AskScreen.Question != sem.Question {
						t.Fatalf("question mismatch: ask_screen=%q prompt_semantic=%q", fe.AskScreen.Question, sem.Question)
					}
				case "plan":
					if !semOK || sem.Kind != convo.PromptKindClaudePermission {
						t.Fatalf("kind mismatch: ask_screen=plan, prompt_semantic ok=%v (%+v)", semOK, sem)
					}
				case "unknown":
					if exp.Kind == "unknown" && semOK {
						t.Fatalf("kind mismatch: ask_screen=unknown, prompt_semantic parsed %+v", sem)
					}
				}
				if semOK && (fe.AskScreen.Kind == "review" || fe.AskScreen.Kind == "question" || fe.AskScreen.Kind == "plan") {
					semOpts := sem.Options
					expHasChat := false
					for _, o := range exp.Options {
						if strings.EqualFold(o.Label, "Chat about this") {
							expHasChat = true
						}
					}
					if !expHasChat && len(semOpts) > len(exp.Options) && strings.EqualFold(semOpts[len(semOpts)-1].Label, "Chat about this") {
						semOpts = semOpts[:len(semOpts)-1]
					}
					if len(fe.AskScreen.Options) != len(semOpts) {
						t.Fatalf("options count mismatch: ask_screen=%d prompt_semantic=%d", len(fe.AskScreen.Options), len(semOpts))
					}
					semCursor := -1
					for i := range semOpts {
						if fe.AskScreen.Options[i].N != semOpts[i].Number || fe.AskScreen.Options[i].Label != semOpts[i].Label {
							t.Fatalf("option[%d] mismatch: ask_screen=(%d,%q) prompt_semantic=(%d,%q)",
								i, fe.AskScreen.Options[i].N, fe.AskScreen.Options[i].Label, semOpts[i].Number, semOpts[i].Label)
						}
						if semOpts[i].Selected {
							semCursor = semOpts[i].Number
						}
					}
					if fe.AskScreen.Cursor != semCursor {
						t.Fatalf("cursor mismatch: ask_screen=%d prompt_semantic=%d", fe.AskScreen.Cursor, semCursor)
					}
				}
				if semOK && (exp.PromptHead != "" || exp.PromptBody != "") && !fx.ShouldSkip("menu_ts") {
					if fe.MenuTS.PromptHead != sem.ToolName {
						t.Fatalf("prompt_head mismatch: menu_ts=%q prompt_semantic=%q", fe.MenuTS.PromptHead, sem.ToolName)
					}
					if fe.MenuTS.PromptBody != sem.RawSubjectBody {
						t.Fatalf("prompt_body mismatch: menu_ts=%q prompt_semantic=%q", fe.MenuTS.PromptBody, sem.RawSubjectBody)
					}
				}
			}

			// 3. ask_screen vs convo_panel_go vs convo_panel_awk parity for Ask/Review detection
			if !fx.ShouldSkip("ask_screen") && !fx.ShouldSkip("convo_panel_go") && !fx.ShouldSkip("convo_panel_awk") {
				lines := strings.Split(fx.Text, "\n")
				_, _, goBounded := askDialogBounds(lines)
				feBounded := fe.AskScreen.Kind == "review" || fe.AskScreen.Kind == "question"
				if feBounded != goBounded {
					t.Fatalf("ask/review detection mismatch: ask_screen=%s (bounded=%v) vs convo_panel_go bounded=%v", fe.AskScreen.Kind, feBounded, goBounded)
				}
				goSteady := steadyScreen([]byte(fx.Text + "\n"))
				awkCmd := exec.Command("awk", "-f", awkFile)
				awkCmd.Env = append(os.Environ(), "LC_ALL=C")
				awkCmd.Stdin = strings.NewReader(strings.ReplaceAll(fx.Text, "\x00", "") + "\n")
				awkOut, err := awkCmd.Output()
				if err != nil {
					t.Fatalf("awk -f failed: %v", err)
				}
				if !bytes.Equal(awkOut, goSteady) {
					t.Fatalf("steady output mismatch between convo_panel_go and convo_panel_awk")
				}
			}

			// 4. notice_dialog vs ask_screen/menu_ts exclusivity: no screen is both a notice and an interactive menu/ask.
			if !fx.ShouldSkip("notice_dialog") && !fx.ShouldSkip("ask_screen") && fe.NoticeDialog.OK && fe.AskScreen.Kind != "unknown" {
				t.Fatalf("screen parsed as both notice_dialog and ask_screen (%s)", fe.AskScreen.Kind)
			}
		})
	}
}
