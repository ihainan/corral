package web

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestInspectScreenBlockerClaudeRealFixtures(t *testing.T) {
	readFixture := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Real Claude Code 2.1.312 screen with unsent text restored after stop.
	restored := readFixture(filepath.Join("view", "restored-after-stop.ansi"))
	got := inspectScreenBlocker("claude", restored, false)
	if got.Code != "box_draft" || got.Draft != "分析现在是否可以部署" || got.Digest == "" {
		t.Fatalf("restored-after-stop.ansi: got %+v, want box_draft with text and digest", got)
	}

	// Real Claude Code screen with unsent Chinese draft after NBSP.
	draftNBSP := readFixture(filepath.Join("view", "main-draft-nbsp.txt"))
	got = inspectScreenBlocker("claude", draftNBSP, false)
	if got.Code != "box_draft" || got.Draft != "一行草稿" || got.Digest == "" {
		t.Fatalf("main-draft-nbsp.txt: got %+v, want box_draft", got)
	}

	// Exact scenario from screenshot 7.png: idle Claude Code with unsent Chinese text.
	rule := strings.Repeat("─", 80)
	shot7 := "● Codex 会话要重新打开才能用上这个技能。\n\n✻ Cogitated for 16s · done 8:38 AM\n\n" +
		rule + "\n❯ 重新登录，我不要系统管理员，我要换一个用户\n" + rule +
		"\n  Opus 5.5·H │ Ctx 75.3K (7.5% / u 9.4%) │ $1.14 (10h2m) │ wk 23% (1d13h)\n" +
		"  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	got = inspectScreenBlocker("claude", shot7, false)
	if got.Code != "box_draft" || got.Draft != "重新登录，我不要系统管理员，我要换一个用户" || got.Digest != boxDigest(shot7) {
		t.Fatalf("screenshot 7 scenario: got %+v", got)
	}

	// Once cleared or sent, the clean empty main input box resolves all blockers (Code == "").
	plainMain := readFixture(filepath.Join("view", "main-plain.txt"))
	if got := inspectScreenBlocker("claude", plainMain, false); got.Code != "" {
		t.Fatalf("main-plain.txt: got %+v, want clear", got)
	}

	// Dim suggestion or placeholder in main box must NOT be treated as a draft.
	dimSuggest := "● Done.\n" + rule + "\n❯ \x1b[2m提交并推送\x1b[0m\n" + rule + "\n  ⏵⏵ auto mode on\n"
	if got := inspectScreenBlocker("claude", dimSuggest, false); got.Code != "" {
		t.Fatalf("dim suggestion: got %+v, want clear", got)
	}

	// Main box with agents footer / mouse hover cursor stays clear.
	for _, name := range []string{"main-agents-footer.txt", "main-hover-main.txt"} {
		s := readFixture(filepath.Join("view", name))
		if got := inspectScreenBlocker("claude", s, false); got.Code != "" {
			t.Fatalf("%s: got %+v, want clear", name, got)
		}
	}

	// Subagent conversation shown in front.
	for _, name := range []string{"subagent-typed.txt", "subagent-live-fullscreen.txt"} {
		s := readFixture(filepath.Join("view", name))
		if got := inspectScreenBlocker("claude", s, false); got.Code != "subagent_view" {
			t.Fatalf("%s: got %+v, want subagent_view", name, got)
		}
	}

	// Agent list focus and background sessions view -> other_view.
	for _, name := range []string{"list-focus-main.txt", "sessions-view.txt"} {
		s := readFixture(filepath.Join("view", name))
		if got := inspectScreenBlocker("claude", s, false); got.Code != "other_view" {
			t.Fatalf("%s: got %+v, want other_view", name, got)
		}
	}

	// Permission dialog -> agent_waiting.
	perm := readFixture(filepath.Join("view", "permission-dialog.txt"))
	if got := inspectScreenBlocker("claude", perm, false); got.Code != "agent_waiting" {
		t.Fatalf("permission-dialog.txt: got %+v, want agent_waiting", got)
	}

	// Model picker -> picker.
	picker := readFixture("model-picker-120.txt")
	if got := inspectScreenBlocker("claude", picker, false); got.Code != "picker" {
		t.Fatalf("model-picker-120.txt: got %+v, want picker", got)
	}

	// Waiting flag with empty box still reports agent_waiting.
	if got := inspectScreenBlocker("claude", plainMain, true); got.Code != "agent_waiting" {
		t.Fatalf("waiting=true with plainMain: got %+v, want agent_waiting", got)
	}

	// Unrecognized / scrolled screen -> no_input (must not falsely report clear).
	if got := inspectScreenBlocker("claude", "$ ls\nREADME.md\n", false); got.Code != "no_input" {
		t.Fatalf("unrecognized screen: got %+v, want no_input", got)
	}
}

func TestInspectScreenBlockerOtherAgents(t *testing.T) {
	// Codex: dim placeholder is clear.
	codexClear := "Some output\n\n› \x1b[2mAsk Codex to do anything\x1b[0m\n\n  ? for shortcuts\n"
	if got := inspectScreenBlocker("codex", codexClear, false); got.Code != "" {
		t.Fatalf("codex clear: got %+v, want clear", got)
	}

	// Codex: typed draft returns draft + text + digest.
	codexDraft := "Some output\n\n› 请帮我检查这个接口\n\n  gpt-5.4 high · ~/proj\n"
	got := inspectScreenBlocker("codex", codexDraft, false)
	if got.Code != "draft" || got.Draft != "请帮我检查这个接口" || got.Digest == "" {
		t.Fatalf("codex draft: got %+v, want draft with text and digest", got)
	}

	// Codex: folded paste returns draft without extractable text (falls back to terminal).
	codexFolded := "Some output\n\n› [Pasted Content 1200 chars]\n\n  gpt-5.4 high · ~/proj\n"
	got = inspectScreenBlocker("codex", codexFolded, false)
	if got.Code != "draft" || got.Draft != "" || got.Digest != "" {
		t.Fatalf("codex folded paste: got %+v, want draft without text/digest", got)
	}

	// Antigravity CLI (agy): empty/grey placeholder clear, typed text draft, prompt agent_waiting.
	agyRuleLine := strings.Repeat("─", 40)
	agyClear := "Done.\n" + agyRuleLine + "\n> \x1b[90mAuto mode: Type a message\x1b[0m\n" + agyRuleLine + "\n"
	if got := inspectScreenBlocker("agy", agyClear, false); got.Code != "" {
		t.Fatalf("agy clear: got %+v, want clear", got)
	}
	agyDraft := "Done.\n" + agyRuleLine + "\n> unsent agy draft\n" + agyRuleLine + "\n"
	got = inspectScreenBlocker("agy", agyDraft, false)
	if got.Code != "draft" || got.Draft != "unsent agy draft" || got.Digest == "" {
		t.Fatalf("agy draft: got %+v, want draft with text and digest", got)
	}
	// Non-grey placeholder words typed by user MUST return DraftCard with exact text + digest.
	agyLiteralPlaceholder := "Done.\n────── 14% · 28k/200k ctx ──────────────\n> Type your message or @path/to/file\n" + agyRuleLine + "\n"
	got = inspectScreenBlocker("agy", agyLiteralPlaceholder, false)
	if got.Code != "draft" || got.Draft != "Type your message or @path/to/file" || got.Digest == "" {
		t.Fatalf("agy literal placeholder draft: got %+v, want draft with text and digest", got)
	}
	// Truecolor grey placeholder is clear.
	agyTruecolorClear := "Done.\n────── 14% · 28k/200k ctx ──────────────\n> \x1b[38;2;128;128;128mType your message or @path/to/file\x1b[0m\n" + agyRuleLine + "\n"
	if got := inspectScreenBlocker("agy", agyTruecolorClear, false); got.Code != "" {
		t.Fatalf("agy truecolor clear: got %+v, want clear", got)
	}
	// Interactive slash panel returns picker.
	agyPicker := "Model Usage\n  Gemini 4 Neon  14%\n\n↑/↓ scroll · esc to close\n"
	if got := inspectScreenBlocker("agy", agyPicker, false); got.Code != "picker" {
		t.Fatalf("agy picker: got %+v, want picker", got)
	}
	agyAsk := "Requesting permission for:\n> 1. Yes\n  2. No\nenter Confirm · esc Skip\n"
	if got := inspectScreenBlocker("agy", agyAsk, false); got.Code != "agent_waiting" {
		t.Fatalf("agy ask: got %+v, want agent_waiting", got)
	}
	// Post-turn ProactiveFeedbackModel survey reports proactive_feedback with 16-hex survey_digest + screen_digest.
	agySurvey := "● Done.\n\nHow's the CLI experience so far? Help us improve:\n[1] Good   [2] Fine   [3] Bad   [0] Skip\n\n? for shortcuts           auto · Gemini Carbon · high\n"
	if got := inspectScreenBlocker("agy", agySurvey, false); got.Code != "proactive_feedback" || !hex16Digest.MatchString(got.SurveyDigest) || got.ScreenDigest != got.SurveyDigest {
		t.Fatalf("agy feedback survey: got %+v, want proactive_feedback with 16-hex survey_digest+screen_digest", got)
	}
	// Ctrl+O renderTranscriptBar scrollback view reports transcript_view with 16-hex screen_digest.
	for _, tc := range []struct {
		name string
		scr  string
	}{
		{"en_dash", "● Tool output line\ntranscript · (1–40 of 120 lines)\nesc close · prev/next prompt · copy prompt\n"},
		{"ascii_hyphen", "● Tool output line\ntranscript · (1-40 of 120 lines)\nesc close · prev/next prompt\n"},
	} {
		if got := inspectScreenBlocker("agy", tc.scr, false); got.Code != "transcript_view" || !hex16Digest.MatchString(got.ScreenDigest) {
			t.Fatalf("agy transcript bar (%s): got %+v, want transcript_view with 16-hex screen_digest", tc.name, got)
		}
	}
	// Subagent detail view ("Viewing subagent" / "esc to return") reports subagent_detail;
	// read-only bot trajectory view ("use /bots to return") reports subagent_view.
	subDetail := "Viewing subagent (research-1)\n● Reading files...\nesc to return · ctrl+o\n"
	if got := inspectScreenBlocker("agy", subDetail, false); got.Code != "subagent_detail" || !hex16Digest.MatchString(got.ScreenDigest) {
		t.Fatalf("agy subagent detail: got %+v, want subagent_detail with 16-hex screen_digest", got)
	}
	botTraj := "Trajectory — research-1 (4 steps)\nRead-only trajectory view\nuse /bots to return\n"
	if got := inspectScreenBlocker("agy", botTraj, false); got.Code != "subagent_view" || !hex16Digest.MatchString(got.ScreenDigest) {
		t.Fatalf("agy bot trajectory: got %+v, want subagent_view with 16-hex screen_digest", got)
	}

	// OpenCode: empty placeholder clear, typed text draft, permission prompt agent_waiting.
	ocClear := "  ┃\n  ┃  Ask anything…\n  ┃\n  ┃  Build · DeepSeek V4.1\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n"
	if got := inspectScreenBlocker("opencode", ocClear, false); got.Code != "" {
		t.Fatalf("opencode clear: got %+v, want clear", got)
	}
	ocDraft := "  ┃\n  ┃  hello opencode\n  ┃\n  ┃  Build · DeepSeek V4.1\n  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n"
	if got := inspectScreenBlocker("opencode", ocDraft, false); got.Code != "draft" {
		t.Fatalf("opencode draft: got %+v, want draft", got)
	}
	ocAsk := "Permission required\nAllow once\nenter confirm · esc dismiss\n"
	if got := inspectScreenBlocker("opencode", ocAsk, false); got.Code != "agent_waiting" {
		t.Fatalf("opencode ask: got %+v, want agent_waiting", got)
	}
}

func TestHerdrAgentKind(t *testing.T) {
	if got := herdrAgentKind("claude", false); got != "claude" {
		t.Fatalf("claude: %q", got)
	}
	if got := herdrAgentKind("codex", false); got != "codex" {
		t.Fatalf("codex: %q", got)
	}
	if got := herdrAgentKind("opencode", false); got != "opencode" {
		t.Fatalf("opencode: %q", got)
	}
	if got := herdrAgentKind("claude", true); got != "agy" {
		t.Fatalf("agyPane=true: %q", got)
	}
	if got := herdrAgentKind("antigravity", false); got != "agy" {
		t.Fatalf("antigravity: %q", got)
	}
}

// Verify the host-side box:<digest> gate for both sending (enter) and clearing
// (ctrl+c) an unsent terminal draft: keys are sent only when the exact draft
// is still in the main input box and Claude Code is not waiting; any screen
// change, empty box, waiting state, or subagent switch refuses with zero keys.
func TestBoxDraftClearGateOnHost(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	dir := t.TempDir()
	// Foreground process on a pseudo-terminal, no hardcoded uid/HOME.
	child := exec.Command("python3", "-c", `
import os, pty, signal, sys, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{pw}
	child.Env = append(os.Environ(), "HERDR_PANE_ID=p1", "HOME="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatal(err)
	}
	// The forked child leads its own session, outside the job's process group;
	// killing the python parent (SIGKILL: its SIGTERM handler never runs) ends it
	// only by the hangup of the pty, which did not come in a sandboxed run (two
	// left behind, 12-01). Ended by its pid as well.
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	sessDir := filepath.Join(dir, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, fmt.Sprintf("%d.json", pid))
	setState := func(st string) {
		body := fmt.Sprintf(`{"sessionId":"%s","status":"%s"}`, sidA, st)
		if err := os.WriteFile(sessFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setState("idle")

	screenFile := filepath.Join(dir, "screen")
	typedFile := filepath.Join(dir, "typed")
	herdrBin := filepath.Join(dir, "herdr")
	herdrScript := "#!/bin/sh\n" +
		`if [ "$1" = pane ] && [ "$2" = read ]; then cat ` + screenFile + `; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = process-info ]; then printf '{}'; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = layout ]; then printf '{"ok":true,"result":{"type":"pane_layout","layout":{"panes":[{"pane_id":"p1","focused":true,"rect":{"x":0,"y":0,"width":40,"height":24}}]}}}'; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = get ]; then printf '{}'; exit 0; fi` + "\n" +
		`printf '%s\n' "$*" >> ` + typedFile + "\n"
	if err := os.WriteFile(herdrBin, []byte(herdrScript), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(gate string, keys []string) (int, string) {
		_ = os.Remove(typedFile)
		cmd := convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		err := c.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		b, _ := os.ReadFile(typedFile)
		return code, strings.TrimSpace(string(b))
	}

	draftScreen := "● Done.\n──────────\n❯ 重新登录，我不要系统管理员，我要换一个用户\n──────────\n  ⏵⏵ auto mode on\n"
	digest := boxDigest(draftScreen)
	if digest == "" {
		t.Fatal("empty digest")
	}

	// 1. Matching digest + send (enter) -> succeeds and sends enter.
	_ = os.WriteFile(screenFile, []byte(draftScreen), 0o600)
	if code, typed := run("box:"+digest, []string{"enter"}); code != 0 || typed != "pane send-keys p1 enter" {
		t.Fatalf("send matching draft: exit=%d typed=%q", code, typed)
	}

	// 2. Matching digest + clear (ctrl+c) -> succeeds and sends ctrl+c.
	if code, typed := run("box:"+digest, []string{"ctrl+c"}); code != 0 || typed != "pane send-keys p1 ctrl+c" {
		t.Fatalf("clear matching draft: exit=%d typed=%q", code, typed)
	}

	// 3. Screen changed to different draft -> refuses (exit 10), presses nothing.
	otherScreen := "● Done.\n──────────\n❯ 另一句话\n──────────\n  ⏵⏵ auto mode on\n"
	_ = os.WriteFile(screenFile, []byte(otherScreen), 0o600)
	if code, typed := run("box:"+digest, []string{"ctrl+c"}); code != 10 || typed != "" {
		t.Fatalf("clear after screen changed: exit=%d typed=%q", code, typed)
	}

	// 4. Screen already emptied -> refuses (exit 10), never sends ctrl+c on empty box.
	emptyScreen := "● Done.\n──────────\n❯ \n──────────\n  ⏵⏵ auto mode on\n"
	_ = os.WriteFile(screenFile, []byte(emptyScreen), 0o600)
	if code, typed := run("box:"+digest, []string{"ctrl+c"}); code != 10 || typed != "" {
		t.Fatalf("clear on empty box: exit=%d typed=%q", code, typed)
	}

	// 5. Agent started waiting -> refuses (exit 9), presses nothing.
	_ = os.WriteFile(screenFile, []byte(draftScreen), 0o600)
	setState("waiting")
	if code, typed := run("box:"+digest, []string{"enter"}); code != 9 || typed != "" {
		t.Fatalf("send while waiting: exit=%d typed=%q", code, typed)
	}

	// 6. Terminal switched to subagent with same text in box -> refuses (exit 13), presses nothing.
	setState("idle")
	subScreen := "● Done.\n──────────\n❯ 重新登录，我不要系统管理员，我要换一个用户\n──────────\n  ◯ main\n  ● general-purpose  Done.\n"
	_ = os.WriteFile(screenFile, []byte(subScreen), 0o600)
	if code, typed := run("box:"+digest, []string{"ctrl+c"}); code != 13 || typed != "" {
		t.Fatalf("clear in subagent view: exit=%d typed=%q", code, typed)
	}
}

func TestAgyBoxDraftGateOnHost(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum", "awk"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	dir := t.TempDir()
	// Create a fake "agy" foreground process holding a presence lock so convoGated
	// recognizes it as an interactive agy session (no hardcoded paths or personal names).
	presenceDir := filepath.Join(dir, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presenceDir, sidA+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("python3", "-c", `
import ctypes, os, pty, signal, sys, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    # Set /proc/<pid>/comm to "agy" via PR_SET_NAME (15)
    libc = ctypes.CDLL("libc.so.6")
    libc.prctl(15, b"agy\x00", 0, 0, 0)
    lock_fd = os.open(sys.argv[1], os.O_RDONLY)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`, lockPath)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{pw}
	child.Env = append(os.Environ(), "HERDR_PANE_ID=p1", "HOME="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	screenFile := filepath.Join(dir, "screen")
	typedFile := filepath.Join(dir, "typed")
	herdrBin := filepath.Join(dir, "herdr")
	herdrScript := "#!/bin/sh\n" +
		`if [ "$1" = pane ] && [ "$2" = read ]; then cat ` + screenFile + `; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = process-info ]; then printf '{}'; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = layout ]; then printf '{"ok":true,"result":{"type":"pane_layout","layout":{"panes":[{"pane_id":"p1","focused":true,"rect":{"x":0,"y":0,"width":40,"height":24}}]}}}'; exit 0; fi` + "\n" +
		`if [ "$1" = pane ] && [ "$2" = get ]; then printf '{}'; exit 0; fi` + "\n" +
		`printf '%s\n' "$*" >> ` + typedFile + "\n"
	if err := os.WriteFile(herdrBin, []byte(herdrScript), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(gate string, keys []string) (int, string) {
		_ = os.Remove(typedFile)
		cmd := convoGatedCommand(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, 0, keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		err := c.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		b, _ := os.ReadFile(typedFile)
		return code, strings.TrimSpace(string(b))
	}

	rule := strings.Repeat("─", 40)
	draftScreen14 := "● Done.\n────── 14% · 28k/200k ctx ──────────────\n> Type your message or @path/to/file\n" + rule + "\n"
	draftScreen18 := "● Done.\n────── 18% · 36k/200k ctx ──────────────\n> Type your message or @path/to/file\n" + rule + "\n"
	digest, ok := agyBoxDigest([]byte(draftScreen14))
	if !ok || digest == "" {
		t.Fatal("empty agy digest")
	}

	// 1. Matching draft + contextDivider tick (14% -> 18%) succeeds for Enter & Ctrl+C.
	_ = os.WriteFile(screenFile, []byte(draftScreen18), 0o600)
	if code, typed := run("abox:"+digest, []string{"enter"}); code != 0 || typed != "pane send-keys p1 enter" {
		t.Fatalf("abox send across ctx tick: exit=%d typed=%q", code, typed)
	}
	if code, typed := run("abox:"+digest, []string{"ctrl+c"}); code != 0 || typed != "pane send-keys p1 ctrl+c" {
		t.Fatalf("abox clear across ctx tick: exit=%d typed=%q", code, typed)
	}

	// 2. Draft edited -> refuses (exit 10), presses nothing.
	otherDraft := "● Done.\n────── 18% · 36k/200k ctx ──────────────\n> modified draft\n" + rule + "\n"
	_ = os.WriteFile(screenFile, []byte(otherDraft), 0o600)
	if code, typed := run("abox:"+digest, []string{"ctrl+c"}); code != 10 || typed != "" {
		t.Fatalf("abox clear after edit: exit=%d typed=%q", code, typed)
	}

	// 3. Empty box -> even if someone passed the empty box digest, abox refuses (exit 10).
	emptyBox := "● Done.\n────── 18% · 36k/200k ctx ──────────────\n> \n" + rule + "\n"
	emptyDig, ok := agyBoxDigest([]byte(emptyBox))
	if !ok {
		t.Fatal("emptyBox digest failed")
	}
	_ = os.WriteFile(screenFile, []byte(emptyBox), 0o600)
	if code, typed := run("abox:"+emptyDig, []string{"ctrl+c"}); code != 10 || typed != "" {
		t.Fatalf("abox on empty box must refuse: exit=%d typed=%q", code, typed)
	}

	// 4. Permission prompt replaced input box -> refuses (exit 9), presses nothing.
	permScreen := "Requesting permission for:\n> 1. Allow once\n  2. Deny\nenter Confirm · esc Skip\n"
	_ = os.WriteFile(screenFile, []byte(permScreen), 0o600)
	if code, typed := run("abox:"+digest, []string{"enter"}); code != 9 || typed != "" {
		t.Fatalf("abox while permission open: exit=%d typed=%q", code, typed)
	}

	// 5. P0-1: Stale scrollback input box ABOVE a new permission prompt -> MUST refuse (exit 9), never send Enter!
	stalePlusPerm := draftScreen14 + "Requesting permission for:\n> 1. Allow once\n  2. Deny\nenter Confirm · esc Skip\nesc to cancel   auto · Gemini 4 Neon · high\n"
	_ = os.WriteFile(screenFile, []byte(stalePlusPerm), 0o600)
	if code, typed := run("abox:"+digest, []string{"enter"}); code != 9 || typed != "" {
		t.Fatalf("P0-1 abox with stale box above permission: exit=%d typed=%q", code, typed)
	}

	// 6. P1-1: Bidirectional grey placeholder vs same-text non-grey user draft race!
	greyPlaceholderScr := "● Done.\n────── 14% · 28k/200k ctx ──────────────\n> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	realSameWordsScr := "● Done.\n────── 14% · 28k/200k ctx ──────────────\n> \x1b[38:2::255:255:255mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	greyDig, okGrey := agyBoxDigest([]byte(greyPlaceholderScr))
	realDig, okReal := agyBoxDigest([]byte(realSameWordsScr))
	if !okGrey || !okReal || greyDig == realDig {
		t.Fatalf("P1-1 grey vs real digests must differ: grey=(%q,%v) real=(%q,%v)", greyDig, okGrey, realDig, okReal)
	}
	// Direction A: Pre-checked grey placeholder (afree:<greyDig>), user typed literal same words -> must refuse (exit 17)!
	_ = os.WriteFile(screenFile, []byte(realSameWordsScr), 0o600)
	if code, typed := run("afree:"+greyDig, []string{"enter"}); code != 17 || typed != "" {
		t.Fatalf("P1-1 afree grey->real draft race: exit=%d typed=%q, want 17", code, typed)
	}
	// Direction B: Pre-checked real draft (abox:<realDig>), user deleted back to grey placeholder -> must refuse (exit 10)!
	_ = os.WriteFile(screenFile, []byte(greyPlaceholderScr), 0o600)
	if code, typed := run("abox:"+realDig, []string{"enter"}); code != 10 || typed != "" {
		t.Fatalf("P1-1 abox real->grey placeholder race: exit=%d typed=%q, want 10", code, typed)
	}
	// Matching real colon-SGR draft -> succeeds!
	_ = os.WriteFile(screenFile, []byte(realSameWordsScr), 0o600)
	if code, typed := run("abox:"+realDig, []string{"enter"}); code != 0 || typed != "pane send-keys p1 enter" {
		t.Fatalf("P1-5 abox colon-SGR matching draft: exit=%d typed=%q, want 0", code, typed)
	}
	// Verify inspectScreenBlocker produces the exact same colon-SGR digest and draft text.
	sb := inspectScreenBlocker("agy", realSameWordsScr, false)
	if sb.Code != "draft" || sb.Draft != "Type your message or @path/to/file" || sb.Digest != realDig {
		t.Fatalf("P1-5 inspectScreenBlocker(agy, colon-SGR) = %+v, want draft with digest %s", sb, realDig)
	}
	// Verify P2-3 model picker classifies as picker (not agent_waiting).
	pickerScr := "Choose a model\n> Gemini 4 Neon (High)\n↑/↓ Navigate · Enter Select · Esc Back\n"
	if got := inspectScreenBlocker("agy", pickerScr, false); got.Code != "picker" {
		t.Fatalf("P2-3 inspectScreenBlocker(agy, modelPicker) = %+v, want picker", got)
	}
}

// TestAgyTwoStageClearModeRecoveryAndBangGuardOnHost exercises the real host
// convoGated shell script for Antigravity CLI Phase 1 safety invariants:
//  1. Two-stage non-interrupting multi-line agy_clear_draft (default mode Stage 1
//     clears without Ctrl+C/Esc; Vim normal/visual mode falls back to Esc+ggdG;
//     stuck non-empty box refuses with exit 11).
//  2. Empty "!" (Bash mode) and empty ":" (Search mode) auto-recover to ">" via
//     BSpace / Esc before bracketed paste.
//  3. Sending "!important" when post-paste screen unexpectedly flips into "!"
//     Bash mode refuses Enter with exit 27 (exitCheckFailedTyped).
func TestAgyTwoStageClearModeRecoveryAndBangGuardOnHost(t *testing.T) {
	for _, p := range []string{"sh", "python3", "sha256sum", "awk"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	dir := t.TempDir()
	presenceDir := filepath.Join(dir, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presenceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presenceDir, sidA+".lock")
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("python3", "-c", `
import ctypes, os, pty, signal, sys, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    import fcntl, termios
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    libc = ctypes.CDLL("libc.so.6")
    libc.prctl(15, b"agy\x00", 0, 0, 0)
    lock_fd = os.open(sys.argv[1], os.O_RDONLY)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`, lockPath)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child.ExtraFiles = []*os.File{pw}
	child.Env = append(os.Environ(), "HERDR_PANE_ID=p1", "HOME="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	defer func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	}()
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	screenFile := filepath.Join(dir, "screen")
	nextFile := filepath.Join(dir, "next_screen")
	modeFile := filepath.Join(dir, "mode")
	logFile := filepath.Join(dir, "rpc.log")
	herdrBin := filepath.Join(dir, "herdr")
	// Stateful fake herdr CLI simulating default mode, vim visual/normal mode,
	// stuck draft, mode recovery, and broken bracketed-paste -> "!" shell flip.
	herdrPy := `#!/usr/bin/env python3
import os, sys
sf, nf, mf, lf = sys.argv[1:5]
args = sys.argv[5:]
if args[:2] == ["pane", "read"]:
    sys.stdout.write(open(sf).read())
    sys.exit(0)
if args[:2] == ["pane", "process-info"]:
    sys.stdout.write('{}')
    sys.exit(0)
if args[:2] == ["pane", "layout"]:
    sys.stdout.write('{"ok":true,"result":{"type":"pane_layout","layout":{"panes":[{"pane_id":"p1","focused":true,"rect":{"x":0,"y":0,"width":48,"height":24}}]}}}')
    sys.exit(0)
if args[:2] == ["pane", "get"]:
    sys.stdout.write('{"pane":{"pane_id":"p1","cols":48}}')
    sys.exit(0)
with open(lf, "a") as f:
    f.write(repr(args) + "\n")
mode = open(mf).read().strip() if os.path.exists(mf) else ""
if args[:2] == ["pane", "send-text"]:
    txt = args[3]
    if mode == "default_clear" and "\x15\x7f" in txt and os.path.exists(nf):
        open(sf, "w").write(open(nf).read())
    elif mode == "vim_clear" and txt == "ggdG" and os.path.exists(nf):
        open(sf, "w").write(open(nf).read())
    elif mode == "bang_flip_on_paste" and txt.startswith("\x1b[200~") and os.path.exists(nf):
        open(sf, "w").write(open(nf).read())
    elif mode in ("recover_bang", "recover_colon") and txt.startswith("\x1b[200~"):
        pasted = txt[len("\x1b[200~"):]
        if pasted.endswith("\x1b[201~"):
            pasted = pasted[:-len("\x1b[201~")]
        cur = open(sf).read()
        open(sf, "w").write(cur.replace("\n> \n", f"\n> {pasted}\n", 1))
elif args[:2] == ["pane", "send-keys"]:
    keys = args[3:]
    if mode == "recover_bang" and keys == ["backspace"] and os.path.exists(nf):
        open(sf, "w").write(open(nf).read())
    elif mode == "recover_colon" and keys == ["esc"] and os.path.exists(nf):
        open(sf, "w").write(open(nf).read())
`
	herdrPyPath := filepath.Join(dir, "herdr.py")
	if err := os.WriteFile(herdrPyPath, []byte(herdrPy), 0o755); err != nil {
		t.Fatal(err)
	}
	herdrWrap := fmt.Sprintf("#!/bin/sh\nexec python3 %q %q %q %q %q \"$@\"\n", herdrPyPath, screenFile, nextFile, modeFile, logFile)
	if err := os.WriteFile(herdrBin, []byte(herdrWrap), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(gate, lenSpec string, keys []string, text string) (int, string) {
		_ = os.Remove(logFile)
		cmd := convoGated(gate, "herdr", "", "p1", "/run/x.sock", int64(pid), start, sidA, lenSpec, keys, 0)
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "XDG_RUNTIME_DIR="+dir, "HOME="+dir)
		if lenSpec != "keys" {
			c.Stdin = strings.NewReader(text)
		}
		err := c.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		b, _ := os.ReadFile(logFile)
		return code, string(b)
	}

	r48 := strings.Repeat("─", 48)
	emptyScr := r48 + "\n> \n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	twoLineDraft := r48 + "\n> line one\n  line two\n" + r48 + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	vimVisualDraft := r48 + "\n> line one\n  line two\n" + r48 + "\n-- VISUAL --   auto · Gemini 4 Neon · high\n"
	emptyBangScr := r48 + "\n! \n" + r48 + "\nbash mode   auto · Gemini 4 Neon · high\n"
	emptyColonScr := r48 + "\n: \n" + r48 + "\nreverse-i-search   auto · Gemini 4 Neon · high\n"
	flippedBangScr := r48 + "\n! important\n" + r48 + "\nbash mode   auto · Gemini 4 Neon · high\n"

	// 1. Default mode 2-line draft clear succeeds in Stage 1 (zero ctrl+c, zero esc).
	dTwo, ok := agyBoxDigestWithCols([]byte(twoLineDraft), 48)
	if !ok {
		t.Fatal("dTwo failed")
	}
	_ = os.WriteFile(screenFile, []byte(twoLineDraft), 0o600)
	_ = os.WriteFile(nextFile, []byte(emptyScr), 0o600)
	_ = os.WriteFile(modeFile, []byte("default_clear"), 0o600)
	if code, log := run("abox:"+dTwo, "keys", []string{"agy_clear_draft"}, ""); code != 0 {
		t.Fatalf("default_clear exit=%d, want 0\nlog=%s", code, log)
	} else {
		if strings.Contains(log, "ctrl+c") || strings.Contains(log, "'esc'") || strings.Contains(log, "ggdG") {
			t.Fatalf("default_clear sent forbidden keys:\n%s", log)
		}
		if !strings.Contains(log, `'\x1b>'`) || !strings.Contains(log, `\x15\x7f`) {
			t.Fatalf("default_clear missing Alt+> or Ctrl+U+BSpace:\n%s", log)
		}
	}

	// 2. Vim VISUAL mode draft clear falls back to Stage 2 (Esc + ggdG) and succeeds.
	dVim, ok := agyBoxDigestWithCols([]byte(vimVisualDraft), 48)
	if !ok {
		t.Fatal("dVim failed")
	}
	_ = os.WriteFile(screenFile, []byte(vimVisualDraft), 0o600)
	_ = os.WriteFile(nextFile, []byte(emptyScr), 0o600)
	_ = os.WriteFile(modeFile, []byte("vim_clear"), 0o600)
	if code, log := run("abox:"+dVim, "keys", []string{"agy_clear_draft"}, ""); code != 0 {
		t.Fatalf("vim_clear exit=%d, want 0\nlog=%s", code, log)
	} else if !strings.Contains(log, "'esc'") || !strings.Contains(log, "'ggdG'") {
		t.Fatalf("vim_clear missing Stage 2 Esc + ggdG:\n%s", log)
	}

	// 3. Stuck draft (still non-empty after both stages) refuses with exit 11 (cannot_verify).
	_ = os.WriteFile(screenFile, []byte(twoLineDraft), 0o600)
	_ = os.Remove(nextFile)
	_ = os.WriteFile(modeFile, []byte("stuck"), 0o600)
	if code, log := run("abox:"+dTwo, "keys", []string{"agy_clear_draft"}, ""); code != 11 {
		t.Fatalf("stuck clear exit=%d, want 11\nlog=%s", code, log)
	}

	// 4. Empty "!" auto-recovers via backspace before bracketed paste + Enter.
	dBang, ok := agyBoxDigestWithCols([]byte(emptyBangScr), 48)
	if !ok {
		t.Fatal("dBang failed")
	}
	_ = os.WriteFile(screenFile, []byte(emptyBangScr), 0o600)
	_ = os.WriteFile(nextFile, []byte(emptyScr), 0o600)
	_ = os.WriteFile(modeFile, []byte("recover_bang"), 0o600)
	if code, log := run("afree:"+dBang, "5", nil, "hello"); code != 0 {
		t.Fatalf("recover_bang exit=%d, want 0\nlog=%s", code, log)
	} else if !strings.Contains(log, "'backspace'") || !strings.Contains(log, "'enter'") {
		t.Fatalf("recover_bang missing backspace or enter:\n%s", log)
	}

	// 5. Empty ":" auto-recovers via esc before bracketed paste + Enter.
	dColon, ok := agyBoxDigestWithCols([]byte(emptyColonScr), 48)
	if !ok {
		t.Fatal("dColon failed")
	}
	_ = os.WriteFile(screenFile, []byte(emptyColonScr), 0o600)
	_ = os.WriteFile(nextFile, []byte(emptyScr), 0o600)
	_ = os.WriteFile(modeFile, []byte("recover_colon"), 0o600)
	if code, log := run("afree:"+dColon, "5", nil, "hello"); code != 0 {
		t.Fatalf("recover_colon exit=%d, want 0\nlog=%s", code, log)
	} else if !strings.Contains(log, "'esc'") || !strings.Contains(log, "'enter'") {
		t.Fatalf("recover_colon missing esc or enter:\n%s", log)
	}

	// 6. Sending "!important" when post-paste screen unexpectedly flips to "!"
	// Bash mode MUST refuse Enter with exit 27 (exitCheckFailedTyped).
	dEmpty, ok := agyBoxDigestWithCols([]byte(emptyScr), 48)
	if !ok {
		t.Fatal("dEmpty failed")
	}
	_ = os.WriteFile(screenFile, []byte(emptyScr), 0o600)
	_ = os.WriteFile(nextFile, []byte(flippedBangScr), 0o600)
	_ = os.WriteFile(modeFile, []byte("bang_flip_on_paste"), 0o600)
	if code, log := run("afree:"+dEmpty, "10", nil, "!important"); code != exitCheckFailedTyped {
		t.Fatalf("bang_flip_on_paste exit=%d, want %d\nlog=%s", code, exitCheckFailedTyped, log)
	} else if strings.Contains(log, "'enter'") {
		t.Fatalf("bang_flip_on_paste pressed Enter despite '!' Bash mode:\n%s", log)
	}
}
