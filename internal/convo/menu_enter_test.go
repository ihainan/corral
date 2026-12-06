package convo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		Name     string   `json:"name"`
		Agent    string   `json:"agent"`
		File     string   `json:"file"`
		Selected int      `json:"selected"`
		Labels   []string `json:"labels"`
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
			if len(m.Options) != len(tc.Labels) {
				t.Fatalf("options len = %d (%+v), want %d (%v)", len(m.Options), m.Options, len(tc.Labels), tc.Labels)
			}
			for i, want := range tc.Labels {
				if m.Options[i].Label != want {
					t.Fatalf("option[%d].Label = %q, want %q", i, m.Options[i].Label, want)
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
