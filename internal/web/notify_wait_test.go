package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

// What a waiting agent asks, as alerts show it, and when its buttons may
// answer: only when all its box shows fits in the alert.
func TestWaitQuestion(t *testing.T) {
	box := func(inner ...string) string {
		out := []string{"⏺ Bash(rm -rf build)", "╭──────────────────────────────────────╮"}
		for _, l := range inner {
			out = append(out, "│ "+l+" │")
		}
		return strings.Join(append(out, "╰──────────────────────────────────────╯", "  Esc to cancel"), "\n")
	}
	// 1. Claude Code Bash approval box
	w := waitQuestionFor("claude", box("Bash command", "  rm -rf build", "", "Do you want to proceed?",
		"❯ 1. Yes", "  2. Yes, and don't ask again for rm", "  3. No, and tell Claude what to do differently"))
	if w.kind != waitKindApprove || !w.complete || w.command != "rm -rf build" {
		t.Fatalf("claude approve: kind=%q complete=%v cmd=%q q=%q", w.kind, w.complete, w.command, w.question)
	}
	if len(w.menu) != 3 || w.menu[0] != (waitChoice{"1", "Yes"}) || w.menu[2] != (waitChoice{"3", "No, and tell Claude what to do differently"}) {
		t.Fatalf("menu %+v", w.menu)
	}
	rEn, rZh := w.reasonFor("claude")
	if rEn != "Claude Code wants to run: rm -rf build" || rZh != "Claude Code 要运行命令：rm -rf build" {
		t.Fatalf("claude reason: en=%q zh=%q", rEn, rZh)
	}
	if got := translateChoiceZh(w.menu[0].label); got != "允许这一次" {
		t.Fatalf("choice zh[0] = %q", got)
	}
	if got := translateChoiceZh(w.menu[2].label); got != "拒绝，并告诉 Claude 怎么做" {
		t.Fatalf("choice zh[2] = %q", got)
	}

	// A command too long to show whole: shown cut, and no buttons.
	w = waitQuestionFor("claude", box("Bash command", "  "+strings.Repeat("x", 400), "Do you want to proceed?", "❯ 1. Yes", "  2. No"))
	longEn, _ := w.reasonFor("claude")
	if w.complete || len(w.menu) != 2 || w.kind != waitKindApprove || !strings.HasSuffix(shownAlertLine(longEn), "…") {
		t.Fatalf("long: kind=%q complete=%v menu=%d shown=%q", w.kind, w.complete, len(w.menu), shownAlertLine(longEn))
	}
	// No box or rule above the menu (its context cannot be told whole): no buttons.
	w = waitQuestionFor("claude", "rm -rf /important\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No")
	if w.complete || len(w.menu) != 2 || w.kind != waitKindApprove {
		t.Fatalf("no box: %+v", w)
	}
	// A rule as the top (Claude Code without a box).
	w = waitQuestionFor("claude", "──────────\n Edit file\n main.go\n Do you want to make this edit to main.go?\n ❯ 1. Yes\n   2. No")
	if !w.complete || w.kind != waitKindApprove || w.questionZh != "要修改 main.go 吗？" {
		t.Fatalf("rule: %+v", w)
	}

	// 2. Claude Code AskUserQuestion menu
	claudeAsk := strings.Join([]string{
		"──────────────────────────────────────",
		"←  ☐ Layout  ✔ Submit  →",
		"Which layout for the home page?",
		"❯ 1. Single column",
		"  2. Two columns",
		"  3. Grid cards",
		"  4. Type something.",
		"Enter to select · ↑/↓ to navigate · Esc to cancel",
	}, "\n")
	w = waitQuestionFor("claude", claudeAsk)
	if w.kind != waitKindQuestion || !w.complete || !strings.Contains(w.question, "Which layout for the home page?") || !strings.Contains(w.questionZh, "3 个选项") {
		t.Fatalf("claude ask: %+v", w)
	}

	// 3. Claude Code plan approval & trust folder
	w = waitQuestionFor("claude", "──────────\nReady to code?\n❯ 1. Yes, and use auto mode\n  2. Yes, manually approve edits\n  3. Tell Claude what to change\nEsc to cancel")
	if w.kind != waitKindPlan || !w.complete {
		t.Fatalf("claude plan: %+v", w)
	}
	w = waitQuestionFor("claude", "──────────\nDo you trust the contents of this project?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEsc to cancel")
	if w.kind != waitKindConfirm || w.questionZh != "你信任这个项目的内容吗？" {
		t.Fatalf("claude trust: %+v", w)
	}

	// 4. Codex command approval & question & status-bar-only
	codexApprove := strings.Join([]string{
		"──────────────────────────────────────",
		"Would you like to run the following command?",
		"  $ npm test",
		"❯ 1. Yes, proceed (y)",
		"  2. Yes, and don't ask again for commands that start with `npm test` (p)",
		"  3. No, and tell Codex what to do differently (esc)",
		"Press enter to confirm or esc to cancel",
	}, "\n")
	w = waitQuestionFor("codex", codexApprove)
	if w.kind != waitKindApprove || !w.complete || w.command != "npm test" {
		t.Fatalf("codex approve: %+v", w)
	}
	rEn, rZh = w.reasonFor("codex")
	if rEn != "Codex wants to run: npm test" || rZh != "Codex 要运行命令：npm test" {
		t.Fatalf("codex approve reason: en=%q zh=%q", rEn, rZh)
	}
	if translateChoiceZh(w.menu[0].label) != "允许这一次" || translateChoiceZh(w.menu[2].label) != "拒绝，并告诉 Codex 怎么做" {
		t.Fatalf("codex choices zh: %q / %q", translateChoiceZh(w.menu[0].label), translateChoiceZh(w.menu[2].label))
	}

	codexQuestion := strings.Join([]string{
		"──────────────────────────────────────",
		"Should we migrate existing sessions?",
		"❯ 1. Migrate automatically",
		"  2. Keep legacy format",
		"enter to submit · esc to cancel",
	}, "\n")
	w = waitQuestionFor("codex", codexQuestion)
	if w.kind != waitKindQuestion || !w.complete || !strings.Contains(w.question, "Should we migrate existing sessions?") {
		t.Fatalf("codex question: %+v", w)
	}

	codexStatusOnly := strings.Join([]string{
		"Worked for 12s",
		"",
		"› Ask Codex to do anything",
		"  ? for shortcuts   gpt-5.3-codex high · 100% context left · ~/project",
	}, "\n")
	w = waitQuestionFor("codex", codexStatusOnly)
	if w.kind != waitKindUnknown || w.question != "" {
		t.Fatalf("codex status-only must not become a question: %+v", w)
	}

	// 5. Antigravity CLI approval, question, and screenshot-style status-bar-only screens
	agyApprove := strings.Join([]string{
		"──────────────────────────────────────",
		"Run this command?",
		"  go test ./internal/web/",
		"❯ 1. Yes, run command",
		"  2. Yes, and always allow in this conversation for commands that start with 'go test'",
		"  3. No, cancel",
		"? for shortcuts   auto · Gemini 4 Neon · high",
	}, "\n")
	w = waitQuestionFor("agy", agyApprove)
	if w.kind != waitKindApprove || !w.complete || w.command != "go test ./internal/web/" {
		t.Fatalf("agy approve: %+v", w)
	}
	if translateChoiceZh(w.menu[0].label) != "允许运行这条命令" || translateChoiceZh(w.menu[2].label) != "拒绝" {
		t.Fatalf("agy choices zh: %q / %q", translateChoiceZh(w.menu[0].label), translateChoiceZh(w.menu[2].label))
	}

	agyQuestion := strings.Join([]string{
		"──────────────────────────────────────",
		"Pick deployment target",
		"❯ 1. Staging",
		"  2. Production",
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	w = waitQuestionFor("agy", agyQuestion)
	if w.kind != waitKindQuestion || !w.complete || !strings.Contains(w.question, "Pick deployment target") {
		t.Fatalf("agy question: %+v", w)
	}

	// Exact screenshot scenario (.brief/user-shot-18.png): input box + status bar only.
	agyScreenshotBox := strings.Join([]string{
		"Updated the blog layout and verified the build.",
		"────────────────────────────────────────",
		"> ",
		"────────────────────────────────────────",
		"  ? for shortcuts   auto · Gemini 4 Neon · high",
	}, "\n")
	w = waitQuestionFor("agy", agyScreenshotBox)
	if w.kind != waitKindUnknown || w.question != "" {
		t.Fatalf("agy screenshot box leaked status bar: %+v", w)
	}

	// Bare status bar (wrapped/cropped bottom of screen) must never become a question.
	for _, bare := range []string{
		"Gemini 4 Neon · high",
		"  ? for shortcuts   auto · Gemini 4 Neon · high · 1 task(s) · /tasks",
		"  esc to cancel     auto · Gemini 4 Neon · high",
		"⏵⏵ bypass permissions on (shift+tab to cycle)\n? for shortcuts",
	} {
		w = waitQuestionFor("agy", bare)
		if w.kind != waitKindUnknown || w.question != "" {
			t.Fatalf("status bar %q leaked as question: %+v", bare, w)
		}
	}

	// 6. Removed "last 3 lines" fallback: non-question output is NOT echoed.
	w = waitQuestion("Some output\n\nWhich file should I edit?\n1. a.go\n2. b.go")
	if w.menu != nil || w.complete || w.kind != waitKindUnknown || w.question != "" {
		t.Fatalf("plain numbered list must not echo last 3 lines: %+v", w)
	}
	// A trailing genuine question sentence (ending with ? or ？) IS accepted.
	w = waitQuestion("Checked the files.\n\nWhich file should I edit?")
	if w.kind != waitKindQuestion || w.question != "Which file should I edit?" {
		t.Fatalf("trailing question sentence: %+v", w)
	}
	if w := waitQuestion(""); w.kind != waitKindUnknown || w.question != "" || w.menu != nil {
		t.Fatalf("empty: %+v", w)
	}

	// 7. Redesign A: buttons allowed ONLY when final displayed text matches raw verbatim.
	// Counterexample: "echo " + 200 alternating alnum + " && rm -rf build" -> masked -> complete MUST be false.
	alnum200 := strings.Repeat("a1b2c3d4e5", 20)
	longCmd := "echo " + alnum200 + " && rm -rf build"
	w = waitQuestionFor("claude", box("Bash command", "  "+longCmd, "", "Do you want to proceed?", "❯ 1. Yes", "  2. No"))
	if w.kind != waitKindApprove || w.complete {
		t.Fatalf("200-alnum command must NOT be complete (buttons forbidden): kind=%q complete=%v cmd=%q", w.kind, w.complete, w.command)
	}
	// Short command with password=... -> masked -> complete MUST be false.
	w = waitQuestionFor("claude", box("Bash command", "  curl -u admin password=demo123", "", "Do you want to proceed?", "❯ 1. Yes", "  2. No"))
	if w.kind != waitKindApprove || w.complete {
		t.Fatalf("short secret command must NOT be complete: kind=%q complete=%v cmd=%q", w.kind, w.complete, w.command)
	}
	// Wrapped multi-line command with dangerous suffix on line 2 -> complete MUST be false too.
	wrappedBox := box("Bash command", "  echo "+strings.Repeat("b", 120), "  && rm -rf x", "", "Do you want to proceed?", "❯ 1. Yes", "  2. No")
	w = waitQuestionFor("claude", wrappedBox)
	if w.kind != waitKindApprove || w.complete {
		t.Fatalf("wrapped command with suffix must NOT be complete: kind=%q complete=%v", w.kind, w.complete)
	}

	// 8. Fix #8: real questions containing "queue" / "select" MUST NOT be dropped by status-bar filter.
	for _, q := range []string{"Which queue should we use?", "Which option should I select?"} {
		// Inside a numbered menu:
		menuScreen := strings.Join([]string{
			"──────────────────────────────────────",
			q,
			"❯ 1. Alpha",
			"  2. Beta",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		w = waitQuestionFor("claude", menuScreen)
		if w.kind != waitKindQuestion || !strings.Contains(w.question, q) {
			t.Fatalf("menu question %q was stripped: %+v", q, w)
		}
		// Standalone trailing question:
		w = waitQuestionFor("codex", "Analyzed config.\n\n"+q+"\n› Ask Codex to do anything\n? for shortcuts   gpt-5.3-codex high · 100% context left · ~/proj")
		if w.kind != waitKindQuestion || w.question != q {
			t.Fatalf("standalone question %q was stripped: %+v", q, w)
		}
	}

	// 9. Fix #9: "login" in filenames or shell commands stays approval, not relogin.
	editLogin := "──────────\n Edit file\n src/login.ts\n Do you want to make this edit to src/login.ts?\n ❯ 1. Yes\n   2. No"
	w = waitQuestionFor("claude", editLogin)
	if w.kind != waitKindApprove || w.questionZh != "要修改 src/login.ts 吗？" {
		t.Fatalf("edit src/login.ts misclassified as %q: %+v", w.kind, w)
	}
	catLogin := box("Bash command", "  cat login.log", "", "Do you want to proceed?", "❯ 1. Yes", "  2. No")
	w = waitQuestionFor("claude", catLogin)
	if w.kind != waitKindApprove || w.command != "cat login.log" {
		t.Fatalf("cat login.log misclassified as %q: %+v", w.kind, w)
	}
	// Real relogin prompt IS still classified as waitKindRelogin.
	realRelogin := "──────────\nYour session has expired. Please sign in again.\n❯ 1. Sign in with browser\n  2. Cancel"
	w = waitQuestionFor("claude", realRelogin)
	if w.kind != waitKindRelogin {
		t.Fatalf("real relogin prompt classified as %q, want relogin", w.kind)
	}
}

func TestWaitQuestionClaudePreviewTruncated(t *testing.T) {
	fixtures := []struct {
		name string
		file string
	}{
		{"truncated-opt2", "claude-preview-truncated-opt2.txt"},
		{"truncated-opt1", "claude-preview-truncated-opt1.txt"},
		{"truncated-multi-lines", "claude-preview-truncated-multi-lines.txt"},
		{"untruncated", "claude-preview-untruncated.txt"},
	}
	wantLabels := []string{"PostgreSQL", "SQLite", "Redis"}
	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "menu-parity", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			w := waitQuestionFor("claude", string(raw))
			if w.kind != waitKindQuestion {
				t.Fatalf("kind = %q, want %q (%+v)", w.kind, waitKindQuestion, w)
			}
			if !strings.Contains(w.question, "Which database should the service use?") {
				t.Fatalf("question = %q, want database question", w.question)
			}
			if len(w.menu) != len(wantLabels) {
				t.Fatalf("menu len = %d (%+v), want %d", len(w.menu), w.menu, len(wantLabels))
			}
			for i, want := range wantLabels {
				if w.menu[i].label != want {
					t.Fatalf("menu[%d].label = %q, want %q", i, w.menu[i].label, want)
				}
			}
		})
	}
}

func TestAlertWordingAndTruncation(t *testing.T) {
	// Word-boundary truncation does not cut in the middle of an English word.
	if got := clipWords("Approve running integration tests across repository", 30); strings.HasSuffix(got, "integrat…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("clipWords split mid-word: %q", got)
	}
	// Chinese title stays within ~30 chars.
	_, titleZh, _, _ := alertText(alertApprove, true, "Very long task title", "这是一个非常长非常长非常长非常长非常长非常长的中文任务名称", "reason", "原因", "ctx", "上下文")
	if n := len([]rune(titleZh)); n > alertTitleMaxZh {
		t.Fatalf("titleZh too long (%d runes): %q", n, titleZh)
	}
	// Context line puts agent and host on body line 2.
	ctxEn, ctxZh := alertContextLine("Claude Code", "Claude Code", "101", "Acme-Blog", "修复登录跳转", "修复登录跳转")
	tEn, tZh, bEn, bZh := alertText(alertApprove, false, "Fix login redirect", "修复登录跳转", "Claude Code wants to run: go test ./...", "Claude Code 要运行命令：go test ./...", ctxEn, ctxZh)
	if tEn != "Approval needed: Fix login redirect" || tZh != "需要批准：修复登录跳转" {
		t.Fatalf("titles: en=%q zh=%q", tEn, tZh)
	}
	if bEn != "Claude Code wants to run: go test ./...\nClaude Code · 101 · Acme-Blog" ||
		bZh != "Claude Code 要运行命令：go test ./...\nClaude Code · 101 · Acme-Blog" {
		t.Fatalf("bodies:\nen=%q\nzh=%q", bEn, bZh)
	}
	// Subagent attribution on body line 2.
	sCtxEn, sCtxZh := subagentContextLine("Blog redesign", "博客改版", "Codex", "Codex", "101")
	tEn, tZh, bEn, bZh = alertText(alertApprove, true, "WP2 download button", "WP2 下载按钮", "Codex wants to run: npm test", "Codex 要运行命令：npm test", sCtxEn, sCtxZh)
	if tEn != "Subagent approval needed: WP2 download button" || tZh != "子智能体需要批准：WP2 下载按钮" {
		t.Fatalf("subagent titles: en=%q zh=%q", tEn, tZh)
	}
	if !strings.Contains(bZh, "\n由「博客改版」派出 · Codex · 101") || !strings.Contains(bEn, "\nStarted by 'Blog redesign' · Codex · 101") {
		t.Fatalf("subagent bodies:\nen=%q\nzh=%q", bEn, bZh)
	}

	// Fix #3: secrets in title, parent task name, and context line are ALL masked.
	secretParent := "deploy ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8 now"
	secCtxEn, secCtxZh := subagentContextLine(secretParent, secretParent, "Antigravity CLI", "Antigravity CLI", "101")
	tEn, tZh, bEn, bZh = alertText(alertApprove, true, "fix password=demo123 login", "修复 password=demo123 登录", "Run check", "运行检查", secCtxEn, secCtxZh)
	for _, out := range []string{tEn, tZh, bEn, bZh} {
		if strings.Contains(out, "demo123") || strings.Contains(out, "ghp_A1b2C3d4") {
			t.Fatalf("secret leaked in notification output: %q", out)
		}
	}
	if !strings.Contains(tEn, "password=…") || !strings.Contains(tZh, "password=…") {
		t.Fatalf("expected masked password in titles: en=%q zh=%q", tEn, tZh)
	}
}

// sent is a send that went (true) or was held back.
func sent(ok bool) func() bool { return func() bool { return ok } }

// An alert is only kept for the wait under way; its token answers once, for
// its user, its keys, and while that wait lasts.
func TestWaitAlertsTokens(t *testing.T) {
	var a waitAlerts
	w1 := a.begin("p")
	a.end("p")
	if a.send(&waitAlert{tag: "p", wait: w1}, sent(true)) {
		t.Fatal("an alert was sent for a wait that ended")
	}
	w2 := a.begin("p")
	if a.send(&waitAlert{tag: "p", wait: w2}, sent(false)) {
		t.Fatal("an alert held back counted as sent")
	}
	if a.end("p") != nil {
		t.Fatal("an alert held back is to be replaced")
	}
	w3 := a.begin("p")
	al := &waitAlert{tag: "p", wait: w3, user: 7, token: "tok", keys: map[string]bool{"1": true, "3": true}}
	if !a.send(al, sent(true)) {
		t.Fatal("not sent")
	}
	if a.use("tok", 8, "1") != nil || a.use("tok", 7, "2") != nil {
		t.Fatal("answered for another user, or with another key")
	}
	if a.use("tok", 7, "1") != al || a.use("tok", 7, "1") != nil {
		t.Fatal("the token does not answer exactly once")
	}
	// A new wait of the same pane: the old alert's token no longer answers.
	w4 := a.begin("p")
	al4 := &waitAlert{tag: "p", wait: w4, user: 7, token: "t4", keys: map[string]bool{"1": true}}
	a.send(al4, sent(true))
	a.begin("p") // (another wait began meanwhile)
	if a.use("t4", 7, "1") != nil {
		t.Fatal("an alert of an earlier wait answered")
	}
	if !a.current("p", a.waiting["p"]) || a.current("p", w4) {
		t.Fatal("current")
	}
	// A session that ends takes its alerts with it.
	a2 := waitAlerts{}
	sid := "0123456789abcdef"
	tag := waitTagPrefix(sid) + "w1-p1"
	wa := a2.begin(tag)
	a2.send(&waitAlert{tag: tag, wait: wa, session: sid, token: "x", keys: map[string]bool{"1": true}}, sent(true))
	if got := a2.endSession(sid); len(got) != 1 || a2.use("x", 0, "1") != nil || a2.current(tag, wa) {
		t.Fatalf("endSession: %d alerts", len(got))
	}
}

// A "needs you" alert's button presses its choice once, for its user, with
// one of its keys, while its wait lasts and the screen is the alert's.
func TestAlertAnswer(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen("Do you want to proceed?\n❯ 1. Yes\n  2. No")
	base, id := herdrReplyEnv(t, h, admin, hd)
	digest, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	tag := waitTagPrefix(id) + "w1-p1"
	alert := func(token string) {
		w := h.srv.waitAlerts.begin(tag)
		if !h.srv.waitAlerts.send(&waitAlert{tag: tag, wait: w, user: me, session: id, pane: "w1:p1", digest: digest, token: token, keys: map[string]bool{"1": true, "2": true}, choices: map[string]string{"1": "Yes", "2": "No"}}, sent(true)) {
			t.Fatal("alert not kept")
		}
	}
	answer := func(c *client, token, key string) resp {
		return c.do("POST", "/api/alerts/answer", map[string]any{"token": token, "key": key})
	}

	alert("t1")
	bob := h.member(admin, "bob")
	mustStatus(t, answer(bob, "t1", "1"), 410, "another user's token")
	mustStatus(t, answer(admin, "t1", "3"), 410, "a key not on the alert")
	mustStatus(t, answer(admin, "nope", "1"), 410, "unknown token")
	mustStatus(t, answer(admin, "t1", "1"), 200, "answer")
	if s := hd.typed(); len(s) != 1 || s[0]["keys"].([]any)[0] != "1" {
		t.Fatalf("typed: %v", s)
	}
	mustStatus(t, answer(admin, "t1", "1"), 410, "the token a second time")

	// Another wait of the pane began: the earlier alert no longer answers.
	alert("t2")
	h.srv.waitAlerts.begin(tag)
	mustStatus(t, answer(admin, "t2", "2"), 410, "an earlier wait's alert")

	// The token taken, the wait ends and an identical one begins before the
	// key is typed: nothing typed (checked right before typing).
	hd.setScreen("Proceed again?\n❯ 1. Yes\n  2. No") // (a screen not answered moments ago)
	digest, _ = admin.do("GET", base+"screen", nil).json()["digest"].(string)
	alert("t5")
	alertAnswerHook = func() { h.srv.waitAlerts.begin(tag) }
	r := answer(admin, "t5", "1")
	alertAnswerHook = nil
	mustStatus(t, r, 410, "the wait changed while answering")
	if len(hd.typed()) != 1 {
		t.Fatal("typed into a later wait")
	}

	// The screen changed since the alert: nothing typed.
	alert("t3")
	hd.setScreen("Working…")
	mustStatus(t, answer(admin, "t3", "2"), 409, "changed screen")
	if len(hd.typed()) != 1 {
		t.Fatal("typed into a changed screen")
	}

	// Alert token missing stored choice label (or mismatched choice label) must refuse fail-closed (Item 5).
	hd.setScreen("Confirm this step?\n❯ 1. Yes\n  2. No")
	digest, _ = admin.do("GET", base+"screen", nil).json()["digest"].(string)
	wNoChoice := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wNoChoice, user: me, session: id, pane: "w1:p1",
		digest: digest, token: "t-no-choice", keys: map[string]bool{"1": true},
	}, sent(true))
	rNoChoice := answer(admin, "t-no-choice", "1")
	mustStatus(t, rNoChoice, 409, "alert without choice label")
	if rNoChoice.code() != "menu_unreadable" {
		t.Fatalf("alert without choice code = %q, want menu_unreadable", rNoChoice.code())
	}
	wWrongChoice := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag: tag, wait: wWrongChoice, user: me, session: id, pane: "w1:p1",
		digest: digest, token: "t-wrong-choice", keys: map[string]bool{"1": true},
		choices: map[string]string{"1": "No"},
	}, sent(true))
	rWrong := answer(admin, "t-wrong-choice", "1")
	mustStatus(t, rWrong, 409, "alert with mismatched choice label")
	if rWrong.code() != "menu_unreadable" {
		t.Fatalf("alert with mismatched choice code = %q, want menu_unreadable", rWrong.code())
	}
	if len(hd.typed()) != 1 {
		t.Fatalf("missing/mismatched alert choices must not send keys, got %v", hd.typed())
	}
}

// The composer's listing: the folder, files that can be typed after "@", and
// the agents' commands and skills with names that are names.
func TestParseComplete(t *testing.T) {
	rec := func(r ...string) string { return strings.Join(r, "\x00") + "\x00" }
	out := rec("/home/a/proj", "claude /deploy", "codex /prompts:fix", "codex $lint", "opencode /ship", "claude /bad name", "other /x", "claude /$(rm)",
		"claude /evil\n-- corral files --\nphantom", completeMarker,
		"src/main.go", "./my notes.md", `a"b\c.md`, "/etc/passwd", "../up", "bad\x1bname", completeMarker, strings.Repeat("d/", 40)+"x") + "cut-sh"
	l := parseComplete(out)
	if l.Cwd != "/home/a/proj" || strings.Join(l.Files, "|") != `src/main.go|my notes.md|a"b\c.md|`+completeMarker || !l.More {
		t.Fatalf("files %q more %v", l.Files, l.More)
	}
	if len(l.Commands) != 4 || l.Commands[0] != (completeCmd{"claude", "/deploy"}) || l.Commands[2] != (completeCmd{"codex", "$lint"}) || l.Commands[3] != (completeCmd{"opencode", "/ship"}) {
		t.Fatalf("commands %+v", l.Commands)
	}
	if l := parseComplete(rec("/x", completeMarker, "a")); l.More || len(l.Files) != 1 {
		t.Fatalf("whole listing: %+v", l)
	}
	if l := parseComplete(""); l.Cwd != "" || len(l.Files) != 0 {
		t.Fatalf("empty: %+v", l)
	}
	if dir := "/x'; rm -rf ~; '"; !strings.HasSuffix(completeCommand(dir), " corral "+sshx.QuoteShell(dir)) {
		t.Fatal("the folder is not quoted as one argument")
	}
}

// A replacement is not sent once the agent waits again (that wait's alert
// replaces the old one).
func TestWaitReplacementSkippedWhenWaitingAgain(t *testing.T) {
	var a waitAlerts
	a.send(&waitAlert{tag: "p", wait: a.begin("p")}, sent(true))
	a.end("p")
	n := 0
	a.sendReplacement("p", func() bool { n++; return true })
	if n != 1 {
		t.Fatal("no replacement after the wait ended")
	}
	a.send(&waitAlert{tag: "p", wait: a.begin("p")}, sent(true))
	a.sendReplacement("p", func() bool { n++; return true })
	if n != 1 {
		t.Fatal("a replacement hid an agent that waits again")
	}
}

// A pane closing keeps the alert it sent, so the blocked→gone transition
// that follows can still replace it on the devices (it was dropped once, and
// phones kept an approval whose buttons no longer worked).
func TestPaneClosedKeepsSentAlertForReplacement(t *testing.T) {
	s := &Server{}
	sid := "0123456789abcdef"
	tag := waitTagPrefix(sid) + "w1-p1"
	wa := s.waitAlerts.begin(tag)
	s.waitAlerts.send(&waitAlert{tag: tag, wait: wa, session: sid, token: "x", keys: map[string]bool{"1": true}}, func() bool { return true })
	s.waitAlerts.noteInput(tag, time.Now())
	s.noteHerdrPaneEvent(sid, "pane_closed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	s.waitAlerts.mu.Lock()
	_, input := s.waitAlerts.lastInput[tag]
	s.waitAlerts.mu.Unlock()
	if input {
		t.Fatal("pane_closed kept the pane's input state")
	}
	if al := s.waitAlerts.end(tag); al == nil {
		t.Fatal("pane_closed dropped the sent alert before gone could replace it")
	}
}

func TestWaitQuestionParsecheck21340Samples(t *testing.T) {
	root, err := testutil.ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	load := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimRight(string(b), "\n")
	}

	// Full screens: recognized as approve and extract the real command (not stopping at the inner dashed rule).
	for _, name := range []string{"menu-claude-parsecheck-2.1.340", "menu-claude-parsecheck-auto-2.1.340"} {
		w := waitQuestionFor("claude", load(name))
		if w.kind != waitKindApprove {
			t.Fatalf("%s: kind = %q, want approve", name, w.kind)
		}
		if !strings.Contains(w.command, "for x in 1 2") {
			t.Fatalf("%s: command = %q, want extracted command containing 'for x in 1 2'", name, w.command)
		}
	}

	// Clipped screens: recognized as approve, but MUST NOT set complete=true
	// (no blind push quick-approve buttons when the prompt header/command was clipped).
	for _, name := range []string{"menu-claude-parsecheck-2.1.340-short", "menu-claude-parsecheck-auto-short-2.1.340"} {
		w := waitQuestionFor("claude", load(name))
		if w.kind != waitKindApprove {
			t.Fatalf("%s: kind = %q, want approve", name, w.kind)
		}
		if w.complete {
			t.Fatalf("%s: clipped screen must have complete=false so push quick-approve buttons are not attached (q=%q)", name, w.question)
		}
	}
}

func TestWaitQuestionMultilineCommandPreservesNewlinesAndDisablesQuickApprove(t *testing.T) {
	multiDashScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command",
		" Run two commands",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" │ echo first",
		" │ echo second",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
	}, "\n")
	w := waitQuestionFor("claude", multiDashScreen)
	if w.kind != waitKindApprove {
		t.Fatalf("kind = %q, want approve", w.kind)
	}
	if w.command != "echo first\necho second" {
		t.Fatalf("command = %q, want %q (must preserve original newline)", w.command, "echo first\necho second")
	}
	if w.complete {
		t.Fatalf("multiline command MUST set complete=false so push notifications omit quick-approve buttons")
	}
	rawEn, rawZh := w.reasonFor("claude")
	_, _, bEn, bZh := alertText(alertApprove, false, "Task", "任务", rawEn, rawZh, "Claude Code · host", "Claude Code · host")
	if !strings.Contains(bEn, "echo first\necho second") || !strings.Contains(bZh, "echo first\necho second") {
		t.Fatalf("notification body flattened multiline command:\nen=%q\nzh=%q", bEn, bZh)
	}
	if exactAlertDisplay(rawEn, rawZh, shownAlertLine(rawEn), shownAlertLine(rawZh)) {
		t.Fatalf("exactAlertDisplay must return false for multiline command")
	}

	// Single-line dashed-rule command still allows quick-approve when short & unmasked.
	singleDashScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────",
		" Bash command",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		" │ echo single-only",
		"╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
	}, "\n")
	ws := waitQuestionFor("claude", singleDashScreen)
	if ws.kind != waitKindApprove || ws.command != "echo single-only" || !ws.complete {
		t.Fatalf("single-line dashed command = (kind=%q cmd=%q complete=%v), want approve/echo single-only/true", ws.kind, ws.command, ws.complete)
	}
}

func TestWaitQuestionAgyNarrowWrappedAndIncompleteButtons(t *testing.T) {
	// Review3 #7: Narrow pane wraps "Yes, run command" onto two indented lines.
	narrowAgy := strings.Join([]string{
		"──────────────────────────────",
		"Run this command?",
		"  pwd",
		"❯ 1. Yes, run",
		"     command",
		"  2. Always allow",
		"     for pwd",
		"  3. No, cancel",
		"esc to cancel",
	}, "\n")
	w := waitQuestionFor("agy", narrowAgy)
	if w.kind != waitKindApprove || !w.complete || len(w.menu) != 3 {
		t.Fatalf("narrow agy waitQuestion = %+v", w)
	}
	if w.menu[0].label != "Yes, run command" {
		t.Fatalf("narrow agy option 1 label = %q, want %q", w.menu[0].label, "Yes, run command")
	}
	if w.menu[1].label != "Always allow for pwd" {
		t.Fatalf("narrow agy option 2 label = %q, want %q", w.menu[1].label, "Always allow for pwd")
	}
	if w.menu[2].label != "No, cancel" {
		t.Fatalf("narrow agy option 3 label = %q, want %q", w.menu[2].label, "No, cancel")
	}
	if got, err := convo.ResolveMenuDigitTarget("agy", narrowAgy, []string{"1"}, w.menu[0].label); err != nil || got != "1. Yes, run command" {
		t.Fatalf("ResolveMenuDigitTarget on narrow agy button 1 = (%q, %v)", got, err)
	}

	// End-to-end alert generation: wrapped full label produces valid button;
	// truncated label that cannot be assembled into a complete choice suppresses that button.
	var curScr string
	var scrMu sync.Mutex
	setScr := func(scr string) {
		scrMu.Lock()
		curScr = scr
		scrMu.Unlock()
	}
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		scrMu.Lock()
		defer scrMu.Unlock()
		return curScr, "dig-agy-wrap", true
	})
	sessID := "abcd1234ef567890"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "agy", AgentStatus: herdr.StatusBlocked, Label: "worker"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Demo"}}, Panes: []herdr.Pane{pane}}
	s, sess, host := newTestNotifyServer(sessID, snap, nil)

	// 1. Wrapped complete label -> button carries full "Yes, run command".
	setScr(narrowAgy)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Demo", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got := waitForNotes(t, notes, mu, 1, 400*time.Millisecond)
	if len(got) != 1 || len(got[0].Actions) != 2 {
		t.Fatalf("wrapped agy alert actions = %+v", got)
	}
	if got[0].Actions[0].Title != "Yes, run command" || got[0].Actions[1].Title != "No, cancel" {
		t.Fatalf("wrapped agy button titles = %+v, want Yes, run command / No, cancel", got[0].Actions)
	}

	// 2. Truncated label ending with ellipsis ("Yes, run…") -> button 1 MUST NOT be generated.
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Demo", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	mu.Lock()
	*notes = nil
	mu.Unlock()
	truncatedAgy := strings.Join([]string{
		"──────────────────────────────",
		"Run this command?",
		"  pwd",
		"❯ 1. Yes, run…",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")
	setScr(truncatedAgy)
	s.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Demo", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, 400*time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("truncated agy alert count = %d, want 1", len(got))
	}
	for _, act := range got[0].Actions {
		if act.Action == "1" {
			t.Fatalf("truncated option 1 MUST NOT generate a button, got %+v", got[0].Actions)
		}
	}
}
