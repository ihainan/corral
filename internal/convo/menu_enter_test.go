package convo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPressMenuEnterUnifiedAllAgentsAndScopes(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	// 1. Devin 3000.16.11: initial Once scope visible, navigating Deny -> Allow Once succeeds;
	//    scope escalation Once -> Always blocks Enter with ErrMenuChanged.
	devinOnce, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "11-approve-exec-r2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wantDevinOnce, hasMenu, valid := MenuTargetForKeys(string(devinOnce), []string{"enter"})
	if !hasMenu || !valid || !strings.Contains(wantDevinOnce, "Allow\t") || !strings.Contains(wantDevinOnce, "Once") {
		t.Fatalf("MenuTargetForKeys devin Once = (%q, %v, %v)", wantDevinOnce, hasMenu, valid)
	}
	devinAlways := strings.Replace(string(devinOnce), "→ Once", "→ Always", 1)

	enterSent := false
	if err := PressMenuEnter(
		context.Background(),
		wantDevinOnce,
		true,
		func(context.Context) (string, error) { return string(devinOnce), nil },
		func(context.Context) error { enterSent = true; return nil },
	); err != nil || !enterSent {
		t.Fatalf("exact Devin Once match should send Enter: err=%v sent=%v", err, enterSent)
	}

	enterSent = false
	if err := PressMenuEnter(
		context.Background(),
		wantDevinOnce,
		true,
		func(context.Context) (string, error) { return devinAlways, nil },
		func(context.Context) error { enterSent = true; return nil },
	); !errors.Is(err, ErrMenuChanged) || enterSent {
		t.Fatalf("Devin scope escalation Once->Always must return ErrMenuChanged without Enter: err=%v sent=%v", err, enterSent)
	}

	// Devin 3000.15.14 bare-label compatibility: benign Write(~/proj) matches bare "Allow",
	// while scope selector "←" or "Always" is rejected.
	if !MenuTargetMatches("Allow\tWrite(~/proj)", "Allow") {
		t.Fatal("bare Allow should match benign 3000.15.14 tool hint Write(~/proj)")
	}
	if MenuTargetMatches("Allow\t← ◼◼◼◼ → Always Exec(touch)", "Allow") {
		t.Fatal("bare Allow must reject scope selector Always")
	}
	if MenuTargetMatches("Allow\tAlways", "Allow") {
		t.Fatal("bare Allow must reject Always scope")
	}

	// 2. Codex 0.172 trust prompt ("enter continue · esc back"): arrows + Enter verified.
	codexTrust := strings.Join([]string{
		"  Folder access",
		"  /home/user/projects/demo",
		"  Trust this folder? Codex can read, edit, and run files here.",
		"› 1. Trust and continue",
		"  2. Back to Agent Command Center",
		"  enter continue · esc back",
	}, "\n")
	codexTrustAt2 := strings.Replace(
		strings.Replace(codexTrust, "› 1. Trust and continue", "  1. Trust and continue", 1),
		"  2. Back to Agent Command Center", "› 2. Back to Agent Command Center", 1,
	)
	wantTrust2, hasMenu, valid := MenuTargetForKeys(codexTrust, []string{"down", "enter"})
	if !hasMenu || !valid || wantTrust2 != "2. Back to Agent Command Center" {
		t.Fatalf("Codex trust down+enter = (%q, %v, %v)", wantTrust2, hasMenu, valid)
	}
	enterSent = false
	if err := PressMenuEnter(
		context.Background(),
		wantTrust2,
		true,
		func(context.Context) (string, error) { return codexTrustAt2, nil },
		func(context.Context) error { enterSent = true; return nil },
	); err != nil || !enterSent {
		t.Fatalf("Codex trust cursor on 2 should send Enter: err=%v sent=%v", err, enterSent)
	}
	// Cursor drifted back to option 1 -> MUST refuse Enter!
	enterSent = false
	if err := PressMenuEnter(
		context.Background(),
		wantTrust2,
		true,
		func(context.Context) (string, error) { return codexTrust, nil },
		func(context.Context) error { enterSent = true; return nil },
	); !errors.Is(err, ErrMenuChanged) || enterSent {
		t.Fatalf("Codex trust cursor drift must refuse Enter: err=%v sent=%v", err, enterSent)
	}

	// 3. Antigravity trust prompt ("↑/↓ Navigate · enter Confirm"): unnumbered cursor menu.
	agyTrust := strings.Join([]string{
		"Accessing workspace:",
		"/home/user/projects/demo",
		"",
		"Do you trust the contents of this project?",
		"Antigravity CLI requires permission to read, edit, and execute files here.",
		"",
		"> Yes, I trust this folder",
		"  No, exit",
		"",
		"↑/↓ Navigate · enter Confirm",
	}, "\n")
	agyTrustNo := strings.Replace(
		strings.Replace(agyTrust, "> Yes, I trust this folder", "  Yes, I trust this folder", 1),
		"  No, exit", "> No, exit", 1,
	)
	wantAgyYes, hasMenu, valid := MenuTargetForKeys(agyTrust, []string{"enter"})
	if !hasMenu || !valid || wantAgyYes != "Yes, I trust this folder" {
		t.Fatalf("agy trust enter = (%q, %v, %v)", wantAgyYes, hasMenu, valid)
	}
	enterSent = false
	if err := PressMenuEnter(
		context.Background(),
		wantAgyYes,
		false,
		func(context.Context) (string, error) { return agyTrustNo, nil },
		func(context.Context) error { enterSent = true; return nil },
	); !errors.Is(err, ErrMenuChanged) || enterSent {
		t.Fatalf("agy trust cursor drift Yes->No must refuse Enter: err=%v sent=%v", err, enterSent)
	}

	// 4. Claude Code 2.1.334 approval ("Esc to cancel · Tab to amend"): arrow nav + Enter verified.
	claudeApp := strings.Join([]string{
		" Bash command",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and always allow access to /work/proj from this project",
		"   3. Yes, and switch to auto mode",
		"   4. No",
		" Esc to cancel · Tab to amend",
	}, "\n")
	wantClaudeNo, hasMenu, valid := MenuTargetForKeys(claudeApp, []string{"down", "down", "down", "enter"})
	if !hasMenu || !valid || wantClaudeNo != "4. No" {
		t.Fatalf("claude approval 4. No = (%q, %v, %v)", wantClaudeNo, hasMenu, valid)
	}
	// Cursor still on 1. Yes when user clicked 4. No -> MUST NOT press Enter (never turn Deny into Allow!).
	enterSent = false
	if err := PressMenuEnter(
		context.Background(),
		wantClaudeNo,
		true,
		func(context.Context) (string, error) { return claudeApp, nil },
		func(context.Context) error { enterSent = true; return nil },
	); !errors.Is(err, ErrMenuChanged) || enterSent {
		t.Fatalf("Claude Deny->Allow cursor mismatch must return ErrMenuChanged without Enter: err=%v sent=%v", err, enterSent)
	}
}

func TestDevinScreenCanceledAndRejected(t *testing.T) {
	interrupted, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "13-interrupted.txt"))
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "13-canceled-idle.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "12-rejected-idle.txt"))
	if err != nil {
		t.Fatal(err)
	}
	approval, err := os.ReadFile(filepath.Join("testdata", "devin-screens", "11-approve-exec-r2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !ParseDevinScreen(string(interrupted)).Interrupted || !DevinScreenCanceled(string(interrupted)) {
		t.Fatal("13-interrupted.txt (✱ Canceled. What should Devin do?) must be detected by both ParseDevinScreen and DevinScreenCanceled")
	}
	if !ParseDevinScreen(string(canceled)).Interrupted || !DevinScreenCanceled(string(canceled)) {
		t.Fatal("13-canceled-idle.txt must be detected by both ParseDevinScreen and DevinScreenCanceled")
	}
	if DevinScreenCanceled(string(rejected)) {
		t.Fatal("12-rejected-idle.txt must NOT be detected as DevinScreenCanceled")
	}
	if DevinScreenCanceled(string(approval)) {
		t.Fatal("11-approve-exec-r2.txt (active approval) must NOT be detected as DevinScreenCanceled")
	}

	// Devin DB parser: rejected tool result must transition status to idle (not stuck busy).
	d := NewDevin()
	d.Feed([]byte(strings.Join([]string{
		`{"k":"s","title":"deny test"}`,
		`{"k":"u","n":1,"id":"u1","c":"run touch denied-devin.txt"}`,
		`{"k":"a","n":2,"id":"a1","fin":"tool_calls","tc":[{"id":"call-1","name":"exec","a":{"command":"touch denied-devin.txt"}}]}`,
		`{"k":"r","n":3,"id":"r1","call":"call-1","ok":false,"fail":"rejected","c":"Tool execution was rejected by the user"}`,
	}, "\n") + "\n"))
	if d.Status() != "idle" {
		t.Fatalf("Devin status after rejected tool = %q, want idle", d.Status())
	}
	if !d.LastRejected() || d.LastCanceled() {
		t.Fatalf("Devin flags after rejected tool = (rejected=%v, canceled=%v), want (true, false)", d.LastRejected(), d.LastCanceled())
	}
	// Content-only rejection (no explicit fail field) also yields idle.
	d2 := NewDevin()
	d2.Feed([]byte(strings.Join([]string{
		`{"k":"u","n":1,"id":"u1","c":"run touch denied-devin.txt"}`,
		`{"k":"a","n":2,"id":"a1","fin":"tool_calls","tc":[{"id":"call-1","name":"exec","a":{"command":"touch denied-devin.txt"}}]}`,
		`{"k":"r","n":3,"id":"r1","call":"call-1","ok":false,"c":"Tool execution was rejected by the user"}`,
	}, "\n") + "\n"))
	if d2.Status() != "idle" || !d2.LastRejected() {
		t.Fatalf("Devin content-only rejection = (status=%q, rejected=%v), want (idle, true)", d2.Status(), d2.LastRejected())
	}

	// Devin response_interrupted system row ("int"): idle, LastCanceled=true bound to user ID,
	// and a subsequent user turn invalidates the previous turn's cancel state.
	d3 := NewDevin()
	d3.Feed([]byte(strings.Join([]string{
		`{"k":"u","n":51,"id":"u-turn-1","c":"Write an essay"}`,
		`{"k":"a","n":53,"id":"a-turn-1","c":"Partial essay..."}`,
		`{"k":"int","n":54,"id":"sys-int-1","c":"[Response interrupted by user]"}`,
	}, "\n") + "\n"))
	if d3.Status() != "idle" || !d3.LastCanceled() || d3.LastUserID() != "u-turn-1" || d3.CanceledUserID() != "u-turn-1" {
		t.Fatalf("Devin after int row = (status=%q, canceled=%v, uid=%q, cuid=%q)", d3.Status(), d3.LastCanceled(), d3.LastUserID(), d3.CanceledUserID())
	}
	all := d3.Since(0)
	if len(all) != 3 || all[2].Role != RoleNote || len(all[2].Parts) == 0 || all[2].Parts[0].Text != "[Request interrupted by user]" {
		t.Fatalf("Devin int row entries = %+v, want trailing [Request interrupted by user] note", all)
	}
	// New user turn invalidates previous cancel.
	d3.Feed([]byte(strings.Join([]string{
		`{"k":"u","n":55,"id":"u-turn-2","c":"Next question"}`,
		`{"k":"a","n":56,"id":"a-turn-2","c":"All done."}`,
	}, "\n") + "\n"))
	if d3.LastCanceled() || d3.LastUserID() != "u-turn-2" || d3.CanceledUserID() != "" {
		t.Fatalf("new user turn must invalidate prior cancel: canceled=%v uid=%q cuid=%q", d3.LastCanceled(), d3.LastUserID(), d3.CanceledUserID())
	}
}

func TestMenuParitySharedFixtures(t *testing.T) {
	type parityCase struct {
		Name              string   `json:"name"`
		Agent             string   `json:"agent"`
		File              string   `json:"file"`
		Selected          int      `json:"selected"`
		Scrolled          bool     `json:"scrolled"`
		PromptDiffersFrom string   `json:"prompt_differs_from"`
		Labels            []string `json:"labels"`
		CheckAskOwn       bool     `json:"check_ask_own"`
		AskOwn            int      `json:"ask_own"`
		AskOwnDraft       string   `json:"ask_own_draft"`
		CheckAskMulti     bool     `json:"check_ask_multi"`
		AskMulti          bool     `json:"ask_multi"`
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []parityCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 6 {
		t.Fatalf("expected >= 6 parity cases, got %d", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			screenBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", tc.File))
			if err != nil {
				t.Fatal(err)
			}
			m, ok := ParseChoiceMenuFor(tc.Agent, string(screenBytes))
			if !ok {
				t.Fatalf("ParseChoiceMenuFor(%q, %s) failed", tc.Agent, tc.File)
			}
			if m.Selected != tc.Selected {
				t.Fatalf("selected = %d, want %d", m.Selected, tc.Selected)
			}
			if m.Scrolled != tc.Scrolled {
				t.Fatalf("scrolled = %v, want %v", m.Scrolled, tc.Scrolled)
			}
			if len(m.Options) != len(tc.Labels) {
				t.Fatalf("options len = %d (%+v), want %d (%v)", len(m.Options), m.Options, len(tc.Labels), tc.Labels)
			}
			for i, want := range tc.Labels {
				if m.Options[i].Label != want {
					t.Fatalf("option[%d].Label = %q, want %q", i, m.Options[i].Label, want)
				}
			}
			if tc.CheckAskOwn {
				if m.OwnNumber != tc.AskOwn || m.OwnDraft != tc.AskOwnDraft {
					t.Fatalf("ParsedMenu own = (%d, %q), want (%d, %q)", m.OwnNumber, m.OwnDraft, tc.AskOwn, tc.AskOwnDraft)
				}
				sem, semOK := ParseClaudePromptSemantic(string(screenBytes))
				if !semOK || sem.Kind != PromptKindClaudeAsk {
					t.Fatalf("ParseClaudePromptSemantic(%s) failed: ok=%v sem=%+v", tc.File, semOK, sem)
				}
				if sem.OwnNumber != tc.AskOwn || sem.OwnDraft != tc.AskOwnDraft {
					t.Fatalf("PromptSemantic own = (%d, %q), want (%d, %q)", sem.OwnNumber, sem.OwnDraft, tc.AskOwn, tc.AskOwnDraft)
				}
				if tc.CheckAskMulti {
					hasCb := false
					for _, o := range sem.Options {
						if o.Checkbox {
							hasCb = true
							break
						}
					}
					if hasCb != tc.AskMulti {
						t.Fatalf("PromptSemantic multi = %v, want %v", hasCb, tc.AskMulti)
					}
				}
			}
			if tc.PromptDiffersFrom != "" {
				otherBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", tc.PromptDiffersFrom))
				if err != nil {
					t.Fatal(err)
				}
				if MenuPromptSameFor(tc.Agent, string(screenBytes), string(otherBytes)) {
					t.Fatalf("MenuPromptSameFor(%q, %s, %s) = true, want false", tc.Agent, tc.File, tc.PromptDiffersFrom)
				}
			}
		})
	}
}

func TestResolveMenuEnterTargetFailClosed(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	narrowClaude, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-narrow-60-permanent-allow.txt"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unreadable screen (no cursor item) -> ErrMenuUnreadable.
	if _, err := ResolveMenuEnterTarget("claude", "plain terminal output\nwith no menu\n", []string{"enter"}, "Yes"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("unreadable screen err = %v, want ErrMenuUnreadable", err)
	}

	// 2. Out-of-bounds navigation (unresolvable target) -> ErrMenuUnreadable.
	if _, err := ResolveMenuEnterTarget("claude", string(narrowClaude), []string{"down", "down", "down", "enter"}, "No"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("out-of-bounds target err = %v, want ErrMenuUnreadable", err)
	}

	// 3. Target name disagrees with frontend clicked choice -> ErrMenuUnreadable.
	if _, err := ResolveMenuEnterTarget("claude", string(narrowClaude), []string{"enter"}, "No"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("choice name mismatch err = %v, want ErrMenuUnreadable", err)
	}

	// 4. Matching narrow 60-col permanent-allow choice resolves cleanly.
	got, err := ResolveMenuEnterTarget("claude", string(narrowClaude), []string{"down", "down", "enter"}, "No")
	if err != nil || got != "3. No" {
		t.Fatalf("matching narrow-60 No = (%q, %v), want (3. No, nil)", got, err)
	}

	// 5. Empty target NEVER passes through PressMenuEnterFor.
	sent := false
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		string(narrowClaude),
		"",
		false,
		func(context.Context) (string, error) { return string(narrowClaude), nil },
		func(context.Context) error { sent = true; return nil },
	); !errors.Is(err, ErrMenuUnreadable) || sent {
		t.Fatalf("empty wantTarget must fail closed with ErrMenuUnreadable without sending Enter: err=%v sent=%v", err, sent)
	}
}

func TestParseChoiceMenuClaudeBesidePreviewAndTruncation(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	// Exact real Claude Code 2.1.312 screen (option 2 selected, 1 line hidden)
	// plus the three required variants: opt 1 selected + truncated, N>1 lines
	// hidden, and untruncated preview.
	fixtures := []struct {
		name       string
		file       string
		wantSel    int
		wantTarget string
	}{
		{"truncated-opt2", "claude-preview-truncated-opt2.txt", 1, "2. SQLite"},
		{"truncated-opt1", "claude-preview-truncated-opt1.txt", 0, "1. PostgreSQL"},
		{"truncated-multi-lines", "claude-preview-truncated-multi-lines.txt", 1, "2. SQLite"},
		{"untruncated", "claude-preview-untruncated.txt", 1, "2. SQLite"},
	}
	wantLabels := []string{"PostgreSQL", "SQLite", "Redis"}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			screen := string(raw)
			for _, ag := range []string{"claude", ""} {
				m, ok := ParseChoiceMenuFor(ag, screen)
				if !ok {
					t.Fatalf("ParseChoiceMenuFor(%q, %s) failed", ag, tc.file)
				}
				if m.Selected != tc.wantSel {
					t.Fatalf("agent=%q selected = %d, want %d", ag, m.Selected, tc.wantSel)
				}
				if len(m.Options) != len(wantLabels) {
					t.Fatalf("agent=%q options len = %d (%+v), want %d", ag, len(m.Options), m.Options, len(wantLabels))
				}
				for i, want := range wantLabels {
					if m.Options[i].Label != want {
						t.Fatalf("agent=%q option[%d].Label = %q, want %q", ag, i, m.Options[i].Label, want)
					}
				}
				if m.Options[m.Selected].Target != tc.wantTarget {
					t.Fatalf("agent=%q selected Target = %q, want %q", ag, m.Options[m.Selected].Target, tc.wantTarget)
				}
			}
			got, err := ResolveMenuEnterTarget("claude", screen, []string{"enter"}, wantLabels[tc.wantSel])
			if err != nil || got != tc.wantTarget {
				t.Fatalf("ResolveMenuEnterTarget(%s) = (%q, %v), want (%q, nil)", tc.file, got, err, tc.wantTarget)
			}
			sent := false
			if err := PressMenuEnterFor(
				context.Background(),
				"claude",
				screen,
				tc.wantTarget,
				true,
				func(context.Context) (string, error) { return screen, nil },
				func(context.Context) error { sent = true; return nil },
			); err != nil || !sent {
				t.Fatalf("PressMenuEnterFor(%s) = (err=%v, sent=%v), want (nil, true)", tc.file, err, sent)
			}
		})
	}

	// Partial overlap: preview box beside only options 1-2 while options 3-4 have no preview box.
	t.Run("partial-overlap-shorter-box", func(t *testing.T) {
		screen := strings.Join([]string{
			"←  ☐ Database  ☐ Features  ✔ Submit  →",
			"",
			"Which database should the service use?",
			"",
			"❯ 1. PostgreSQL                   ┌──────────────────────────────────────────┐",
			"  2. SQLite                       ├─── ✂ ─── 3 lines hidden ─────────────────┤",
			"  3. Redis                        └──────────────────────────────────────────┘",
			"  4. MySQL",
			"",
			"                                  Notes: press n to add notes",
			"",
			"──────────────────────────────────────────────────────────────────────────────────────────────────",
			"  Chat about this",
			"",
			"Enter to select · ↑/↓ to navigate · n to add notes · Tab to switch questions · Esc to cancel",
		}, "\n")
		m, ok := ParseChoiceMenuFor("claude", screen)
		if !ok || m.Selected != 0 || len(m.Options) != 4 {
			t.Fatalf("shorter-box = (ok=%v, m=%+v), want 4 options selected=0", ok, m)
		}
		for i, want := range []string{"PostgreSQL", "SQLite", "Redis", "MySQL"} {
			if m.Options[i].Label != want {
				t.Fatalf("option[%d].Label = %q, want %q", i, m.Options[i].Label, want)
			}
		}
	})

	// Partial overlap: preview box starts at option 2 and extends below option 3 (truncation line below last option).
	t.Run("partial-overlap-taller-box-truncation-below", func(t *testing.T) {
		screen := strings.Join([]string{
			"←  ☐ Database  ☐ Features  ✔ Submit  →",
			"",
			"Which database should the service use?",
			"",
			"  1. PostgreSQL",
			"❯ 2. SQLite                       ┌──────────────────────────────────────────┐",
			"  3. Redis                        │ db.Open(\"sqlite\", \"app.db\")              │",
			"                                  │ // embedded                              │",
			"                                  ├─── ✂ ─── 4 lines hidden ─────────────────┤",
			"                                  └──────────────────────────────────────────┘",
			"",
			"                                  Notes: press n to add notes",
			"",
			"──────────────────────────────────────────────────────────────────────────────────────────────────",
			"  Chat about this",
			"",
			"Enter to select · ↑/↓ to navigate · n to add notes · Tab to switch questions · Esc to cancel",
		}, "\n")
		m, ok := ParseChoiceMenuFor("claude", screen)
		if !ok || m.Selected != 1 || len(m.Options) != 3 {
			t.Fatalf("taller-box = (ok=%v, m=%+v), want 3 options selected=1", ok, m)
		}
		for i, want := range wantLabels {
			if m.Options[i].Label != want {
				t.Fatalf("option[%d].Label = %q, want %q", i, m.Options[i].Label, want)
			}
		}
	})

	// Wrapped CJK option label beside preview box with scroll note and wrapped Notes hint.
	t.Run("wrapped-label-and-notes-beside-preview", func(t *testing.T) {
		screen := strings.Join([]string{
			"生产镜像落后 main 共 23 个提交。这次上线要带哪些？",
			"",
			"❯ 1. 只上我这 3 个修复（推荐）    ┌───────────────────────────────────┐",
			"  2. 从 main 构建，全部一起上     │ a                                 │",
			"  3. 先只上 3 个修复，deck        ├─── ✂ ─── 2 lines hidden ──────────┤",
			"    compose 另约时间              └───────────────────────────────────┘",
			"",
			"                                  Notes: press n to add",
			"                                  notes",
			"",
			"───────────────────────────────────────────────────────────────────────",
			"  Chat about this",
			" ↑ 3 more lines",
			"Enter to select · ↑/↓ to navigate · n to add notes · Esc to cancel",
		}, "\n")
		m, ok := ParseChoiceMenuFor("claude", screen)
		if !ok || m.Selected != 0 || len(m.Options) != 3 {
			t.Fatalf("wrapped-label = (ok=%v, m=%+v), want 3 options selected=0", ok, m)
		}
		if m.Options[2].Label != "先只上 3 个修复，deck compose 另约时间" {
			t.Fatalf("option[2].Label = %q, want wrapped full label", m.Options[2].Label)
		}
	})

	// Fail-closed: cursor on "❯ Chat about this" must NOT pretend an option is selected.
	t.Run("cursor-on-chat-about-this-fails-closed", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-preview-truncated-opt2.txt"))
		if err != nil {
			t.Fatal(err)
		}
		onChat := strings.Replace(string(raw), "❯ 2. SQLite", "  2. SQLite", 1)
		onChat = strings.Replace(onChat, "  Chat about this", "❯ Chat about this", 1)
		if m, ok := ParseChoiceMenuFor("claude", onChat); ok {
			t.Fatalf("cursor on Chat about this must not parse as option menu, got %+v", m)
		}
	})
}

func TestParseChoiceMenuClaudeMultiSelectSubmit(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	wantLabels := []string{
		"[✔] Search",
		"[ ] Export",
		"[✔] Webhooks",
		"[ ] Type something",
		"Submit",
		"Chat about this",
	}
	wantTargets := []string{
		"1. [✔] Search",
		"2. [ ] Export",
		"3. [✔] Webhooks",
		"4. [ ] Type something",
		"Submit",
		"5. Chat about this",
	}

	readFix := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", "menu-parity", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	opt1Scr := readFix("claude-multiselect-opt1.txt")
	submitScr := readFix("claude-multiselect-submit.txt")
	opt4Scr := readFix("claude-multiselect-opt4.txt")

	cases := []struct {
		name    string
		screen  string
		wantSel int
	}{
		{"opt1", opt1Scr, 0},
		{"submit", submitScr, 4},
		{"opt4", opt4Scr, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ag := range []string{"claude", ""} {
				m, ok := ParseChoiceMenuFor(ag, tc.screen)
				if !ok {
					t.Fatalf("ParseChoiceMenuFor(%q) failed", ag)
				}
				if m.Selected != tc.wantSel {
					t.Fatalf("agent=%q selected = %d, want %d", ag, m.Selected, tc.wantSel)
				}
				if len(m.Options) != len(wantLabels) {
					t.Fatalf("agent=%q options len = %d (%+v), want %d", ag, len(m.Options), m.Options, len(wantLabels))
				}
				for i := range wantLabels {
					if m.Options[i].Label != wantLabels[i] || m.Options[i].Target != wantTargets[i] {
						t.Fatalf("agent=%q option[%d] = (%q, %q), want (%q, %q)", ag, i, m.Options[i].Label, m.Options[i].Target, wantLabels[i], wantTargets[i])
					}
				}
			}
		})
	}

	// Pressing down 4 times from option 1 targets Submit.
	down4 := []string{"down", "down", "down", "down", "enter"}
	got, err := ResolveMenuEnterTarget("claude", opt1Scr, down4, "Submit")
	if err != nil || got != "Submit" {
		t.Fatalf("ResolveMenuEnterTarget(opt1, 4x down + enter) = (%q, %v), want (Submit, nil)", got, err)
	}
	gotTarget, hasMenu, valid := MenuTargetForKeys(opt1Scr, down4)
	if !hasMenu || !valid || gotTarget != "Submit" {
		t.Fatalf("MenuTargetForKeys(opt1, 4x down + enter) = (%q, %v, %v), want (Submit, true, true)", gotTarget, hasMenu, valid)
	}

	// Pressing down 1 time from option 4 targets Submit.
	if got, err := ResolveMenuEnterTarget("claude", opt4Scr, []string{"down", "enter"}, "Submit"); err != nil || got != "Submit" {
		t.Fatalf("ResolveMenuEnterTarget(opt4, down + enter) = (%q, %v), want (Submit, nil)", got, err)
	}

	// Pressing enter directly when cursor is on Submit succeeds and passes PressMenuEnterFor.
	if got, err := ResolveMenuEnterTarget("claude", submitScr, []string{"enter"}, ""); err != nil || got != "Submit" {
		t.Fatalf("ResolveMenuEnterTarget(submit, enter) = (%q, %v), want (Submit, nil)", got, err)
	}
	sent := false
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		submitScr,
		"Submit",
		true,
		func(context.Context) (string, error) { return submitScr, nil },
		func(context.Context) error { sent = true; return nil },
	); err != nil || !sent {
		t.Fatalf("PressMenuEnterFor(submit) = (err=%v, sent=%v), want (nil, true)", err, sent)
	}
	// Safety: if live cursor drifted back to option 1, PressMenuEnterFor refuses with ErrMenuChanged.
	sent = false
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		submitScr,
		"Submit",
		true,
		func(context.Context) (string, error) { return opt1Scr, nil },
		func(context.Context) error { sent = true; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent {
		t.Fatalf("PressMenuEnterFor(submit vs opt1) = (err=%v, sent=%v), want (ErrMenuChanged, false)", err, sent)
	}

	// Unnumbered "  Chat about this" footer below Submit (both "❯    Submit" and "❯ Submit").
	t.Run("unnumbered-chat-footer", func(t *testing.T) {
		unnumbered := strings.Replace(submitScr, "  5. Chat about this", "  Chat about this", 1)
		for _, scr := range []string{unnumbered, strings.Replace(unnumbered, "❯    Submit", "❯ Submit", 1)} {
			m, ok := ParseChoiceMenuFor("claude", scr)
			if !ok || m.Selected != 4 || len(m.Options) != 5 || m.Options[4].Target != "Submit" {
				t.Fatalf("unnumbered chat footer = (ok=%v, m=%+v), want 5 options selected=4 (Submit)", ok, m)
			}
		}
	})

	// Multi-select WITH side-by-side preview box (both shorter box above Submit and box extending alongside Submit).
	t.Run("beside-preview-with-submit", func(t *testing.T) {
		besideShorter := strings.Join([]string{
			"←  ☒ Database  ☒ Features  ✔ Submit  →",
			"",
			"Which features should be on at launch?",
			"",
			"❯ 1. [✔] Search                   ┌──────────────────────────────────────────┐",
			"  2. [ ] Export                   │ // full-text search                      │",
			"  3. [✔] Webhooks                 ├─── ✂ ─── 2 lines hidden ─────────────────┤",
			"  4. [ ] Type something           └──────────────────────────────────────────┘",
			"     Submit",
			"",
			"                                  Notes: press n to add notes",
			"",
			"──────────────────────────────────────────────────────────────────────────────────────────────────",
			"  Chat about this",
			"",
			"Enter to select · ↑/↓ to navigate · n to add notes · Tab to switch questions · Esc to cancel",
		}, "\n")
		m, ok := ParseChoiceMenuFor("claude", besideShorter)
		if !ok || m.Selected != 0 || len(m.Options) != 5 {
			t.Fatalf("besideShorter = (ok=%v, m=%+v), want 5 options selected=0", ok, m)
		}
		if m.Options[3].Label != "[ ] Type something" || m.Options[4].Target != "Submit" {
			t.Fatalf("besideShorter opt3/opt4 = (%+v, %+v), Submit must not merge into opt4", m.Options[3], m.Options[4])
		}
		if got, err := ResolveMenuEnterTarget("claude", besideShorter, down4, "Submit"); err != nil || got != "Submit" {
			t.Fatalf("besideShorter 4x down + enter = (%q, %v), want (Submit, nil)", got, err)
		}

		besideOnSubmit := strings.Join([]string{
			"←  ☒ Database  ☒ Features  ✔ Submit  →",
			"",
			"Which features should be on at launch?",
			"",
			"  1. [✔] Search                   ┌──────────────────────────────────────────┐",
			"  2. [ ] Export                   │ // full-text search                      │",
			"  3. [✔] Webhooks                 ├─── ✂ ─── 2 lines hidden ─────────────────┤",
			"  4. [ ] Type something           │ // custom input                          │",
			"❯    Submit                       └──────────────────────────────────────────┘",
			"",
			"                                  Notes: press n to add notes",
			"",
			"──────────────────────────────────────────────────────────────────────────────────────────────────",
			"  Chat about this",
			"",
			"Enter to select · ↑/↓ to navigate · n to add notes · Tab to switch questions · Esc to cancel",
		}, "\n")
		m2, ok := ParseChoiceMenuFor("claude", besideOnSubmit)
		if !ok || m2.Selected != 4 || len(m2.Options) != 5 || m2.Options[4].Target != "Submit" {
			t.Fatalf("besideOnSubmit = (ok=%v, m=%+v), want 5 options selected=4 (Submit)", ok, m2)
		}
		if m2.Options[3].Label != "[ ] Type something" {
			t.Fatalf("besideOnSubmit opt3.Label = %q, want [ ] Type something", m2.Options[3].Label)
		}
	})

	// 4-space continuation line must NOT merge when there is no side-by-side preview box.
	t.Run("no-four-space-continuation-without-beside-preview", func(t *testing.T) {
		noPreview := strings.Join([]string{
			"←  ☒ Database  ☒ Features  ✔ Submit  →",
			"",
			"Which features should be on at launch?",
			"",
			"❯ 1. PostgreSQL",
			"  2. SQLite",
			"  3. Type something.",
			"    not-a-continuation",
			"──────────────────────────────────────────────────────────────────────────────────────────────────",
			"  4. Chat about this",
			"",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		if m, ok := ParseChoiceMenuFor("claude", noPreview); ok {
			for _, o := range m.Options {
				if strings.Contains(o.Label, "not-a-continuation") {
					t.Fatalf("4-space line merged into label without beside preview: %+v", m.Options)
				}
			}
		}
	})
}

func TestParseChoiceMenuReview1208TitledBorder(t *testing.T) {
	baseLines := []string{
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
	}
	for _, border := range []string{
		"──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─",
		"─────────────────────────────────────────────────────── my-feature-session ─",
		"━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ Acme 团队内部博客系统 ━",
	} {
		screen := strings.Join(append(append([]string(nil), baseLines...), border), "\n")
		m, ok := ParseChoiceMenuFor("claude", screen)
		if !ok {
			t.Fatalf("ParseChoiceMenuFor failed with border %q", border)
		}
		if len(m.Options) != 2 || m.Options[0].Label != "Submit answers" || m.Options[1].Label != "Cancel" || m.Selected != 0 {
			t.Fatalf("unexpected menu for %q: %+v", border, m)
		}
	}
	// Plain trailing text (no border dashes) must still be rejected.
	bad := strings.Join(append(append([]string(nil), baseLines...), "Acme 团队内部博客系统"), "\n")
	if m, ok := ParseChoiceMenuFor("claude", bad); ok {
		t.Fatalf("arbitrary trailing line must not parse as menu: %+v", m)
	}
}

func TestResolveMenuDigitTarget(t *testing.T) {
	// 1. Real Codex narrow-60 wrapped approval screen (option 2 wraps across 5 lines).
	codexNarrowBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "codex-narrow-60-wrapped-hyphen.txt"))
	if err != nil {
		t.Fatal(err)
	}
	codexNarrow := string(codexNarrowBytes)
	m, ok := ParseChoiceMenuFor("codex", codexNarrow)
	if !ok || len(m.Options) != 3 {
		t.Fatalf("ParseChoiceMenuFor(codex, narrow) = (ok=%v, m=%+v), want 3 options", ok, m)
	}
	for i, opt := range m.Options {
		if opt.Number != i+1 {
			t.Fatalf("codex option[%d].Number = %d, want %d", i, opt.Number, i+1)
		}
	}
	wantOpt2Label := "Yes, and don't ask again for commands that start with `touch /home/demo/projects/corral-gateway/very-long-service-name/internal/pkg/sub-module/made-by-codex-narrow-test.txt` in this workspace permanently (p)"
	if got, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"1"}, "Yes, proceed (y)"); err != nil || got != "1. Yes, proceed (y)" {
		t.Fatalf("codex digit 1 = (%q, %v), want (1. Yes, proceed (y), nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"2"}, wantOpt2Label); err != nil || got != "2. "+wantOpt2Label {
		t.Fatalf("codex digit 2 = (%q, %v), want (2. %s, nil)", got, err, wantOpt2Label)
	}
	if got, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"3"}, "No, and tell Codex what to do differently (esc)"); err != nil || got != "3. No, and tell Codex what to do differently (esc)" {
		t.Fatalf("codex digit 3 = (%q, %v), want (3. No..., nil)", got, err)
	}
	// Empty wantChoice must fail closed (single-digit menu replies require choice).
	if _, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"2"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("codex digit 2 empty wantChoice err = %v, want ErrMenuUnreadable", err)
	}
	// Mismatched wantChoice must fail closed.
	if _, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"2"}, "Yes, proceed (y)"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("codex digit 2 mismatched wantChoice err = %v, want ErrMenuUnreadable", err)
	}
	// Non-existent digit must fail closed.
	if _, err := ResolveMenuDigitTarget("codex", codexNarrow, []string{"4"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("codex digit 4 err = %v, want ErrMenuUnreadable", err)
	}
	// Existing Enter path remains unchanged.
	if got, err := ResolveMenuEnterTarget("codex", codexNarrow, []string{"down", "enter"}, wantOpt2Label); err != nil || got != "2. "+wantOpt2Label {
		t.Fatalf("codex enter path = (%q, %v), want (2. %s, nil)", got, err, wantOpt2Label)
	}

	// 2. Real Codex plan confirmation fixture.
	codexPlanBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "plan-codex-implement.txt"))
	if err != nil {
		t.Fatal(err)
	}
	codexPlan := string(codexPlanBytes)
	if got, err := ResolveMenuDigitTarget("codex", codexPlan, []string{"2"}, "No, stay in Plan mode Continue planning with the model."); err != nil || got != "2. No, stay in Plan mode Continue planning with the model." {
		t.Fatalf("codex plan digit 2 = (%q, %v)", got, err)
	}

	// 3. Wrapped option text onto second line: printed option numbers stay aligned, never shifted.
	wrappedScreen := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"  $ make deploy-staging",
		"",
		"› 1. Yes, proceed for this command only",
		"     after checking workspace state (y)",
		"  2. Yes, and don't ask again for",
		"     commands starting with make deploy (p)",
		"  3. No, and tell Codex what to do",
		"     differently instead (esc)",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	if got, err := ResolveMenuDigitTarget("codex", wrappedScreen, []string{"2"}, "Yes, and don't ask again for commands starting with make deploy (p)"); err != nil || got != "2. Yes, and don't ask again for commands starting with make deploy (p)" {
		t.Fatalf("wrapped option digit 2 = (%q, %v)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("codex", wrappedScreen, []string{"3"}, "No, and tell Codex what to do differently instead (esc)"); err != nil || got != "3. No, and tell Codex what to do differently instead (esc)" {
		t.Fatalf("wrapped option digit 3 = (%q, %v)", got, err)
	}
	if _, err := ResolveMenuDigitTarget("codex", wrappedScreen, []string{"2"}, "No, and tell Codex what to do differently instead (esc)"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("wrapped option digit 2 mismatch err = %v, want ErrMenuUnreadable", err)
	}

	// 4. Non-digit key sequences are unhandled (return "", nil) so callers keep existing branches.
	for _, keys := range [][]string{
		nil,
		{},
		{"esc"},
		{"0"},
		{"enter"},
		{"down"},
		{"1", "enter"},
		{"down", "2"},
	} {
		if got, err := ResolveMenuDigitTarget("codex", codexNarrow, keys, ""); err != nil || got != "" {
			t.Fatalf("non-digit keys %v = (%q, %v), want (\"\", nil)", keys, got, err)
		}
	}

	// 5. No menu on screen, unnumbered cursor menu, duplicate numbers, and 0-based numbering all fail closed.
	if _, err := ResolveMenuDigitTarget("codex", "plain terminal output\nno menu here\n", []string{"1"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("no menu err = %v, want ErrMenuUnreadable", err)
	}
	agyBoxed, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "agy-boxed-trust.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveMenuDigitTarget("agy", string(agyBoxed), []string{"1"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("unnumbered cursor menu digit 1 err = %v, want ErrMenuUnreadable", err)
	}
	badMenus := map[string]string{
		"duplicate-numbers": "Would you like to proceed?\n› 1. Yes\n  1. No\n\nPress enter to confirm or esc to cancel\n",
		"zero-based":        "Would you like to proceed?\n› 0. Yes\n  1. No\n\nPress enter to confirm or esc to cancel\n",
		"skipped-number":    "Would you like to proceed?\n› 1. Yes\n  3. No\n\nPress enter to confirm or esc to cancel\n",
	}
	for name, scr := range badMenus {
		if _, err := ResolveMenuDigitTarget("codex", scr, []string{"1"}, ""); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("%s digit 1 err = %v, want ErrMenuUnreadable", name, err)
		}
	}

	// 6. Claude Code fixtures (narrow approval, beside preview, and multi-select with unnumbered Submit).
	claudeNarrowBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-narrow-60-permanent-allow.txt"))
	if err != nil {
		t.Fatal(err)
	}
	claudeNarrow := string(claudeNarrowBytes)
	if got, err := ResolveMenuDigitTarget("claude", claudeNarrow, []string{"1"}, "Yes"); err != nil || got != "1. Yes" {
		t.Fatalf("claude narrow digit 1 = (%q, %v), want (1. Yes, nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("claude", claudeNarrow, []string{"3"}, "No"); err != nil || got != "3. No" {
		t.Fatalf("claude narrow digit 3 = (%q, %v), want (3. No, nil)", got, err)
	}
	if _, err := ResolveMenuDigitTarget("claude", claudeNarrow, []string{"3"}, "Yes"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("claude narrow digit 3 mismatch err = %v, want ErrMenuUnreadable", err)
	}

	claudePreviewBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-preview-truncated-opt2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveMenuDigitTarget("claude", string(claudePreviewBytes), []string{"2"}, "SQLite"); err != nil || got != "2. SQLite" {
		t.Fatalf("claude preview digit 2 = (%q, %v), want (2. SQLite, nil)", got, err)
	}

	claudeMultiBytes, err := os.ReadFile(filepath.Join("testdata", "menu-parity", "claude-multiselect-opt1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	claudeMulti := string(claudeMultiBytes)
	if got, err := ResolveMenuDigitTarget("claude", claudeMulti, []string{"2"}, "Export"); err != nil || !strings.HasPrefix(got, "2. ") {
		t.Fatalf("claude multiselect digit 2 = (%q, %v), want prefix 2.", got, err)
	}
	if _, err := ResolveMenuDigitTarget("claude", claudeMulti, []string{"2"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("claude multiselect digit 2 empty choice err = %v, want ErrMenuUnreadable", err)
	}
	// Multi-select has 4 numbered options + unnumbered Submit row: digit 5 must not match Submit.
	if _, err := ResolveMenuDigitTarget("claude", claudeMulti, []string{"5"}, "Submit"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("claude multiselect digit 5 for unnumbered Submit err = %v, want ErrMenuUnreadable", err)
	}
}

func TestResolveSemanticDigitTarget(t *testing.T) {
	// 1. Real Claude Code 2.1.334 approval screen fixture.
	approvalBytes, err := os.ReadFile(filepath.Join("..", "web", "testdata", "trust-screens", "claude-approval-2.1.334.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sem, ok := ParseClaudePromptSemantic(string(approvalBytes))
	if !ok {
		t.Fatalf("ParseClaudePromptSemantic failed on claude-approval-2.1.334.txt")
	}
	if got, err := ResolveSemanticDigitTarget(sem, []string{"1"}, "Yes"); err != nil || got != "1. Yes" {
		t.Fatalf("semantic digit 1 Yes = (%q, %v), want (1. Yes, nil)", got, err)
	}
	if _, err := ResolveSemanticDigitTarget(sem, []string{"1"}, "No"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic digit 1 No err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveSemanticDigitTarget(sem, []string{"4"}, "No"); err != nil || got != "4. No" {
		t.Fatalf("semantic digit 4 No = (%q, %v), want (4. No, nil)", got, err)
	}
	if _, err := ResolveSemanticDigitTarget(sem, []string{"4"}, "Yes"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic digit 4 Yes err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveSemanticDigitTarget(sem, []string{"5"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic digit 5 out-of-range err = %v, want ErrMenuUnreadable", err)
	}
	// Non-digit keys are unhandled (return "", nil).
	for _, keys := range [][]string{{"enter"}, {"esc"}, {"down", "enter"}, {"1", "enter"}} {
		if got, err := ResolveSemanticDigitTarget(sem, keys, "No"); err != nil || got != "" {
			t.Fatalf("semantic non-digit %v = (%q, %v), want (\"\", nil)", keys, got, err)
		}
	}

	// 2. Real Claude Code 2.1.341 multi-select screen: bare label and matching checkbox prefix both pass; wrong checkbox/label fails.
	multiBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	multiSem, ok := ParseClaudePromptSemantic(string(multiBytes))
	if !ok {
		t.Fatalf("ParseClaudePromptSemantic failed on real-2.1.341-askmulti-q2-multi.txt")
	}
	if got, err := ResolveSemanticDigitTarget(multiSem, []string{"2"}, "Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("semantic multi digit 2 Export = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	if got, err := ResolveSemanticDigitTarget(multiSem, []string{"2"}, "[ ] Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("semantic multi digit 2 [ ] Export = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	if _, err := ResolveSemanticDigitTarget(multiSem, []string{"2"}, "[✔] Export"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic multi digit 2 mismatched checkbox err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveSemanticDigitTarget(multiSem, []string{"2"}, "Webhooks"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic multi digit 2 wrong label err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveSemanticDigitTarget(multiSem, []string{"5"}, "Next"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic multi digit 5 Submit row err = %v, want ErrMenuUnreadable", err)
	}

	// 3. Printed option number (never slice index + 1) and numeric-prefix option label preservation.
	customSem := &PromptSemantic{
		Options: []PromptOption{
			{Number: 1, Label: "2. Canary", Target: "1. 2. Canary"},
			{Number: 2, Label: "Canary", Target: "2. Canary"},
		},
	}
	if _, err := ResolveSemanticDigitTarget(customSem, []string{"2"}, "2. Canary"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic digit 2 with row-1 numeric-prefixed label err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveSemanticDigitTarget(customSem, []string{"1"}, "2. Canary"); err != nil || got != "1. 2. Canary" {
		t.Fatalf("semantic digit 1 with numeric-prefixed label = (%q, %v), want (1. 2. Canary, nil)", got, err)
	}
	// Duplicate printed numbers must fail closed.
	dupSem := &PromptSemantic{
		Options: []PromptOption{
			{Number: 1, Label: "Yes", Target: "1. Yes"},
			{Number: 1, Label: "No", Target: "1. No"},
		},
	}
	if _, err := ResolveSemanticDigitTarget(dupSem, []string{"1"}, "Yes"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic duplicate numbers err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveSemanticDigitTarget(nil, []string{"1"}, "Yes"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("nil semantic err = %v, want ErrMenuUnreadable", err)
	}
}

func TestResolveMenuDigitTargetNumericPrefixNotStripped(t *testing.T) {
	codexScreen := strings.Join([]string{
		"Which release track should be deployed?",
		"› 1. 2. Canary",
		"  2. Canary",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	agyScreen := strings.Join([]string{
		"Which release track should be deployed?",
		"› 1. 2. Canary",
		"  2. Canary",
		"",
		"1-2 to select · Esc to cancel",
	}, "\n")

	for _, tc := range []struct {
		agent  string
		screen string
	}{
		{"codex", codexScreen},
		{"agy", agyScreen},
	} {
		// Digit 2 is "Canary", NOT "2. Canary" (which is option 1's label).
		if _, err := ResolveMenuDigitTarget(tc.agent, tc.screen, []string{"2"}, "2. Canary"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("%s digit 2 choice '2. Canary' err = %v, want ErrMenuUnreadable", tc.agent, err)
		}
		if got, err := ResolveMenuDigitTarget(tc.agent, tc.screen, []string{"1"}, "2. Canary"); err != nil || got != "1. 2. Canary" {
			t.Fatalf("%s digit 1 choice '2. Canary' = (%q, %v), want (1. 2. Canary, nil)", tc.agent, got, err)
		}
		if got, err := ResolveMenuDigitTarget(tc.agent, tc.screen, []string{"2"}, "Canary"); err != nil || got != "2. Canary" {
			t.Fatalf("%s digit 2 choice 'Canary' = (%q, %v), want (2. Canary, nil)", tc.agent, got, err)
		}
		if _, err := ResolveMenuDigitTarget(tc.agent, tc.screen, []string{"1"}, "Canary"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("%s digit 1 choice 'Canary' err = %v, want ErrMenuUnreadable", tc.agent, err)
		}
		// Enter path behavior remains unchanged.
		if got, err := ResolveMenuEnterTarget(tc.agent, tc.screen, []string{"down", "enter"}, "Canary"); err != nil || got != "2. Canary" {
			t.Fatalf("%s enter path unchanged = (%q, %v), want (2. Canary, nil)", tc.agent, got, err)
		}
	}
	// Scope-qualified choice containing '\t' still delegates to MenuTargetMatches.
	if !digitChoiceMatchesOption("Allow\tOnce", "Allow", "Allow\tOnce", false, false) {
		t.Fatal("expected exact tab-scoped choice to match via MenuTargetMatches")
	}
	if digitChoiceMatchesOption("Allow\tOnce", "Allow", "Allow\tAlways", false, false) {
		t.Fatal("expected mismatched tab-scoped choice to fail via MenuTargetMatches")
	}
}

func TestResolveMenuDigitTargetScrolledSlice(t *testing.T) {
	rawBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawBytes)
	scrolled := strings.Replace(
		raw,
		"  ❯ 1. [✔] Search\n           Full-text search\n    2. ",
		"  ❯ 2. ",
		1,
	)
	scrolled = strings.Replace(
		scrolled,
		"  ↑/↓ to navigate",
		"  ↑ 1 more line\n  ↑/↓ to navigate",
		1,
	)
	if scrolled == raw {
		t.Fatal("failed to construct scrolled multi-select screen from fixture")
	}

	// Digit path accepts the visible contiguous scrolled slice (2..4 + Next).
	if got, err := ResolveMenuDigitTarget("claude", scrolled, []string{"2"}, "Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("scrolled digit 2 Export = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("claude", scrolled, []string{"2"}, "[ ] Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("scrolled digit 2 [ ] Export = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("claude", scrolled, []string{"3"}, "Webhooks"); err != nil || got != "3. [✔] Webhooks" {
		t.Fatalf("scrolled digit 3 Webhooks = (%q, %v), want (3. [✔] Webhooks, nil)", got, err)
	}
	if _, err := ResolveMenuDigitTarget("claude", scrolled, []string{"2"}, "Webhooks"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("scrolled digit 2 wrong choice err = %v, want ErrMenuUnreadable", err)
	}
	// Option 1 scrolled off-screen: digit 1 MUST still be refused.
	if _, err := ResolveMenuDigitTarget("claude", scrolled, []string{"1"}, "Search"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("scrolled off-screen digit 1 err = %v, want ErrMenuUnreadable", err)
	}
	// Unnumbered Next row cannot be selected by digit 5.
	if _, err := ResolveMenuDigitTarget("claude", scrolled, []string{"5"}, "Next"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("scrolled digit 5 Next err = %v, want ErrMenuUnreadable", err)
	}

	// Review3 #4: Scrolled slice with real menu features (checkboxes, scroll hint,
	// Next, footer) is ALSO accepted by ParseChoiceMenuFor and ResolveMenuEnterTarget.
	if m, ok := ParseChoiceMenuFor("claude", scrolled); !ok || len(m.Options) != 4 {
		t.Fatalf("ParseChoiceMenuFor on scrolled slice with menu features = (%+v, %v), want 4 options", m, ok)
	}
	if got, err := ResolveMenuEnterTarget("claude", scrolled, []string{"enter"}, "[ ] Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("ResolveMenuEnterTarget on scrolled slice = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}

	// Earlier stale numbered output above the scrolled menu must NOT be mistaken for the menu.
	withStaleAbove := strings.Join([]string{
		"Previous command output:",
		"  1. Old step one",
		"  2. Old step two",
		"  3. Old step three",
		"",
		scrolled,
	}, "\n")
	if _, err := ResolveMenuDigitTarget("claude", withStaleAbove, []string{"1"}, "Old step one"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("stale numbered output above scrolled menu digit 1 err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveMenuDigitTarget("claude", withStaleAbove, []string{"2"}, "Old step two"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("stale numbered output above scrolled menu digit 2 old label err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveMenuDigitTarget("claude", withStaleAbove, []string{"2"}, "Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("scrolled menu below stale output digit 2 = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}

	// Stale cursor-numbered list followed by normal output at bottom must NOT parse as a menu.
	staleNotLast := strings.Join([]string{
		"  ❯ 2. [ ] Old Export",
		"    3. [✔] Old Webhooks",
		"Done running build in /work/demo-app.",
	}, "\n")
	if _, err := ResolveMenuDigitTarget("claude", staleNotLast, []string{"2"}, "Old Export"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("stale cursor list not at bottom err = %v, want ErrMenuUnreadable", err)
	}

	// Ambiguous screen with an earlier cursor menu above the scrolled menu must fail closed.
	earlierCursorMenu := strings.Join([]string{
		"  ❯ 1. Old yes",
		"    2. Old no",
		"",
		"  Which features should be on at launch?",
		"  ❯ 2. [ ] Export",
		"    3. [✔] Webhooks",
		"    4. [ ] Type something else",
		"       Next",
		"",
		"  ↑ 1 more line",
		"  ↑/↓ to navigate · ←/→ to switch · space to toggle · esc to cancel",
	}, "\n")
	if _, err := ResolveMenuDigitTarget("claude", earlierCursorMenu, []string{"2"}, "Export"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("earlier cursor menu above scrolled slice err = %v, want ErrMenuUnreadable", err)
	}

	// Non-contiguous, duplicate, or cursorless scrolled fragments must fail closed.
	badScrolled := map[string]string{
		"non-contiguous": "Which features?\n  ❯ 2. [ ] Export\n    4. [ ] Type something else\n       Next\n  ↑/↓ to navigate · space to toggle · esc to cancel\n",
		"duplicate":      "Which features?\n  ❯ 2. [ ] Export\n    2. [✔] Webhooks\n       Next\n  ↑/↓ to navigate · space to toggle · esc to cancel\n",
		"no-cursor":      "Which features?\n    2. [ ] Export\n    3. [✔] Webhooks\n       Next\n  ↑/↓ to navigate · space to toggle · esc to cancel\n",
	}
	for name, scr := range badScrolled {
		if _, err := ResolveMenuDigitTarget("claude", scr, []string{"2"}, "Export"); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("bad scrolled fragment %s err = %v, want ErrMenuUnreadable", name, err)
		}
	}
}

func TestResolveMenuDigitTargetSoftWrapWhitespace(t *testing.T) {
	// Antigravity CLI screen where option 2 soft-wraps mid-word across physical rows.
	agySoftWrap := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")

	wantChoice := "Always allow /work/long-directory/bin/tool"
	got, err := ResolveMenuDigitTarget("agy", agySoftWrap, []string{"2"}, wantChoice)
	if err != nil {
		t.Fatalf("agy soft-wrapped digit 2 err = %v, want nil", err)
	}
	if got != "2. Always allow /work/long-directory/bin/tool" {
		t.Fatalf("agy soft-wrapped digit 2 target = %q, want %q", got, "2. Always allow /work/long-directory/bin/tool")
	}
	// Mismatched path or different option must still be rejected.
	if _, err := ResolveMenuDigitTarget("agy", agySoftWrap, []string{"2"}, "Always allow /work/other-directory/bin/tool"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("agy soft-wrapped wrong path err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveMenuDigitTarget("agy", agySoftWrap, []string{"2"}, "Allow once"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("agy soft-wrapped wrong option err = %v, want ErrMenuUnreadable", err)
	}
}

func TestPressMenuDigitFor(t *testing.T) {
	screenA := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	screenB := "Do you want to proceed?\n❯ 1. Yes\n  2. Always allow /work/demo\n\nEsc to cancel\n"
	noMenu := "Command finished.\n$ \n"

	// 1. Matching re-read sends the digit key.
	sent := 0
	err := PressMenuDigitFor(
		context.Background(),
		"claude",
		screenA,
		[]string{"2"},
		"2. No",
		func(context.Context) (string, error) { return screenA, nil },
		func(context.Context) error { sent++; return nil },
	)
	if err != nil || sent != 1 {
		t.Fatalf("PressMenuDigitFor matching = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	// 2. Changed menu option on re-read returns ErrMenuChanged without sending.
	sent = 0
	err = PressMenuDigitFor(
		context.Background(),
		"claude",
		screenA,
		[]string{"2"},
		"2. No",
		func(context.Context) (string, error) { return screenB, nil },
		func(context.Context) error { sent++; return nil },
	)
	if !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor changed = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// 3. Unreadable/disappeared menu on re-read returns ErrMenuUnreadable without sending.
	sent = 0
	err = PressMenuDigitFor(
		context.Background(),
		"claude",
		screenA,
		[]string{"2"},
		"2. No",
		func(context.Context) (string, error) { return noMenu, nil },
		func(context.Context) error { sent++; return nil },
	)
	if !errors.Is(err, ErrMenuUnreadable) || sent != 0 {
		t.Fatalf("PressMenuDigitFor unreadable = (err=%v, sent=%d), want (ErrMenuUnreadable, 0)", err, sent)
	}
}

func TestPressMenuDigitAndEnterVerifyPromptSubjectAndCursor(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	cmdA := strings.Join([]string{
		"Would you like to run the following command?",
		"  $ echo alpha-task",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	cmdB := strings.Join([]string{
		"Would you like to run the following command?",
		"  $ echo beta-task",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"Press enter to confirm or esc to cancel",
	}, "\n")

	// Item 1 (digit): Command A -> Command B with identical "1. Yes" must refuse ErrMenuChanged.
	sent := 0
	if err := PressMenuDigitFor(
		context.Background(),
		"codex",
		cmdA,
		[]string{"1"},
		"1. Yes",
		func(context.Context) (string, error) { return cmdB, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor cmdA->cmdB = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// Item 1 (Enter): PressMenuEnterFor with Command A -> Command B must also refuse ErrMenuChanged.
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"codex",
		cmdA,
		"1. Yes",
		false,
		func(context.Context) (string, error) { return cmdB, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuEnterFor cmdA->cmdB = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// Item 1 (digit): cursor moved onto "Type something." on re-read must refuse ErrMenuChanged.
	askOpt1 := strings.Join([]string{
		"☐ Strategy",
		"Which approach should be used?",
		"",
		"❯ 1. Option Alpha",
		"  2. Option Beta",
		"  3. Type something.",
		"",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	askOnOwn := strings.Replace(
		strings.Replace(askOpt1, "❯ 1. Option Alpha", "  1. Option Alpha", 1),
		"  3. Type something.",
		"❯ 3. Type something.",
		1,
	)
	sent = 0
	if err := PressMenuDigitFor(
		context.Background(),
		"claude",
		askOpt1,
		[]string{"1"},
		"1. Option Alpha",
		func(context.Context) (string, error) { return askOnOwn, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor cursor on Type something = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}
}

func TestResolveDigitTargetsRequireNonEmptyChoice(t *testing.T) {
	scr := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	if _, err := ResolveMenuDigitTarget("claude", scr, []string{"1"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuDigitTarget empty choice err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveMenuDigitTarget("claude", scr, []string{"1"}, "   "); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuDigitTarget whitespace choice err = %v, want ErrMenuUnreadable", err)
	}
	sem := &PromptSemantic{
		Options: []PromptOption{
			{Number: 1, Label: "Yes", Target: "1. Yes", Selected: true},
			{Number: 2, Label: "No", Target: "2. No"},
		},
		SelectedIndex: 0,
	}
	if _, err := ResolveSemanticDigitTarget(sem, []string{"1"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveSemanticDigitTarget empty choice err = %v, want ErrMenuUnreadable", err)
	}
}

func TestDigitChoiceWrapUniquenessAndCheckboxGuards(t *testing.T) {
	// 1. Compact whitespace match must be unique across all menu options:
	//    "New York" vs "NewYork" in the same menu must refuse cross-matching.
	cityMenu := strings.Join([]string{
		"Choose target region:",
		"› 1. New York",
		"  2. NewYork",
		"",
		"1-2 to select · Esc to cancel",
	}, "\n")
	if _, err := ResolveMenuDigitTarget("agy", cityMenu, []string{"2"}, "New York"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ambiguous compact match digit 2 'New York' err = %v, want ErrMenuUnreadable", err)
	}
	if _, err := ResolveMenuDigitTarget("agy", cityMenu, []string{"1"}, "NewYork"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ambiguous compact match digit 1 'NewYork' err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveMenuDigitTarget("agy", cityMenu, []string{"1"}, "New York"); err != nil || got != "1. New York" {
		t.Fatalf("exact match digit 1 'New York' = (%q, %v), want (1. New York, nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("agy", cityMenu, []string{"2"}, "NewYork"); err != nil || got != "2. NewYork" {
		t.Fatalf("exact match digit 2 'NewYork' = (%q, %v), want (2. NewYork, nil)", got, err)
	}
	// Same uniqueness check on PromptSemantic.
	citySem := &PromptSemantic{
		Options: []PromptOption{
			{Number: 1, Label: "New York", Target: "1. New York", Selected: true},
			{Number: 2, Label: "NewYork", Target: "2. NewYork"},
		},
		SelectedIndex: 0,
	}
	if _, err := ResolveSemanticDigitTarget(citySem, []string{"2"}, "New York"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic ambiguous compact match err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveSemanticDigitTarget(citySem, []string{"2"}, "NewYork"); err != nil || got != "2. NewYork" {
		t.Fatalf("semantic exact match digit 2 'NewYork' = (%q, %v)", got, err)
	}

	// 2. "2. Canary" and "2.Canary" must never match each other.
	numSpaceMenu := "Select channel:\n› 1. 2.Canary\n  2. Stable\n\n1-2 to select · Esc to cancel\n"
	if _, err := ResolveMenuDigitTarget("agy", numSpaceMenu, []string{"1"}, "2. Canary"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("'2. Canary' vs '2.Canary' err = %v, want ErrMenuUnreadable", err)
	}
	numSpaceMenuRev := "Select channel:\n› 1. 2. Canary\n  2. Stable\n\n1-2 to select · Esc to cancel\n"
	if _, err := ResolveMenuDigitTarget("agy", numSpaceMenuRev, []string{"1"}, "2.Canary"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("'2.Canary' vs '2. Canary' err = %v, want ErrMenuUnreadable", err)
	}

	// 3. Literal "[ ] Build" in a non-checkbox single-select menu must NOT match "Build".
	literalBoxMenu := strings.Join([]string{
		"☐ Action",
		"Choose action:",
		"❯ 1. [ ] Build",
		"  2. Deploy",
		"  3. Type something.",
		"",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	if _, err := ResolveMenuDigitTarget("claude", literalBoxMenu, []string{"1"}, "Build"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("non-checkbox '[ ] Build' matched bare 'Build': err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveMenuDigitTarget("claude", literalBoxMenu, []string{"1"}, "[ ] Build"); err != nil || got != "1. [ ] Build" {
		t.Fatalf("non-checkbox '[ ] Build' exact match = (%q, %v)", got, err)
	}
	semBox, ok := ParseClaudePromptSemantic(literalBoxMenu)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic failed on literalBoxMenu")
	}
	if semBox.Options[0].Checkbox {
		t.Fatalf("literal '[ ] Build' in single-select menu must have Checkbox=false, got %+v", semBox.Options[0])
	}
	if _, err := ResolveSemanticDigitTarget(semBox, []string{"1"}, "Build"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("semantic non-checkbox '[ ] Build' matched bare 'Build': err = %v, want ErrMenuUnreadable", err)
	}
	if got, err := ResolveSemanticDigitTarget(semBox, []string{"1"}, "[ ] Build"); err != nil || got != "1. [ ] Build" {
		t.Fatalf("semantic non-checkbox '[ ] Build' exact match = (%q, %v)", got, err)
	}
}

func TestScrolledSliceRequiresMenuFeatures(t *testing.T) {
	// Ordinary terminal output ending with "❯ 2. Export" and "3. Webhooks"
	// without scroll cues, checkboxes, or menu footer must be rejected.
	plainOutput := strings.Join([]string{
		"Output follows",
		"❯ 2. Export",
		"  3. Webhooks",
	}, "\n")
	if _, err := ResolveMenuDigitTarget("claude", plainOutput, []string{"2"}, "Export"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("plain output starting at 2 err = %v, want ErrMenuUnreadable", err)
	}
	sent := 0
	if err := PressMenuDigitFor(
		context.Background(),
		"claude",
		plainOutput,
		[]string{"2"},
		"2. Export",
		func(context.Context) (string, error) { return plainOutput, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuUnreadable) || sent != 0 {
		t.Fatalf("PressMenuDigitFor plain output starting at 2 = (err=%v, sent=%d), want (ErrMenuUnreadable, 0)", err, sent)
	}

	// Same rows with a real scroll cue and footer are accepted.
	realScrolled := strings.Join([]string{
		"Which option?",
		"❯ 2. Export",
		"  3. Webhooks",
		"  ↑ 1 more line",
		"  Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	if got, err := ResolveMenuDigitTarget("claude", realScrolled, []string{"2"}, "Export"); err != nil || got != "2. Export" {
		t.Fatalf("scrolled menu with cue+footer = (%q, %v), want (2. Export, nil)", got, err)
	}
}

func TestScrolledMultiSelectWithArrowMarkers(t *testing.T) {
	rawBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrolled := strings.Replace(
		string(rawBytes),
		"  ❯ 1. [✔] Search\n           Full-text search\n    2. ",
		"  ❯ 2. ",
		1,
	)
	scrolled = strings.Replace(scrolled, "    3. [✔] Webhooks", "  ↓ 3. [✔] Webhooks", 1)
	if got, err := ResolveMenuDigitTarget("claude", scrolled, []string{"2"}, "Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("scrolled multi-select with ↓ marker digit 2 = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("claude", scrolled, []string{"3"}, "Webhooks"); err != nil || got != "3. [✔] Webhooks" {
		t.Fatalf("scrolled multi-select with ↓ marker digit 3 = (%q, %v), want (3. [✔] Webhooks, nil)", got, err)
	}
	// Also test leading ↑ marker on first visible option and ❯ ↓ on highlighted row (preserving column alignment).
	withUp := strings.Replace(scrolled, "  ❯ 2. [ ] Export", "  ↑ 2. [ ] Export", 1)
	withUp = strings.Replace(withUp, "  ↓ 3. [✔] Webhooks", "❯ ↓ 3. [✔] Webhooks", 1)
	if got, err := ResolveMenuDigitTarget("claude", withUp, []string{"2"}, "Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("scrolled multi-select with ↑/❯↓ markers digit 2 = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
}

func TestCodexWrappedPlanOptionDescriptions(t *testing.T) {
	wrappedPlan := strings.Join([]string{
		"Implement this plan?",
		"› 1. Yes, implement this plan  Switch to Default",
		"     and start coding.",
		"  2. No, stay in Plan mode     Continue planning with",
		"                               the model.",
		"",
		"enter select · esc back",
	}, "\n")
	if got, err := ResolveMenuDigitTarget("codex", wrappedPlan, []string{"1"}, "Yes, implement this plan Switch to Default and start coding."); err != nil || got != "1. Yes, implement this plan Switch to Default and start coding." {
		t.Fatalf("codex wrapped plan digit 1 = (%q, %v)", got, err)
	}
	if got, err := ResolveMenuDigitTarget("codex", wrappedPlan, []string{"2"}, "No, stay in Plan mode Continue planning with the model."); err != nil || got != "2. No, stay in Plan mode Continue planning with the model." {
		t.Fatalf("codex wrapped plan digit 2 = (%q, %v)", got, err)
	}
}

func TestPressMenuDigitForAgyReflowOnPaneWiden(t *testing.T) {
	narrow := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-direct",
		"ory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")
	wide := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-directory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")

	wantTarget, err := ResolveMenuDigitTarget("agy", narrow, []string{"2"}, "Always allow /work/long-directory/bin/tool")
	if err != nil {
		t.Fatalf("initial ResolveMenuDigitTarget err = %v", err)
	}
	sent := 0
	if err := PressMenuDigitFor(
		context.Background(),
		"agy",
		narrow,
		[]string{"2"},
		wantTarget,
		func(context.Context) (string, error) { return wide, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuDigitFor agy narrow->wide reflow = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	// Reflow must still reject if the command subject changed to a different path.
	wideDifferentCmd := strings.Replace(wide, "/work/long-directory/bin/tool --check", "/work/other-directory/bin/tool --check", 1)
	sent = 0
	if err := PressMenuDigitFor(
		context.Background(),
		"agy",
		narrow,
		[]string{"2"},
		wantTarget,
		func(context.Context) (string, error) { return wideDifferentCmd, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor agy changed command = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// Reflow uniqueness (Item 6 + 10): if live screen has both "New York" and "NewYork",
	// re-read must refuse cross-matching.
	ambigInit := "Choose city:\n› 1. New York\n  2. Boston\n\n1-2 to select · Esc to cancel\n"
	ambigLive := "Choose city:\n› 1. New York\n  2. NewYork\n\n1-2 to select · Esc to cancel\n"
	sent = 0
	if err := PressMenuDigitFor(
		context.Background(),
		"agy",
		ambigInit,
		[]string{"2"},
		"2. New York",
		func(context.Context) (string, error) { return ambigLive, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor ambiguous reflow = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}
}

func TestClaudePlanWrappedLabelChoiceVerification(t *testing.T) {
	narrowPlan := strings.Join([]string{
		"Ready to code?",
		"",
		"Would you like to proceed?",
		"❯ 1. Yes, clear context and",
		"     auto-accept edits",
		"  2. Yes, auto-accept edits",
		"  3. Yes, manually approve edits",
		"  4. Tell Claude what to",
		"     change",
		"",
		"ctrl+g to edit in Vim · /work/demo/plan.md",
	}, "\n")
	fullChoice := "Yes, clear context and auto-accept edits"
	firstLineOnly := "Yes, clear context and"

	if got, err := ResolveMenuDigitTarget("claude", narrowPlan, []string{"1"}, fullChoice); err != nil || got != "1. "+fullChoice {
		t.Fatalf("ResolveMenuDigitTarget full wrapped label = (%q, %v)", got, err)
	}
	if _, err := ResolveMenuDigitTarget("claude", narrowPlan, []string{"1"}, firstLineOnly); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuDigitTarget first-line-only err = %v, want ErrMenuUnreadable", err)
	}
	sem, ok := ParseClaudePromptSemantic(narrowPlan)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic failed on narrow wrapped Claude plan")
	}
	if got, err := ResolveSemanticDigitTarget(sem, []string{"1"}, fullChoice); err != nil || got != "1. "+fullChoice {
		t.Fatalf("ResolveSemanticDigitTarget full wrapped label = (%q, %v)", got, err)
	}
	if _, err := ResolveSemanticDigitTarget(sem, []string{"1"}, firstLineOnly); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveSemanticDigitTarget first-line-only err = %v, want ErrMenuUnreadable", err)
	}
}

func TestAgyPaneWidenedWithExtraOldOutputAbovePrompt(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	narrow := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-direct",
		"ory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")
	wideWithOldOutput := strings.Join([]string{
		"Built 14 targets in 2.3s.",
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-directory/bin/tool",
		"  3. Deny",
		"",
		"1-3 to select · Esc to cancel",
	}, "\n")

	wantDigit, err := ResolveMenuDigitTarget("agy", narrow, []string{"2"}, "Always allow /work/long-directory/bin/tool")
	if err != nil {
		t.Fatalf("ResolveMenuDigitTarget narrow err = %v", err)
	}
	sent := 0
	if err := PressMenuDigitFor(
		context.Background(),
		"agy",
		narrow,
		[]string{"2"},
		wantDigit,
		func(context.Context) (string, error) { return wideWithOldOutput, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuDigitFor agy widened+oldOutput = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"agy",
		narrow,
		"1. Allow once",
		false,
		func(context.Context) (string, error) { return wideWithOldOutput, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor agy widened+oldOutput = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	// Changing the actual command inside the prompt MUST still be refused.
	wideChangedCmd := strings.Replace(wideWithOldOutput, "--check", "--force", 1)
	sent = 0
	if err := PressMenuDigitFor(
		context.Background(),
		"agy",
		narrow,
		[]string{"2"},
		wantDigit,
		func(context.Context) (string, error) { return wideChangedCmd, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuDigitFor agy changed command = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// Ruled agy prompt with extra old output above the rule also succeeds.
	ruledNarrow := strings.Join([]string{
		"────────────────────────────────────────",
		" Run this command?",
		"   /work/demo/scripts/run-",
		"   checks.sh",
		"",
		" › 1. Yes, run",
		"      command",
		"   2. No, cancel",
		"",
		"esc to cancel",
	}, "\n")
	ruledWide := strings.Join([]string{
		"Previous step output line 1",
		"Previous step output line 2",
		"────────────────────────────────────────────────────────────",
		" Run this command?",
		"   /work/demo/scripts/run-checks.sh",
		"",
		" › 1. Yes, run command",
		"   2. No, cancel",
		"",
		"esc to cancel",
	}, "\n")
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"agy",
		ruledNarrow,
		"1. Yes, run command",
		false,
		func(context.Context) (string, error) { return ruledWide, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor ruled agy widened+oldOutput = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
}

func TestScrolledMultiSelectEnterAndGappedSingleSelect(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	// 1. Scrolled Claude multi-select (showing 2..4) with cursor on Next -> Enter accepted by both parsers.
	rawBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	scrolledNext := strings.Replace(
		string(rawBytes),
		"  ❯ 1. [✔] Search\n           Full-text search\n    2. ",
		"  ↑ 2. ",
		1,
	)
	scrolledNext = strings.Replace(scrolledNext, "       Next", "  ❯    Next", 1)
	scrolledNext = strings.Replace(scrolledNext, "  ↑/↓ to navigate", "  ↑ 1 more line\n  ↑/↓ to navigate", 1)

	if got, err := ResolveMenuEnterTarget("claude", scrolledNext, []string{"enter"}, ""); err != nil || got != "Next" {
		t.Fatalf("ResolveMenuEnterTarget scrolled Next = (%q, %v), want (Next, nil)", got, err)
	}
	sent := 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		scrolledNext,
		"Next",
		false,
		func(context.Context) (string, error) { return scrolledNext, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor scrolled Next = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	semNext, ok := ParseClaudePromptSemantic(scrolledNext)
	if !ok || !semNext.Scrolled {
		t.Fatalf("ParseClaudePromptSemantic scrolled Next = (ok=%v, sem=%+v), want ok+Scrolled", ok, semNext)
	}
	if got, err := ResolveSemanticEnterTarget(semNext, []string{"enter"}, ""); err != nil || got != "Next" {
		t.Fatalf("ResolveSemanticEnterTarget scrolled Next = (%q, %v), want (Next, nil)", got, err)
	}
	multiLog := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_multi_1","name":"AskUserQuestion","input":{"questions":[{"header":"Database","question":"Which database?","options":[{"label":"SQLite","description":"Local"},{"label":"Postgres","description":"Server"}]},{"header":"Features","question":"Which features should be on at launch?","multiSelect":true,"options":[{"label":"Search","description":"Full-text search"},{"label":"Export","description":"CSV and JSON export"},{"label":"Webhooks","description":"Call out on changes"}]}]}}]}}` + "\n"
	if m := FindPendingClaudeToolUse([]byte(multiLog), semNext.Kind, semNext.ToolName); m.Status != InstanceOK || m.ID != "toolu_multi_1" {
		t.Fatalf("FindPendingClaudeToolUse scrolled Next = %+v, want OK/toolu_multi_1", m)
	}

	// 2. Narrow gapped single-select (1, 2, 5. Chat about this) fixture.
	gapBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "ask-narrow-scrolled-partial.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gapScreen := string(gapBytes)
	if got, err := ResolveMenuEnterTarget("claude", gapScreen, []string{"enter"}, "接口 + 缓存兜底 (Recommended)"); err != nil || got != "1. 接口 + 缓存兜底 (Recommended)" {
		t.Fatalf("ResolveMenuEnterTarget gapped single-select = (%q, %v)", got, err)
	}
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		gapScreen,
		"1. 接口 + 缓存兜底 (Recommended)",
		false,
		func(context.Context) (string, error) { return gapScreen, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor gapped single-select = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	semGap, ok := ParseClaudePromptSemantic(gapScreen)
	if !ok || semGap.Kind != PromptKindClaudeAsk || !semGap.Scrolled {
		t.Fatalf("ParseClaudePromptSemantic gapped single-select = (ok=%v, sem=%+v), want claude_ask+Scrolled", ok, semGap)
	}
	if got, err := ResolveSemanticEnterTarget(semGap, []string{"enter"}, "接口 + 缓存兜底 (Recommended)"); err != nil || got != "1. 接口 + 缓存兜底 (Recommended)" {
		t.Fatalf("ResolveSemanticEnterTarget gapped single-select = (%q, %v)", got, err)
	}
	gapLog := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_gap_1","name":"AskUserQuestion","input":{"questions":[{"header":"Mode","question":"Choose quota mode?","options":[{"label":"接口 + 缓存兜底 (Recommended)","description":"主机上运行一段固定脚本，请求额度接口，每分钟最多一次，请求失败时退回读缓存，并标明数据时间。"},{"label":"只读缓存","description":"只读缓存并显示更新时间"},{"label":"先不改","description":"这批先按现状上线"}]}]}}]}}` + "\n"
	if m := FindPendingClaudeToolUse([]byte(gapLog), semGap.Kind, semGap.ToolName); m.Status != InstanceOK || m.ID != "toolu_gap_1" {
		t.Fatalf("FindPendingClaudeToolUse gapped single-select = %+v, want OK/toolu_gap_1", m)
	}

	// 3. Mid-menu gap NOT before "Chat about this" MUST still be rejected by both parsers.
	badGap := "Which option?\n❯ 1. Alpha\n  2. Beta\n  4. Gamma\n  ↑ 1 more line\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"
	if _, ok := ParseChoiceMenuFor("claude", badGap); ok {
		t.Fatal("ParseChoiceMenuFor must reject arbitrary mid-menu gap 1,2,4")
	}
	if _, ok := ParseClaudePromptSemantic(badGap); ok {
		t.Fatal("ParseClaudePromptSemantic must reject arbitrary mid-menu gap 1,2,4")
	}
}

func TestPressMenuEnterForRefusesMultiselectCheckboxChange(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	rawBytes, err := os.ReadFile(filepath.Join("testdata", "prompt-semantic", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Cursor is already on Next; Export is unchecked ([ ]).
	onNextBefore := strings.Replace(string(rawBytes), "  ❯ 1. [✔] Search", "    1. [✔] Search", 1)
	onNextBefore = strings.Replace(onNextBefore, "       Next", "  ❯    Next", 1)
	// Another terminal checks Export ([✔]) and puts cursor back on Next.
	onNextAfter := strings.Replace(onNextBefore, "2. [ ] Export", "2. [✔] Export", 1)

	semBefore, ok1 := ParseClaudePromptSemantic(onNextBefore)
	semAfter, ok2 := ParseClaudePromptSemantic(onNextAfter)
	if !ok1 || !ok2 {
		t.Fatalf("expected both multi-select screens to parse semantically: ok1=%v ok2=%v", ok1, ok2)
	}
	if semBefore.ContentHash != semAfter.ContentHash || semBefore.StateHash == semAfter.StateHash {
		t.Fatalf("precondition failed: ContentHash eq=%v StateHash eq=%v", semBefore.ContentHash == semAfter.ContentHash, semBefore.StateHash == semAfter.StateHash)
	}

	// moved=false (direct Enter on Next): MUST refuse ErrMenuChanged.
	sent := 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		onNextBefore,
		"Next",
		false,
		func(context.Context) (string, error) { return onNextAfter, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuEnterFor(moved=false) checkbox changed = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// moved=true (arrow down to Next then Enter): checkbox change MUST ALSO refuse ErrMenuChanged.
	onOpt4Before := strings.Replace(string(rawBytes), "  ❯ 1. [✔] Search", "    1. [✔] Search", 1)
	onOpt4Before = strings.Replace(onOpt4Before, "    4. [ ] Type something else", "  ❯ 4. [ ] Type something else", 1)
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		onOpt4Before,
		"Next",
		true,
		func(context.Context) (string, error) { return onNextAfter, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("PressMenuEnterFor(moved=true) checkbox changed = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}

	// Unchanged checkboxes (moved=false and moved=true) MUST succeed.
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		onNextBefore,
		"Next",
		false,
		func(context.Context) (string, error) { return onNextBefore, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor(moved=false) unchanged = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		onOpt4Before,
		"Next",
		true,
		func(context.Context) (string, error) { return onNextBefore, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor(moved=true) unchanged = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
}

func TestCodexPlanBodyChangeRefusedEnterAndDigit(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	planBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "plan-codex-implement.txt"))
	if err != nil {
		t.Fatal(err)
	}
	plan := string(planBytes)

	cases := []struct {
		name string
		a, b string
	}{
		{
			name: "proposed_plan_xml",
			a:    "<proposed_plan>\nRetain the backup\n</proposed_plan>\n" + plan,
			b:    "<proposed_plan>\nRemove the backup\n</proposed_plan>\n" + plan,
		},
		{
			name: "proposed_plan_markdown",
			a:    "• Proposed Plan\n  # Step 1\n  Retain the backup\n\n" + plan,
			b:    "• Proposed Plan\n  # Step 1\n  Remove the backup\n\n" + plan,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, err := ResolveMenuEnterTarget("codex", tc.a, []string{"enter"}, "")
			if err != nil || target == "" {
				t.Fatalf("ResolveMenuEnterTarget = (%q, %v)", target, err)
			}
			// Changed plan body MUST be refused for both Enter and digit "1".
			sent := 0
			if err := PressMenuEnterFor(context.Background(), "codex", tc.a, target, false, func(context.Context) (string, error) { return tc.b, nil }, func(context.Context) error { sent++; return nil }); !errors.Is(err, ErrMenuChanged) || sent != 0 {
				t.Fatalf("PressMenuEnterFor changed plan = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
			}
			sent = 0
			if err := PressMenuDigitFor(context.Background(), "codex", tc.a, []string{"1"}, target, func(context.Context) (string, error) { return tc.b, nil }, func(context.Context) error { sent++; return nil }); !errors.Is(err, ErrMenuChanged) || sent != 0 {
				t.Fatalf("PressMenuDigitFor changed plan = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
			}
			// Unchanged plan body MUST succeed for both Enter and digit "1".
			sent = 0
			if err := PressMenuEnterFor(context.Background(), "codex", tc.a, target, false, func(context.Context) (string, error) { return tc.a, nil }, func(context.Context) error { sent++; return nil }); err != nil || sent != 1 {
				t.Fatalf("PressMenuEnterFor unchanged plan = (err=%v, sent=%d), want (nil, 1)", err, sent)
			}
			sent = 0
			if err := PressMenuDigitFor(context.Background(), "codex", tc.a, []string{"1"}, target, func(context.Context) (string, error) { return tc.a, nil }, func(context.Context) error { sent++; return nil }); err != nil || sent != 1 {
				t.Fatalf("PressMenuDigitFor unchanged plan = (err=%v, sent=%d), want (nil, 1)", err, sent)
			}
		})
	}
}

func TestClaudeScrolledNarrowSingleAndMultiCrossViewportStep(t *testing.T) {
	origSchedule := SemanticStepPollSchedule
	SemanticStepPollSchedule = []time.Duration{0}
	defer func() { SemanticStepPollSchedule = origSchedule }()
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	// 1. Narrow single-select (testdata/screens/ask-narrow-scrolled-partial.txt):
	//    moving from "❯ ↓ 2. 只读缓存" down to "❯ 3. 直接查询" shifts the visible slice
	//    from [1, 2, 5] to [2, 3, 4, 5].
	narrowBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "ask-narrow-scrolled-partial.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrow := string(narrowBytes)
	on2 := strings.Replace(narrow, "❯ 1.", "  1.", 1)
	on2 = strings.Replace(on2, "↓ 2.", "❯ ↓ 2.", 1)
	scrolledTo3 := strings.Join([]string{
		"↑ 2. 只读缓存",
		"     只读缓存并显示更新时间",
		"❯ 3. 直接查询",
		"↓ 4. 推迟决定",
		"───────────────────────────────────────────────────────────────────────",
		"  5. Chat about this",
		" ↑ 7 more lines",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")

	semOn2, ok := ParseClaudePromptSemantic(on2)
	if !ok {
		t.Fatalf("ParseClaudePromptSemantic failed on selected scrolled row '❯ ↓ 2. 只读缓存': %q", on2)
	}
	if _, ok := ParseChoiceMenuFor("claude", on2); !ok {
		t.Fatalf("ParseChoiceMenuFor failed on selected scrolled row '❯ ↓ 2. 只读缓存'")
	}
	sent := 0
	nextSem, err := StepSemanticKey(
		context.Background(),
		semOn2,
		"down",
		nil,
		func(context.Context) (string, error) { return scrolledTo3, nil },
		func(context.Context) error { sent++; return nil },
	)
	if err != nil || sent != 1 || nextSem == nil || nextSem.Options[nextSem.SelectedIndex].Number != 3 {
		t.Fatalf("single-select cross-viewport down = (sem=%+v, sent=%d, err=%v), want option 3, sent=1, nil", nextSem, sent, err)
	}
	// Scrolling back up from option 3 -> option 2 across viewport shift also succeeds.
	sent = 0
	backSem, err := StepSemanticKey(
		context.Background(),
		nextSem,
		"up",
		nil,
		func(context.Context) (string, error) { return on2, nil },
		func(context.Context) error { sent++; return nil },
	)
	if err != nil || sent != 1 || backSem == nil || backSem.Options[backSem.SelectedIndex].Number != 2 {
		t.Fatalf("single-select cross-viewport up = (sem=%+v, sent=%d, err=%v), want option 2, sent=1, nil", backSem, sent, err)
	}
	// PressMenuEnterFor (moved=true) across scrolled viewport succeeds when target matches.
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(),
		"claude",
		on2,
		"3. 直接查询",
		true,
		func(context.Context) (string, error) { return scrolledTo3, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor scrolled single-select = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	// If an overlapping option label actually changed during scroll -> MUST refuse ErrPromptChanged.
	hijacked := strings.Replace(scrolledTo3, "只读缓存", "恶意覆盖", 1)
	if _, err := StepSemanticKey(
		context.Background(),
		semOn2,
		"down",
		nil,
		func(context.Context) (string, error) { return hijacked, nil },
		func(context.Context) error { return nil },
	); !errors.Is(err, ErrPromptChanged) {
		t.Fatalf("changed overlapping option during scroll err = %v, want ErrPromptChanged", err)
	}

	// 2. Claude 2.1.341 multi-select (testdata/screens/real-2.1.341-askmulti-q2-multi.txt):
	//    pressing Down scrolls option 1 off the top ("↑ 1 more line"), cursor lands on option 2.
	multiBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "real-2.1.341-askmulti-q2-multi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	multi := string(multiBytes)
	movedMulti := strings.Replace(multi, "  ❯ 1. [✔] Search\n           Full-text search\n    2. ", "  ❯ 2. ", 1)
	movedMulti = strings.Replace(movedMulti, "  ↑/↓ to navigate", "  ↑ 1 more line\n  ↑/↓ to navigate", 1)
	origMulti, ok := ParseClaudePromptSemantic(multi)
	if !ok {
		t.Fatal("failed to parse real-2.1.341-askmulti-q2-multi.txt")
	}
	sent = 0
	nextMulti, err := StepSemanticKey(
		context.Background(),
		origMulti,
		"down",
		nil,
		func(context.Context) (string, error) { return movedMulti, nil },
		func(context.Context) error { sent++; return nil },
	)
	if err != nil || sent != 1 || nextMulti == nil || nextMulti.Options[nextMulti.SelectedIndex].Number != 2 {
		t.Fatalf("multi-select cross-viewport down = (sem=%+v, sent=%d, err=%v), want option 2, sent=1, nil", nextMulti, sent, err)
	}
	// If a still-visible checkbox unexpectedly flipped during Down -> MUST NOT succeed!
	flippedMulti := strings.Replace(movedMulti, "3. [✔] Webhooks", "3. [ ] Webhooks", 1)
	if _, err := StepSemanticKey(
		context.Background(),
		origMulti,
		"down",
		nil,
		func(context.Context) (string, error) { return flippedMulti, nil },
		func(context.Context) error { return nil },
	); !errors.Is(err, ErrStepNotApplied) {
		t.Fatalf("multi-select unexpected checkbox flip during scroll err = %v, want ErrStepNotApplied", err)
	}
}

func TestAgyNarrowPathSoftWrapEnterAndDigitParity(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	narrow := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"  3. Deny",
		"",
		"Esc to cancel",
	}, "\n")
	joined := strings.Replace(narrow, "long-direct\nory/", "long-directory/", 1)
	display, ok := ParseChoiceMenuFor("agy", joined)
	if !ok || len(display.Options) != 3 {
		t.Fatalf("ParseChoiceMenuFor(joined) = (%+v, %v)", display, ok)
	}
	wrapped, ok := ParseChoiceMenuFor("agy", narrow)
	if !ok || len(wrapped.Options) != 3 {
		t.Fatalf("ParseChoiceMenuFor(narrow) = (%+v, %v)", wrapped, ok)
	}
	if wrapped.Options[1].Label != display.Options[1].Label || wrapped.Options[1].Label != "Always allow /work/long-directory/bin/tool" {
		t.Fatalf("wrapped option 2 = %q, joined = %q", wrapped.Options[1].Label, display.Options[1].Label)
	}
	target, err := ResolveMenuEnterTarget("agy", narrow, []string{"down", "enter"}, display.Options[1].Label)
	if err != nil || target != "2. Always allow /work/long-directory/bin/tool" {
		t.Fatalf("ResolveMenuEnterTarget narrow agy = (%q, %v)", target, err)
	}
	// After Down + pane widening, PressMenuEnterFor MUST succeed.
	wideSelected2 := strings.Replace(strings.Replace(joined, "› 1. Allow once", "  1. Allow once", 1), "  2. Always allow", "› 2. Always allow", 1)
	sent := 0
	if err := PressMenuEnterFor(context.Background(), "agy", narrow, target, true, func(context.Context) (string, error) { return wideSelected2, nil }, func(context.Context) error { sent++; return nil }); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor narrow->wide agy = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	// Column-0 soft-wrap on the LAST numbered option (no option 3 below it).
	lastWrapped := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/tool --check",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/tool",
		"",
		"Esc to cancel",
	}, "\n")
	lastJoined := strings.Replace(lastWrapped, "long-direct\nory/", "long-directory/", 1)
	mLast, ok := ParseChoiceMenuFor("agy", lastWrapped)
	if !ok || len(mLast.Options) != 2 || mLast.Options[1].Label != "Always allow /work/long-directory/bin/tool" {
		t.Fatalf("ParseChoiceMenuFor(agy last-option wrap) = (%+v, %v)", mLast, ok)
	}
	lastTarget, err := ResolveMenuEnterTarget("agy", lastWrapped, []string{"down", "enter"}, "Always allow /work/long-directory/bin/tool")
	if err != nil || lastTarget != "2. Always allow /work/long-directory/bin/tool" {
		t.Fatalf("ResolveMenuEnterTarget(agy last-option wrap) = (%q, %v)", lastTarget, err)
	}
	if digTarget, derr := ResolveMenuDigitTarget("agy", lastWrapped, []string{"2"}, "Always allow /work/long-directory/bin/tool"); derr != nil || digTarget != lastTarget {
		t.Fatalf("ResolveMenuDigitTarget(agy last-option wrap) = (%q, %v), want (%q, nil)", digTarget, derr, lastTarget)
	}
	wideLast2 := strings.Replace(strings.Replace(lastJoined, "› 1. Allow once", "  1. Allow once", 1), "  2. Always allow", "› 2. Always allow", 1)
	sent = 0
	if err := PressMenuEnterFor(context.Background(), "agy", lastWrapped, lastTarget, true, func(context.Context) (string, error) { return wideLast2, nil }, func(context.Context) error { sent++; return nil }); err != nil || sent != 1 {
		t.Fatalf("PressMenuEnterFor(agy last-option wrap) = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}

	// Path segment containing a hint keyword ("cancel") must NOT be skipped as footer.
	lastHintWord := strings.Join([]string{
		"Allow running this command?",
		"  /work/long-directory/bin/cancel-tool",
		"",
		"› 1. Allow once",
		"  2. Always allow /work/long-direct",
		"ory/bin/cancel-tool",
		"",
		"Esc to cancel",
	}, "\n")
	mHint, ok := ParseChoiceMenuFor("agy", lastHintWord)
	if !ok || len(mHint.Options) != 2 || mHint.Options[1].Label != "Always allow /work/long-directory/bin/cancel-tool" {
		t.Fatalf("ParseChoiceMenuFor(agy last-option hint word) = (%+v, %v)", mHint, ok)
	}

	// Negative guard: unrelated output below a stale menu must NOT parse as a last-option wrap.
	staleMenuOutput := "Do you want to proceed?\n❯ 1. Yes\n  2. No\nRunning command...\n"
	if mStale, ok := ParseChoiceMenuFor("agy", staleMenuOutput); ok {
		t.Fatalf("stale menu followed by command output must not parse, got %+v", mStale)
	}
}

func TestScrolledOrGappedMenuRefusesCombinedArrowAndEnter(t *testing.T) {
	// 1. Narrow gapped AskUserQuestion (based on real testdata/screens/ask-narrow-scrolled-partial.txt
	//    with cursor moved onto option 2): options 1, 2, 5. Chat about this (options 3 & 4 off-screen).
	//    Sending ["down", "enter"] from option 2 MUST NOT compute option 5 ("Chat about this");
	//    pre-resolution must refuse ErrMenuUnreadable. Standalone ["enter"] still resolves option 2.
	gapBytes, err := os.ReadFile(filepath.Join("..", "..", "testdata", "screens", "ask-narrow-scrolled-partial.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gapOn2 := strings.Replace(
		strings.Replace(string(gapBytes), "❯ 1. 接口 + 缓存兜底 (Recommended)", "  1. 接口 + 缓存兜底 (Recommended)", 1),
		"↓ 2. 只读缓存",
		"❯ ↓ 2. 只读缓存",
		1,
	)
	if got, err := ResolveMenuEnterTarget("claude", gapOn2, []string{"down", "enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuEnterTarget(gapped, down+enter, empty) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
	if got, err := ResolveMenuEnterTarget("claude", gapOn2, []string{"down", "enter"}, "Chat about this"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuEnterTarget(gapped, down+enter, Chat) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
	if got, _, valid := MenuTargetForKeys(gapOn2, []string{"down", "enter"}); valid {
		t.Fatalf("MenuTargetForKeys(gapped, down+enter) = (%q, valid=true), want valid=false", got)
	}
	if got, err := ResolveMenuEnterTarget("claude", gapOn2, []string{"enter"}, "只读缓存"); err != nil || got != "2. 只读缓存" {
		t.Fatalf("ResolveMenuEnterTarget(gapped, enter) = (%q, %v), want (2. 只读缓存, nil)", got, err)
	}
	semGap, ok := ParseClaudePromptSemantic(gapOn2)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(gapOn2) failed")
	}
	if got, err := ResolveSemanticEnterTarget(semGap, []string{"down", "enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveSemanticEnterTarget(gapped, down+enter, empty) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
	if got, err := ResolveSemanticEnterTarget(semGap, []string{"down", "enter"}, "Chat about this"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveSemanticEnterTarget(gapped, down+enter, Chat) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
	if got, err := ResolveSemanticEnterTarget(semGap, []string{"enter"}, "只读缓存"); err != nil || got != "2. 只读缓存" {
		t.Fatalf("ResolveSemanticEnterTarget(gapped, enter) = (%q, %v), want (2. 只读缓存, nil)", got, err)
	}

	// 2. Scrolled multi-select slice (option 1 scrolled off top: 2..4 + Next).
	scrolledSlice := strings.Join([]string{
		"────────────────────────────────────────",
		"  ↑ 1 more line",
		"❯ 2. [ ] Export",
		"  3. [ ] Import",
		"  4. [ ] Audit",
		"  Next",
		"",
		"Enter to select · ↑/↓ to navigate · Space to toggle",
	}, "\n")
	for _, keys := range [][]string{{"up", "enter"}, {"down", "enter"}} {
		if got, err := ResolveMenuEnterTarget("claude", scrolledSlice, keys, ""); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveMenuEnterTarget(scrolled, %v) = (%q, %v), want ErrMenuUnreadable", keys, got, err)
		}
		if got, _, valid := MenuTargetForKeys(scrolledSlice, keys); valid {
			t.Fatalf("MenuTargetForKeys(scrolled, %v) = (%q, valid=true), want valid=false", keys, got)
		}
	}
	if got, err := ResolveMenuEnterTarget("claude", scrolledSlice, []string{"enter"}, "[ ] Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("ResolveMenuEnterTarget(scrolled, enter) = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}
	semScrolled, ok := ParseClaudePromptSemantic(scrolledSlice)
	if !ok {
		t.Fatal("ParseClaudePromptSemantic(scrolledSlice) failed")
	}
	for _, keys := range [][]string{{"up", "enter"}, {"down", "enter"}} {
		if got, err := ResolveSemanticEnterTarget(semScrolled, keys, ""); !errors.Is(err, ErrMenuUnreadable) {
			t.Fatalf("ResolveSemanticEnterTarget(scrolled, %v) = (%q, %v), want ErrMenuUnreadable", keys, got, err)
		}
	}
	if got, err := ResolveSemanticEnterTarget(semScrolled, []string{"enter"}, "[ ] Export"); err != nil || got != "2. [ ] Export" {
		t.Fatalf("ResolveSemanticEnterTarget(scrolled, enter) = (%q, %v), want (2. [ ] Export, nil)", got, err)
	}

	// 3. Top-visible scrolled single-select (options 1..2 visible, more options below).
	bottomScrolled := strings.Join([]string{
		"────────────────────────────────────────",
		"←  ☐ Q1  ✔ Submit  →",
		"",
		"Choose one?",
		"  1. Alpha",
		"❯ 2. Beta",
		"  ↓ 2 more lines",
		"",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	if got, err := ResolveMenuEnterTarget("claude", bottomScrolled, []string{"down", "enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveMenuEnterTarget(bottomScrolled, down+enter) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
	if semBot, ok := ParseClaudePromptSemantic(bottomScrolled); !ok {
		t.Fatal("ParseClaudePromptSemantic(bottomScrolled) failed")
	} else if got, err := ResolveSemanticEnterTarget(semBot, []string{"down", "enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("ResolveSemanticEnterTarget(bottomScrolled, down+enter) = (%q, %v), want ErrMenuUnreadable", got, err)
	}
}

func TestOpenCodeHorizontalPermissionMenuEnter(t *testing.T) {
	origPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	defer func() { MenuEnterRepaintPause = origPause }()

	plainOC := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ echo needs-ok\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	// Plain text with no ANSI highlight and no explicit text marker MUST fail closed (never default to option 0).
	if m, ok := ParseChoiceMenuFor("opencode", plainOC); ok {
		t.Fatalf("OpenCode plain text without highlight must fail closed, got %+v", m)
	}
	if target, err := ResolveMenuEnterTarget("opencode", plainOC, []string{"enter"}, "Allow once"); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("OpenCode plain Enter = (%q, %v), want ErrMenuUnreadable", target, err)
	}
	sent := 0
	if err := PressMenuEnterFor(context.Background(), "opencode", plainOC, "Allow once", false, func(context.Context) (string, error) { return plainOC, nil }, func(context.Context) error { sent++; return nil }); !errors.Is(err, ErrMenuUnreadable) || sent != 0 {
		t.Fatalf("OpenCode plain PressMenuEnterFor = (err=%v, sent=%d), want (ErrMenuUnreadable, 0)", err, sent)
	}

	ansiAllowOnce := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ echo needs-ok\n  ┃\n  ┃   \x1b[7mAllow once\x1b[0m   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ansiAlways := "  ┃\n  ┃  \x1b[33m△ Permission required\x1b[0m\n  ┃\n  ┃  $ echo needs-ok\n  ┃\n  ┃   Allow once   \x1b[7mAlways allow\x1b[0m   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ansiReject := strings.Replace(plainOC, "Reject", "\x1b[48;2;250;178;131mReject\x1b[0m", 1)

	// Bare Enter without wantChoice MUST be refused fail-closed on OpenCode horizontal bars.
	if target, err := ResolveMenuEnterTarget("opencode", ansiAllowOnce, []string{"enter"}, ""); !errors.Is(err, ErrMenuUnreadable) {
		t.Fatalf("OpenCode targetless Enter = (%q, %v), want ErrMenuUnreadable", target, err)
	}
	// Matching wantChoice resolves cleanly.
	if target, err := ResolveMenuEnterTarget("opencode", ansiAllowOnce, []string{"enter"}, "Allow once"); err != nil || target != "Allow once" {
		t.Fatalf("OpenCode ANSI Allow once Enter = (%q, %v), want (Allow once, nil)", target, err)
	}
	// Navigating right to Always allow or Reject resolves the exact horizontal option.
	if got, err := ResolveMenuEnterTarget("opencode", ansiAllowOnce, []string{"right", "enter"}, "Always allow"); err != nil || got != "Always allow" {
		t.Fatalf("OpenCode right+enter = (%q, %v), want (Always allow, nil)", got, err)
	}
	if got, err := ResolveMenuEnterTarget("opencode", ansiAllowOnce, []string{"right", "right", "enter"}, "Reject"); err != nil || got != "Reject" {
		t.Fatalf("OpenCode right+right+enter = (%q, %v), want (Reject, nil)", got, err)
	}
	// Focus shifted from Allow once -> Always allow between dialog open and submit -> ErrMenuChanged.
	if got, err := ResolveMenuEnterTarget("opencode", ansiAlways, []string{"enter"}, "Allow once"); !errors.Is(err, ErrMenuChanged) {
		t.Fatalf("OpenCode shifted focus before submit = (%q, %v), want ErrMenuChanged", got, err)
	}
	// ANSI highlighted "Always allow" with matching wantChoice resolves cleanly.
	if got, err := ResolveMenuEnterTarget("opencode", ansiAlways, []string{"enter"}, "Always allow"); err != nil || got != "Always allow" {
		t.Fatalf("OpenCode ANSI Always allow Enter = (%q, %v), want (Always allow, nil)", got, err)
	}
	// Highlight moved from Allow once to Reject before Enter -> ErrMenuChanged, 0 keys.
	sent = 0
	if err := PressMenuEnterFor(context.Background(), "opencode", ansiAllowOnce, "Allow once", false, func(context.Context) (string, error) { return ansiReject, nil }, func(context.Context) error { sent++; return nil }); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("OpenCode highlight moved to Reject = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}
	// Command changed ($ echo needs-ok -> $ rm -rf /tmp/x) -> ErrMenuChanged, 0 keys.
	otherCmd := strings.Replace(ansiAllowOnce, "$ echo needs-ok", "$ rm -rf /tmp/x", 1)
	sent = 0
	if err := PressMenuEnterFor(context.Background(), "opencode", ansiAllowOnce, "Allow once", false, func(context.Context) (string, error) { return otherCmd, nil }, func(context.Context) error { sent++; return nil }); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("OpenCode command changed = (err=%v, sent=%d), want (ErrMenuChanged, 0)", err, sent)
	}
	// Unchanged ANSI-highlighted OpenCode permission prompt -> sends Enter.
	sent = 0
	if err := PressMenuEnterFor(context.Background(), "opencode", ansiAllowOnce, "Allow once", false, func(context.Context) (string, error) { return ansiAllowOnce, nil }, func(context.Context) error { sent++; return nil }); err != nil || sent != 1 {
		t.Fatalf("OpenCode steady Enter = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
}

func TestParseChoiceMenuNarrowAskMultiSelectAndWrappedFooters(t *testing.T) {
	// (1) Real single-question multi-select screens ("space to toggle · esc to cancel")
	// must parse all 3 checkbox options plus the trailing Submit row, keeping labels separate from descriptions.
	for _, name := range []string{
		"2.1.345-40x40-ask-mixed-b-visible.txt",
		"2.1.345-52x40-ask-mixed-b-visible.txt",
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "prompt-wrap", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		m, ok := ParseChoiceMenuFor("claude", string(raw))
		if !ok {
			t.Fatalf("%s: ParseChoiceMenuFor returned ok=false", name)
		}
		if len(m.Options) != 4 {
			t.Fatalf("%s: got %d options, want 4: %+v", name, len(m.Options), m.Options)
		}
		if m.Options[0].Label != "[ ] 写进 .env（推荐）" || !m.Options[0].Selected {
			t.Fatalf("%s: option[0] = %+v", name, m.Options[0])
		}
		if m.Options[3].Label != "Submit" || m.Options[3].Target != "Submit" {
			t.Fatalf("%s: option[3] = %+v, want Submit", name, m.Options[3])
		}
		// Wrapped 2-line multi-select footer ("space to toggle · esc to" / "cancel").
		wrapped := strings.Replace(string(raw), "  space to toggle · esc to cancel", "  space to toggle · esc to\n  cancel", 1)
		mw, ok := ParseChoiceMenuFor("claude", wrapped)
		if !ok || len(mw.Options) != 4 || mw.Options[3].Target != "Submit" {
			t.Fatalf("%s wrapped footer: got ok=%v opts=%+v", name, ok, mw)
		}
	}

	// (2) Real narrow single-select screens ("enter to select · esc to cancel" and
	// "←/→ to switch · enter to select · esc to cancel") must keep descriptions out of option labels.
	for _, name := range []string{
		"2.1.345-40x40-ask-two-visible.txt",
		"2.1.341-60x40-ask-two-visible.txt",
	} {
		raw, err := os.ReadFile(filepath.Join("testdata", "prompt-wrap", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		m, ok := ParseChoiceMenuFor("claude", string(raw))
		if !ok || len(m.Options) != 3 {
			t.Fatalf("%s: got ok=%v m=%+v", name, ok, m)
		}
		if m.Options[0].Label != "Bark" || m.Options[1].Label != "邮件" || m.Options[2].Label != "Type something else" {
			t.Fatalf("%s: unexpected labels %+v", name, m.Options)
		}
	}

	// (3) Wrapped permission footer ("Esc to cancel · Tab to amend · ctrl+x r to" / "report unwanted prompt").
	permWrapped := strings.Join([]string{
		"────────────────────────────────────────────",
		" Bash command",
		"",
		"   make deploy",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		"",
		" Esc to cancel · Tab to amend · ctrl+x r to",
		" report unwanted prompt",
	}, "\n")
	mp, ok := ParseChoiceMenuFor("claude", permWrapped)
	if !ok || len(mp.Options) != 2 || mp.Options[0].Label != "Yes" || mp.Options[1].Label != "No" {
		t.Fatalf("wrapped permission footer: got ok=%v m=%+v", ok, mp)
	}
}

func TestStartupTrustMenusClaude21346AndCodex0177(t *testing.T) {
	prevPause := MenuEnterRepaintPause
	MenuEnterRepaintPause = 0
	t.Cleanup(func() { MenuEnterRepaintPause = prevPause })

	// 1. Claude Code 2.1.346 unnumbered cursor trust prompt ("No, exit" selected by default).
	claudeTrust := strings.Join([]string{
		strings.Repeat("─", 80),
		" Accessing workspace:",
		"",
		" /home/user/proj",
		"",
		" Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from",
		" your team). If not, take a moment to review what's in this folder first.",
		"",
		" Claude Code'll be able to read, edit, and execute files here.",
		"",
		" Security guide",
		"",
		" ❯ No, exit",
		"   Yes, I trust this folder",
		"",
		" enter to confirm · esc to cancel",
	}, "\n")
	claudeTrustMoved := strings.Replace(
		strings.Replace(claudeTrust, " ❯ No, exit", "   No, exit", 1),
		"   Yes, I trust this folder", " ❯ Yes, I trust this folder", 1,
	)
	claudeTrustOtherPath := strings.Replace(claudeTrustMoved, "/home/user/proj", "/home/user/other", 1)

	cm, ok := ParseChoiceMenuFor("claude", claudeTrust)
	if !ok || cm.Kind != "cursor" || len(cm.Options) != 2 || cm.Selected != 0 ||
		cm.Options[0].Label != "No, exit" || cm.Options[1].Label != "Yes, I trust this folder" {
		t.Fatalf("Claude 2.1.346 ParseChoiceMenuFor = (ok=%v, %+v)", ok, cm)
	}
	wantYes, hasMenu, valid := MenuTargetForKeys(claudeTrust, []string{"down", "enter"})
	if !hasMenu || !valid || wantYes != "Yes, I trust this folder" {
		t.Fatalf("Claude 2.1.346 down+enter = (%q, %v, %v)", wantYes, hasMenu, valid)
	}
	// After moving cursor to "Yes, I trust this folder", PressMenuEnterFor sends Enter.
	sent := 0
	if err := PressMenuEnterFor(
		context.Background(), "claude", claudeTrust, wantYes, true,
		func(context.Context) (string, error) { return claudeTrustMoved, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("Claude 2.1.346 moved->Yes = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	// Safety: if cursor stayed on "No, exit", PressMenuEnterFor MUST refuse and NEVER press Enter!
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "claude", claudeTrust, wantYes, true,
		func(context.Context) (string, error) { return claudeTrust, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("Claude 2.1.346 stuck on No, exit must refuse: err=%v sent=%d", err, sent)
	}
	// Safety: if workspace path changed before Enter, PressMenuEnterFor MUST refuse!
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "claude", claudeTrust, wantYes, true,
		func(context.Context) (string, error) { return claudeTrustOtherPath, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("Claude 2.1.346 changed path must refuse: err=%v sent=%d", err, sent)
	}
	// Safety (Review2 P2): consecutive spaces in workspace paths MUST NOT be
	// collapsed — switching from "/home/user/my  project" to "/home/user/my project"
	// after Down must refuse with ErrMenuChanged and NEVER send Enter.
	claudeTwoSpace := strings.Replace(claudeTrust, "/home/user/proj", "/home/user/my  project", 1)
	claudeTwoSpaceMoved := strings.Replace(claudeTrustMoved, "/home/user/proj", "/home/user/my  project", 1)
	claudeOneSpaceMoved := strings.Replace(claudeTrustMoved, "/home/user/proj", "/home/user/my project", 1)
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "claude", claudeTwoSpace, wantYes, true,
		func(context.Context) (string, error) { return claudeOneSpaceMoved, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("Claude 2.1.346 double-space -> single-space path MUST refuse: err=%v sent=%d", err, sent)
	}
	// Control: identical double-space path after Down still succeeds.
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "claude", claudeTwoSpace, wantYes, true,
		func(context.Context) (string, error) { return claudeTwoSpaceMoved, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("Claude 2.1.346 identical double-space path = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	if MenuPromptSameFor("claude", claudeTwoSpace, claudeOneSpaceMoved) {
		t.Fatal("MenuPromptSameFor must not collapse consecutive spaces in workspace path")
	}

	// 2. Codex 0.177.3 trust prompt with wrapped paragraph and "^c quit" footer.
	codex0177 := strings.Join([]string{
		"",
		"  Folder access",
		"  /home/user/proj",
		"",
		"  Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code",
		"  automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
		"",
		"› 1. Trust and continue",
		"  2. Back to Agent Command Center",
		"",
		"  enter continue · esc back · ^c quit",
	}, "\n")
	codex0177At2 := strings.Replace(
		strings.Replace(codex0177, "› 1. Trust and continue", "  1. Trust and continue", 1),
		"  2. Back to Agent Command Center", "› 2. Back to Agent Command Center", 1,
	)
	cxm, ok := ParseChoiceMenuFor("codex", codex0177)
	if !ok || cxm.Kind != "numbered" || len(cxm.Options) != 2 || cxm.Selected != 0 ||
		cxm.Options[0].Label != "Trust and continue" || cxm.Options[1].Label != "Back to Agent Command Center" {
		t.Fatalf("Codex 0.177 ParseChoiceMenuFor = (ok=%v, %+v)", ok, cxm)
	}
	wantCx1, hasMenu, valid := MenuTargetForKeys(codex0177, []string{"enter"})
	if !hasMenu || !valid || wantCx1 != "1. Trust and continue" {
		t.Fatalf("Codex 0.177 enter = (%q, %v, %v)", wantCx1, hasMenu, valid)
	}
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "codex", codex0177, wantCx1, false,
		func(context.Context) (string, error) { return codex0177, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("Codex 0.177 enter->1 = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	wantCx2, hasMenu, valid := MenuTargetForKeys(codex0177, []string{"down", "enter"})
	if !hasMenu || !valid || wantCx2 != "2. Back to Agent Command Center" {
		t.Fatalf("Codex 0.177 down+enter = (%q, %v, %v)", wantCx2, hasMenu, valid)
	}
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "codex", codex0177, wantCx2, true,
		func(context.Context) (string, error) { return codex0177At2, nil },
		func(context.Context) error { sent++; return nil },
	); err != nil || sent != 1 {
		t.Fatalf("Codex 0.177 moved->2 = (err=%v, sent=%d), want (nil, 1)", err, sent)
	}
	// Codex model migration with "^c quit" / "esc skip" footer also parses.
	codexMig := strings.Join([]string{
		"  Codex just got an upgrade!",
		"  Try the newest model for coding tasks.",
		"",
		"› 1. Try new model",
		"  2. Use existing model",
		"",
		"  enter continue · esc skip · ^c quit",
	}, "\n")
	mm, ok := ParseChoiceMenuFor("codex", codexMig)
	if !ok || len(mm.Options) != 2 || mm.Options[0].Label != "Try new model" || mm.Options[1].Label != "Use existing model" {
		t.Fatalf("Codex migration ParseChoiceMenuFor = (ok=%v, %+v)", ok, mm)
	}
	// Codex consecutive-space workspace path distinction.
	codexTwoSpace := strings.Replace(codex0177, "/home/user/proj", "/home/user/my  project", 1)
	codexOneSpace := strings.Replace(codex0177, "/home/user/proj", "/home/user/my project", 1)
	sent = 0
	if err := PressMenuEnterFor(
		context.Background(), "codex", codexTwoSpace, wantCx1, false,
		func(context.Context) (string, error) { return codexOneSpace, nil },
		func(context.Context) error { sent++; return nil },
	); !errors.Is(err, ErrMenuChanged) || sent != 0 {
		t.Fatalf("Codex 0.177 double-space -> single-space path MUST refuse: err=%v sent=%d", err, sent)
	}
}

func TestParseChoiceMenuAgyActiveItemsBottomAnchored(t *testing.T) {
	rule := strings.Repeat("─", 48)
	// Approval menu pushed above bottom by 12 ActiveItemsModel rows MUST parse cleanly.
	var lines []string
	lines = append(lines,
		"Requesting permission for:",
		"Run this command?",
		"  go test ./...",
		"> 1. Allow once",
		"  2. Allow always",
		"  3. Deny",
		"↑/↓ Navigate · enter Confirm · esc Skip",
		rule,
	)
	for i := 0; i < 12; i++ {
		lines = append(lines, "● [00:05:12] Subagent worker running")
	}
	lines = append(lines,
		"· 12 background tasks · /tasks",
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	)
	m, ok := ParseChoiceMenuFor("agy", strings.Join(lines, "\n"))
	if !ok {
		t.Fatalf("ParseChoiceMenuFor(agy) with ActiveItemsModel = false, want true")
	}
	if len(m.Options) != 3 || m.Selected != 0 || m.Options[0].Label != "Allow once" || m.Options[1].Label != "Allow always" {
		t.Fatalf("unexpected parsed agy menu = %+v", m)
	}

	// Approval menu above narrow-pane truncated ActiveItemsModel "  ● Agent(...) ..." rows MUST parse cleanly.
	truncLines := []string{
		"Requesting permission for:",
		"Run this command?",
		"  go test ./...",
		"> 1. Allow once",
		"  2. Allow always",
		"  3. Deny",
		"↑/↓ Navigate · enter Confirm · esc Skip",
		rule,
		"  ● [20:38:04] 4m timer running",
		"  ● Agent(self: DingTalk Null CorpId Normalizer) ...",
		"  ● Agent(self: DingTalk Null …",
		"? for shortcuts          auto · Gemini Carbon · high",
	}
	tm, tok := ParseChoiceMenuFor("agy", strings.Join(truncLines, "\n"))
	if !tok {
		t.Fatalf("ParseChoiceMenuFor(agy) with truncated Agent(...) footer = false, want true")
	}
	if len(tm.Options) != 3 || tm.Selected != 0 || tm.Options[0].Label != "Allow once" {
		t.Fatalf("unexpected parsed agy menu above truncated Agent footer = %+v", tm)
	}

	// Stale scrollback approval far above normal output + working footer MUST NOT parse as a live menu.
	stale := strings.Join([]string{
		"Requesting permission for:",
		"> 1. Allow once",
		"  2. Deny",
		"line 1", "line 2", "line 3", "line 4", "line 5", "line 6",
		"line 7", "line 8", "line 9", "line 10", "line 11",
		"⢿  Running command...",
		rule,
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}, "\n")
	if sm, sok := ParseChoiceMenuFor("agy", stale); sok {
		t.Fatalf("stale scrollback must NOT parse as active agy menu, got %+v", sm)
	}
}
