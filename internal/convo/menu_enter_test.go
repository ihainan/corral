package convo

import (
	"context"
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
	if !DevinScreenCanceled(string(canceled)) {
		t.Fatal("13-canceled-idle.txt must be detected as DevinScreenCanceled")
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
}
