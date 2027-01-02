package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/term"
)

func TestAgyIdleInputAndBoxPipeParity(t *testing.T) {
	rule := strings.Repeat("─", 80)

	idleEmpty := strings.Join([]string{
		"● Done.",
		rule,
		">",
		rule,
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
		"",
	}, "\n")

	idlePlaceholder := strings.Join([]string{
		"● Done.",
		rule,
		"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		rule,
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
	}, "\n")

	idleAcceptEdits := strings.Join([]string{
		"● Done.",
		rule,
		"> Accept-edits mode: file edits auto-appr...",
		rule,
		"? for shortcuts",
		"accept-edits · Gemini 4 Neon · high",
	}, "\n")

	idleWrappedPlaceholder := strings.Join([]string{
		"● Done.",
		rule,
		"> Auto mode: edits & safe commands auto-approved",
		"  (shift+tab to cycle)",
		rule,
		"? for shortcuts",
		"auto · Gemini 4 Neon · high",
		"Update available",
		"Press ? for help",
	}, "\n")

	// Live reproduction: background task strip between two extra rules below the input box.
	idleWithBgTaskStrip := strings.Join([]string{
		"⣾  Running command...",
		rule,
		">",
		rule,
		"  ● [21:48:39] cd /repo && gh run watch 44747496286 --exit-status ... running",
		rule,
		"esc to cancel                               auto · Gemini 4 Neon · high · 1 task(s) · /tasks",
	}, "\n")

	withDraft := strings.Join([]string{
		"● Done.",
		rule,
		"> fix the failing test",
		rule,
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
	}, "\n")

	permPrompt := strings.Join([]string{
		"Command",
		rule,
		"",
		"Requesting permission for:",
		"   echo PROBE_PERM > /tmp/out.txt",
		"",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command",
		"esc to cancel                                accept-edits · Gemini 4 Neon · high",
	}, "\n")

	trustPrompt := strings.Join([]string{
		"Do you trust the contents of this project?",
		"",
		"> Yes, I trust this folder",
		"  No, exit",
		"",
		"  ↑/↓ Navigate · enter Confirm",
	}, "\n")

	if err := agyIdleInput(idleEmpty); err != nil {
		t.Fatalf("idleEmpty err = %v, want nil", err)
	}
	if err := agyIdleInput(idlePlaceholder); err != nil {
		t.Fatalf("idlePlaceholder err = %v, want nil", err)
	}
	if err := agyIdleInput(idleAcceptEdits); err != nil {
		t.Fatalf("idleAcceptEdits err = %v, want nil", err)
	}
	if err := agyIdleInput(idleWrappedPlaceholder); err != nil {
		t.Fatalf("idleWrappedPlaceholder err = %v, want nil", err)
	}
	if err := agyIdleInput(idleWithBgTaskStrip); err != nil {
		t.Fatalf("idleWithBgTaskStrip err = %v, want nil", err)
	}
	if err := agyIdleInput(withDraft); !errors.Is(err, errDraft) {
		t.Fatalf("withDraft err = %v, want errDraft", err)
	}
	if err := agyIdleInput(permPrompt); !errors.Is(err, errAgyAsks) {
		t.Fatalf("permPrompt err = %v, want errAgyAsks", err)
	}
	if err := agyIdleInput(trustPrompt); !errors.Is(err, errAgyAsks) {
		t.Fatalf("trustPrompt err = %v, want errAgyAsks", err)
	}

	// Verify Go agyBoxDigest and shell agyBoxPipe produce identical SHA-256 digests.
	for name, scr := range map[string]string{
		"idleEmpty":              idleEmpty,
		"idlePlaceholder":        idlePlaceholder,
		"idleAcceptEdits":        idleAcceptEdits,
		"idleWrappedPlaceholder": idleWrappedPlaceholder,
		"idleWithBgTaskStrip":    idleWithBgTaskStrip,
		"withDraft":              withDraft,
	} {
		want, ok := agyBoxDigest([]byte(scr))
		if !ok {
			t.Fatalf("%s: agyBoxDigest ok=false", name)
		}
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: agyBoxPipe failed: %v", name, err)
		}
		sum := sha256.Sum256(out)
		got := hex.EncodeToString(sum[:])
		if got != want {
			t.Fatalf("%s: pipe digest %s != go digest %s\npipe out:\n%q", name, got, want, string(out))
		}
	}

	// Verify agyBoxPipe outputs empty when a permission or trust prompt is shown.
	for name, scr := range map[string]string{
		"permPrompt":  permPrompt,
		"trustPrompt": trustPrompt,
	} {
		if _, ok := agyBoxDigest([]byte(scr)); ok {
			t.Fatalf("%s: agyBoxDigest should be false", name)
		}
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: agyBoxPipe failed: %v", name, err)
		}
		if len(out) != 0 {
			t.Fatalf("%s: agyBoxPipe returned %q, want empty", name, string(out))
		}
	}
}

func TestAgyFdsSh(t *testing.T) {
	tmp := t.TempDir()
	base := filepath.Join(tmp, ".gemini", "antigravity-cli")
	sid := "6490c7d4-0626-4ed8-a158-da789586d5b1"
	otherSID := "11111111-2222-3333-4444-555555555555"

	if err := os.MkdirAll(filepath.Join(base, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "crashes"), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(base, "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	proc := filepath.Join(tmp, "proc", "123")
	fdDir := filepath.Join(proc, "fd")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Crash log and older conversation DB must be ignored in favor of presence/<sid>.lock.
	_ = os.Symlink(filepath.Join(base, "crashes", "crash_123_"+otherSID+".log"), filepath.Join(fdDir, "3"))
	_ = os.Symlink(filepath.Join(base, "conversations", otherSID+".db"), filepath.Join(fdDir, "4"))
	_ = os.Symlink(filepath.Join(base, "presence", sid+".lock"), filepath.Join(fdDir, "5"))

	cmd := exec.Command("sh", "-c", agyFdsSh+"\nagy_fds \"$1\"; printf '%s\\n%s' \"$agysid\" \"$agylog\"", "sh", proc)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("agy_fds failed: %v", err)
	}
	parts := strings.Split(string(out), "\n")
	if len(parts) != 2 || parts[0] != sid || parts[1] != logPath {
		t.Fatalf("agy_fds = %q, want %s and %s", string(out), sid, logPath)
	}
}

func TestAgyLocateLogAndArgs(t *testing.T) {
	sid := "6490c7d4-0626-4ed8-a158-da789586d5b1"
	logPath := "/home/u/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"

	if !convoLogOf("agy", logPath, sid) {
		t.Fatalf("convoLogOf rejected valid agy transcript_full.jsonl")
	}
	if convoLogOf("agy", "/home/u/.gemini/antigravity-cli/brain/"+sid+"/.system_generated/logs/transcript.jsonl", sid) {
		t.Fatalf("convoLogOf accepted compact transcript.jsonl instead of transcript_full.jsonl")
	}
	if convoLogOf("agy", logPath, convoNoSession) {
		t.Fatalf("convoLogOf accepted zero session id")
	}

	raw := strings.Join([]string{
		"pid=4242",
		"start=100",
		"fg=1",
		"procstart=100",
		"sid=" + sid,
		"log=" + logPath,
		"agent=agy",
		"HERDR_PANE_ID=w1:p1",
		"HERDR_SOCKET_PATH=/tmp/herdr.sock",
	}, "\n") + "\x00"
	loc := parseConvoLocate(raw)
	if len(loc.procs) != 1 || loc.procs[0].agent != "agy" || loc.procs[0].sid != sid || loc.procs[0].log != logPath {
		t.Fatalf("parseConvoLocate = %+v", loc.procs)
	}

	// Fresh agy (zero session id, empty log) must also be accepted.
	rawFresh := strings.Join([]string{
		"pid=4243",
		"start=101",
		"fg=1",
		"procstart=101",
		"sid=" + convoNoSession,
		"log=",
		"agent=agy",
		"HERDR_PANE_ID=w1:p2",
		"HERDR_SOCKET_PATH=/tmp/herdr.sock",
	}, "\n") + "\x00"
	locFresh := parseConvoLocate(rawFresh)
	if len(locFresh.procs) != 1 || locFresh.procs[0].agent != "agy" || locFresh.procs[0].sid != convoNoSession || locFresh.procs[0].log != "" {
		t.Fatalf("parseConvoLocate fresh = %+v", locFresh.procs)
	}

	args := agentArgs("agy", agentStart{resume: sid})
	if len(args) != 2 || args[0] != "--conversation" || args[1] != sid {
		t.Fatalf("agentArgs agy resume = %v", args)
	}

	parsed := parseAgySessions([]byte(`[{"id":"` + sid + `","title":"My Task","first":"Hello","ms":1700000000000},{"id":"not-a-uuid","title":"Bad","ms":1}]`))
	if len(parsed) != 1 || parsed[0].ID != sid || parsed[0].Title != "My Task" || parsed[0].Modified != 1700000000000 {
		t.Fatalf("parseAgySessions = %+v", parsed)
	}
}

func TestAgyNonInterSh(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"agy"}, false},
		{[]string{"agy", "--mode", "auto", "--model", "gemini-4-neon-high"}, false},
		{[]string{"agy", "--conversation", "6490c7d4-0626-4ed8-a158-da789586d5b1"}, false},
		{[]string{"agy", "-i", "help me"}, false},
		{[]string{"agy", "--model", "models"}, false}, // "models" is the value of --model, not subcommand
		{[]string{"agy", "-p", "hi"}, true},
		{[]string{"agy", "--print", "hi"}, true},
		{[]string{"agy", "--prompt=hi"}, true},
		{[]string{"agy", "models"}, true},
		{[]string{"agy", "mcp", "list"}, true},
		{[]string{"agy", "acp"}, true},
	}
	for _, tc := range cases {
		f := filepath.Join(t.TempDir(), "cmdline")
		if err := os.WriteFile(f, []byte(strings.Join(tc.args, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		script := strings.Replace(agyFdsSh, `"/proc/$1/cmdline"`, `"$1"`, 1) + "\nagy_noninter \"$1\""
		cmd := exec.Command("sh", "-c", script, "sh", f)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		got := strings.TrimSpace(string(out)) != ""
		if got != tc.want {
			t.Fatalf("agy_noninter(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestAgyColorDraftModeAndSentHelpers(t *testing.T) {
	rule := strings.Repeat("─", 80)

	// ANSI grey dynamic suggestion must NOT be treated as a user draft.
	ansiSuggestion := strings.Join([]string{
		"\x1b[90m" + rule + "\x1b[0m",
		"\x1b[94m>\x1b[39m \x1b[90mTry asking to run the test suite\x1b[39m",
		"\x1b[90m" + rule + "\x1b[0m",
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
	}, "\n")
	if err := agyIdleInputColor(ansiSuggestion); err != nil {
		t.Fatalf("ansiSuggestion err = %v, want nil", err)
	}

	ansi256Suggestion := strings.Join([]string{
		"\x1b[38;5;8m" + rule + "\x1b[0m",
		"\x1b[38;5;12m>\x1b[0m \x1b[38;5;8mCustom dynamic hint\x1b[0m",
		"\x1b[38;5;8m" + rule + "\x1b[0m",
		"? for shortcuts                                      plan · Gemini 4 Neon · high",
	}, "\n")
	if err := agyIdleInputColor(ansi256Suggestion); err != nil {
		t.Fatalf("ansi256Suggestion err = %v, want nil", err)
	}

	// Normal-colour user draft MUST still be refused as errDraft.
	ansiDraft := strings.Join([]string{
		"\x1b[90m" + rule + "\x1b[0m",
		"\x1b[94m>\x1b[39m fix the failing build",
		"\x1b[90m" + rule + "\x1b[0m",
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
	}, "\n")
	if err := agyIdleInputColor(ansiDraft); !errors.Is(err, errDraft) {
		t.Fatalf("ansiDraft err = %v, want errDraft", err)
	}

	// Mode parsing across all 4 agy modes + background task strip + prompt.
	if got := agyModeOnScreen(ansiSuggestion); got != "auto" {
		t.Fatalf("mode auto = %q", got)
	}
	if got := agyModeOnScreen(ansi256Suggestion); got != "plan" {
		t.Fatalf("mode plan = %q", got)
	}
	acceptScr := strings.Join([]string{rule, ">", rule, "? for shortcuts   accept-edits · Gemini 4 Neon · high"}, "\n")
	if got := agyModeOnScreen(acceptScr); got != "acceptEdits" {
		t.Fatalf("mode acceptEdits = %q", got)
	}
	defaultScr := strings.Join([]string{rule, ">", rule, "? for shortcuts   Gemini 4 Neon · high"}, "\n")
	if got := agyModeOnScreen(defaultScr); got != "default" {
		t.Fatalf("mode default = %q", got)
	}
	if got := agyModeOnScreen("Run this command?\n> 1. Yes, run command\n  2. No, cancel"); got != "" {
		t.Fatalf("mode during prompt = %q, want empty", got)
	}

	// Sent-missing / sent-enter input checks.
	if waiting, known := agyInInput(ansiDraft, "fix the failing build"); !waiting || !known {
		t.Fatalf("agyInInput waiting=%v known=%v, want true true", waiting, known)
	}
	if !agyTypedWhole(ansiDraft, "fix the failing build") {
		t.Fatalf("agyTypedWhole should be true")
	}
	if waiting, known := agyInInput(defaultScr, "fix the failing build"); waiting || !known {
		t.Fatalf("agyInInput empty box waiting=%v known=%v, want false true", waiting, known)
	}

	// Turns outline filter.
	if !turnLine("agy", []byte(`{"step_index":0,"type":"USER_INPUT","content":"hi"}`)) {
		t.Fatalf("turnLine should match agy USER_INPUT")
	}
	if turnLine("agy", []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","content":"hi"}`)) {
		t.Fatalf("turnLine should skip agy PLANNER_RESPONSE")
	}
}

func TestAgyScreenAsksAndWaitCache(t *testing.T) {
	rule := strings.Repeat("─", 80)

	// Permission prompt with Reason:, tall wrapped command, ANSI colon SGR, and
	// 35 trailing blank lines must be detected as asking (not errScreen).
	perm := strings.Join([]string{
		"\x1b[38:2:200:200:200mReason: The command restarts docker compose in a shared directory.\x1b[0m",
		"Requesting permission for:",
		"  mkdir -p /home/alice/tmp/backup && sqlite3 corral.db && docker compose up -d",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. Yes, and always allow",
		"  3. No, cancel",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command · ctrl+r Review",
		"esc to cancel",
	}, "\n") + strings.Repeat("\n", 35)
	if !agyScreenAsks(perm) {
		t.Fatalf("agyScreenAsks(perm) = false, want true")
	}
	if err := agyIdleInputColor(perm); !errors.Is(err, errAgyAsks) {
		t.Fatalf("agyIdleInputColor(perm) = %v, want errAgyAsks", err)
	}

	// Footer-only confirmation cue (e.g. long command pushed top header out of 60 lines).
	footOnly := strings.Join([]string{
		"  some very long command tail",
		"> 1. Yes, allow",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")
	if !agyScreenAsks(footOnly) {
		t.Fatalf("agyScreenAsks(footOnly) = false, want true")
	}

	// Idle input box must NOT report asking even if older scrollback mentions permission text.
	idleAfterPerm := strings.Join([]string{
		"Requesting permission for:",
		"Run this command?",
		"● Done.",
		rule,
		">",
		rule,
	}, "\n")
	if agyScreenAsks(idleAfterPerm) {
		t.Fatalf("agyScreenAsks(idleAfterPerm) = true, want false")
	}

	// Running command with agy's non-blocking CLI feedback banner + "esc to cancel"
	// working footer must NOT trigger a false "waiting for you" popup.
	runningWithFeedback := strings.Join([]string{
		"● Running (cd /home/alice/tmp/corral-devtools/wtsteps/web && node scrip...) (ctrl+o to expand)",
		"⋮ Running command...",
		"└ Tip: Press ctrl+g to open an external editor for long prompts.",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}, "\n")
	if agyScreenAsks(runningWithFeedback) {
		t.Fatalf("agyScreenAsks(runningWithFeedback) = true, want false")
	}

	// Plain running footer ("───" + "esc to cancel") without an input box must NOT report asking.
	runningNoBox := strings.Join([]string{
		"● Running (pnpm run build) (ctrl+o to expand)",
		"⢿  Running command...",
		rule,
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}, "\n")
	if agyScreenAsks(runningNoBox) {
		t.Fatalf("agyScreenAsks(runningNoBox) = true, want false")
	}

	// Stale scrollback mentioning permission phrases far above a running footer must NOT trigger asking.
	staleScrollback := strings.Join([]string{
		"Requesting permission for:",
		"Run this command?",
		"line 1", "line 2", "line 3", "line 4", "line 5", "line 6",
		"line 7", "line 8", "line 9", "line 10", "line 11",
		"⢿  Running command...",
		rule,
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}, "\n")
	if agyScreenAsks(staleScrollback) {
		t.Fatalf("agyScreenAsks(staleScrollback) = true, want false")
	}

	// Queued follow-up messages rendered above agy's input box must be extracted
	// cleanly while ignoring collapsed attachment chips.
	queuedScreen := strings.Join([]string{
		"  ▸ 📎 1 image(s) (277 KB)  (ctrl+o to expand)",
		"● Edited 1 file (security_test.go) (ctrl+o to expand)",
		"⋮ Initial focus is on completing...",
		"▸ 以及基于 Herdr（90 个 RPC）与 tmux 接口还能做哪些高价值功能 -> 你来自行决定。 (alt+m to send immediately)",
		"▸ 第二条排队消息",
		rule,
		">",
		rule,
		"Press up to edit queued messages                                     auto · Gemini 4 Neon · high",
	}, "\n")
	q := agyQueuedOnScreen(queuedScreen)
	if len(q) != 2 || q[0].Text != "以及基于 Herdr（90 个 RPC）与 tmux 接口还能做哪些高价值功能 -> 你来自行决定。" || q[1].Text != "第二条排队消息" || q[0].ImageCount != 0 || q[1].ImageCount != 0 {
		t.Fatalf("agyQueuedOnScreen = %+v", q)
	}
	if qEmpty := agyQueuedOnScreen(idleAfterPerm); len(qEmpty) != 0 {
		t.Fatalf("agyQueuedOnScreen(idle) = %+v, want empty", qEmpty)
	}

	// Queued follow-up message immediately preceded by a collapsed attachment chip
	// ("▸ 📎 1 image(s) ... (ctrl+o to expand)") must be extracted for UI display
	// with ImageCount populated, while agyActiveQueuedDigestWithCols stays fail-closed.
	queuedWithAttach := strings.Join([]string{
		"● Edited 1 file (main.go) (ctrl+o to expand)",
		"⋮ Running tests...",
		"  ▸ 📎 1 image(s) (277 KB) (ctrl+o to expand)",
		"▸ 同时检查一下这段代码 (alt+m to send immediately)",
		"▸ 第二条纯文本排队消息",
		rule,
		">",
		rule,
		"Press up to edit queued messages                                     auto · Gemini 4 Neon · high",
	}, "\n")
	qAtt := agyQueuedOnScreenWithCols(queuedWithAttach, 80)
	if len(qAtt) != 2 || qAtt[0].Text != "同时检查一下这段代码" || qAtt[0].ImageCount != 1 || qAtt[1].Text != "第二条纯文本排队消息" || qAtt[1].ImageCount != 0 {
		t.Fatalf("agyQueuedOnScreenWithCols(queuedWithAttach) = %+v", qAtt)
	}
	if _, okDig := agyActiveQueuedDigestWithCols(queuedWithAttach, 80); okDig {
		t.Fatalf("agyActiveQueuedDigestWithCols(queuedWithAttach) = ok, want fail-closed false")
	}

	// Expanded attachment chip with numbered rows inside a queued block must attach
	// ImageCount to the queued text without folding numbered rows into text.
	queuedExpandedAttach := strings.Join([]string{
		"  ▾ 📎 2 image(s) (512 KB) (ctrl+o to collapse)",
		"    1. shot-a.png · image/png · 256 KB",
		"    2. shot-b.png · image/png · 256 KB",
		"▸ 对比这两张截图的布局差异 (alt+m to send immediately)",
		rule,
		">",
		rule,
		"Press up to edit queued messages",
	}, "\n")
	qExp := agyQueuedOnScreenWithCols(queuedExpandedAttach, 80)
	if len(qExp) != 1 || qExp[0].Text != "对比这两张截图的布局差异" || qExp[0].ImageCount != 2 {
		t.Fatalf("agyQueuedOnScreenWithCols(queuedExpandedAttach) = %+v", qExp)
	}
	if _, okDig := agyActiveQueuedDigestWithCols(queuedExpandedAttach, 80); okDig {
		t.Fatalf("agyActiveQueuedDigestWithCols(queuedExpandedAttach) = ok, want fail-closed false")
	}

	// Wait cache: fresh within convoTitleTTL, invalidated by pressed >= agyWaitAt,
	// backed off on failure for convoTitleBackoff.
	now := time.Now()
	st := &convoState{
		agyWaitAt:  now.Add(-time.Second),
		agyWaitFor: "w28:p1\x001\x002\x00sid",
		agyWait:    true,
	}
	if w, ok := st.agyWaitKept(st.agyWaitFor, now.Add(-2*time.Second), now); !ok || !w {
		t.Fatalf("fresh cache = (%v, %v), want (true, true)", w, ok)
	}
	if _, ok := st.agyWaitKept(st.agyWaitFor, now.Add(-500*time.Millisecond), now); ok {
		t.Fatalf("cache should invalidate when pressed after agyWaitAt")
	}
	if _, ok := st.agyWaitKept(st.agyWaitFor, time.Time{}, now.Add(convoTitleTTL)); ok {
		t.Fatalf("cache should expire after convoTitleTTL")
	}
	st.agyWaitFail = true
	st.agyWaitFailAt = now.Add(-2 * time.Second)
	if w, ok := st.agyWaitKept(st.agyWaitFor, time.Time{}, now); !ok || !w {
		t.Fatalf("failed read should honor backoff: (%v, %v)", w, ok)
	}

	// isAgyHerdrPane fallback via noteAgyPane when herdrSocks has no hp.Agent.
	s := &Server{}
	if s.isAgyHerdrPane("s1", "w28:p1") {
		t.Fatalf("expected false before noteAgyPane")
	}
	s.noteAgyPane("s1", "w28:p1", true)
	if !s.isAgyHerdrPane("s1", "w28:p1") {
		t.Fatalf("expected true after noteAgyPane(true)")
	}
	s.noteAgyPane("s1", "w28:p1", false)
	if s.isAgyHerdrPane("s1", "w28:p1") {
		t.Fatalf("expected false after noteAgyPane(false)")
	}
}

func TestAgyDBErrorsAndBgCmdScan(t *testing.T) {
	sid := "6490c7d4-0626-4ed8-a158-da789586d5b1"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	wantDB := "/home/alice/.gemini/antigravity-cli/conversations/" + sid + ".db"
	if got := agyDBPathFromLog(logPath, sid); got != wantDB {
		t.Fatalf("agyDBPathFromLog = %q, want %q", got, wantDB)
	}
	if got := agyDBPathFromLog(logPath, "not-a-uuid"); got != "" {
		t.Fatalf("invalid sid should return empty, got %q", got)
	}

	// parseCmdScan + cmdProber must detect agy background commands and show them when idle/done.
	scanOut := strings.Join([]string{
		"clock\t1700000000\t100",
		"cmd\t159134\t5000\tagy:" + sid + "\tgh run watch 44857204981",
	}, "\n")
	cmds, whole := parseCmdScan(scanOut)
	if !whole {
		t.Fatalf("expected whole=true")
	}
	got := cmds[sid]
	if len(got) != 1 || got[0].Task != "agy-159134" || got[0].Title != "gh run watch 44857204981" {
		t.Fatalf("parsed agy bgCmd = %+v", got)
	}

	// cmdProber.consider accepts agy when idle/done and decorates herdrSummary.
	p := newCmdProber(nil)
	p.consider("w28:p1", "agy", "idle", sid)
	p.mu.Lock()
	p.at = time.Now().Add(time.Second)
	p.cmds = cmds
	p.mu.Unlock()
	sum := herdrSummary{Workspaces: []herdrWorkspace{{Agents: []herdrAgent{{PaneID: "w28:p1", Agent: "agy", Status: "idle"}}}}}
	p.decorate(&sum)
	if sum.Workspaces[0].Agents[0].BgCmds != 1 {
		t.Fatalf("expected BgCmds=1 for agy idle pane, got %+v", sum.Workspaces[0].Agents[0])
	}

	// agyRunGone: matches by Cmd or What, and clears all when live is empty.
	all := []convo.Running{
		{ID: "t1", Kind: "cmd", What: "Watch CI", Cmd: "gh run watch 44857204981"},
		{ID: "t2", Kind: "cmd", What: "Old build", Cmd: "make build"},
	}
	if !agyRunGone(all[0], nil, 2, all) {
		t.Fatalf("expected gone when live is empty")
	}
	if agyRunGone(all[0], got, 2, all) {
		t.Fatalf("live task t1 should not be marked gone")
	}
	if !agyRunGone(all[1], got, 2, all) {
		t.Fatalf("dead task t2 should be marked gone")
	}
}

func TestAgyContextDividerTruecolorGreyAndBoxParity(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctxDiv14 := "────── 14% · 28k/200k ctx ──────────────"
	ctxDiv18 := "────── 18% · 36k/200k ctx ──────────────"
	ctxDiv1m := "── 5% · 50k/1m ctx ──"

	// 1. Truecolor & colon-separated SGR grey placeholders count as empty.
	truecolorPlaceholder := strings.Join([]string{
		"● Done.",
		ctxDiv14,
		"> \x1b[38;2;128;128;128mType your message or @path/to/file\x1b[0m",
		rule,
	}, "\n")
	if err := agyIdleInputColor(truecolorPlaceholder); err != nil {
		t.Fatalf("truecolor grey placeholder = %v, want nil", err)
	}
	if _, ok := agyDraftText(truecolorPlaceholder); ok {
		t.Fatalf("truecolor grey placeholder should not extract draft text")
	}

	colonTruecolorNoticeOnly := strings.Join([]string{
		ctxDiv1m,
		"  ⎿ Interrupted",
		"> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m",
		rule,
	}, "\n")
	if err := agyIdleInputColor(colonTruecolorNoticeOnly); err != nil {
		t.Fatalf("colon truecolor grey placeholder with Interrupted aux = %v, want nil", err)
	}

	// P0-2: Folded lines ("↑ 3 more lines") or attachments ("📎") above a grey
	// placeholder MUST NOT be treated as an empty idle box.
	colonTruecolorHidden := strings.Join([]string{
		ctxDiv1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (24 KB)",
		"  ⎿ Interrupted",
		"> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m",
		rule,
	}, "\n")
	if err := agyIdleInputColor(colonTruecolorHidden); !errors.Is(err, errDraft) {
		t.Fatalf("colon truecolor grey placeholder with folded lines + attachment = %v, want errDraft (P0-2)", err)
	}

	colon256 := strings.Join([]string{
		ctxDiv14,
		"> \x1b[38:5:244mAuto mode: Type a message\x1b[0m",
		rule,
	}, "\n")
	if err := agyIdleInputColor(colon256); err != nil {
		t.Fatalf("colon 256 grey placeholder = %v, want nil", err)
	}

	// 2. P0-2: Literal placeholder text typed by the user (non-grey) MUST trigger errDraft
	//    and MUST NOT be stripped from agyBoxDigest!
	sameWordsUserDraft := strings.Join([]string{
		ctxDiv14,
		"> \x1b[0mType your message or @path/to/file",
		rule,
	}, "\n")
	if err := agyIdleInputColor(sameWordsUserDraft); !errors.Is(err, errDraft) {
		t.Fatalf("non-grey literal placeholder text = %v, want errDraft", err)
	}
	if d, ok := agyDraftText(sameWordsUserDraft); !ok || d != "Type your message or @path/to/file" {
		t.Fatalf("agyDraftText(sameWordsUserDraft) = (%q, %v), want literal text", d, ok)
	}
	brightRGBDraft := strings.Join([]string{
		ctxDiv14,
		"> \x1b[38;2;255;255;255mType your message or @path/to/file\x1b[0m",
		rule,
	}, "\n")
	if err := agyIdleInputColor(brightRGBDraft); !errors.Is(err, errDraft) {
		t.Fatalf("bright white RGB draft = %v, want errDraft", err)
	}

	// 3. contextDivider tick (14% -> 18%) produces identical digest for the same box,
	//    while empty box vs user-typed placeholder text produce DISTINCT digests.
	empty14 := strings.Join([]string{ctxDiv14, "> ", rule}, "\n")
	empty18 := strings.Join([]string{ctxDiv18, "> ", rule}, "\n")
	plainSameWords14 := strings.Join([]string{ctxDiv14, "> Type your message or @path/to/file", rule}, "\n")
	plainSameWords18 := strings.Join([]string{ctxDiv18, "> Type your message or @path/to/file", rule}, "\n")
	auxDraft := strings.Join([]string{ctxDiv1m, "  ↑ 2 more lines", "  📎 spec.png", "  ⎿ Interrupted", "> fix bug", rule}, "\n")

	d14, ok1 := agyBoxDigest([]byte(empty14))
	d18, ok2 := agyBoxDigest([]byte(empty18))
	if !ok1 || !ok2 || d14 != d18 {
		t.Fatalf("contextDivider empty box digests should match across ctx ticks: (%q,%v) vs (%q,%v)", d14, ok1, d18, ok2)
	}
	ds14, ok3 := agyBoxDigest([]byte(plainSameWords14))
	ds18, ok4 := agyBoxDigest([]byte(plainSameWords18))
	if !ok3 || !ok4 || ds14 != ds18 {
		t.Fatalf("contextDivider draft box digests should match across ctx ticks: (%q,%v) vs (%q,%v)", ds14, ok3, ds18, ok4)
	}
	if ds14 == d14 {
		t.Fatalf("P0-2 violation: user draft with placeholder text collided with empty box digest %q", d14)
	}

	// 4. Go agyBoxDigest vs POSIX awk agyBoxPipe parity across all cases.
	if _, err := exec.LookPath("awk"); err == nil {
		if _, err := exec.LookPath("sha256sum"); err == nil {
			cases := map[string]struct {
				scr     string
				hasText bool
			}{
				"empty_ctx_divider": {scr: empty14, hasText: false},
				"same_words_draft":  {scr: plainSameWords14, hasText: true},
				"aux_headers_draft": {scr: auxDraft, hasText: true},
				"plain_draft":       {scr: "Output\n" + rule + "\n> hello world\n" + rule + "\n", hasText: true},
				"plain_empty_aux":   {scr: ctxDiv1m + "\n  ⎿ Interrupted\n>   \n" + rule + "\n", hasText: false},
			}
			for name, tc := range cases {
				wantDig, ok := agyBoxDigest([]byte(tc.scr))
				if !ok {
					t.Fatalf("%s: agyBoxDigest ok=false", name)
				}
				cmd := exec.Command("sh", "-c", agyBoxPipe+" | sha256sum")
				cmd.Stdin = strings.NewReader(tc.scr)
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%s: agyBoxPipe err: %v", name, err)
				}
				gotDig := strings.Fields(string(out))[0]
				if gotDig != wantDig {
					t.Fatalf("%s: agyBoxPipe digest %q != Go agyBoxDigest %q", name, gotDig, wantDig)
				}
				// Verify agyBoxHasTextPipe parity with Go agyBoxHasText.
				box, _ := agyBox([]byte(tc.scr))
				if agyBoxHasText(box) != tc.hasText {
					t.Fatalf("%s: agyBoxHasText = %v, want %v", name, agyBoxHasText(box), tc.hasText)
				}
				hasCmd := exec.Command("sh", "-c", agyBoxPipe+" | "+agyBoxHasTextPipe)
				hasCmd.Stdin = strings.NewReader(tc.scr)
				hasErr := hasCmd.Run()
				if (hasErr == nil) != tc.hasText {
					t.Fatalf("%s: agyBoxHasTextPipe exit0=%v, want %v", name, hasErr == nil, tc.hasText)
				}
			}
		}
	}
}

func TestAgyPickerAndActiveItemsAnchoredPrompts(t *testing.T) {
	rule := strings.Repeat("─", 48)

	// 1. Approval prompt pushed above >12 lines by ActiveItemsModel MUST still be detected.
	var pushedLines []string
	pushedLines = append(pushedLines,
		"Requesting permission for:",
		"Run this command?",
		"  rm -rf build/",
		"> 1. Allow once",
		"  2. Allow always",
		"  3. Deny",
		"↑/↓ Navigate · enter Confirm · esc Skip",
		rule,
	)
	for i := 1; i <= 14; i++ {
		pushedLines = append(pushedLines, "● [00:12:34] Subagent worker running")
	}
	pushedLines = append(pushedLines,
		"· 14 background tasks · /tasks",
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	)
	pushedPerm := strings.Join(pushedLines, "\n")
	if err := agyIdleInputColor(pushedPerm); !errors.Is(err, errAgyAsks) {
		t.Fatalf("permission pushed above ActiveItemsModel: got %v, want errAgyAsks", err)
	}
	if !agyScreenAsks(pushedPerm) {
		t.Fatalf("agyScreenAsks(pushedPerm) = false, want true")
	}

	// 2. ask_question pushed above ActiveItemsModel MUST still be detected.
	pushedQ := strings.Join([]string{
		"Question 1/2",
		"Which approach do you prefer?",
		"> 1. Option A",
		"  2. Option B",
		"↑/↓ Navigate · enter Confirm · esc Skip",
		rule,
		"● [00:01:02] Background tests working",
		"● [00:02:10] Lint check running",
		"● [00:03:00] Build running",
		"● [00:04:00] Docs sync running",
		"● [00:05:00] Typecheck running",
		"● [00:06:00] Benchmark running",
		"● [00:07:00] Indexer running",
		"● [00:08:00] Packager running",
		"● [00:09:00] Scanner running",
		"● [00:10:00] Verifier running",
		"· 10 background tasks",
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}, "\n")
	if err := agyIdleInputColor(pushedQ); !errors.Is(err, errAgyAsks) {
		t.Fatalf("ask_question pushed above ActiveItemsModel: got %v, want errAgyAsks", err)
	}

	// 3. Interactive slash panels (/usage, /tasks, /model, /rewind) return errAgyPicker.
	pickerScreens := []string{
		"Model Usage\n  Gemini 4 Neon   14%\n\n↑/↓ scroll · esc to close\n",
		"Background Tasks\n  1. pnpm test  running\n\n↑/↓ select · enter view · esc back\n",
		"Rewind Conversation\n  Turn 3: refactor parser\n\n↑/↓ move · enter rewind · esc close\n",
	}
	for i, ps := range pickerScreens {
		if err := agyIdleInputColor(ps); !errors.Is(err, errAgyPicker) {
			t.Fatalf("picker screen %d: got %v, want errAgyPicker", i, err)
		}
		if agyScreenAsks(ps) {
			t.Fatalf("picker screen %d must not report agyScreenAsks=true", i)
		}
	}

	// 4. Plain working footer ("esc to cancel") must NOT be misclassified as picker.
	workingOnly := "● Running (go test ./...) (ctrl+o to expand)\n⢿  Running command...\n" + rule + "\nesc to cancel   auto · Gemini 4 Neon · high\n"
	if err := agyIdleInputColor(workingOnly); !errors.Is(err, errScreen) {
		t.Fatalf("workingOnly = %v, want errScreen (not picker/asks)", err)
	}
}

func TestAgyNonInterShellHelper(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk")
	}
	runCheck := func(argv ...string) bool {
		t.Helper()
		raw := strings.Join(argv, "\x00") + "\x00"
		// Run the exact awk body from agy_noninter() in agyFdsSh.
		script := strings.Replace(agyFdsSh, `tr '\0' '\001' <"/proc/$1/cmdline" 2>/dev/null`, `tr '\0' '\001'`, 1)
		cmd := exec.Command("sh", "-c", script+"\nagy_noninter 0\n")
		cmd.Stdin = strings.NewReader(raw)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("agy_noninter(%v): %v", argv, err)
		}
		return strings.TrimSpace(string(out)) == "1"
	}
	for _, nonInter := range [][]string{
		{"agy", "server", "status"},
		{"agy", "usage"},
		{"agy", "models"},
		{"agy", "conversations", "list"},
		{"agy", "agentview"},
		{"agy", "login"},
		{"agy", "logout"},
		{"agy", "--hub"},
		{"agy", "--hub-port", "4400", "--hub"},
		{"agy", "--hub=true"},
		{"agy", "-p", "hi"},
		{"agy", "--model", "gemini-4-neon", "usage"},
	} {
		if !runCheck(nonInter...) {
			t.Errorf("agy_noninter(%v) = false, want true", nonInter)
		}
	}
	for _, inter := range [][]string{
		{"agy"},
		{"agy", "--mode", "auto", "--effort", "xhigh", "--sandbox"},
		{"agy", "--model", "gemini-api:custom-v1", "--conversation", "11111111-2222-4333-8444-555555555555"},
		{"agy", "-r", "11111111-2222-4333-8444-555555555555"},
	} {
		if runCheck(inter...) {
			t.Errorf("agy_noninter(%v) = true, want false", inter)
		}
	}
}

func TestAgyFdsNumericOrderTargetAndCmdlineHint(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	root := t.TempDir()
	rootSID := "513a6dde-6e11-4a02-bcd9-aec56443fd09"
	subSID := "37b2eeaa-1111-4222-8333-444444444444"
	otherSID := "99999999-1111-4222-8333-444444444444"

	presDir := filepath.Join(root, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rootLock := filepath.Join(presDir, rootSID+".lock")
	subLock := filepath.Join(presDir, subSID+".lock")
	_ = os.WriteFile(rootLock, nil, 0o600)
	_ = os.WriteFile(subLock, nil, 0o600)
	rootLogDir := filepath.Join(root, ".gemini", "antigravity-cli", "brain", rootSID, ".system_generated", "logs")
	_ = os.MkdirAll(rootLogDir, 0o700)
	rootLog := filepath.Join(rootLogDir, "transcript_full.jsonl")
	_ = os.WriteFile(rootLog, []byte("{}\n"), 0o600)

	runAgyFds := func(pidDir, wantSID string) (string, string) {
		t.Helper()
		script := agyFdsSh + "\nagy_fds \"$1\" \"$2\"\nprintf '%s\\t%s\\n' \"$agysid\" \"$agylog\"\n"
		out, err := exec.Command(sh, "-c", script, "test", pidDir, wantSID).CombinedOutput()
		if err != nil {
			t.Fatalf("agy_fds(%s, %s) failed: %v\nout=%s", pidDir, wantSID, err, out)
		}
		parts := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 2)
		if len(parts) != 2 {
			t.Fatalf("unexpected output: %q", out)
		}
		return parts[0], parts[1]
	}

	// 1. fd/64 -> rootLock and fd/102 -> subLock ("102" < "64" in ASCII glob order!):
	//    agy_fds without hint MUST pick numeric lowest FD (64 -> rootSID).
	p1 := filepath.Join(root, "proc1")
	_ = os.MkdirAll(filepath.Join(p1, "fd"), 0o700)
	_ = os.WriteFile(filepath.Join(p1, "cmdline"), []byte("agy\x00"), 0o600)
	_ = os.Symlink(rootLock, filepath.Join(p1, "fd", "64"))
	_ = os.Symlink(subLock, filepath.Join(p1, "fd", "102"))
	if sid, lg := runAgyFds(p1, ""); sid != rootSID || lg != rootLog {
		t.Fatalf("agy_fds(fd/64 vs fd/102) = (%q, %q), want (%q, %q)", sid, lg, rootSID, rootLog)
	}

	// 2. Recycled lower fd/12 -> subLock and fd/64 -> rootLock WITH --conversation hint in cmdline:
	//    agy_fds without $2 MUST pick rootSID via cmdline hint.
	p2 := filepath.Join(root, "proc2")
	_ = os.MkdirAll(filepath.Join(p2, "fd"), 0o700)
	_ = os.WriteFile(filepath.Join(p2, "cmdline"), []byte("agy\x00--conversation="+strings.ToUpper(rootSID)+"\x00"), 0o600)
	_ = os.Symlink(subLock, filepath.Join(p2, "fd", "12"))
	_ = os.Symlink(rootLock, filepath.Join(p2, "fd", "64"))
	if sid, lg := runAgyFds(p2, ""); sid != rootSID || lg != rootLog {
		t.Fatalf("agy_fds(cmdline --conversation= hint) = (%q, %q), want (%q, %q)", sid, lg, rootSID, rootLog)
	}

	// 3. Target SID verification (as called by front()): bare cmdline with fd/12 subagent
	//    and fd/64 root MUST match rootSID when passed as $2, and MUST NOT match otherSID.
	_ = os.WriteFile(filepath.Join(p2, "cmdline"), []byte("agy\x00"), 0o600)
	if sid, _ := runAgyFds(p2, rootSID); sid != rootSID {
		t.Fatalf("agy_fds(target rootSID) = %q, want %q", sid, rootSID)
	}
	if sid, _ := runAgyFds(p2, otherSID); sid == otherSID {
		t.Fatalf("agy_fds(target otherSID) unexpectedly matched %q", sid)
	}
}

func TestAgySFTP64ByteRewriteAnchor(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-sftp", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(root, "transcript_full.jsonl")
	line1 := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:00:00Z","content":"<USER_REQUEST>\nfirst turn original prompt with plenty of padding bytes\n</USER_REQUEST>"}` + "\n"
	line2 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T01:00:05Z","model":"gemini-4-neon-high","content":"first assistant reply with enough bytes for anchor"}` + "\n"
	if err := os.WriteFile(logPath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &convoState{}
	st.adopt("11111111-2222-4333-8444-555555555555", logPath, "agy", "")
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("initial read: %v", err)
	}
	gen1 := st.gen
	if st.agyHeadLen != agyAnchorBytes || st.agyTailLen != agyAnchorBytes {
		t.Fatalf("anchors not populated: headLen=%d tailLen=%d", st.agyHeadLen, st.agyTailLen)
	}
	ents1 := st.parser.Since(0)
	if len(ents1) != 2 {
		t.Fatalf("initial entries = %d, want 2", len(ents1))
	}

	// Simulate in-place TranscriptAppender.Rewrite producing a LARGER file (so size >= prevOff)
	// with different content at the old offset (same-second mtime too).
	rw1 := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:01:00Z","content":"<USER_REQUEST>\nrewritten prompt after /rewind with totally different bytes\n</USER_REQUEST>"}` + "\n"
	rw2 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T01:01:05Z","model":"gemini-4-neon-high","content":"rewritten reply after compact or rewind that is longer than before"}` + "\n"
	rw3 := `{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:01:10Z","content":"<USER_REQUEST>\nthird turn after rewrite\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(logPath, []byte(rw1+rw2+rw3), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("read after rewrite: %v", err)
	}
	if st.gen == gen1 {
		t.Fatalf("expected st.gen to bump on in-place Rewrite detection, stayed %d", gen1)
	}
	ents2 := st.parser.Since(0)
	if len(ents2) != 3 {
		t.Fatalf("entries after rewrite = %d, want 3 (clean full replay)", len(ents2))
	}
	if got := ents2[0].Parts[0].Text; !strings.Contains(got, "rewritten prompt") {
		t.Fatalf("entry[0] = %q, want rewritten prompt", got)
	}
	if got := ents2[2].Parts[0].Text; got != "third turn after rewrite" {
		t.Fatalf("entry[2] = %q, want third turn after rewrite", got)
	}

	// Simulate same-size in-place Rewrite within the same second (ModTime equal, size equal,
	// different content).
	gen2 := st.gen
	origBytes := []byte(rw1 + rw2 + rw3)
	sameSizeBytes := []byte(strings.Replace(string(origBytes), "third turn after rewrite", "FINAL turn after rewrite", 1))
	if len(sameSizeBytes) != len(origBytes) {
		t.Fatalf("test setup: lengths differ %d vs %d", len(sameSizeBytes), len(origBytes))
	}
	if err := os.WriteFile(logPath, sameSizeBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("read after same-size rewrite: %v", err)
	}
	if st.gen == gen2 {
		t.Fatalf("expected st.gen to bump on same-size in-place Rewrite")
	}
	ents3 := st.parser.Since(0)
	if len(ents3) != 3 || ents3[2].Parts[0].Text != "FINAL turn after rewrite" {
		t.Fatalf("entries after same-size rewrite = %+v", ents3)
	}

	// Simulate same-size in-place Rewrite within the same second AFTER a >2s
	// poll gap (e.g. browser backgrounded for 4s before next poll): must still
	// detect via !agyStatSettled, then settle only after >=3s with a clean check.
	gen2b := st.gen
	st.agyStatSeenAt = time.Now().Add(-4 * time.Second)
	st.agyStatSettled = false
	prevStat, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	delayedSameSize := []byte(strings.Replace(string(sameSizeBytes), "FINAL turn after rewrite", "DELAY turn after rewrite", 1))
	if len(delayedSameSize) != len(sameSizeBytes) {
		t.Fatalf("test setup: delayed lengths differ %d vs %d", len(delayedSameSize), len(sameSizeBytes))
	}
	if err := os.WriteFile(logPath, delayedSameSize, 0o600); err != nil {
		t.Fatal(err)
	}
	// Restore exact original mtime to simulate a same-second rewrite followed by a 4s poll gap.
	if err := os.Chtimes(logPath, prevStat.ModTime(), prevStat.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("read after delayed same-second same-size rewrite: %v", err)
	}
	if st.gen == gen2b {
		t.Fatalf("P1-4 regression: delayed same-second same-size Rewrite was missed")
	}
	ents3b := st.parser.Since(0)
	if len(ents3b) != 3 || ents3b[2].Parts[0].Text != "DELAY turn after rewrite" {
		t.Fatalf("entries after delayed same-size rewrite = %+v", ents3b)
	}
	// Now keep the file truly unchanged past the 3s settle window and verify it settles.
	st.agyStatSeenAt = time.Now().Add(-4 * time.Second)
	st.agyStatSettled = false
	genSettled := st.gen
	if _, err := h.srv.readConvoWithCtx(context.Background(), sess, st, true); err != nil {
		t.Fatalf("read to settle static file: %v", err)
	}
	if st.gen != genSettled {
		t.Fatalf("static file unexpectedly bumped gen %d -> %d", genSettled, st.gen)
	}
	if !st.agyStatSettled {
		t.Fatalf("expected static file to mark agyStatSettled=true after >=3s clean anchor verify")
	}

	// Simulate readOlderCtx pagination cursor fingerprint mismatch after in-place Rewrite:
	// set st.from to the start of rw3 with its recorded anchor, then overwrite the file.
	st.from = int64(len(rw1) + len(rw2))
	st.older = true
	st.updateAgyFrom([]byte(rw3))
	gen3 := st.gen
	rewound := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:02:00Z","content":"<USER_REQUEST>\nfresh timeline after rewind\n</USER_REQUEST>"}` + "\n"
	// Make it at least as long as st.from + 64 so a naive length-only check would NOT catch it!
	pad := strings.Repeat("x", len(rw1)+len(rw2)+128)
	rewoundBig := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-20T01:02:00Z","content":"<USER_REQUEST>\n` + pad + `\n</USER_REQUEST>"}` + "\n" + rewound
	if err := os.WriteFile(logPath, []byte(rewoundBig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.readOlderCtx(context.Background(), sess, st); err != nil {
		t.Fatalf("readOlderCtx after rewrite: %v", err)
	}
	if st.gen == gen3 {
		t.Fatalf("expected readOlderCtx to bump st.gen and replay cleanly on anchor mismatch")
	}
	ents4 := st.parser.Since(0)
	if len(ents4) != 2 || ents4[1].Parts[0].Text != "fresh timeline after rewind" {
		t.Fatalf("entries after readOlderCtx rewrite replay = %+v", ents4)
	}
}

func TestAgyInputHistoryAndComplete(t *testing.T) {
	// 1. histItemOf falls back to rec.Workspace when rec.Project is empty.
	agyLine := []byte(`{"display":"check build status","timestamp":1760000000123,"workspace":"/home/alice/proj/demo","conversationId":"11111111-2222-4333-8444-555555555555"}`)
	it, ok := histItemOf(agyLine, "")
	if !ok || it.Text != "check build status" || it.TS != 1760000000123 || it.Project != "/home/alice/proj/demo" {
		t.Fatalf("histItemOf(agy) = (%+v, %v)", it, ok)
	}
	if _, ok := histItemOf(agyLine, "missing"); ok {
		t.Fatalf("histItemOf should filter non-matching query")
	}

	// 2. apiInputHistory?agent=agy reads ~/.gemini/antigravity-cli/history.jsonl and rejects symlinks.
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)
	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "hist-host", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)

	agyDir := filepath.Join(root, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	histFile := filepath.Join(agyDir, "history.jsonl")
	if err := os.WriteFile(histFile, append(agyLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	hr := adm.do("GET", "/api/sessions/"+sessID+"/input-history?agent=agy", nil)
	mustStatus(t, hr, 200, "agy input history")
	items, _ := hr.json()["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("agy input-history items = %+v, want 1", hr.json())
	}
	first := items[0].(map[string]any)
	if first["text"] != "check build status" || first["project"] != "/home/alice/proj/demo" {
		t.Fatalf("first item = %+v", first)
	}

	// Unknown agent rejected with 400.
	bad := adm.do("GET", "/api/sessions/"+sessID+"/input-history?agent=unknown", nil)
	mustStatus(t, bad, 400, "unsupported agent")

	// Symlink history.jsonl must be refused (treated as absent, never followed).
	if err := os.Remove(histFile); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret.jsonl")
	_ = os.WriteFile(secret, append(agyLine, '\n'), 0o600)
	if err := os.Symlink(secret, histFile); err != nil {
		t.Fatal(err)
	}
	symResp := adm.do("GET", "/api/sessions/"+sessID+"/input-history?agent=agy", nil)
	mustStatus(t, symResp, 200, "symlink refused as absent")
	symItems, _ := symResp.json()["items"].([]any)
	if len(symItems) != 0 {
		t.Fatalf("symlink history must not be followed, got %+v", symItems)
	}

	// 3. parseComplete accepts agy skills and deduplicates identical (agent, name) pairs.
	rawComp := strings.Join([]string{
		"/home/alice/proj",
		"agy /run-workflow",
		"agy /run-workflow",
		"agy /agent-handoff",
		"claude /commit",
		completeMarker,
		"main.go",
	}, "\x00") + "\x00"
	cl := parseComplete(rawComp)
	if len(cl.Commands) != 3 {
		t.Fatalf("parseComplete commands = %+v, want 3 deduplicated entries", cl.Commands)
	}
	if cl.Commands[0].Agent != "agy" || cl.Commands[0].Name != "/run-workflow" ||
		cl.Commands[1].Agent != "agy" || cl.Commands[1].Name != "/agent-handoff" {
		t.Fatalf("unexpected agy commands = %+v", cl.Commands)
	}
	cmdStr := completeCommand("/tmp")
	for _, want := range []string{
		".gemini/antigravity-cli/builtin/skills/*/",
		".gemini/config/skills/*/",
		".agents/skills/*/",
		".agent/skills/*/",
		"agy /%s",
	} {
		if !strings.Contains(cmdStr, want) {
			t.Errorf("completeCommand missing %q", want)
		}
	}
}

func TestAgyRound2BoxSecurityAndParity(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctxDiv14 := "────── 14% · 28k/200k ctx ──────────────"

	runPipe := func(t *testing.T, scr string) (out []byte, digest string, hasText bool) {
		t.Helper()
		if _, err := exec.LookPath("awk"); err != nil {
			t.Skip("no awk")
		}
		if _, err := exec.LookPath("sha256sum"); err != nil {
			t.Skip("no sha256sum")
		}
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Stdin = strings.NewReader(scr)
		var err error
		out, err = cmd.Output()
		if err != nil {
			t.Fatalf("agyBoxPipe failed: %v", err)
		}
		if len(out) == 0 {
			return nil, "", false
		}
		sum := sha256.Sum256(out)
		digest = hex.EncodeToString(sum[:])
		hasCmd := exec.Command("sh", "-c", agyBoxHasTextPipe)
		hasCmd.Stdin = strings.NewReader(string(out))
		hasText = hasCmd.Run() == nil
		return out, digest, hasText
	}

	// P0-1: Stale scrollback input box ABOVE a new approval prompt, ask_question,
	// picker, or regular output MUST NEVER match a box on Go or POSIX awk!
	staleAboveCases := map[string]struct {
		scr     string
		wantErr error
	}{
		"stale_box_above_permission": {
			scr: strings.Join([]string{
				ctxDiv14,
				"> old draft",
				rule,
				"Requesting permission for:",
				"> 1. Allow once",
				"  2. Deny",
				"enter Confirm · esc Skip",
				"esc to cancel   auto · Gemini 4 Neon · high",
			}, "\n"),
			wantErr: errAgyAsks,
		},
		"stale_box_above_ask_question": {
			scr: strings.Join([]string{
				rule,
				"> \x1b[90mType your message or @path/to/file\x1b[0m",
				rule,
				"Question 1/2",
				"Pick a strategy:",
				"> 1. Option A",
				"  2. Option B",
				"enter Confirm · esc Skip",
			}, "\n"),
			wantErr: errAgyAsks,
		},
		"stale_box_above_picker": {
			scr: strings.Join([]string{
				rule,
				"> /model",
				rule,
				"Choose a model",
				"> Gemini 4 Neon (High)",
				"  Gemini 4 Flash",
				"↑/↓ Navigate · Enter Select · Esc Back",
			}, "\n"),
			wantErr: errAgyPicker,
		},
		"stale_box_above_output": {
			scr: strings.Join([]string{
				rule,
				"> hello",
				rule,
				"● Working on your request...",
				"esc to cancel   auto · Gemini 4 Neon · high",
			}, "\n"),
			wantErr: errScreen,
		},
	}
	for name, tc := range staleAboveCases {
		if _, ok := agyBoxDigest([]byte(tc.scr)); ok {
			t.Fatalf("P0-1 %s: Go agyBoxDigest matched stale scrollback box", name)
		}
		if out, _, _ := runPipe(t, tc.scr); len(out) != 0 {
			t.Fatalf("P0-1 %s: agyBoxPipe matched stale scrollback box: %q", name, string(out))
		}
		if err := agyIdleInputColor(tc.scr); !errors.Is(err, tc.wantErr) {
			t.Fatalf("P0-1 %s: agyIdleInputColor = %v, want %v", name, err, tc.wantErr)
		}
		wantAsks := errors.Is(tc.wantErr, errAgyAsks)
		if gotAsks := agyScreenAsks(tc.scr); gotAsks != wantAsks {
			t.Fatalf("P0-1 %s: agyScreenAsks = %v, want %v", name, gotAsks, wantAsks)
		}
	}

	// P1-1 & P1-5: Grey placeholder (including colon-separated SGR truecolor/256)
	// normalizes to empty prompt ">" (hasText=false), while non-grey literal user
	// draft with identical words preserves full visible text (hasText=true) and
	// produces a DISTINCT digest across both Go and POSIX awk!
	greyPlaceholders := []string{
		ctxDiv14 + "\n> \x1b[90mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> \x1b[38;5;244mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> \x1b[38:5:244mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> \x1b[38;2;128;128;128mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
	}
	emptyPlain := ctxDiv14 + "\n> \n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	emptyDig, ok := agyBoxDigest([]byte(emptyPlain))
	if !ok {
		t.Fatal("emptyPlain digest failed")
	}
	for i, scr := range greyPlaceholders {
		goDig, ok := agyBoxDigest([]byte(scr))
		if !ok || goDig != emptyDig {
			t.Fatalf("grey placeholder %d: goDig=%q ok=%v, want emptyDig=%q", i, goDig, ok, emptyDig)
		}
		box, _ := agyBox([]byte(scr))
		if agyBoxHasText(box) {
			t.Fatalf("grey placeholder %d: Go agyBoxHasText=true, want false", i)
		}
		_, pipeDig, pipeHas := runPipe(t, scr)
		if pipeDig != goDig || pipeHas {
			t.Fatalf("grey placeholder %d: pipe=(%q, has=%v), want (%q, false)", i, pipeDig, pipeHas, goDig)
		}
	}
	sameWordsDrafts := []string{
		ctxDiv14 + "\n> \x1b[0mType your message or @path/to/file\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> \x1b[38:2::255:255:255mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
		ctxDiv14 + "\n> Type your message or @path/to/file\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n",
	}
	for i, scr := range sameWordsDrafts {
		goDig, ok := agyBoxDigest([]byte(scr))
		if !ok || goDig == emptyDig {
			t.Fatalf("P1-1 draft %d: goDig=%q ok=%v collided with emptyDig=%q", i, goDig, ok, emptyDig)
		}
		box, _ := agyBox([]byte(scr))
		if !agyBoxHasText(box) {
			t.Fatalf("P1-1 draft %d: Go agyBoxHasText=false, want true", i)
		}
		_, pipeDig, pipeHas := runPipe(t, scr)
		if pipeDig != goDig || !pipeHas {
			t.Fatalf("P1-1 draft %d: pipe=(%q, has=%v), want (%q, true)", i, pipeDig, pipeHas, goDig)
		}
	}

	// P1-3: Trailing standalone SGR-only line (\n\x1b[0m) MUST NOT cause line-count
	// drift or fallback to plain-text placeholder prefix matching!
	sgrDriftDraft := ctxDiv14 + "\n> Type your message or @path/to/file\n" + rule + "\n\x1b[0m"
	if err := agyIdleInputColor(sgrDriftDraft); !errors.Is(err, errDraft) {
		t.Fatalf("P1-3 sgrDriftDraft: agyIdleInputColor = %v, want errDraft", err)
	}
	if d, ok := agyDraftText(sgrDriftDraft); !ok || d != "Type your message or @path/to/file" {
		t.Fatalf("P1-3 sgrDriftDraft: agyDraftText = (%q, %v), want literal text", d, ok)
	}

	// P1-2: Multi-line draft containing indented OR column-0 pasted horizontal rules
	// must NOT truncate the lower half of the draft.
	pastedRuleA := strings.Join([]string{
		rule,
		"> first",
		"  " + strings.Repeat("─", 24),
		"  second",
		rule,
		"? for shortcuts   auto · Gemini 4 Neon · high",
	}, "\n")
	pastedRuleB := strings.Replace(pastedRuleA, "  second", "  second edited", 1)
	dA, okA := agyBoxDigest([]byte(pastedRuleA))
	dB, okB := agyBoxDigest([]byte(pastedRuleB))
	if !okA || !okB || dA == dB {
		t.Fatalf("P1-2 indented rule: dA=(%q,%v) dB=(%q,%v) must both match and differ", dA, okA, dB, okB)
	}
	_, pipeDA, _ := runPipe(t, pastedRuleA)
	_, pipeDB, _ := runPipe(t, pastedRuleB)
	if pipeDA != dA || pipeDB != dB {
		t.Fatalf("P1-2 indented rule pipe mismatch: (%q,%q) vs (%q,%q)", pipeDA, pipeDB, dA, dB)
	}

	col0PastedA := strings.Join([]string{
		rule,
		"> first",
		strings.Repeat("─", 24),
		"second",
		rule,
		"? for shortcuts   auto · Gemini 4 Neon · high",
	}, "\n")
	col0PastedB := strings.Replace(col0PastedA, "\nsecond\n", "\nsecond edited\n", 1)
	cA, okCA := agyBoxDigest([]byte(col0PastedA))
	cB, okCB := agyBoxDigest([]byte(col0PastedB))
	if !okCA || !okCB || cA == cB {
		t.Fatalf("P1-2 col-0 pasted rule: cA=(%q,%v) cB=(%q,%v) must both match and differ", cA, okCA, cB, okCB)
	}
	_, pipeCA, _ := runPipe(t, col0PastedA)
	_, pipeCB, _ := runPipe(t, col0PastedB)
	if pipeCA != cA || pipeCB != cB {
		t.Fatalf("P1-2 col-0 pasted rule pipe mismatch: (%q,%q) vs (%q,%q)", pipeCA, pipeCB, cA, cB)
	}

	// P2-3: Picker with "↑/↓ Navigate · Enter Select · Esc Back" MUST classify as
	// errAgyPicker (never preempted by agyAsking as errAgyAsks).
	modelPicker := strings.Join([]string{
		"Choose a model",
		"> Gemini 4 Neon (High)",
		"  Gemini 4 Flash (Medium)",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if err := agyIdleInputColor(modelPicker); !errors.Is(err, errAgyPicker) {
		t.Fatalf("P2-3 modelPicker: agyIdleInputColor = %v, want errAgyPicker", err)
	}
	if agyScreenAsks(modelPicker) {
		t.Fatalf("P2-3 modelPicker: agyScreenAsks = true, want false")
	}
	tasksPicker := strings.Join([]string{
		"Background Tasks",
		"> 1. pnpm test  running",
		"  2. go test    done",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if err := agyIdleInputColor(tasksPicker); !errors.Is(err, errAgyPicker) {
		t.Fatalf("P2-3 tasksPicker: agyIdleInputColor = %v, want errAgyPicker", err)
	}

	// P2-5: 65-line draft box (> old 60-line limit, <= 88-line limit) works identically
	// in both Go and POSIX awk.
	tallLines := []string{ctxDiv14, "> line 1"}
	for i := 2; i <= 65; i++ {
		tallLines = append(tallLines, "  draft continuation line")
	}
	tallLines = append(tallLines, rule, "? for shortcuts   auto · Gemini 4 Neon · high")
	tallScr := strings.Join(tallLines, "\n")
	tallGo, okTall := agyBoxDigest([]byte(tallScr))
	if !okTall {
		t.Fatalf("P2-5 tall 65-line box: Go agyBoxDigest ok=false, want true")
	}
	_, tallPipe, tallHas := runPipe(t, tallScr)
	if tallPipe != tallGo || !tallHas {
		t.Fatalf("P2-5 tall 65-line box: pipe=(%q, has=%v), want (%q, true)", tallPipe, tallHas, tallGo)
	}
}

func TestAgyRenameSessionNamePersistence(t *testing.T) {
	var cs convoStates
	sess := &term.Session{ID: "sess-1", OwnerID: 7, HostID: 99}
	sid := "11111111-2222-4333-8444-555555555555"

	// 1. Named session persists by (owner, host, sid) across re-locates.
	cs.setAgySessionName(sess, "w1:p1", sid, "  Sprint-Review\x1b[0m  ")
	if got := cs.getAgySessionName(sess, "w1:p1", sid); got != "Sprint-Review[0m" && got != "Sprint-Review" {
		// sanitizeClaudeSessionName strips control chars (ESC); verify non-empty and trimmed.
		t.Fatalf("unexpected sanitized name: %q", got)
	}
	cs.setAgySessionName(sess, "w1:p1", sid, "  Release-Prep  ")
	if got := cs.getAgySessionName(sess, "w1:p9", sid); got != "Release-Prep" {
		t.Fatalf("getAgySessionName by sid = %q, want Release-Prep", got)
	}

	// 2. Fresh session without UUID (convoNoSession) persists by pane and migrates once UUID appears.
	cs.setAgySessionName(sess, "w1:p2", convoNoSession, "Fresh-Task")
	if got := cs.getAgySessionName(sess, "w1:p2", convoNoSession); got != "Fresh-Task" {
		t.Fatalf("getAgySessionName fresh = %q, want Fresh-Task", got)
	}
	sid2 := "22222222-3333-4444-8555-666666666666"
	if got := cs.getAgySessionName(sess, "w1:p2", sid2); got != "Fresh-Task" {
		t.Fatalf("getAgySessionName migrated = %q, want Fresh-Task", got)
	}
	// After migration, pane key was cleared so a /clear on that pane does not leak the old name.
	if got := cs.getAgySessionName(sess, "w1:p2", convoNoSession); got != "" {
		t.Fatalf("pane key should be cleared after migration, got %q", got)
	}

	// 3. /clear clears unmigrated pane name.
	cs.setAgySessionName(sess, "w1:p3", convoNoSession, "Temp-Name")
	cs.clearAgyPaneSessionName(sess, "w1:p3")
	if got := cs.getAgySessionName(sess, "w1:p3", convoNoSession); got != "" {
		t.Fatalf("after clearAgyPaneSessionName = %q, want empty", got)
	}
}

// TestAgyPhase1GeometricLocatorAndParity verifies 18 adversarial cases across
// Go web (agyBoxWithCols) and POSIX LC_ALL=C awk (agyBoxPipe with pcols),
// covering DingTalk ActiveItemsModel live bug, multi-line ActiveItemsModel +
// scroll hints, ctx-first bottom dividers, halloween themed dividers, history
// userPromptSeparator across W=48/60/62/100, ToolConfirmationModel.ExpandedView,
// SuggestionModel autocomplete menus, and three-state chevrons (>, !, :).
func TestAgyPhase1GeometricLocatorAndParity(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	runPipe := func(t *testing.T, scr string, cols int) (out []byte, digest string, hasText bool) {
		t.Helper()
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Env = append(os.Environ(), "pcols="+strconv.Itoa(cols))
		cmd.Stdin = strings.NewReader(scr)
		var err error
		out, err = cmd.Output()
		if err != nil {
			t.Fatalf("agyBoxPipe(cols=%d) failed: %v", cols, err)
		}
		if len(out) == 0 {
			return nil, "", false
		}
		sum := sha256.Sum256(out)
		digest = hex.EncodeToString(sum[:])
		hasCmd := exec.Command("sh", "-c", agyBoxHasTextPipe)
		hasCmd.Stdin = strings.NewReader(string(out))
		hasText = hasCmd.Run() == nil
		return out, digest, hasText
	}

	r100 := strings.Repeat("─", 100)
	r60 := strings.Repeat("─", 60)
	r58 := strings.Repeat("─", 58)
	r48 := strings.Repeat("─", 48)
	r46 := strings.Repeat("─", 46)

	// Helper to pad a context or themed divider to exact column width.
	padDiv := func(left, mid string, total int) string {
		// count runes in left+mid (all 1-col in our fixtures)
		used := len([]rune(left)) + len([]rune(mid))
		return left + mid + strings.Repeat("─", total-used)
	}

	cases := []struct {
		name        string
		scr         string
		cols        int
		wantOK      bool
		wantHasText bool
		wantChev    byte
		wantErr     error
		wantDraft   string
		wantBlocker string
	}{
		{
			name: "01_dingtalk_live_active_items_agent_duration",
			scr: strings.Join([]string{
				"● Investigating Wave 3 diff...",
				r100,
				">",
				r100,
				"  ● Agent(research: Adversarial Wave 3 Diff Reviewer) · Gemini 4 Carbon  Running command · 12m11s",
				r100,
				"auto · Gemini 4 Neon · xhigh",
			}, "\n"),
			cols:        100,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "02_active_items_multiline_with_scroll_hints",
			scr: strings.Join([]string{
				r100,
				"> \x1b[90mAsk anything...\x1b[0m",
				r100,
				"  ↑ 2 more",
				"  ● Agent(research: Audit A) · Gemini 4 Carbon  Reading files · 4m05s",
				"  ● Bash(go test ./...)  Running · 1m12s",
				"  ↓ 3 more",
				r100,
				"esc to cancel                                              auto · Gemini 4 Neon · xhigh",
			}, "\n"),
			cols:        100,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "03_two_shift_alert_card_plus_active_items",
			scr: strings.Join([]string{
				r100,
				"> ",
				r100,
				"  ● Agent(research: Worker 1) · Gemini 4 Carbon  Thinking · 2m01s",
				r100,
				"  ⚑ 1 needs you · Alt+[ agents",
				r100,
				"auto · Gemini 4 Neon · xhigh",
			}, "\n"),
			cols:        100,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "04_bottom_ctx_first_0_percent",
			scr: strings.Join([]string{
				r48,
				"> ",
				padDiv("────", " ctx 0% ", 48),
				"? for shortcuts   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "05_bottom_ctx_first_42_percent_with_tokens",
			scr: strings.Join([]string{
				r48,
				"> ",
				padDiv("────", " ctx 42% · 84k/200k ", 48),
				"? for shortcuts   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "06_halloween_themed_dividers",
			scr: strings.Join([]string{
				padDiv("──────────────────", " /^v^\\ ", 48),
				"> ",
				padDiv("──────────────────", " /^v^\\ ", 48),
				"? for shortcuts   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "07_history_separators_only_cols_48",
			scr: strings.Join([]string{
				r46,
				"> old prompt 1",
				"● Answer 1",
				r46,
				"> old prompt 2",
				"● Answer 2",
			}, "\n"),
			cols:        48,
			wantOK:      false,
			wantErr:     errScreen,
			wantBlocker: "no_input",
		},
		{
			name: "08_history_separators_only_cols_60",
			scr: strings.Join([]string{
				r58,
				"> old prompt 1",
				r58,
				"esc to cancel   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        60,
			wantOK:      false,
			wantErr:     errScreen,
			wantBlocker: "no_input",
		},
		{
			name: "09_real_prompt_at_exact_cols_60",
			scr: strings.Join([]string{
				r58,
				"> old prompt in history",
				r60,
				"> ",
				r60,
				"? for shortcuts   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        60,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '>',
			wantErr:     nil,
			wantBlocker: "",
		},
		{
			name: "10_history_separators_only_cols_62",
			scr: strings.Join([]string{
				r60,
				"> old prompt 1",
				r60,
				"esc to cancel   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        62,
			wantOK:      false,
			wantErr:     errScreen,
			wantBlocker: "no_input",
		},
		{
			name: "11_history_separators_only_cols_100",
			scr: strings.Join([]string{
				r60,
				"> old prompt 1",
				r60,
				"esc to cancel   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        100,
			wantOK:      false,
			wantErr:     errScreen,
			wantBlocker: "no_input",
		},
		{
			name: "12_tool_confirmation_expanded_view",
			scr: strings.Join([]string{
				r60,
				"  Full Command",
				r60,
				"> rm -rf /tmp/foo",
				"  pgup/pgdn scroll Full Command · enter confirm · esc back",
			}, "\n"),
			cols:        60,
			wantOK:      false,
			wantErr:     errAgyAsks,
			wantBlocker: "agent_waiting",
		},
		{
			name: "13_autocomplete_slash_mo",
			scr: strings.Join([]string{
				r60,
				"> /mo",
				r60,
				"  > /model         Switch active model",
				"    /mode          Change execution mode",
				"  ↑/↓ Navigate · enter Select · tab Complete",
				"  esc to cancel",
			}, "\n"),
			cols:        60,
			wantOK:      true,
			wantHasText: true,
			wantChev:    '>',
			wantErr:     errDraft,
			wantDraft:   "/mo",
			wantBlocker: "draft",
		},
		{
			name: "14_autocomplete_at_file",
			scr: strings.Join([]string{
				r60,
				"> @src/main.go",
				r60,
				"  > src/main.go",
				"    src/main_test.go",
				"  ↑/↓ Navigate · enter Select · tab Complete",
				"  esc to cancel",
			}, "\n"),
			cols:        60,
			wantOK:      true,
			wantHasText: true,
			wantChev:    '>',
			wantErr:     errDraft,
			wantDraft:   "@src/main.go",
			wantBlocker: "draft",
		},
		{
			name: "15_autocomplete_footer_rejected_when_box_empty",
			scr: strings.Join([]string{
				r60,
				"> \x1b[90mAsk anything...\x1b[0m",
				r60,
				"  > /model",
				"  ↑/↓ Navigate · enter Select · tab Complete",
			}, "\n"),
			cols:        60,
			wantOK:      false,
			wantErr:     errAgyAsks,
			wantBlocker: "agent_waiting",
		},
		{
			name: "16_empty_bang_bash_mode_prompt",
			scr: strings.Join([]string{
				r48,
				"! ",
				r48,
				"bash mode   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: false,
			wantChev:    '!',
			wantErr:     errAgyModePrompt,
			wantBlocker: "",
		},
		{
			name: "17_empty_colon_search_mode_prompt",
			scr: strings.Join([]string{
				r48,
				": ",
				r48,
				"reverse-i-search   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: false,
			wantChev:    ':',
			wantErr:     errAgyModePrompt,
			wantBlocker: "",
		},
		{
			name: "18_non_empty_bang_bash_draft_and_compaction_cancelled_aux",
			scr: strings.Join([]string{
				r48,
				"  ⎿ Compaction cancelled",
				"! ls -la",
				r48,
				"bash mode   auto · Gemini 4 Neon · high",
			}, "\n"),
			cols:        48,
			wantOK:      true,
			wantHasText: true,
			wantChev:    '!',
			wantErr:     errDraft,
			wantDraft:   "! ls -la",
			wantBlocker: "draft",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			box, ok := agyBoxWithCols([]byte(tc.scr), tc.cols)
			if ok != tc.wantOK {
				t.Fatalf("agyBoxWithCols ok=%v, want %v (box=%q)", ok, tc.wantOK, box)
			}
			goDig, okDig := agyBoxDigestWithCols([]byte(tc.scr), tc.cols)
			if okDig != tc.wantOK {
				t.Fatalf("agyBoxDigestWithCols ok=%v, want %v", okDig, tc.wantOK)
			}
			pipeOut, pipeDig, pipeHas := runPipe(t, tc.scr, tc.cols)
			if (len(pipeOut) > 0) != tc.wantOK {
				t.Fatalf("agyBoxPipe matched=%v, want %v (out=%q)", len(pipeOut) > 0, tc.wantOK, string(pipeOut))
			}
			if tc.wantOK {
				if pipeDig != goDig {
					t.Fatalf("digest mismatch: pipe=%s go=%s\npipe=%q\ngo=%q", pipeDig, goDig, string(pipeOut), strings.Join(box, "\n")+"\n")
				}
				if gotHas := agyBoxHasText(box); gotHas != tc.wantHasText {
					t.Fatalf("agyBoxHasText=%v, want %v (box=%q)", gotHas, tc.wantHasText, box)
				}
				if pipeHas != tc.wantHasText {
					t.Fatalf("agyBoxHasTextPipe=%v, want %v", pipeHas, tc.wantHasText)
				}
				if gotChev := agyBoxChevron(box); gotChev != tc.wantChev {
					t.Fatalf("agyBoxChevron=%q, want %q", gotChev, tc.wantChev)
				}
			}
			gotErr := agyIdleInputColorWithCols(tc.scr, tc.cols)
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("agyIdleInputColorWithCols = %v, want %v", gotErr, tc.wantErr)
			}
			sb := inspectScreenBlockerWithCols("agy", tc.scr, false, tc.cols)
			if sb.Code != tc.wantBlocker {
				t.Fatalf("inspectScreenBlockerWithCols = %+v, want code=%q", sb, tc.wantBlocker)
			}
			if tc.wantDraft != "" && (sb.Draft != tc.wantDraft || sb.Digest != goDig) {
				t.Fatalf("inspectScreenBlockerWithCols draft=(%q,%q), want (%q,%q)", sb.Draft, sb.Digest, tc.wantDraft, goDig)
			}
		})
	}

	// Verify bottom ctx-first 0% -> 15% tick yields identical digest on both Go and awk!
	ctx0 := r48 + "\n> \n" + padDiv("────", " ctx 0% ", 48) + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	ctx15 := r48 + "\n> \n" + padDiv("────", " ctx 15% · 30k/200k ", 48) + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	d0, ok0 := agyBoxDigestWithCols([]byte(ctx0), 48)
	d15, ok15 := agyBoxDigestWithCols([]byte(ctx15), 48)
	_, pd0, _ := runPipe(t, ctx0, 48)
	_, pd15, _ := runPipe(t, ctx15, 48)
	if !ok0 || !ok15 || d0 != d15 || pd0 != d0 || pd15 != d15 {
		t.Fatalf("bottom ctx tick digest mismatch: go=(%s,%s) pipe=(%s,%s)", d0, d15, pd0, pd15)
	}

	// P0-3: ASCII-only whitespace parity — non-grey NBSP (\u00A0) and CJK space (\u3000)
	// MUST be treated as non-empty text with identical SHA-256 across web Go and awk!
	for _, tc := range []struct {
		name string
		scr  string
	}{
		{
			name: "nbsp_single_line",
			scr:  r48 + "\n> \u00a0\n" + r48 + "\n? for shortcuts",
		},
		{
			name: "nbsp_and_cjk_space_multiline",
			scr:  r48 + "\n> line 1\n\u00a0\n\u3000\n" + r48 + "\n? for shortcuts",
		},
	} {
		t.Run("p0_3_"+tc.name, func(t *testing.T) {
			box, ok := agyBoxWithCols([]byte(tc.scr), 48)
			if !ok || !agyBoxHasText(box) {
				t.Fatalf("expected boxed hasText=true, got ok=%v box=%q", ok, box)
			}
			goDig, _ := agyBoxDigestWithCols([]byte(tc.scr), 48)
			pipeOut, pipeDig, pipeHas := runPipe(t, tc.scr, 48)
			if pipeDig != goDig || !pipeHas {
				t.Fatalf("NBSP parity mismatch: go=(%s,true) pipe=(%s,%v) out=%q", goDig, pipeDig, pipeHas, string(pipeOut))
			}
			if err := agyIdleInputColorWithCols(tc.scr, 48); !errors.Is(err, errDraft) {
				t.Fatalf("agyIdleInputColorWithCols = %v, want errDraft", err)
			}
		})
	}

	// P1-4: 100-col BMP East-Asian Wide ("── 上下文 12% ──") & BMP Emoji ("── ✨ ctx 5% ──")
	// themed dividers at paneCols=100 must match across web Go and awk!
	cjkDiv100 := "── 上下文 12% " + strings.Repeat("─", 86)    // 2 + 1 + 6 + 5 + 86 = 100
	emojiDiv100 := "── ✨ ctx 5% " + strings.Repeat("─", 87) // 2 + 1 + 2 + 8 + 87 = 100
	for _, tc := range []struct {
		name string
		div  string
	}{
		{"cjk_100", cjkDiv100},
		{"bmp_emoji_100", emojiDiv100},
	} {
		t.Run("p1_4_"+tc.name, func(t *testing.T) {
			if w, _, ok := agyDividerMetrics(tc.div); !ok || w != 100 {
				t.Fatalf("agyDividerMetrics(%q) = (w=%d, ok=%v), want (100, true)", tc.div, w, ok)
			}
			scr := tc.div + "\n> \n" + r100 + "\n? for shortcuts\n"
			goDig, ok := agyBoxDigestWithCols([]byte(scr), 100)
			if !ok {
				t.Fatalf("agyBoxDigestWithCols failed for %s", tc.name)
			}
			pipeOut, pipeDig, pipeHas := runPipe(t, scr, 100)
			if pipeDig != goDig || pipeHas {
				t.Fatalf("100-col divider parity mismatch: go=%s pipe=(%s,%v) out=%q", goDig, pipeDig, pipeHas, string(pipeOut))
			}
		})
	}

	// P0-5: agyInputText and agyTypedWhole MUST return false on "!" Bash mode and ":" search mode.
	bangCmdScr := r48 + "\n! rm -rf /tmp/foo\n" + r48 + "\nbash mode\n"
	if got, ok := agyInputText(bangCmdScr); ok || got != "" {
		t.Fatalf("agyInputText on ! Bash mode = (%q, %v), want (\"\", false)", got, ok)
	}
	if agyTypedWhole(bangCmdScr, "rm -rf /tmp/foo") {
		t.Fatalf("agyTypedWhole must return false on ! Bash mode")
	}
	colonCmdScr := r48 + "\n: rm -rf /tmp/foo\n" + r48 + "\nreverse-i-search\n"
	if got, ok := agyInputText(colonCmdScr); ok || got != "" {
		t.Fatalf("agyInputText on : search mode = (%q, %v), want (\"\", false)", got, ok)
	}
	if agyTypedWhole(colonCmdScr, "rm -rf /tmp/foo") {
		t.Fatalf("agyTypedWhole must return false on : search mode")
	}

	// P0-2: Narrower real prompt box below an older wider divider (when paneCols=0)
	// must NOT let the footer scan skip past column-0 ">" to match the older wider rule.
	narrowBelowWide := strings.Join([]string{
		r100,
		"> old prompt in wider window",
		r100,
		"● response",
		r48,
		"> ",
		r48,
		"? for shortcuts",
	}, "\n")
	if _, ok := agyBoxWithCols([]byte(narrowBelowWide), 0); ok {
		t.Fatalf("footer scan must abort on col-0 chevron rather than matching stale wider divider")
	}
	if out, _, _ := runPipe(t, narrowBelowWide, 0); len(out) != 0 {
		t.Fatalf("agyBoxPipe footer scan must abort on col-0 chevron, got %q", string(out))
	}

	// P2-1: >=120-line capture with trailing newlines has identical winStart across Go and awk;
	// plain-text agyBoxBounds rejects SuggestionModel autocomplete on placeholder text.
	var tallLines []string
	tallLines = append(tallLines, r100, "old wide history line")
	for i := 0; i < 119; i++ {
		tallLines = append(tallLines, "scrollback line "+strconv.Itoa(i))
	}
	tallLines = append(tallLines, r48, "> ", r48, "? for shortcuts")
	tallScr := strings.Join(tallLines, "\n") + "\n\n\n"
	goTallDig, okTall := agyBoxDigestWithCols([]byte(tallScr), 0)
	pipeTallOut, pipeTallDig, _ := runPipe(t, tallScr, 0)
	if !okTall || pipeTallDig != goTallDig {
		t.Fatalf("trailing-newline >=120-line parity mismatch: go=(%s,%v) pipe=(%s,%q)", goTallDig, okTall, pipeTallDig, string(pipeTallOut))
	}
	plainPlaceholderAuto := []string{
		r60,
		"> Ask anything...",
		r60,
		"  > /model",
		"  ↑/↓ Navigate · enter Select · tab Complete",
	}
	if _, _, ok := agyBoxBounds(plainPlaceholderAuto); ok {
		t.Fatalf("plain-text agyBoxBounds must treat known placeholder as empty for tab-complete exception")
	}

	// P0-2: unwrapAgyScreenCols and herdrPaneColsSh (process-info PTY TIOCGWINSZ/stty
	// first, never using pane layout rect.width; fallback to pane get "cols", else 0).
	rawWithHdr := []byte("CORRAL_PCOLS=104\n" + r48 + "\n> \n" + r48 + "\n")
	cleanBytes, parsedCols := unwrapAgyScreenCols(rawWithHdr)
	if parsedCols != 104 || strings.HasPrefix(string(cleanBytes), "CORRAL_PCOLS=") {
		t.Fatalf("unwrapAgyScreenCols = (%q, %d), want stripped header and cols=104", string(cleanBytes), parsedCols)
	}
	spawnPTY := func(cols int) int {
		t.Helper()
		py := `
import fcntl, os, pty, signal, struct, sys, termios, time
cols = int(sys.argv[1])
m, s = pty.openpty()
fcntl.ioctl(s, termios.TIOCSWINSZ, struct.pack("HHHH", 40, cols, 0, 0))
pid = os.fork()
if pid == 0:
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
os.close(3)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGKILL), sys.exit(0)))
while True:
    time.sleep(10)
`
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("python3", "-c", py, strconv.Itoa(cols))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.ExtraFiles = []*os.File{pw}
		if err := cmd.Start(); err != nil {
			_ = pr.Close()
			_ = pw.Close()
			t.Fatalf("start pty helper: %v", err)
		}
		_ = pw.Close()
		pgid := cmd.Process.Pid
		t.Cleanup(func() {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			_ = cmd.Wait()
		})
		buf := make([]byte, 32)
		n, err := pr.Read(buf)
		_ = pr.Close()
		if err != nil {
			t.Fatalf("read pty pid: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
		if err != nil || pid <= 0 {
			t.Fatalf("bad pty pid %q: %v", string(buf[:n]), err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		return pid
	}
	pid150 := spawnPTY(150)
	pid94 := spawnPTY(94)

	dir := t.TempDir()
	fakeHerdr := filepath.Join(dir, "herdr")
	// Fake herdr supporting:
	// - p1: process-info with reversed key order (foreground_processes before shell_pid), real 150-col PTY; layout lies with 151
	// - p2: process-info with shell_pid=0, foreground_processes[0].pid real 94-col PTY; layout lies with 56
	// - p3: process-info fails -> falls back to pane get "cols": 84
	// - p4: both fail/empty -> returns 0 (never falls back to layout 149)
	herdrBinScript := "#!/bin/sh\n" +
		`sub=$2; pane=$4` + "\n" +
		`[ "$sub" = "get" ] && pane=$3` + "\n" +
		`if [ "$sub" = "layout" ]; then` + "\n" +
		`  printf '{"ok":true,"result":{"type":"pane_layout","layout":{"panes":[{"pane_id":"p1","rect":{"width":151}},{"pane_id":"p2","rect":{"width":56}},{"pane_id":"p4","rect":{"width":149}}]}}}'` + "\n" +
		`  exit 0` + "\n" +
		`fi` + "\n" +
		`if [ "$sub" = "process-info" ]; then` + "\n" +
		`  case $pane in` + "\n" +
		`    p1) printf '{"ok":true,"result":{"process_info":{"foreground_processes":[{"name":"agy","pid":` + strconv.Itoa(pid94) + `}],"pane_id":"p1","shell_pid":` + strconv.Itoa(pid150) + `}}}' ;;` + "\n" +
		`    p2) printf '{"ok":true,"result":{"process_info":{"pane_id":"p2","shell_pid":0,"foreground_processes":[{"name":"agy","pid":` + strconv.Itoa(pid94) + `}]}}}' ;;` + "\n" +
		`    *) exit 1 ;;` + "\n" +
		`  esac` + "\n" +
		`  exit 0` + "\n" +
		`fi` + "\n" +
		`if [ "$sub" = "get" ]; then` + "\n" +
		`  case $pane in` + "\n" +
		`    p3) printf '{"pane":{"pane_id":"p3","cols":84}}' ;;` + "\n" +
		`    *) printf '{"pane":{"pane_id":"p4"}}' ;;` + "\n" +
		`  esac` + "\n" +
		`  exit 0` + "\n" +
		`fi` + "\n" +
		`exit 1` + "\n"
	if err := os.WriteFile(fakeHerdr, []byte(herdrBinScript), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		pane string
		cols string
	}{
		{"p1", "150"},
		{"p2", "94"},
		{"p3", "84"},
		{"p4", "0"},
	} {
		shCmd := "sock=/tmp/x.sock; p=" + want.pane + "\n" + herdrPaneColsSh(`"$p"`, "got") + "\nprintf '%s' \"$got\"\n"
		c := exec.Command("sh", "-c", shCmd)
		c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, err := c.Output()
		if err != nil || string(out) != want.cols {
			t.Fatalf("herdrPaneColsSh(%s) = (%q, %v), want %q", want.pane, string(out), err, want.cols)
		}
	}
}

// TestAgyRealHerdrCapturesPTYColsRegression locks in real captured herdr agy
// screens where pane.layout rect.width differed from kernel PTY TIOCGWINSZ:
//   - default/w46:p1: rect.width=151 vs real PTY=150 (with 60-col history divider & ">" without trailing space)
//   - 3/w3Y:p5: rect.width=56 vs real PTY=94 (with 58-col history divider)
//   - corral-ihainan-3/w5:p7: rect.width=149 vs real PTY=44 (with 41-col history divider)
func TestAgyRealHerdrCapturesPTYColsRegression(t *testing.T) {
	runPipe := func(t *testing.T, scr string, paneCols int) (out []byte, digest string, hasText bool) {
		t.Helper()
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Env = append(os.Environ(), "pcols="+strconv.Itoa(paneCols))
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("agyBoxPipe failed: %v", err)
		}
		if len(out) == 0 {
			return nil, "", false
		}
		sum := sha256.Sum256(out)
		digest = hex.EncodeToString(sum[:])
		ht := exec.Command("sh", "-c", agyBoxHasTextPipe)
		ht.Stdin = strings.NewReader(string(out))
		return out, digest, ht.Run() == nil
	}

	captures := []struct {
		name         string
		ptyCols      int
		wrongLayoutW int
		histCols     int
		promptLine   string
	}{
		{
			name:         "default_w46_p1_150",
			ptyCols:      150,
			wrongLayoutW: 151,
			histCols:     60,
			promptLine:   ">", // real capture has no trailing space after '>'
		},
		{
			name:         "session3_w3Y_p5_94",
			ptyCols:      94,
			wrongLayoutW: 56,
			histCols:     58,
			promptLine:   "> ",
		},
		{
			name:         "corral_ihainan_3_w5_p7_44",
			ptyCols:      44,
			wrongLayoutW: 149,
			histCols:     41,
			promptLine:   "> ",
		},
	}

	for _, tc := range captures {
		t.Run(tc.name, func(t *testing.T) {
			rLive := strings.Repeat("─", tc.ptyCols)
			rHist := strings.Repeat("─", tc.histCols)
			scr := strings.Join([]string{
				"● Previous output with history divider",
				rHist,
				"> old message",
				rHist,
				"● Done.",
				rLive,
				tc.promptLine,
				rLive,
				"? for shortcuts   auto · Gemini Neon · high",
			}, "\n") + "\n"

			// 1. With real PTY column width: Go agyBoxWithCols, awk agyBoxPipe,
			// agyIdleInputColorWithCols, and inspectScreenBlockerWithCols all succeed
			// with identical SHA-256 digest.
			box, ok := agyBoxWithCols([]byte(scr), tc.ptyCols)
			if !ok {
				t.Fatalf("agyBoxWithCols(ptyCols=%d) = false, want true", tc.ptyCols)
			}
			if agyBoxHasText(box) {
				t.Fatalf("agyBoxHasText = true, want false (box=%q)", box)
			}
			goDig, okDig := agyBoxDigestWithCols([]byte(scr), tc.ptyCols)
			pipeOut, pipeDig, pipeHas := runPipe(t, scr, tc.ptyCols)
			if !okDig || pipeDig != goDig || pipeHas {
				t.Fatalf("parity mismatch at ptyCols=%d: go=(%s,%v) pipe=(%s,%v) out=%q", tc.ptyCols, goDig, okDig, pipeDig, pipeHas, string(pipeOut))
			}
			if err := agyIdleInputColorWithCols(scr, tc.ptyCols); err != nil {
				t.Fatalf("agyIdleInputColorWithCols(ptyCols=%d) = %v, want nil", tc.ptyCols, err)
			}
			sb := inspectScreenBlockerWithCols("agy", scr, false, tc.ptyCols)
			if sb.Code != "" {
				t.Fatalf("inspectScreenBlockerWithCols(ptyCols=%d) = %+v, want Code=\"\"", tc.ptyCols, sb)
			}

			// 2. Wrong pane.layout rect.width fails (reproducing the production bug).
			if _, okWrong := agyBoxWithCols([]byte(scr), tc.wrongLayoutW); okWrong {
				t.Fatalf("expected wrong layout width %d to fail matching %d-col dividers", tc.wrongLayoutW, tc.ptyCols)
			}
			if wrongOut, _, _ := runPipe(t, scr, tc.wrongLayoutW); len(wrongOut) != 0 {
				t.Fatalf("expected agyBoxPipe with wrong layout width %d to emit empty, got %q", tc.wrongLayoutW, string(wrongOut))
			}

			// 3. Stale history dividers (60 / 58 / 41) are STILL rejected when real PTY cols are supplied.
			histOnly := strings.Join([]string{
				rHist,
				"> stale history prompt",
				rHist,
				"? for shortcuts   auto · Gemini Neon · high",
			}, "\n") + "\n"
			if _, okHist := agyBoxWithCols([]byte(histOnly), tc.ptyCols); okHist {
				t.Fatalf("stale %d-col history divider must be rejected at ptyCols=%d", tc.histCols, tc.ptyCols)
			}
			if histOut, _, _ := runPipe(t, histOnly, tc.ptyCols); len(histOut) != 0 {
				t.Fatalf("agyBoxPipe must reject stale %d-col history divider at ptyCols=%d, got %q", tc.histCols, tc.ptyCols, string(histOut))
			}
			if err := agyIdleInputColorWithCols(histOnly, tc.ptyCols); err == nil {
				t.Fatalf("agyIdleInputColorWithCols must reject stale %d-col history divider at ptyCols=%d", tc.histCols, tc.ptyCols)
			}
			if sbHist := inspectScreenBlockerWithCols("agy", histOnly, false, tc.ptyCols); sbHist.Code != "no_input" {
				t.Fatalf("inspectScreenBlockerWithCols(histOnly, ptyCols=%d) = %+v, want Code=no_input", tc.ptyCols, sbHist)
			}
		})
	}
}

func TestAgyProactiveFeedbackSurveyVirtualBoxAndParity(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk not found")
	}
	runPipe := func(t *testing.T, scr string, cols int) (out []byte, digest string, hasText bool, meta string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Env = append(os.Environ(), "pcols="+strconv.Itoa(cols))
		cmd.Stdin = strings.NewReader(scr)
		var err error
		out, err = cmd.Output()
		if err != nil {
			t.Fatalf("agyBoxPipe failed: %v", err)
		}
		if len(out) > 0 {
			sum := sha256.Sum256(out)
			digest = hex.EncodeToString(sum[:])
			c2 := exec.Command("sh", "-c", agyBoxHasTextPipe)
			c2.Stdin = strings.NewReader(string(out))
			hasText = c2.Run() == nil
			c3 := exec.Command("sh", "-c", agyBoxMetaPipe)
			c3.Stdin = strings.NewReader(string(out))
			if mb, merr := c3.Output(); merr == nil {
				meta = strings.TrimSpace(string(mb))
			}
		}
		return out, digest, hasText, meta
	}

	survey80 := strings.Join([]string{
		"● Done. Updated configuration files.",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"

	survey48Wrapped := strings.Join([]string{
		"● Done. Updated configuration files.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good   [2] Fine",
		"[3] Bad   [0] Skip",
		"",
		"? for shortcuts   plan · Gemini Carbon · high",
	}, "\n") + "\n"

	surveyAcceptEdits := strings.Join([]string{
		"● Done.",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"· 1 background task",
		"● [00:05] worker running",
		"? for shortcuts   accept-edits · Gemini Carbon · high",
	}, "\n") + "\n"

	surveyAfterNumberedList := strings.Join([]string{
		"● Done. Summary:",
		"1. Update docs",
		"2. Add tests",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"

	survey48PTYHardWrap := strings.Join([]string{
		"  SURVEY_ANCHOR_READY_9921",
		"",
		"How's the CLI experience so far? Help us improve",
		":",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n") + "\n"

	survey32NarrowWithNumberedList := strings.Join([]string{
		"● Done. Summary:",
		"  1. First item",
		"How's the CLI experience so",
		"far? Help us improve:",
		"[1] Good  [2] Fine  [3] Bad",
		"[0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n") + "\n"

	survey47WrappedAcceptEdits := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts   accept edits · Gemini Carbon",
		"· high",
	}, "\n") + "\n"

	survey47NarrowAcceptEdits := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   accept edits · Gemini Carbon · high",
	}, "\n") + "\n"

	survey47NarrowAgentBadge := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   ⚑ 1 needs you · alt+[ agents",
	}, "\n") + "\n"

	survey47AltAgentsOnly := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   alt+[ agents",
	}, "\n") + "\n"

	for _, tc := range []struct {
		name     string
		scr      string
		cols     int
		wantMode string
	}{
		{"80col_single_line", survey80, 80, "auto"},
		{"48col_wrapped_two_lines", survey48Wrapped, 48, "plan"},
		{"with_active_items_footer", surveyAcceptEdits, 80, "acceptEdits"},
		{"after_numbered_list_reply", surveyAfterNumberedList, 80, "auto"},
		{"48col_pty_hard_wrap_colon", survey48PTYHardWrap, 48, "auto"},
		{"32col_narrow_wrap_after_numbered_list", survey32NarrowWithNumberedList, 32, "auto"},
		{"47col_wrapped_accept_edits_space", survey47WrappedAcceptEdits, 47, "acceptEdits"},
		{"47col_narrow_accept_edits_space", survey47NarrowAcceptEdits, 47, "acceptEdits"},
		{"47col_narrow_agent_badge", survey47NarrowAgentBadge, 47, "default"},
		{"47col_alt_agents_only", survey47AltAgentsOnly, 47, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if agyScreenAsksWithCols(tc.scr, tc.cols) {
				t.Fatalf("agyScreenAsks = true, want false")
			}
			// Retired virtual '?' box: agyBoxWithCols and agyBoxPipe MUST NOT match surveys.
			if _, ok := agyBoxWithCols([]byte(tc.scr), tc.cols); ok {
				t.Fatalf("agyBoxWithCols = true, want false (virtual '?' box retired)")
			}
			if pipeOut, _, _, _ := runPipe(t, tc.scr, tc.cols); len(pipeOut) != 0 {
				t.Fatalf("agyBoxPipe emitted %q on survey, want empty", string(pipeOut))
			}
			if err := agyIdleInputColorWithCols(tc.scr, tc.cols); errors.Is(err, errAgyModePrompt) {
				t.Fatalf("agyIdleInputColor = errAgyModePrompt, must not treat survey as empty box")
			}
			// Dedicated survey detector & inspectScreenBlocker MUST detect proactive_feedback + 16-hex digest.
			sd, _, _, okSurvey := agyDetectFeedbackSurveyFromRaw([]byte(tc.scr), tc.cols)
			if !okSurvey || !hex16Digest.MatchString(sd) {
				t.Fatalf("agyDetectFeedbackSurveyFromRaw = (%q, %v), want valid 16-hex survey_digest", sd, okSurvey)
			}
			if sb := inspectScreenBlockerWithCols("agy", tc.scr, false, tc.cols); sb.Code != "proactive_feedback" || sb.SurveyDigest != sd || sb.ScreenDigest != sd {
				t.Fatalf("inspectScreenBlocker = %+v, want proactive_feedback with digest %q", sb, sd)
			}
			if gotMode := agyModeOnScreenWithCols(tc.scr, tc.cols); gotMode != tc.wantMode {
				t.Fatalf("agyModeOnScreen = %q, want %q", gotMode, tc.wantMode)
			}
			if _, okIn := agyInputTextWithCols(tc.scr, tc.cols); okIn {
				t.Fatalf("agyInputTextWithCols = true, want false for survey")
			}
		})
	}

	// Survey with "esc to cancel" and/or agent badge MUST be detected as proactive_feedback
	// (while STILL never matching agyBoxWithCols or agyBoxPipe).
	runningWithFeedback := strings.Join([]string{
		"● Running (cd /srv/workspace/app && node scripts/check.mjs) (ctrl+o to expand)",
		"⋮ Running command...",
		"└ Tip: Press ctrl+g to open an external editor for long prompts.",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"esc to cancel                                          auto · Gemini Carbon · high",
	}, "\n") + "\n"

	runningWithAgentBadge := strings.Join([]string{
		"● Running command...",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"esc to cancel      ⚑ 1 needs you · alt+[ agents",
	}, "\n") + "\n"

	for _, tc := range []struct {
		name string
		scr  string
	}{
		{"running_with_esc_to_cancel", runningWithFeedback},
		{"running_with_esc_to_cancel_and_agent_badge", runningWithAgentBadge},
	} {
		t.Run("active_footer_"+tc.name, func(t *testing.T) {
			if _, ok := agyBoxWithCols([]byte(tc.scr), 80); ok {
				t.Fatalf("agyBoxWithCols = true, want false")
			}
			if pipeOut, _, _, _ := runPipe(t, tc.scr, 80); len(pipeOut) != 0 {
				t.Fatalf("agyBoxPipe emitted %q, want empty", string(pipeOut))
			}
			sd, hasWC, _, okSurvey := agyDetectFeedbackSurveyFromRaw([]byte(tc.scr), 80)
			if !okSurvey || !hasWC || !hex16Digest.MatchString(sd) {
				t.Fatalf("agyDetectFeedbackSurveyFromRaw(%s) = (sd=%q, hasWC=%v, ok=%v), want (16-hex, true, true)", tc.name, sd, hasWC, okSurvey)
			}
			if sb := inspectScreenBlocker("agy", tc.scr, false); sb.Code != "proactive_feedback" || sb.SurveyDigest != sd {
				t.Fatalf("inspectScreenBlocker(%s) = %+v, want proactive_feedback", tc.name, sb)
			}
		})
	}

	assistantQuotingSurvey := strings.Join([]string{
		"● How's the CLI experience so far? [1] Good [2] Fine [3] Bad [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"

	assistantIndentedQuote := strings.Join([]string{
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"

	modalBelowSurvey := strings.Join([]string{
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n") + "\n"

	subagentQuotingSurvey := strings.Join([]string{
		"Viewing subagent (research-1)",
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"esc to return · ctrl+o",
	}, "\n") + "\n"

	transcriptQuotingSurvey := strings.Join([]string{
		"transcript · (1–40 of 120 lines)",
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"ctrl+o to return · ↑/↓ scroll",
	}, "\n") + "\n"

	if got := agyTopLevelBlocker(subagentQuotingSurvey); got != "subagent_detail" {
		t.Fatalf("agyTopLevelBlocker(subagentQuotingSurvey) = %q, want subagent_detail", got)
	}

	bareColonPrompt := strings.Join([]string{
		"● Done.",
		":",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n") + "\n"

	for _, tc := range []struct {
		name        string
		scr         string
		wantAsks    bool
		wantBlocker string
	}{
		{"assistant_bullet_quoting_survey", assistantQuotingSurvey, false, "no_input"},
		{"assistant_indented_quoting_survey", assistantIndentedQuote, false, "no_input"},
		{"modal_below_survey", modalBelowSurvey, true, "agent_waiting"},
		{"subagent_view_quoting_survey", subagentQuotingSurvey, false, "subagent_detail"},
		{"transcript_view_quoting_survey", transcriptQuotingSurvey, false, "transcript_view"},
		{"bare_colon_line_not_survey", bareColonPrompt, false, "no_input"},
	} {
		t.Run("negative_"+tc.name, func(t *testing.T) {
			if got := agyScreenAsks(tc.scr); got != tc.wantAsks {
				t.Fatalf("agyScreenAsks = %v, want %v", got, tc.wantAsks)
			}
			if _, ok := agyBoxWithCols([]byte(tc.scr), 80); ok {
				t.Fatalf("agyBoxWithCols = true, want false")
			}
			if _, _, _, okS := agyDetectFeedbackSurveyFromRaw([]byte(tc.scr), 80); okS {
				t.Fatalf("agyDetectFeedbackSurveyFromRaw = true, want false")
			}
			if pipeOut, _, _, _ := runPipe(t, tc.scr, 80); len(pipeOut) != 0 {
				t.Fatalf("agyBoxPipe emitted %q, want empty", string(pipeOut))
			}
			if err := agyIdleInputColor(tc.scr); errors.Is(err, errAgyModePrompt) {
				t.Fatalf("agyIdleInputColor = errAgyModePrompt, must not match survey")
			}
			if sb := inspectScreenBlocker("agy", tc.scr, false); sb.Code != tc.wantBlocker {
				t.Fatalf("inspectScreenBlocker = %+v, want Code=%q", sb, tc.wantBlocker)
			}
		})
	}
}

func wrapAgyWebTextAt(prefix, contIndent, body string, cols int, hard bool) []string {
	firstW := cols - len([]rune(prefix))
	contW := cols - len([]rune(contIndent))
	if firstW < 6 {
		firstW = 6
	}
	if contW < 6 {
		contW = 6
	}
	if hard {
		rs := []rune(body)
		var out []string
		for idx := 0; len(rs) > 0; idx++ {
			w := firstW
			ind := prefix
			if idx > 0 {
				w = contW
				ind = contIndent
			}
			if len(rs) <= w {
				out = append(out, ind+string(rs))
				break
			}
			out = append(out, ind+string(rs[:w]))
			rs = rs[w:]
		}
		return out
	}
	words := strings.Fields(body)
	var out []string
	cur := ""
	for _, w := range words {
		lim := firstW
		ind := prefix
		if len(out) > 0 {
			lim = contW
			ind = contIndent
		}
		if cur == "" {
			cur = w
			continue
		}
		if len([]rune(cur))+1+len([]rune(w)) <= lim {
			cur += " " + w
		} else {
			out = append(out, ind+cur)
			cur = w
		}
	}
	if cur != "" {
		ind := prefix
		if len(out) > 0 {
			ind = contIndent
		}
		out = append(out, ind+cur)
	}
	return out
}

func TestAgyClassfixV3MatrixAwkBudgetAndParity(t *testing.T) {
	// 1. Verify POSIX LC_ALL=C awk regex compliance and < 116 KiB (118,784 B)
	//    expanded SSH command budget across all agy gates on both herdr & tmux.
	for name, pipe := range map[string]string{
		"agyBoxPipe":         agyBoxPipe,
		"agyBoxHasTextPipe":  agyBoxHasTextPipe,
		"agyBoxMetaPipe":     agyBoxMetaPipe,
		"agyScreenGuardPipe": agyScreenGuardPipe,
		"agyQueueDigestPipe": agyQueueDigestPipe,
		"agyTrustPipe":       agyTrustPipe,
	} {
		for _, forbidden := range []string{"(?:", `\s`, `\b`} {
			if strings.Contains(pipe, forbidden) {
				t.Fatalf("%s contains non-POSIX regex token %q", name, forbidden)
			}
		}
	}

	const maxBudget = 118784 // 116 KiB
	dig := strings.Repeat("a", 64)
	dig16 := "0123456789abcdef"
	gates := []struct {
		name string
		gate string
		spec string
		keys []string
	}{
		{"afree", "afree:" + dig, "5", nil},
		{"afree_immediate", "afree:" + dig, "5!", nil},
		{"abox", "abox:" + dig, "keys", []string{"enter"}},
		{"amode_digest", "amode:" + dig, "keys", []string{"shift+tab"}},
		{"asurvey", "asurvey:" + dig16, "keys", []string{"0"}},
		{"atrust_trust", "atrust:" + dig16 + ":trust", "keys", []string{}},
		{"atrust_exit", "atrust:" + dig16 + ":exit", "keys", []string{}},
		{"areplyv2", "areplyv2:" + dig, "keys", []string{"1"}},
		{"astop", "astop", "keys", []string{"esc"}},
		{"aescp", "aescp", "keys", []string{"esc"}},
		{"aescp_digest16", "aescp:" + dig16, "keys", []string{"esc"}},
		{"aescp_digest64", "aescp:" + dig, "keys", []string{"esc"}},
		{"asendnow", "asendnow:" + dig + ":" + dig, "keys", []string{"alt+m"}},
		{"look_digest", "look:" + dig, "keys", []string{"1"}},
	}
	for _, mode := range []string{"herdr", "tmux"} {
		for _, g := range gates {
			cmd := convoGated(g.gate, mode, "sess0", "w1:p1", "/run/herdr.sock", 1234, 5678, "11111111-1111-4111-8111-111111111111", g.spec, g.keys, 40)
			if len(cmd) >= maxBudget {
				t.Fatalf("convoGated(%s, %s) length = %d bytes, must be < %d", mode, g.name, len(cmd), maxBudget)
			}
			t.Logf("convoGated(%s, %s) length = %d bytes (< %d)", mode, g.name, len(cmd), maxBudget)
			if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("convoGated(%s, %s) sh -n syntax failed: %v\n%s", mode, g.name, err, out)
			}
			if g.name == "astop" || strings.HasPrefix(g.name, "aescp") {
				if !strings.Contains(cmd, "strip_sgr") {
					t.Fatalf("convoGated(%s, %s) missing agy awk helper injection", mode, g.name)
				}
			}
		}
	}

	// 2. 36-48, 57, 58, 59, 60, 80, 120 column matrix: Go vs POSIX AWK parity.
	runAwk := func(t *testing.T, scr string, cols int) (boxOut []byte, hasText bool, meta string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", agyBoxPipe)
		cmd.Env = append(os.Environ(), fmt.Sprintf("pcols=%d", cols))
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("agyBoxPipe(cols=%d) failed: %v", cols, err)
		}
		if len(out) == 0 {
			return nil, false, ""
		}
		htCmd := exec.Command("sh", "-c", agyBoxHasTextPipe)
		htCmd.Stdin = bytes.NewReader(out)
		hasText = htCmd.Run() == nil
		mCmd := exec.Command("sh", "-c", agyBoxMetaPipe)
		mCmd.Stdin = bytes.NewReader(out)
		mOut, _ := mCmd.Output()
		return out, hasText, strings.TrimSpace(string(mOut))
	}

	widths := []int{36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 57, 58, 59, 60, 80, 120}
	for _, cols := range widths {
		rule := strings.Repeat("─", cols)
		for _, hard := range []bool{false, true} {
			// Wrapped Interrupted notice.
			intLines := wrapAgyWebTextAt("  ⎿ ", "    ", "Interrupted · What should Antigravity CLI do instead?", cols, hard)
			scrInt := strings.Join(append(append([]string{rule}, intLines...), "> ", rule, "? for shortcuts"), "\n") + "\n"
			infoInt, okInt := agyBoxInspectWithCols([]byte(scrInt), cols)
			awkOut, awkHT, awkMeta := runAwk(t, scrInt, cols)
			if !okInt || string(awkOut) != strings.Join(infoInt.box, "\n")+"\n" || awkHT || agyBoxHasText(infoInt.box) || !strings.HasPrefix(awkMeta, "> ") {
				t.Fatalf("cols=%d hard=%v interrupted parity mismatch: ok=%v awkHT=%v meta=%q", cols, hard, okInt, awkHT, awkMeta)
			}

			// Wrapped Compaction cancelled. notice.
			cmpLines := wrapAgyWebTextAt("  ⎿ ", "    ", "Compaction cancelled. Conversation was not compacted.", cols, hard)
			scrCmp := strings.Join(append(append([]string{rule}, cmpLines...), "> ", rule, "? for shortcuts"), "\n") + "\n"
			infoCmp, okCmp := agyBoxInspectWithCols([]byte(scrCmp), cols)
			awkOut, awkHT, _ = runAwk(t, scrCmp, cols)
			if !okCmp || string(awkOut) != strings.Join(infoCmp.box, "\n")+"\n" || awkHT || agyBoxHasText(infoCmp.box) {
				t.Fatalf("cols=%d hard=%v compaction parity mismatch: ok=%v awkHT=%v", cols, hard, okCmp, awkHT)
			}

			// Expanded attachment + numbered row -> non-empty & complete=false.
			attHdr := wrapAgyWebTextAt("  ▾ 📎 ", "    ", "1 media attached (ctrl+o to collapse)", cols, hard)
			attRow := wrapAgyWebTextAt("    1. ", "      ", "demo.png · image/png · 24 KB", cols, hard)
			attLines := append([]string{rule}, attHdr...)
			attLines = append(attLines, attRow...)
			attLines = append(attLines, "> ", rule, "? for shortcuts")
			scrAtt := strings.Join(attLines, "\n") + "\n"
			infoAtt, okAtt := agyBoxInspectWithCols([]byte(scrAtt), cols)
			awkOut, awkHT, _ = runAwk(t, scrAtt, cols)
			if !okAtt || !infoAtt.hasAttachments || infoAtt.complete || !agyBoxHasText(infoAtt.box) || !awkHT || string(awkOut) != strings.Join(infoAtt.box, "\n")+"\n" {
				t.Fatalf("cols=%d hard=%v expanded attach parity mismatch: ok=%v attach=%v complete=%v awkHT=%v", cols, hard, okAtt, infoAtt.hasAttachments, infoAtt.complete, awkHT)
			}
			if err := agyIdleInputColorWithCols(scrAtt, cols); !errors.Is(err, errDraft) {
				t.Fatalf("cols=%d hard=%v expanded attach idle err = %v, want errDraft", cols, hard, err)
			}
		}

		// Negative: arbitrary 3 indented lines MUST be rejected by both Go & AWK.
		arb := strings.Join([]string{rule, "    foo one", "    bar two", "    baz three", "> ", rule, "? for shortcuts"}, "\n") + "\n"
		if _, ok := agyBoxWithCols([]byte(arb), cols); ok {
			t.Fatalf("cols=%d Go accepted arbitrary indented lines", cols)
		}
		if awkOut, _, _ := runAwk(t, arb, cols); len(awkOut) != 0 {
			t.Fatalf("cols=%d AWK accepted arbitrary indented lines", cols)
		}

		// Negative: numbered attachment row after collapsed ▸ 📎 MUST be rejected.
		badCol := strings.Join([]string{rule, "  ▸ 📎 1 media attached (ctrl+o to expand)", "    1. demo.png · image/png · 24 KB", "> ", rule, "? for shortcuts"}, "\n") + "\n"
		if _, ok := agyBoxWithCols([]byte(badCol), cols); ok {
			t.Fatalf("cols=%d Go accepted numbered row after collapsed attach", cols)
		}
		if awkOut, _, _ := runAwk(t, badCol, cols); len(awkOut) != 0 {
			t.Fatalf("cols=%d AWK accepted numbered row after collapsed attach", cols)
		}
	}

	// 3. Folded ↓ 4 more lines (even styled grey) strips from agyDraftText, sets
	//    complete=false, and makes agyBoxHasText / agyBoxHasTextPipe true.
	r48 := strings.Repeat("─", 48)
	scrFoldDown := strings.Join([]string{
		r48,
		"> first visible line",
		"  \x1b[90m↓ 4 more lines\x1b[0m",
		r48,
		"? for shortcuts",
	}, "\n") + "\n"
	infoFD, okFD := agyBoxInspectWithCols([]byte(scrFoldDown), 48)
	if !okFD || !infoFD.hasFoldedDraft || infoFD.complete || infoFD.visibleDraft != "first visible line" {
		t.Fatalf("folded ↓ inspect = %+v ok=%v", infoFD, okFD)
	}
	if d, okD := agyDraftTextWithCols(scrFoldDown, 48); !okD || d != "first visible line" {
		t.Fatalf("agyDraftText(folded ↓) = (%q, %v), want ('first visible line', true)", d, okD)
	}
	awkOut, awkHT, awkMeta := runAwk(t, scrFoldDown, 48)
	if string(awkOut) != strings.Join(infoFD.box, "\n")+"\n" || !awkHT || awkMeta != "> 8" {
		t.Fatalf("folded ↓ AWK parity: ht=%v meta=%q", awkHT, awkMeta)
	}
	if sb := inspectScreenBlockerWithCols("agy", scrFoldDown, false, 48); sb.Code != "draft" || sb.Complete || !sb.Truncated {
		t.Fatalf("folded ↓ blocker = %+v, want draft with Complete=false Truncated=true", sb)
	}

	// 4. Wrapped 2-line status bar on 36-53 col screens preserves mode, model, and effort.
	for _, cols := range []int{36, 40, 44, 48, 53} {
		r := strings.Repeat("─", cols)
		scrWrappedStatus := strings.Join([]string{
			fmt.Sprintf("CORRAL_PCOLS=%d", cols),
			r,
			"> ",
			r,
			"accept edits · Gemini Carbon",
			"· high",
		}, "\n")
		if got := agyModeOnScreenWithCols(scrWrappedStatus, cols); got != "acceptEdits" {
			t.Fatalf("cols=%d agyModeOnScreen = %q, want acceptEdits", cols, got)
		}
		m, e := agyStatusModelEffort(scrWrappedStatus)
		if m != "Gemini Carbon" || e != "high" {
			t.Fatalf("cols=%d agyStatusModelEffort = (%q, %q), want ('Gemini Carbon', 'high')", cols, m, e)
		}
	}
}

func TestAgyClassfixV3NonToolPanelsTrustAndGopclntabNegatives(t *testing.T) {
	// 1. Trust prompt regex fix (including 36-48 col 2-line soft/hard wraps).
	for _, tc := range []struct {
		name string
		scr  string
	}{
		{"project_single", "Do you trust the contents of this project?\n> 1. Yes, trust folder\n  2. No\n"},
		{"folder_single", "Do you trust the files in this folder?\n> 1. Yes\n  2. No\n"},
		{"project_soft_38", "Do you trust the contents of this\nproject?\n> 1. Yes\n  2. No\n"},
		{"project_hard_36", "Do you trust the contents of this pr\noject?\n> 1. Yes\n  2. No\n"},
		{"trust_folder_btn", "Workspace check\n> 1. Trust folder\n  2. Exit\n"},
	} {
		if sb := inspectScreenBlocker("agy", tc.scr, false); sb.Code != "workspace_trust" {
			t.Fatalf("%s: inspectScreenBlocker = %+v, want workspace_trust", tc.name, sb)
		}
	}

	// 2. Non-tool panels MUST classify as errAgyPicker BEFORE agyChoiceCursorRe.
	nonToolPanels := []struct {
		name string
		scr  string
	}{
		{"LimitOptionsModel_quota", "Quota limit reached\n> 1. Switch model\n  2. Upgrade to keep going\nEsc to close\n"},
		{"LimitOptionsModel_credits", "Out of AI credits\n> 1. Buy credits\n  2. Cancel\n"},
		{"FeedbackModel_cat", "What went wrong? Select a category\n> 1. Incorrect answer\n  2. Slow response\n"},
		{"FeedbackModel_more", "Mind telling us more?\n> 1. Submit\n  2. Skip\n"},
		{"McpAuthModel", "Authenticate MCP server: docs-server\n> 1. Open browser\n  2. Cancel\n"},
		{"SettingsErrorModel", "Could not overwrite the file: /workspace/demo/settings.json\n> 1. Retry\n  2. Cancel\n"},
		{"UnpairPanelModel", "⚠ Unpair remote device?\n> 1. Unpair\n  2. Cancel\n"},
		{"btwModel", "Side answer: go test -p 2\nPress Enter/Esc to dismiss\n"},
		{"esc_cancel_picker", "Select theme\n> 1. Dark\n  2. Light\n↑/↓ Navigate · Enter Select · Esc Cancel\n"},
	}
	for _, tc := range nonToolPanels {
		_, lines := splitAgyScreenLines(tc.scr)
		if err := agyNotBoxedErr(lines); !errors.Is(err, errAgyPicker) {
			t.Fatalf("%s: agyNotBoxedErr = %v, want errAgyPicker", tc.name, err)
		}
		if agyScreenAsks(tc.scr) {
			t.Fatalf("%s: agyScreenAsks = true, want false", tc.name)
		}
		if sb := inspectScreenBlocker("agy", tc.scr, false); sb.Code != "picker" {
			t.Fatalf("%s: inspectScreenBlocker = %+v, want picker", tc.name, sb)
		}
	}

	// 3. SubagentDetailModel -> errAgySubagentView / subagent_view (not approval, not idle box).
	subScr := "Trajectory — research-1 (6 steps)\nRead-only trajectory view\nuse /bots to return\n"
	if agyScreenAsks(subScr) {
		t.Fatalf("subagent view must not trigger agyScreenAsks")
	}
	if sb := inspectScreenBlocker("agy", subScr, false); sb.Code != "subagent_view" {
		t.Fatalf("subagent view blocker = %+v, want subagent_view", sb)
	}

	// 4. Negative tests for remaining .gopclntab view types: must NEVER match as idle ">" box.
	r60 := strings.Repeat("─", 60)
	gopclntabViews := []struct {
		name string
		scr  string
	}{
		{"CodeSearchModel", r60 + "\nSearch files in /workspace/demo\n> query\n  1. main.go\n" + r60 + "\n↑/↓ Navigate · Enter Open · Esc Close\n"},
		{"CommentInputModel", r60 + "\nAdd review comment on line 42\n> looks good\n" + r60 + "\nEnter Save · Esc Cancel\n"},
		{"ArtifactDetailModel", r60 + "\nArtifact: plan.md\n  # Plan\n" + r60 + "\n↑/↓ Scroll · Esc Back\n"},
		{"AuthModel", r60 + "\nAuthentication required\nSign in with Google or run agy login\n" + r60 + "\nEnter Continue · Esc Quit\n"},
		{"VariantsModel", r60 + "\nSelect reasoning variant\n> 1. High\n  2. Medium\n" + r60 + "\n↑/↓ Navigate · Enter Select · Esc Back\n"},
		{"ConversationPickerModel", r60 + "\nResume conversation\n> 1. Fix parser (2m ago)\n  2. Add tests (1h ago)\n" + r60 + "\n↑/↓ Navigate · Enter Resume · Esc Close\n"},
	}
	for _, tc := range gopclntabViews {
		if err := agyIdleInputColorWithCols(tc.scr, 60); err == nil {
			t.Fatalf("%s must NEVER be classified as idle input box", tc.name)
		}
		if _, ok := agyBoxWithCols([]byte(tc.scr), 60); ok {
			t.Fatalf("%s must NEVER match agyBoxWithCols", tc.name)
		}
	}
}

func TestAgyClassfixV3RuneSafeDraftAndPausedQueuedLifecycle(t *testing.T) {
	r48 := strings.Repeat("─", 48)

	// 1. UTF-8 multi-byte rune safety & exact intra-line whitespace preservation (P0-9).
	cjkMsg := "请严格核对多字节中文字符不会被按字节截断并完整匹配到末尾"
	cjkScr := r48 + "\n> " + cjkMsg + "\n" + r48 + "\n? for shortcuts\n"
	if !agyTypedWholeWithCols(cjkScr, cjkMsg, 48) {
		t.Fatalf("agyTypedWhole failed on valid multi-byte UTF-8 message")
	}
	if w, k := agyInInputWithCols(cjkScr, cjkMsg, 48); !w || !k {
		t.Fatalf("agyInInput(UTF-8) = (%v, %v), want (true, true)", w, k)
	}

	// Same 40-char prefix with different tail MUST NOT authorize sentEnter / in_box.
	longPrefix := "0123456789012345678901234567890123456789"
	scrTailA := r48 + "\n> " + longPrefix + " alpha\n" + r48 + "\n? for shortcuts\n"
	if agyTypedWholeWithCols(scrTailA, longPrefix+" beta", 48) {
		t.Fatalf("agyTypedWhole must reject same-prefix different-tail message")
	}

	// Meaningful intra-line spaces MUST NOT be collapsed.
	scrDoubleSpace := r48 + "\n> printf \"a  b\"\n" + r48 + "\n? for shortcuts\n"
	if !agyTypedWholeWithCols(scrDoubleSpace, `printf "a  b"`, 48) {
		t.Fatalf("agyTypedWhole should match exact double-space text")
	}
	if agyTypedWholeWithCols(scrDoubleSpace, `printf "a b"`, 48) {
		t.Fatalf("agyTypedWhole must reject single-space vs double-space mismatch")
	}

	// Folded lines or attachments MUST reject agyTypedWhole (complete=false).
	scrFolded := r48 + "\n  ↑ 2 more lines\n> hello\n" + r48 + "\n? for shortcuts\n"
	if agyTypedWholeWithCols(scrFolded, "hello", 48) {
		t.Fatalf("agyTypedWhole must reject folded box (complete=false)")
	}
	if _, known := agyInInputWithCols(scrFolded, "hello", 48); known {
		t.Fatalf("agyInInput must return known=false on incomplete folded box")
	}

	// 2. Paused & multi-line queued block anchored directly above PromptModel;
	//    historical scrollback ▸ bullets MUST NEVER be ingested (P1-7).
	pausedQueueScr := strings.Join([]string{
		"● Earlier assistant response:",
		"▸ historical bullet one in scrollback",
		"▸ historical bullet two in scrollback",
		"",
		"● Done explaining.",
		"Queued messages are paused",
		"▸ first paused prompt that wraps onto",
		"  a second indented line",
		"▸ second paused prompt",
		r48,
		"> ",
		r48,
		"Press ↑ to edit queued messages",
		"auto · Gemini Carbon · high",
	}, "\n")
	q := agyQueuedOnScreenWithCols(pausedQueueScr, 48)
	if len(q) != 2 {
		t.Fatalf("agyQueuedOnScreenWithCols(paused) = %+v, want 2 items", q)
	}
	if q[0].Text != "first paused prompt that wraps onto a second indented line" || q[1].Text != "second paused prompt" {
		t.Fatalf("agyQueuedOnScreenWithCols(paused) items = %+v", q)
	}

	// Historical ▸ bullets separated by assistant text without active queue block -> empty.
	histOnlyScr := strings.Join([]string{
		"▸ old bullet in scrollback (alt+m to send immediately)",
		"● Assistant finished work.",
		r48,
		"> ",
		r48,
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n")
	if got := agyQueuedOnScreenWithCols(histOnlyScr, 48); len(got) != 0 {
		t.Fatalf("historical scrollback ▸ bullet must not be ingested as queued: %+v", got)
	}

	// 3. SSH agyScreenGuardPipe parity for astop & aescp.
	runGuard := func(scr string) string {
		cmd := exec.Command("sh", "-c", agyScreenGuardPipe)
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("agyScreenGuardPipe failed: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := runGuard("Allow calling this tool?\n> 1. Yes\n"); got != "waiting" {
		t.Fatalf("guard(approval) = %q, want waiting", got)
	}
	if got := runGuard("Quota limit reached\n> 1. Switch\nEsc to close\n"); got != "dialog" {
		t.Fatalf("guard(picker) = %q, want dialog", got)
	}
	if got := runGuard("Trajectory — sub (2 steps)\nRead-only trajectory view\nuse /bots to return\n"); got != "dialog" {
		t.Fatalf("guard(subagent) = %q, want dialog", got)
	}
	if got := runGuard("⠋ Running build...\nesc to cancel   auto · Gemini Carbon · high\n"); got != "running" {
		t.Fatalf("guard(working) = %q, want running", got)
	}
}

func TestAgyRound2TrackBRegressions(t *testing.T) {
	r40 := strings.Repeat("─", 40)

	// --- P0-6: Multi-line drafts fail closed in sentEnter / in_box due to soft-wrap trailing-space ambiguity ---
	t.Run("P0_6_blank_lines_short_lines_indent_and_unknown_cols", func(t *testing.T) {
		blankScr := r40 + "\n> foo\n\n  bar\n" + r40 + "\n? for shortcuts\n"
		for _, cand := range []string{"foobar", "foo bar", "foo\nbar", "foo\n\nbar"} {
			if agyTypedWholeWithCols(blankScr, cand, 40) {
				t.Fatalf("P0-6: multi-line > foo\\n\\n  bar must fail closed for %q", cand)
			}
			if w, k := agyInInputWithCols(blankScr, cand, 40); w || k {
				t.Fatalf("P0-6: agyInInput multi-line > foo\\n\\n  bar (%q) = (%v,%v), want (false,false)", cand, w, k)
			}
		}

		shortNewlineScr := r40 + "\n> foo\n  bar\n" + r40 + "\n? for shortcuts\n"
		for _, cand := range []string{"foobar", "foo bar", "foo\nbar"} {
			if agyTypedWholeWithCols(shortNewlineScr, cand, 40) {
				t.Fatalf("P0-6: multi-line > foo\\n  bar must fail closed for %q", cand)
			}
			if w, k := agyInInputWithCols(shortNewlineScr, cand, 40); w || k {
				t.Fatalf("P0-6: agyInInput multi-line > foo\\n  bar (%q) = (%v,%v), want (false,false)", cand, w, k)
			}
		}

		// Unknown cols (< 12) with multi-line draft MUST fail closed.
		if agyTypedWholeWithCols(shortNewlineScr, "foo\nbar", 0) {
			t.Fatalf("P0-6: multi-line draft with paneCols=0 must fail closed")
		}
		if _, known := agyInInputWithCols(shortNewlineScr, "foo\nbar", 0); known {
			t.Fatalf("P0-6: agyInInput multi-line with paneCols=0 must return known=false")
		}
		if sb := inspectScreenBlockerWithCols("agy", shortNewlineScr, false, 0); sb.Complete {
			t.Fatalf("P0-6: multi-line blocker with paneCols=0 must set Complete=false, got %+v", sb)
		}

		// Extra leading indentation (> foo\n     bar -> 3 user spaces) must fail closed too.
		indentScr := r40 + "\n> foo\n     bar\n" + r40 + "\n? for shortcuts\n"
		for _, cand := range []string{"foo bar", "foo\nbar", "foo\n   bar"} {
			if agyTypedWholeWithCols(indentScr, cand, 40) {
				t.Fatalf("P0-6: multi-line > foo\\n     bar must fail closed for %q", cand)
			}
			if w, k := agyInInputWithCols(indentScr, cand, 40); w || k {
				t.Fatalf("P0-6: agyInInput multi-line > foo\\n     bar (%q) = (%v,%v), want (false,false)", cand, w, k)
			}
		}
		if sb := inspectScreenBlockerWithCols("agy", indentScr, false, 40); sb.Complete {
			t.Fatalf("P0-6: extra-indented draft blocker must set Complete=false, got %+v", sb)
		}

		// P0-6 explicit double-space soft-wrap vs newline regression: 40-col
		// 34*'x' + "  bar" renders identically to 34*'x' + "\nbar".
		x34 := strings.Repeat("x", 34)
		dblSpaceWrapScr := r40 + "\n> " + x34 + "\n  bar\n" + r40 + "\n? for shortcuts\n"
		for _, cand := range []string{x34 + "  bar", x34 + "\nbar", x34 + " bar", x34 + "bar"} {
			if agyTypedWholeWithCols(dblSpaceWrapScr, cand, 40) {
				t.Fatalf("P0-6: 40-col 34*'x'+bar screen must NOT auto-authorize %q", cand)
			}
			if w, k := agyInInputWithCols(dblSpaceWrapScr, cand, 40); w || k {
				t.Fatalf("P0-6: agyInInput 40-col 34*'x'+bar (%q) = (%v,%v), want (false,false)", cand, w, k)
			}
		}

		// Trailing spaces in single-line wantText are invisible on screen -> fail closed.
		singleScr := r40 + "\n> hello\n" + r40 + "\n? for shortcuts\n"
		if !agyTypedWholeWithCols(singleScr, "hello", 40) {
			t.Fatalf("P0-6: exact single-line 'hello' without trailing spaces should match")
		}
		if agyTypedWholeWithCols(singleScr, "hello ", 40) {
			t.Fatalf("P0-6: single-line want with trailing space 'hello ' must fail closed")
		}
		if w, k := agyInInputWithCols(singleScr, "hello ", 40); w || k {
			t.Fatalf("P0-6: agyInInput single-line trailing space = (%v,%v), want (false,false)", w, k)
		}

		// P0-6 Round 2 counterexample: 40-col screen "> abcdefghijklmnopqrstuvwxyz0123456789\n  bar"
		// has wrap-vs-newline ambiguity -> MUST reject ALL THREE in sentEnter / in_box!
		ambigScr := r40 + "\n> abcdefghijklmnopqrstuvwxyz0123456789\n  bar\n" + r40 + "\n? for shortcuts\n"
		for _, cand := range []string{
			"abcdefghijklmnopqrstuvwxyz0123456789bar",
			"abcdefghijklmnopqrstuvwxyz0123456789 bar",
			"abcdefghijklmnopqrstuvwxyz0123456789\nbar",
		} {
			if agyTypedWholeWithCols(ambigScr, cand, 40) {
				t.Fatalf("P0-6: ambiguous 40-col screen must NOT auto-authorize %q", cand)
			}
			if w, k := agyInInputWithCols(ambigScr, cand, 40); w || k {
				t.Fatalf("P0-6: agyInInput on ambiguous 40-col screen (%q) = (%v,%v), want (false,false)", cand, w, k)
			}
		}

		// Soft-wrap and CJK hard-wrap multi-line screens also have wrap-vs-newline ambiguity
		// for sentEnter/in_box (refused for auto-Enter so user confirms manually).
		softWrapScr := r40 + "\n> please fix the failing unit test in\n  behavior check\n" + r40 + "\n? for shortcuts\n"
		if agyTypedWholeWithCols(softWrapScr, "please fix the failing unit test in behavior check", 40) {
			t.Fatalf("P0-6: ambiguous 40-col soft-wrap screen must NOT auto-authorize sentEnter")
		}
		cjk1 := "请严格核对多字节中文字符不会被按字节截断" // 19 CJK = 38 cols
		cjk2 := "并完整匹配到末尾"
		hardWrapScr := r40 + "\n> " + cjk1 + "\n  " + cjk2 + "\n" + r40 + "\n? for shortcuts\n"
		if agyTypedWholeWithCols(hardWrapScr, cjk1+cjk2, 40) {
			t.Fatalf("P0-6: ambiguous 40-col CJK hard-wrap screen must NOT auto-authorize sentEnter")
		}
	})

	// --- Post-paste SSH safety invariants: valid col-0 ">" non-empty box passes, hard safety violations fail closed ---
	t.Run("PostPaste_ssh_safety_invariants", func(t *testing.T) {
		runPostPasteGate := func(scr string, cols int) bool {
			boxCmd := exec.Command("sh", "-c", agyBoxPipe)
			boxCmd.Env = append(os.Environ(), fmt.Sprintf("pcols=%d", cols))
			boxCmd.Stdin = strings.NewReader(scr)
			boxOut, err := boxCmd.Output()
			if err != nil || len(bytes.TrimSpace(boxOut)) == 0 {
				return false
			}
			metaCmd := exec.Command("sh", "-c", agyBoxMetaPipe)
			metaCmd.Stdin = bytes.NewReader(boxOut)
			metaOut, err := metaCmd.Output()
			if err != nil {
				return false
			}
			fields := strings.Fields(string(metaOut))
			if len(fields) == 0 || fields[0] != ">" {
				return false
			}
			htCmd := exec.Command("sh", "-c", agyBoxHasTextPipe)
			htCmd.Stdin = bytes.NewReader(boxOut)
			return htCmd.Run() == nil
		}

		// Valid PromptModel renderings on col-0 ">" MUST pass.
		r24 := strings.Repeat("─", 24)
		r47 := strings.Repeat("─", 47)
		goodCases := []struct {
			name string
			scr  string
			cols int
		}{
			{"short_text", r40 + "\n> hello\n" + r40 + "\n? for shortcuts\n", 40},
			{"collapsed_25_lines", r40 + "\n> [Pasted text #1 +25 lines]\n" + r40 + "\n? for shortcuts\n", 40},
			{"collapsed_1001_chars", r40 + "\n> [Pasted text #2 1001 chars]\n" + r40 + "\n? for shortcuts\n", 40},
			{"future_unknown_chip", r40 + "\n> [25 lines pasted]\n" + r40 + "\n? for shortcuts\n", 40},
			{"folded_up", r40 + "\n  ↑ 7 more lines\n> line 08\n" + r40 + "\n? for shortcuts\n", 40},
			{"folded_down", r40 + "\n> line 01\n  ↓ 3 more lines\n" + r40 + "\n? for shortcuts\n", 40},
			{"attached_media_empty_prompt", r40 + "\n  ▸ 📎 1 media attached\n> \n" + r40 + "\n? for shortcuts\n", 40},
			{"tab_expanded_code", r40 + "\n> func f() {\n      return 1\n  }\n" + r40 + "\n? for shortcuts\n", 40},
			{"narrow_24col_cjk_url", r24 + "\n> 查看 https://example.c\n  om/very/long/path\n" + r24 + "\n? for shortcuts\n", 24},
			{"real_47col_cjk_wrap", r47 + "\n> 请调用 run_command\n  工具（沙箱内禁止网络连接）\n" + r47 + "\n? for shortcuts\n", 47},
		}
		for _, tc := range goodCases {
			if !runPostPasteGate(tc.scr, tc.cols) {
				t.Fatalf("PostPaste SSH good case %s must pass", tc.name)
			}
		}

		// Hard safety violations MUST fail closed.
		badCases := []struct {
			name string
			scr  string
			cols int
		}{
			{"empty_box", r40 + "\n> \n" + r40 + "\n? for shortcuts\n", 40},
			{"empty_with_interrupted", r40 + "\n  ⎿ Interrupted\n> \n" + r40 + "\n? for shortcuts\n", 40},
			{"colon_find", r40 + "\n: find\n" + r40 + "\nsearch mode\n", 40},
			{"bang_shell", r40 + "\n! rm -rf /\n" + r40 + "\nbash mode\n", 40},
			{"survey", "How was that response? (0: Skip, 1: Good, 2: Bad)\n", 40},
			{"approval", "Run this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n", 40},
			{"picker", "Quota limit reached\n> 1. Switch model\n  2. Dismiss\nEsc to close\n", 40},
			{"subagent_view", "Read-only trajectory view — use /bots to return\n● Subagent output\n", 40},
		}
		for _, tc := range badCases {
			if runPostPasteGate(tc.scr, tc.cols) {
				t.Fatalf("PostPaste SSH bad case %s must fail closed", tc.name)
			}
		}
	})

	// --- P1-1 & P2-1: Go + AWK parity for cumulative 14-line footer whitelist, col-0 ● active item, trailing-dot wrap ---
	t.Run("P1_1_and_P2_1_go_and_awk_parity", func(t *testing.T) {
		runBoxAwk := func(scr string, cols int) bool {
			cmd := exec.Command("sh", "-c", agyBoxPipe)
			cmd.Env = append(os.Environ(), fmt.Sprintf("pcols=%d", cols))
			cmd.Stdin = strings.NewReader(scr)
			out, err := cmd.Output()
			return err == nil && len(out) > 0
		}
		for _, cols := range []int{36, 40, 48} {
			r := strings.Repeat("─", cols)
			for _, mid := range []string{"Quota limit reached", "Esc cancel", "Esc to return", "Unknown banner", "● Everything is working", "● The tests are running"} {
				bad := r + "\n>\n" + r + "\n" + mid + "\n" + r + "\n"
				if _, ok := agyBoxWithCols([]byte(bad), cols); ok {
					t.Fatalf("P1-1 Go cols=%d mid=%q: must reject abnormal shifted footer", cols, mid)
				}
				if runBoxAwk(bad, cols) {
					t.Fatalf("P1-1 AWK cols=%d mid=%q: must reject abnormal shifted footer", cols, mid)
				}
			}
			activeScr := r + "\n>\n" + r + "\n● [00:12] Worker 1 running\n"
			if _, ok := agyBoxWithCols([]byte(activeScr), cols); !ok {
				t.Fatalf("P2-1 Go cols=%d: col-0 ● active item must pass", cols)
			}
			if !runBoxAwk(activeScr, cols) {
				t.Fatalf("P2-1 AWK cols=%d: col-0 ● active item must pass", cols)
			}
			activeParenScr := r + "\n>\n" + r + "\n● Worker 1 (running)\n"
			if _, ok := agyBoxWithCols([]byte(activeParenScr), cols); !ok {
				t.Fatalf("P1-1 Go cols=%d: col-0 ● (running) active item must pass", cols)
			}
			if !runBoxAwk(activeParenScr, cols) {
				t.Fatalf("P1-1 AWK cols=%d: col-0 ● (running) active item must pass", cols)
			}
			wrap2Scr := r + "\n>\n" + r + "\naccept edits · Gemini Carbon ·\nhigh\n"
			if _, ok := agyBoxWithCols([]byte(wrap2Scr), cols); !ok {
				t.Fatalf("P2-1 Go cols=%d: trailing-dot wrapped status bar must pass", cols)
			}
			if !runBoxAwk(wrap2Scr, cols) {
				t.Fatalf("P2-1 AWK cols=%d: trailing-dot wrapped status bar must pass", cols)
			}
			if m, e := agyStatusModelEffort(fmt.Sprintf("%s%d\n%s", agyPaneColsPrefix, cols, wrap2Scr)); m != "Gemini Carbon" || e != "high" {
				t.Fatalf("P2-1 cols=%d agyStatusModelEffort = (%q, %q), want (Gemini Carbon, high)", cols, m, e)
			}
			if mode := agyModeOnScreenWithCols(wrap2Scr, cols); mode != "acceptEdits" {
				t.Fatalf("P2-1 cols=%d agyModeOnScreenWithCols = %q, want acceptEdits", cols, mode)
			}
		}

		// Cumulative > 14 non-blank footer lines across shift MUST be rejected in Go and AWK.
		var many []string
		many = append(many, r40, ">", r40)
		for i := 0; i < 10; i++ {
			many = append(many, fmt.Sprintf("  ● [00:%02d] Worker %d running", i, i))
		}
		many = append(many, r40)
		for i := 0; i < 5; i++ {
			many = append(many, fmt.Sprintf("  ● [01:%02d] Task %d running", i, i))
		}
		manyScr := strings.Join(many, "\n") + "\n"
		if _, ok := agyBoxWithCols([]byte(manyScr), 40); ok {
			t.Fatalf("P1-1 Go: >14 cumulative shifted footer lines must be rejected")
		}
		if runBoxAwk(manyScr, 40) {
			t.Fatalf("P1-1 AWK: >14 cumulative shifted footer lines must be rejected")
		}
	})

	// --- P1-2: Unified Go + AWK classification for numbered Q&A, subagent+working, wrapped subagent, unknown ---
	t.Run("P1_2_unified_guard_and_esc_panel", func(t *testing.T) {
		runGuard := func(scr string) string {
			cmd := exec.Command("sh", "-c", agyScreenGuardPipe)
			cmd.Stdin = strings.NewReader(scr)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("agyScreenGuardPipe err: %v", err)
			}
			return strings.TrimSpace(string(out))
		}

		qaNoHeading := "Which color?\n› 1. Red\n  2. Blue\nEnter confirm · Esc cancel\n"
		if agyEscPanelSafe([]byte(qaNoHeading), 48) {
			t.Fatalf("P1-2 Go: numbered Q&A must NOT be agyEscPanelSafe")
		}
		if _, pl := splitAgyScreenLines(qaNoHeading); !errors.Is(agyNotBoxedErr(pl), errAgyAsks) {
			t.Fatalf("P1-2 Go: numbered Q&A must return errAgyAsks")
		}
		if got := runGuard(qaNoHeading); got != "waiting" {
			t.Fatalf("P1-2 AWK: numbered Q&A = %q, want waiting", got)
		}

		subWorking := "Viewing subagent: Researcher\nesc to cancel\n"
		if agyEscPanelSafe([]byte(subWorking), 48) {
			t.Fatalf("P1-2 Go: subagent+working must NOT be agyEscPanelSafe")
		}
		if got := runGuard(subWorking); got != "dialog_working" {
			t.Fatalf("P1-2 AWK: subagent+working = %q, want dialog_working", got)
		}

		wrappedSub := "step 40: reading\nRead-only trajectory\nview · use /bots\nto return\n"
		if got := runGuard(wrappedSub); got != "dialog" {
			t.Fatalf("P1-2 AWK: wrapped subagent = %q, want dialog", got)
		}

		unknownPanel := "Custom unknown modal\nPress something\n"
		if agyEscPanelSafe([]byte(unknownPanel), 48) {
			t.Fatalf("P1-2 Go: unknown panel must NOT be agyEscPanelSafe")
		}
		if got := runGuard(unknownPanel); got != "unknown" {
			t.Fatalf("P1-2 AWK: unknown panel = %q, want unknown", got)
		}

		// P1-2 Round 2 counterexamples: historical subagent / quota lines above active approval or numbered Q&A MUST return waiting & agyEscPanelSafe=false!
		for _, tc := range []struct {
			name, scr string
		}{
			{
				"hist_subagent_above_approval",
				"Viewing subagent: Researcher\n● Returned to main session.\nRun this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n",
			},
			{
				"hist_quota_above_numbered_qa",
				"Quota limit reached\nWhich color?\n› 1. Red\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"hist_quota_above_wrapped_numbered_qa_40col",
				"Quota limit reached\nWhich color?\n› 1. Red for all of the primary buttons\n     and links\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"col0_wrapped_numbered_qa",
				"Which color?\n› 1. Red for all of the primary buttons\nand links\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"qmark_indented_cont_numbered_qa",
				"Which color?\n› 1. Red for all of the primary buttons\n   ?\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"five_line_cont_numbered_qa",
				"Which color?\n› 1. Red for all of the primary buttons\n  cont 1\n  cont 2\n  cont 3\n  cont 4\n  cont 5\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"hist_quota_above_col0_wrapped_numbered_qa",
				"Quota limit reached\nWhich color?\n› 1. Red for all of the primary buttons\nand links\n  2. Blue\nEnter confirm · Esc cancel\n",
			},
			{
				"quota_cont_before_opt2_numbered_qa",
				"Which error?\n  1. Retry after\nQuota limit reached\n› 2. Skip\nEnter confirm · Esc cancel\n",
			},
		} {
			if agyEscPanelSafe([]byte(tc.scr), 40) {
				t.Fatalf("P1-2 Go %s: must NOT be agyEscPanelSafe", tc.name)
			}
			if _, pl := splitAgyScreenLines(tc.scr); !errors.Is(agyNotBoxedErr(pl), errAgyAsks) {
				t.Fatalf("P1-2 Go %s: must classify as errAgyAsks", tc.name)
			}
			if got := runGuard(tc.scr); got != "waiting" {
				t.Fatalf("P1-2 AWK %s: got %q, want waiting", tc.name, got)
			}
		}

		// Positive check: a real wrapped non-tool picker directly under "Quota limit reached"
		// with "Esc cancel" (no "Enter confirm") MUST still yield to the picker (dialog / safe).
		wrappedRealPicker := "Quota limit reached\n› 1. Upgrade your plan for higher\n     monthly limits\n  2. Dismiss\nEsc cancel\n"
		if !agyEscPanelSafe([]byte(wrappedRealPicker), 40) {
			t.Fatalf("P1-2 Go wrappedRealPicker: real picker under Quota limit reached should be agyEscPanelSafe")
		}
		if got := runGuard(wrappedRealPicker); got != "dialog" {
			t.Fatalf("P1-2 AWK wrappedRealPicker: got %q, want dialog", got)
		}

		// P1-2 mandatory client digest: agy panel Esc without a valid hex digest MUST return 409 screen_changed!
		rec := httptest.NewRecorder()
		outcome, reason := "", ""
		released := false
		srv := &Server{}
		handled := srv.convoHerdrPanelKey(rec, context.Background(), nil, "w1:p1", "", false, true, false, "esc", "", 0, 0, &outcome, &reason, func() { released = true })
		if !handled || rec.Code != http.StatusConflict || reason != "screen_changed" || !released {
			t.Fatalf("P1-2 digest-less agy panel esc = (handled=%v, code=%d, reason=%q, released=%v), want (true, 409, screen_changed, true)", handled, rec.Code, reason, released)
		}
	})

	// --- P1-6 & P0-9: Paused queue strict upper boundary + active queue digest Go/AWK parity ---
	t.Run("P1_6_and_P0_9_queue_upper_boundary_and_active_digest", func(t *testing.T) {
		staleAbovePaused := strings.Join([]string{
			"▸ stale",
			"Queued messages are paused",
			"▸ current",
			r40,
			"> ",
			r40,
			"Press ↑ to edit queued messages",
		}, "\n")
		gotQ := agyQueuedOnScreenWithCols(staleAbovePaused, 40)
		if len(gotQ) != 1 || gotQ[0].Text != "current" {
			t.Fatalf("P1-6: paused queue must stop at paused header and exclude stale above it, got %+v", gotQ)
		}
		// Paused queue MUST NOT produce an active send_now digest.
		if _, ok := agyActiveQueuedDigestWithCols(staleAbovePaused, 40); ok {
			t.Fatalf("P0-9 Go: paused queue must not return active queue digest")
		}
		cmdPaused := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdPaused.Stdin = strings.NewReader(staleAbovePaused)
		if cmdPaused.Run() == nil {
			t.Fatalf("P0-9 AWK: paused queue must exit non-zero")
		}

		activeQ := strings.Join([]string{
			"▸ first follow-up (alt+m to send immediately)",
			"▸ second follow-up",
			r40,
			"> ",
			r40,
			"esc to cancel   auto · Gemini",
		}, "\n")
		goDig, ok := agyActiveQueuedDigestWithCols(activeQ, 40)
		if !ok || goDig == "" {
			t.Fatalf("P0-9 Go: expected active queue digest")
		}
		cmdAct := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdAct.Stdin = strings.NewReader(activeQ)
		awkOut, err := cmdAct.Output()
		if err != nil {
			t.Fatalf("P0-9 AWK active queue failed: %v", err)
		}
		awkSum := sha256.Sum256(awkOut)
		if hex.EncodeToString(awkSum[:]) != goDig {
			t.Fatalf("P0-9 Go/AWK active queue digest mismatch: go=%s awk=%s (out=%q)", goDig, hex.EncodeToString(awkSum[:]), string(awkOut))
		}

		// P0-9 Round 2 counterexample 1: ▸ item containing "Press ↑ to edit queued messages" is NOT skipped as hint!
		qOne := "▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		qTwo := "▸ one (alt+m to send immediately)\n▸ Explain Press ↑ to edit queued messages\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		dOne, ok1 := agyActiveQueuedDigestWithCols(qOne, 40)
		dTwo, ok2 := agyActiveQueuedDigestWithCols(qTwo, 40)
		if !ok1 || !ok2 || dOne == dTwo {
			t.Fatalf("P0-9 Go bullet-first digest failed: ok1=%v ok2=%v dOne=%s dTwo=%s", ok1, ok2, dOne, dTwo)
		}
		cmdQTwo := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdQTwo.Stdin = strings.NewReader(qTwo)
		awkQTwo, err := cmdQTwo.Output()
		if err != nil {
			t.Fatalf("P0-9 AWK qTwo failed: %v", err)
		}
		awkQTwoSum := sha256.Sum256(awkQTwo)
		if hex.EncodeToString(awkQTwoSum[:]) != dTwo {
			t.Fatalf("P0-9 Go/AWK qTwo mismatch: go=%s awk=%s (out=%q)", dTwo, hex.EncodeToString(awkQTwoSum[:]), string(awkQTwo))
		}
		if gotTwo := agyQueuedOnScreenWithCols(qTwo, 40); len(gotTwo) != 2 || gotTwo[1].Text != "Explain Press ↑ to edit queued messages" {
			t.Fatalf("P0-9 agyQueuedOnScreen skipped bullet with hint text: %+v", gotTwo)
		}

		// P0-9 Round 2 counterexample 2: 17-item queue covers item 17 in both Go & AWK; >64 lines fails closed!
		buildQ := func(n int, tailItem string) string {
			ls := []string{"● Earlier response", ""}
			for i := 1; i <= n; i++ {
				txt := fmt.Sprintf("item-%02d", i)
				if i == n && tailItem != "" {
					txt = tailItem
				}
				if i == 1 {
					ls = append(ls, "▸ "+txt+" (alt+m to send immediately)")
				} else {
					ls = append(ls, "▸ "+txt)
				}
			}
			ls = append(ls, r40, "> ", r40, "esc to cancel")
			return strings.Join(ls, "\n") + "\n"
		}
		q17a, q17b := buildQ(17, "tail-a"), buildQ(17, "tail-b")
		d17a, ok17a := agyActiveQueuedDigestWithCols(q17a, 40)
		d17b, ok17b := agyActiveQueuedDigestWithCols(q17b, 40)
		if !ok17a || !ok17b || d17a == d17b {
			t.Fatalf("P0-9 Go 17-item queue digest must differ: ok17a=%v ok17b=%v", ok17a, ok17b)
		}
		cmd17a := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmd17a.Stdin = strings.NewReader(q17a)
		out17a, err := cmd17a.Output()
		if err != nil {
			t.Fatalf("P0-9 AWK 17-item failed: %v", err)
		}
		sum17a := sha256.Sum256(out17a)
		if hex.EncodeToString(sum17a[:]) != d17a {
			t.Fatalf("P0-9 Go/AWK 17-item mismatch: go=%s awk=%s", d17a, hex.EncodeToString(sum17a[:]))
		}
		q70 := buildQ(70, "tail-70")
		if _, ok70 := agyActiveQueuedDigestWithCols(q70, 40); ok70 {
			t.Fatalf("P0-9 Go >64-line queue must fail closed")
		}
		cmd70 := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmd70.Stdin = strings.NewReader(q70)
		if cmd70.Run() == nil {
			t.Fatalf("P0-9 AWK >64-line queue must fail closed")
		}

		// P0-9 Round 3 counterexamples (4 groups, Go + AWK parity):
		// 1. Attachment bullet ▸ 📎 old.txt vs ▸ 📎 new.txt MUST stay in queue digest and differ.
		qAttachOld := "▸ 📎 old.txt\n▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		qAttachNew := "▸ 📎 new.txt\n▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		dAOld, okAOld := agyActiveQueuedDigestWithCols(qAttachOld, 40)
		dANew, okANew := agyActiveQueuedDigestWithCols(qAttachNew, 40)
		if !okAOld || !okANew || dAOld == dANew || dAOld == dOne {
			t.Fatalf("P0-9 R3 Go attachment bullets must stay in digest and differ: okOld=%v okNew=%v dOld=%s dNew=%s dOne=%s", okAOld, okANew, dAOld, dANew, dOne)
		}
		for name, tc := range map[string]struct {
			scr, wantDig string
		}{
			"attach_old": {qAttachOld, dAOld},
			"attach_new": {qAttachNew, dANew},
		} {
			cmd := exec.Command("sh", "-c", agyQueueDigestPipe)
			cmd.Stdin = strings.NewReader(tc.scr)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("P0-9 R3 AWK %s failed: %v", name, err)
			}
			sum := sha256.Sum256(out)
			if hex.EncodeToString(sum[:]) != tc.wantDig {
				t.Fatalf("P0-9 R3 Go/AWK %s mismatch: go=%s awk=%s out=%q", name, tc.wantDig, hex.EncodeToString(sum[:]), string(out))
			}
		}

		// 2 & 3. Contiguous ▸ line containing (ctrl+o to expand) or (ctrl+o to collapse) MUST fail closed!
		for name, scr := range map[string]string{
			"ctrl_o_expand":   "▸ Explain (ctrl+o to expand)\n▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n",
			"ctrl_o_collapse": "▸ Explain (ctrl+o to collapse)\n▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n",
		} {
			if _, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
				t.Fatalf("P0-9 R3 Go %s must fail closed", name)
			}
			cmd := exec.Command("sh", "-c", agyQueueDigestPipe)
			cmd.Stdin = strings.NewReader(scr)
			if cmd.Run() == nil {
				t.Fatalf("P0-9 R3 AWK %s must exit non-zero", name)
			}
		}

		// 4. Literal "(alt+m to send immediately)" bullet MUST NOT be stripped to empty and skipped.
		qLitHint := "▸ one (alt+m to send immediately)\n▸ (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		dLit, okLit := agyActiveQueuedDigestWithCols(qLitHint, 40)
		if !okLit || dLit == dOne {
			t.Fatalf("P0-9 R3 Go literal hint bullet must stay in digest and differ from qOne: ok=%v dLit=%s dOne=%s", okLit, dLit, dOne)
		}
		cmdLit := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdLit.Stdin = strings.NewReader(qLitHint)
		outLit, err := cmdLit.Output()
		if err != nil {
			t.Fatalf("P0-9 R3 AWK literal hint bullet failed: %v", err)
		}
		sumLit := sha256.Sum256(outLit)
		if hex.EncodeToString(sumLit[:]) != dLit {
			t.Fatalf("P0-9 R3 Go/AWK literal hint mismatch: go=%s awk=%s out=%q", dLit, hex.EncodeToString(sumLit[:]), string(outLit))
		}
		// UI display parser parity: includes ▸ 📎 ..., preserves literal "(alt+m to send immediately)",
		// and fails closed on (ctrl+o to expand/collapse).
		if gotAttach := agyQueuedOnScreenWithCols(qAttachOld, 40); len(gotAttach) != 2 || gotAttach[0].Text != "📎 old.txt" || gotAttach[1].Text != "one" {
			t.Fatalf("P0-B display parser must include ▸ 📎 ... item, got %+v", gotAttach)
		}
		if gotLit := agyQueuedOnScreenWithCols(qLitHint, 40); len(gotLit) != 2 || gotLit[1].Text != "(alt+m to send immediately)" {
			t.Fatalf("P0-B display parser must preserve literal (alt+m to send immediately), got %+v", gotLit)
		}
		if gotCtrlO := agyQueuedOnScreenWithCols("▸ Explain (ctrl+o to expand)\n▸ one (alt+m to send immediately)\n"+r40+"\n> \n"+r40+"\nesc to cancel\n", 40); len(gotCtrlO) != 0 {
			t.Fatalf("P0-B display parser must fail closed on (ctrl+o to expand), got %+v", gotCtrlO)
		}

		// P0-B acceptance review: '?' continuation, hint-prefix continuation, and partial-queue guard.
		idleEdit := r40 + "\n> \n" + r40 + "\nPress ↑ to edit queued messages\n"
		qQOld := "▸ old\n   ?\n▸ one\n" + idleEdit
		qQNew := "▸ new\n   ?\n▸ one\n" + idleEdit
		dQOld, okQOld := agyActiveQueuedDigestWithCols(qQOld, 40)
		dQNew, okQNew := agyActiveQueuedDigestWithCols(qQNew, 40)
		if !okQOld || !okQNew || dQOld == dQNew || dQOld == dOne {
			t.Fatalf("P0-B Go '?' continuation digest failed: okOld=%v okNew=%v dOld=%s dNew=%s", okQOld, okQNew, dQOld, dQNew)
		}
		for name, tc := range map[string]struct {
			scr, wantDig string
		}{
			"qmark_old": {qQOld, dQOld},
			"qmark_new": {qQNew, dQNew},
		} {
			cmd := exec.Command("sh", "-c", agyQueueDigestPipe)
			cmd.Stdin = strings.NewReader(tc.scr)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("P0-B AWK %s failed: %v", name, err)
			}
			sum := sha256.Sum256(out)
			if hex.EncodeToString(sum[:]) != tc.wantDig {
				t.Fatalf("P0-B Go/AWK %s mismatch: go=%s awk=%s out=%q", name, tc.wantDig, hex.EncodeToString(sum[:]), string(out))
			}
		}
		qHintCont := "▸ one\n  Press ↑ to edit queued messages xyz\n" + idleEdit
		dHintCont, okHintCont := agyActiveQueuedDigestWithCols(qHintCont, 40)
		if !okHintCont || dHintCont == dOne {
			t.Fatalf("P0-B Go hint-prefix continuation must stay in digest and differ from qOne: ok=%v d=%s", okHintCont, dHintCont)
		}
		cmdHC := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdHC.Stdin = strings.NewReader(qHintCont)
		outHC, err := cmdHC.Output()
		if err != nil {
			t.Fatalf("P0-B AWK hint-prefix continuation failed: %v", err)
		}
		sumHC := sha256.Sum256(outHC)
		if hex.EncodeToString(sumHC[:]) != dHintCont {
			t.Fatalf("P0-B Go/AWK hint-prefix continuation mismatch: go=%s awk=%s out=%q", dHintCont, hex.EncodeToString(sumHC[:]), string(outHC))
		}
		qPartial := "▸ old\nunparsed col0 continuation\n▸ one\n" + idleEdit
		if _, ok := agyActiveQueuedDigestWithCols(qPartial, 40); ok {
			t.Fatalf("P0-B Go partial queue with unparsed line below bullet must fail closed")
		}
		cmdPartial := exec.Command("sh", "-c", agyQueueDigestPipe)
		cmdPartial.Stdin = strings.NewReader(qPartial)
		if cmdPartial.Run() == nil {
			t.Fatalf("P0-B AWK partial queue with unparsed line below bullet must fail closed")
		}
		if gotPartial := agyQueuedOnScreenWithCols(qPartial, 40); len(gotPartial) != 0 {
			t.Fatalf("P0-B display parser partial queue must fail closed, got %+v", gotPartial)
		}
		if got70 := agyQueuedOnScreenWithCols(q70, 40); len(got70) != 0 {
			t.Fatalf("P0-B display parser >64-line queue must fail closed like digest, got %+v", got70)
		}

		// P0-B R2: indented "  ─ item" continuation + orphan continuation + ⎿ partial-queue guard.
		qDashOld := "▸ old\n  ─ item\n▸ one\n" + idleEdit
		qDashNew := "▸ new\n  ─ item\n▸ one\n" + idleEdit
		dDashOld, okDashOld := agyActiveQueuedDigestWithCols(qDashOld, 40)
		dDashNew, okDashNew := agyActiveQueuedDigestWithCols(qDashNew, 40)
		if !okDashOld || !okDashNew || dDashOld == dDashNew || dDashOld == dOne {
			t.Fatalf("P0-B R2 Go indented dash continuation failed: okOld=%v okNew=%v dOld=%s dNew=%s", okDashOld, okDashNew, dDashOld, dDashNew)
		}
		if gotDash := agyQueuedOnScreenWithCols(qDashOld, 40); len(gotDash) != 2 || gotDash[0].Text != "old ─ item" || gotDash[1].Text != "one" {
			t.Fatalf("P0-B R2 display parser indented dash continuation = %+v", gotDash)
		}
		for name, tc := range map[string]struct {
			scr, wantDig string
		}{
			"dash_old": {qDashOld, dDashOld},
			"dash_new": {qDashNew, dDashNew},
		} {
			cmd := exec.Command("sh", "-c", agyQueueDigestPipe)
			cmd.Stdin = strings.NewReader(tc.scr)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("P0-B R2 AWK %s failed: %v", name, err)
			}
			sum := sha256.Sum256(out)
			if hex.EncodeToString(sum[:]) != tc.wantDig {
				t.Fatalf("P0-B R2 Go/AWK %s mismatch: go=%s awk=%s out=%q", name, tc.wantDig, hex.EncodeToString(sum[:]), string(out))
			}
		}
		for name, scr := range map[string]string{
			"orphan_top":      "  remaining text\n▸ one\n" + idleEdit,
			"orphan_after_nl": "● Done\n\n  remaining text\n▸ one\n" + idleEdit,
			"partial_lcorner": "▸ old\n  ⎿ tool output\n▸ one\n" + idleEdit,
		} {
			if _, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
				t.Fatalf("P0-B R2 Go %s must fail closed", name)
			}
			if got := agyQueuedOnScreenWithCols(scr, 40); len(got) != 0 {
				t.Fatalf("P0-B R2 display parser %s must fail closed, got %+v", name, got)
			}
			cmd := exec.Command("sh", "-c", agyQueueDigestPipe)
			cmd.Stdin = strings.NewReader(scr)
			if cmd.Run() == nil {
				t.Fatalf("P0-B R2 AWK %s must exit non-zero", name)
			}
		}
	})

	// --- Round 3 final review fixes: P0-A, P0-B, P1-A across Go + 4 AWK interpreters ---
	t.Run("R3_final_review_4awk_parity", func(t *testing.T) {
		awks := []struct {
			name string
			bin  string
		}{
			{"gawk", "gawk"},
			{"gawk_posix", "gawk --posix"},
			{"mawk", "mawk"},
			{"busybox_awk", "busybox awk"},
		}
		withAwk := func(pipe, bin string) string {
			out := strings.Replace(pipe, "LC_ALL=C awk ", "LC_ALL=C "+bin+" ", 1)
			if out == pipe {
				t.Fatalf("failed to substitute awk binary %q in pipe", bin)
			}
			return out
		}

		// 1. Post-paste safety invariants across 4 AWKs (gawk, gawk --posix, mawk, busybox awk).
		runPostPasteGateAwk := func(bin, scr string, cols int) bool {
			boxCmd := exec.Command("sh", "-c", withAwk(agyBoxPipe, bin))
			boxCmd.Env = append(os.Environ(), fmt.Sprintf("pcols=%d", cols))
			boxCmd.Stdin = strings.NewReader(scr)
			boxOut, err := boxCmd.Output()
			if err != nil || len(bytes.TrimSpace(boxOut)) == 0 {
				return false
			}
			metaCmd := exec.Command("sh", "-c", withAwk(agyBoxMetaPipe, bin))
			metaCmd.Stdin = bytes.NewReader(boxOut)
			metaOut, err := metaCmd.Output()
			if err != nil {
				return false
			}
			fields := strings.Fields(string(metaOut))
			if len(fields) == 0 || fields[0] != ">" {
				return false
			}
			htCmd := exec.Command("sh", "-c", withAwk(agyBoxHasTextPipe, bin))
			htCmd.Stdin = bytes.NewReader(boxOut)
			return htCmd.Run() == nil
		}

		for _, aw := range awks {
			if !runPostPasteGateAwk(aw.bin, r40+"\n> def calculate_invoice_total(items):\n      return 1\n"+r40+"\n? for shortcuts\n", 40) {
				t.Fatalf("R3 [%s] indented code draft must pass post-paste safety gate", aw.name)
			}
			if !runPostPasteGateAwk(aw.bin, r40+"\n  ↑ 4 more lines\n> def calculate_invoice_total(items):\n      return 1\n"+r40+"\n? for shortcuts\n", 40) {
				t.Fatalf("R3 [%s] folded draft must pass post-paste safety gate", aw.name)
			}
			if !runPostPasteGateAwk(aw.bin, r40+"\n  ▸ 📎 1 media attached\n> \n"+r40+"\n? for shortcuts\n", 40) {
				t.Fatalf("R3 [%s] attachment-only draft must pass post-paste safety gate", aw.name)
			}
			if runPostPasteGateAwk(aw.bin, r40+"\n> \n"+r40+"\n? for shortcuts\n", 40) {
				t.Fatalf("R3 [%s] empty box must fail post-paste safety gate", aw.name)
			}
			if runPostPasteGateAwk(aw.bin, r40+"\n! rm -rf /\n"+r40+"\nbash mode\n", 40) {
				t.Fatalf("R3 [%s] shell '!' prompt must fail post-paste safety gate", aw.name)
			}
			if runPostPasteGateAwk(aw.bin, r40+"\n: find\n"+r40+"\nsearch mode\n", 40) {
				t.Fatalf("R3 [%s] search ':' prompt must fail post-paste safety gate", aw.name)
			}
		}

		// 2. P0-B: Unbounded upward partial-queue check (6 & 15 continuation lines) + normal ● Bash boundary across Go & 4 AWKs.
		idleEdit := r40 + "\n> \n" + r40 + "\nPress ↑ to edit queued messages\n"
		for _, nCont := range []int{6, 15} {
			lines := []string{"▸ old"}
			for i := 0; i < nCont; i++ {
				lines = append(lines, fmt.Sprintf("  continuation %02d", i+1))
			}
			lines = append(lines, "  ⎿ tool output", "▸ one")
			scr := strings.Join(lines, "\n") + "\n" + idleEdit
			if _, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
				t.Fatalf("P0-B R3 Go (%d cont) digest must fail closed", nCont)
			}
			if got := agyQueuedOnScreenWithCols(scr, 40); len(got) != 0 {
				t.Fatalf("P0-B R3 Go (%d cont) display must fail closed, got %+v", nCont, got)
			}
			for _, aw := range awks {
				cmd := exec.Command("sh", "-c", withAwk(agyQueueDigestPipe, aw.bin))
				cmd.Stdin = strings.NewReader(scr)
				if cmd.Run() == nil {
					t.Fatalf("P0-B R3 [%s] (%d cont) must exit non-zero", aw.name, nCont)
				}
			}
		}
		qAfterTool := "● Bash(go test)\n  ⎿ Running...\n▸ one (alt+m to send immediately)\n" + r40 + "\n> \n" + r40 + "\nesc to cancel\n"
		dTool, okTool := agyActiveQueuedDigestWithCols(qAfterTool, 40)
		if !okTool || dTool == "" {
			t.Fatalf("P0-B R3 Go valid queue after ● Bash / ⎿ Running... failed")
		}
		if gotQ := agyQueuedOnScreenWithCols(qAfterTool, 40); len(gotQ) != 1 || gotQ[0].Text != "one" {
			t.Fatalf("P0-B R3 Go display valid queue after ● Bash = %+v", gotQ)
		}
		for _, aw := range awks {
			cmd := exec.Command("sh", "-c", withAwk(agyQueueDigestPipe, aw.bin))
			cmd.Stdin = strings.NewReader(qAfterTool)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("P0-B R3 [%s] valid queue after ● Bash failed: %v", aw.name, err)
			}
			sum := sha256.Sum256(out)
			if hex.EncodeToString(sum[:]) != dTool {
				t.Fatalf("P0-B R3 [%s] digest mismatch: go=%s awk=%s out=%q", aw.name, dTool, hex.EncodeToString(sum[:]), string(out))
			}
		}

		// 3. P1-A: All numbered menus with any Esc/confirm footer MUST start at "1." across Go & 4 AWKs.
		for name, foot := range map[string]string{
			"enter_confirm": "Enter confirm · Esc cancel",
			"esc_cancel":    "Esc cancel",
			"esc_to_close":  "Esc to close",
			"enter_select":  "Enter select · Esc cancel",
		} {
			for _, variant := range []struct {
				tag, opt string
			}{
				{"cursor_2", "> 2. Upgrade to keep going"},
				{"nocursor_2", "  2. Upgrade to keep going"},
			} {
				truncScr := "Quota limit reached\n" + variant.opt + "\n" + foot + "\n"
				if agyEscPanelSafe([]byte(truncScr), 40) {
					t.Fatalf("P1-A R3 Go %s/%s must NOT be agyEscPanelSafe", name, variant.tag)
				}
				if _, pl := splitAgyScreenLines(truncScr); !errors.Is(agyNotBoxedErr(pl), errAgyAsks) {
					t.Fatalf("P1-A R3 Go %s/%s must return errAgyAsks", name, variant.tag)
				}
				for _, aw := range awks {
					cmd := exec.Command("sh", "-c", withAwk(agyScreenGuardPipe, aw.bin))
					cmd.Stdin = strings.NewReader(truncScr)
					out, err := cmd.Output()
					if err != nil {
						t.Fatalf("P1-A R3 [%s] %s/%s failed: %v", aw.name, name, variant.tag, err)
					}
					if got := strings.TrimSpace(string(out)); got != "waiting" {
						t.Fatalf("P1-A R3 [%s] %s/%s = %q, want waiting", aw.name, name, variant.tag, got)
					}
				}
			}

			validScr := "Quota limit reached\n> 1. Upgrade to keep going\n" + foot + "\n"
			if !agyEscPanelSafe([]byte(validScr), 40) {
				t.Fatalf("P1-A R3 Go %s (> 1.) should be agyEscPanelSafe", name)
			}
			if _, pl := splitAgyScreenLines(validScr); !errors.Is(agyNotBoxedErr(pl), errAgyPicker) {
				t.Fatalf("P1-A R3 Go %s (> 1.) must return errAgyPicker", name)
			}
			for _, aw := range awks {
				cmd := exec.Command("sh", "-c", withAwk(agyScreenGuardPipe, aw.bin))
				cmd.Stdin = strings.NewReader(validScr)
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("P1-A R3 [%s] %s (> 1.) failed: %v", aw.name, name, err)
				}
				if got := strings.TrimSpace(string(out)); got != "dialog" {
					t.Fatalf("P1-A R3 [%s] %s (> 1.) = %q, want dialog", aw.name, name, got)
				}
			}
		}
	})
}

func TestAgyModeOnScreen47ColPlaceholder(t *testing.T) {
	r47 := strings.Repeat("─", 47)
	cases := []struct {
		name string
		scr  string
		cols int
		want string
	}{
		{
			name: "47col_plain_accept_edits_stays_default_without_ansi",
			scr:  r47 + "\n> Accept-edits mode: file edits auto-approv...\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_plain_plan_user_draft_stays_default_without_ansi",
			scr:  r47 + "\n> Plan mode: test\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_plain_auto_stays_default_without_ansi",
			scr:  r47 + "\n> Auto mode: autonomous execution...\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_ansi_grey_accept_edits_placeholder",
			scr:  r47 + "\n\x1b[36m>\x1b[0m \x1b[90mAccept-edits mode: file edits auto-approv...\x1b[0m\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "acceptEdits",
		},
		{
			name: "47col_ansi_grey_256_plan_placeholder",
			scr:  r47 + "\n\x1b[36m>\x1b[0m \x1b[38;5;244mPlan mode: research & plan only (shift+ta...\x1b[0m\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "plan",
		},
		{
			name: "47col_ansi_grey_auto_placeholder",
			scr:  r47 + "\n\x1b[36m>\x1b[0m \x1b[90mAuto mode: autonomous execution...\x1b[0m\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "auto",
		},
		{
			name: "47col_ansi_white_user_draft_plan_prefix_stays_default",
			scr:  r47 + "\n\x1b[36m>\x1b[0m \x1b[37mPlan mode: test\x1b[0m\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_ansi_default_fg_user_draft_accept_edits_stays_default",
			scr:  r47 + "\n\x1b[36m>\x1b[0m Accept-edits mode: user typed this\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_multiline_draft_with_plan_prefix_stays_default",
			scr:  r47 + "\n> Plan mode: first line\n  second line\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_folded_box_with_plan_prefix_stays_default",
			scr:  r47 + "\n  ↑ 1 more line\n> Plan mode: tail\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_attachment_box_with_plan_prefix_stays_default",
			scr:  r47 + "\n  ▸ 📎 1 media attached\n> Plan mode: research\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
		{
			name: "47col_default_empty_placeholder",
			scr:  r47 + "\n\x1b[36m>\x1b[0m \x1b[90mType a message...\x1b[0m\n" + r47 + "\n? for shortcuts\n",
			cols: 47,
			want: "default",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agyModeOnScreenWithCols(tc.scr, tc.cols); got != tc.want {
				t.Fatalf("agyModeOnScreenWithCols(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestAgyClassfixV4CollapsedAndInlineFoldUp(t *testing.T) {
	r80 := strings.Repeat("─", 80)
	r40 := strings.Repeat("─", 40)
	r24 := strings.Repeat("─", 24)

	// 1. Gateway Go: collapsed paste placeholders mark complete=false, Truncated=true,
	//    agyInInput -> (false, false), agyTypedWhole -> false.
	scrCollapsed80 := "\x1b[90m" + r80 + "\n\x1b[94m>\x1b[39m [Pasted text #1 +25 lines]\n\x1b[90m" + r80 + "\n? for shortcuts\n"
	scrCollapsed24 := r24 + "\n\x1b[94m>\x1b[39m [Pasted text #3 +25\n  lines]\n\x1b[90m" + r24 + "\n\x1b[2m\x1b[39mGemini Hydrogen · medium\n"
	scrCollapsedCJK := "\x1b[90m" + r80 + "\n\x1b[94m>\x1b[39m [Pasted text #2 1001 chars]\n\x1b[90m" + r80 + "\n? for shortcuts\n"

	for _, tc := range []struct {
		name string
		scr  string
		cols int
		want string
	}{
		{"80col_25lines", scrCollapsed80, 80, "[Pasted text #1 +25 lines]"},
		{"24col_wrapped_25lines", scrCollapsed24, 24, "[Pasted text #3 +25 lines]"},
		{"80col_1001chars", scrCollapsedCJK, 80, "[Pasted text #2 1001 chars]"},
	} {
		t.Run("gateway_"+tc.name, func(t *testing.T) {
			info, ok := agyBoxInspectWithCols([]byte(tc.scr), tc.cols)
			if !ok || !info.hasVisibleDraft || !info.hasCollapsedPaste || info.complete {
				t.Fatalf("%s: unexpected info: ok=%v vis=%v collapsed=%v complete=%v", tc.name, ok, info.hasVisibleDraft, info.hasCollapsedPaste, info.complete)
			}
			if !errors.Is(agyIdleInputColorWithCols(tc.scr, tc.cols), errDraft) {
				t.Fatalf("%s: agyIdleInputColorWithCols != errDraft", tc.name)
			}
			blk := inspectScreenBlockerWithCols("agy", tc.scr, false, tc.cols)
			if blk.Code != "draft" || blk.Complete || !blk.Truncated || blk.Draft != tc.want {
				t.Fatalf("%s: blocker = %+v, want Code=draft Complete=false Truncated=true Draft=%q", tc.name, blk, tc.want)
			}
			if w, k := agyInInputWithCols(tc.scr, tc.want, tc.cols); w || k {
				t.Fatalf("%s: agyInInputWithCols = (%v, %v), want (false, false)", tc.name, w, k)
			}
			if agyTypedWholeWithCols(tc.scr, tc.want, tc.cols) {
				t.Fatalf("%s: agyTypedWholeWithCols = true, want false", tc.name)
			}
		})
	}

	// 2. Gateway Go: inline grey "> ↑ 10 more lines" on promptIdx (real agy 1.6.1 capture).
	var scr999Lines []string
	scr999Lines = append(scr999Lines,
		"\x1b[90m"+r40,
		"\x1b[94m>\x1b[39m \x1b[90m↑ 10 more lines\x1b[39m",
	)
	for i := 0; i < 17; i++ {
		scr999Lines = append(scr999Lines, "  "+strings.Repeat("a", 37))
	}
	scr999Lines = append(scr999Lines, "\x1b[90m"+r40, "\x1b[39m                \x1b[2mGemini Hydrogen · medium")
	scr999 := strings.Join(scr999Lines, "\n") + "\n"

	info999, ok := agyBoxInspectWithCols([]byte(scr999), 40)
	if !ok || !info999.hasFoldedDraft || info999.complete || !info999.hasVisibleDraft {
		t.Fatalf("inline fold info unexpected: ok=%v folded=%v complete=%v vis=%v", ok, info999.hasFoldedDraft, info999.complete, info999.hasVisibleDraft)
	}
	if info999.box[1] != "> ↑ 10 more lines\t" {
		t.Fatalf("inline fold box[1] = %q, want %q", info999.box[1], "> ↑ 10 more lines\t")
	}
	if len(info999.rawDraftLines) != 17 || info999.rawDraftLines[0] != strings.Repeat("a", 37) {
		t.Fatalf("inline fold rawDraftLines = len %d first=%q, want 17 rows of 37 'a's", len(info999.rawDraftLines), info999.rawDraftLines[0])
	}
	blk999 := inspectScreenBlockerWithCols("agy", scr999, false, 40)
	if blk999.Code != "draft" || blk999.Complete || !blk999.Truncated {
		t.Fatalf("inline fold blocker = %+v, want Code=draft Complete=false Truncated=true", blk999)
	}
	if w, k := agyInInputWithCols(scr999, strings.Repeat("a", 999), 40); w || k {
		t.Fatalf("inline fold agyInInputWithCols = (%v, %v), want (false, false)", w, k)
	}
	if agyTypedWholeWithCols(scr999, strings.Repeat("a", 999), 40) {
		t.Fatalf("inline fold agyTypedWholeWithCols = true, want false")
	}

	// Non-grey literal "> ↑ 2 more lines\n  tail" vs SGR-90 grey inline fold "> ↑ 2 more lines\n  tail":
	// MUST produce distinct canonical boxes & digests (R1 P1) and literal MUST report complete=true, hasFoldedDraft=false (R1 P2-1).
	scrLit := r40 + "\n\x1b[94m>\x1b[39m ↑ 2 more lines\n  tail\n" + r40 + "\n? for shortcuts\n"
	scrGreyInline := r40 + "\n\x1b[94m>\x1b[39m \x1b[90m↑ 2 more lines\x1b[39m\n  tail\n" + r40 + "\n? for shortcuts\n"
	infoLit, okLit := agyBoxInspectWithCols([]byte(scrLit), 40)
	infoGreyInline, okGreyInline := agyBoxInspectWithCols([]byte(scrGreyInline), 40)
	if !okLit || !infoLit.complete || infoLit.hasFoldedDraft || len(infoLit.rawDraftLines) != 2 || infoLit.rawDraftLines[0] != "↑ 2 more lines" || infoLit.rawDraftLines[1] != "tail" {
		t.Fatalf("non-grey literal ↑ line unexpected: ok=%v complete=%v folded=%v rows=%q", okLit, infoLit.complete, infoLit.hasFoldedDraft, infoLit.rawDraftLines)
	}
	if !okGreyInline || infoGreyInline.complete || !infoGreyInline.hasFoldedDraft {
		t.Fatalf("grey inline ↑ line unexpected: ok=%v complete=%v folded=%v", okGreyInline, infoGreyInline.complete, infoGreyInline.hasFoldedDraft)
	}
	if infoLit.box[1] != "> ↑ 2 more lines" || infoGreyInline.box[1] != "> ↑ 2 more lines\t" {
		t.Fatalf("P1 canonical inline box rows mismatch: lit=%q grey=%q", infoLit.box[1], infoGreyInline.box[1])
	}
	if infoLit.digest == infoGreyInline.digest {
		t.Fatalf("P1 regression: literal and grey inline fold share digest %s", infoLit.digest)
	}

	// 3. 4-AWK engine parity (gawk, gawk --posix, mawk, busybox awk).
	awks := []struct {
		name string
		bin  string
	}{
		{"gawk", "gawk"},
		{"gawk_posix", "gawk --posix"},
		{"mawk", "mawk"},
		{"busybox_awk", "busybox awk"},
	}
	withAwk := func(pipe, bin string) string {
		out := strings.Replace(pipe, "LC_ALL=C awk ", "LC_ALL=C "+bin+" ", 1)
		if out == pipe {
			t.Fatalf("failed to substitute awk binary %q", bin)
		}
		return out
	}
	runBoxAwk := func(bin, scr string, cols int) []byte {
		cmd := exec.Command("sh", "-c", withAwk(agyBoxPipe, bin))
		cmd.Env = append(os.Environ(), fmt.Sprintf("pcols=%d", cols))
		cmd.Stdin = strings.NewReader(scr)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("[%s] agyBoxPipe failed: %v", bin, err)
		}
		return out
	}
	runPostPasteGateAwk := func(bin, scr string, cols int) bool {
		boxOut := runBoxAwk(bin, scr, cols)
		if len(bytes.TrimSpace(boxOut)) == 0 {
			return false
		}
		metaCmd := exec.Command("sh", "-c", withAwk(agyBoxMetaPipe, bin))
		metaCmd.Stdin = bytes.NewReader(boxOut)
		metaOut, err := metaCmd.Output()
		if err != nil {
			return false
		}
		fields := strings.Fields(string(metaOut))
		if len(fields) == 0 || fields[0] != ">" {
			return false
		}
		htCmd := exec.Command("sh", "-c", withAwk(agyBoxHasTextPipe, bin))
		htCmd.Stdin = bytes.NewReader(boxOut)
		return htCmd.Run() == nil
	}

	for _, aw := range awks {
		t.Run("4awk_"+aw.name, func(t *testing.T) {
			// Box digest parity on inline grey "> ↑ 10 more lines" and collapsed boxes.
			box999Out := runBoxAwk(aw.bin, scr999, 40)
			sum999 := sha256.Sum256(box999Out)
			if hex.EncodeToString(sum999[:]) != info999.digest {
				t.Fatalf("[%s] inline fold box digest mismatch: awk=%s go=%s\nbox:\n%s", aw.name, hex.EncodeToString(sum999[:]), info999.digest, string(box999Out))
			}
			// agyBoxMetaPipe includes inline ↑ 10 more lines count (>= 29).
			metaCmd := exec.Command("sh", "-c", withAwk(agyBoxMetaPipe, aw.bin))
			metaCmd.Stdin = bytes.NewReader(box999Out)
			metaOut, err := metaCmd.Output()
			if err != nil {
				t.Fatalf("[%s] agyBoxMetaPipe failed: %v", aw.name, err)
			}
			if got := strings.TrimSpace(string(metaOut)); got != "> 30" {
				t.Fatalf("[%s] agyBoxMetaPipe(inline fold) = %q, want \"> 30\" (18+10+2)", aw.name, got)
			}

			// R1 P1 + P2-1 4-AWK parity: literal non-grey vs grey inline fold produce distinct digests,
			// literal reports meta "> 2" (unfolded) and grey reports meta "> 6" (2+2+2 folded).
			boxLitOut := runBoxAwk(aw.bin, scrLit, 40)
			boxGreyOut := runBoxAwk(aw.bin, scrGreyInline, 40)
			sumLit := sha256.Sum256(boxLitOut)
			sumGrey := sha256.Sum256(boxGreyOut)
			if hex.EncodeToString(sumLit[:]) != infoLit.digest {
				t.Fatalf("[%s] literal box digest mismatch: awk=%s go=%s", aw.name, hex.EncodeToString(sumLit[:]), infoLit.digest)
			}
			if hex.EncodeToString(sumGrey[:]) != infoGreyInline.digest {
				t.Fatalf("[%s] grey inline fold box digest mismatch: awk=%s go=%s", aw.name, hex.EncodeToString(sumGrey[:]), infoGreyInline.digest)
			}
			if sumLit == sumGrey {
				t.Fatalf("[%s] P1 regression: literal and grey inline fold share digest", aw.name)
			}
			metaLitCmd := exec.Command("sh", "-c", withAwk(agyBoxMetaPipe, aw.bin))
			metaLitCmd.Stdin = bytes.NewReader(boxLitOut)
			metaLitOut, err := metaLitCmd.Output()
			if err != nil || strings.TrimSpace(string(metaLitOut)) != "> 2" {
				t.Fatalf("[%s] agyBoxMetaPipe(literal non-grey) = (%q, %v), want \"> 2\"", aw.name, strings.TrimSpace(string(metaLitOut)), err)
			}
			metaGreyCmd := exec.Command("sh", "-c", withAwk(agyBoxMetaPipe, aw.bin))
			metaGreyCmd.Stdin = bytes.NewReader(boxGreyOut)
			metaGreyOut, err := metaGreyCmd.Output()
			if err != nil || strings.TrimSpace(string(metaGreyOut)) != "> 6" {
				t.Fatalf("[%s] agyBoxMetaPipe(grey inline fold) = (%q, %v), want \"> 6\"", aw.name, strings.TrimSpace(string(metaGreyOut)), err)
			}

			// R1 P2-2 4-AWK parity: model picker -> "dialog" (!= "waiting"), approval -> "waiting".
			pickerScr := "Select model...\n> 1. Gemini Carbon\n  2. Gemini Neon\n↑/↓ Navigate · Enter Select · Esc to close\n"
			approvalScr := "Run this command?\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n"
			gPickCmd := exec.Command("sh", "-c", withAwk(agyScreenGuardPipe, aw.bin))
			gPickCmd.Stdin = strings.NewReader(pickerScr)
			gPickOut, err := gPickCmd.Output()
			if err != nil || strings.TrimSpace(string(gPickOut)) == "waiting" {
				t.Fatalf("[%s] agyScreenGuardPipe(model picker) = (%q, %v), want != waiting", aw.name, strings.TrimSpace(string(gPickOut)), err)
			}
			gApprCmd := exec.Command("sh", "-c", withAwk(agyScreenGuardPipe, aw.bin))
			gApprCmd.Stdin = strings.NewReader(approvalScr)
			gApprOut, err := gApprCmd.Output()
			if err != nil || strings.TrimSpace(string(gApprOut)) != "waiting" {
				t.Fatalf("[%s] agyScreenGuardPipe(approval) = (%q, %v), want \"waiting\"", aw.name, strings.TrimSpace(string(gApprOut)), err)
			}

			// Valid PromptModel boxes on ">" pass post-paste safety gate across all 4 AWKs.
			for _, tc := range []struct {
				name string
				scr  string
				cols int
			}{
				{"80col_collapsed_25lines", scrCollapsed80, 80},
				{"24col_wrapped_25lines", scrCollapsed24, 24},
				{"80col_collapsed_1001chars", scrCollapsedCJK, 80},
				{"future_unknown_chip", r80 + "\n> [25 lines pasted]\n" + r80 + "\n? for shortcuts\n", 80},
				{"inline_grey_fold_up", scr999, 40},
				{"literal_unfolded_arrow", scrLit, 40},
				{"media_attachment_chip", r40 + "\n  ▸ 📎 1 media attached\n> \n" + r40 + "\n? for shortcuts\n", 40},
			} {
				if !runPostPasteGateAwk(aw.bin, tc.scr, tc.cols) {
					t.Fatalf("[%s] valid post-paste case %s should pass", aw.name, tc.name)
				}
			}

			// Hard safety violations fail closed across all 4 AWKs.
			for _, tc := range []struct {
				name string
				scr  string
				cols int
			}{
				{"empty_box", r40 + "\n> \n" + r40 + "\n? for shortcuts\n", 40},
				{"empty_interrupted", r40 + "\n  ⎿ Interrupted\n> \n" + r40 + "\n? for shortcuts\n", 40},
				{"shell_bang", r40 + "\n! rm -rf /\n" + r40 + "\nbash mode\n", 40},
				{"search_colon", r40 + "\n: find\n" + r40 + "\nsearch mode\n", 40},
				{"survey", "How was that response? (0: Skip, 1: Good, 2: Bad)\n", 40},
			} {
				if runPostPasteGateAwk(aw.bin, tc.scr, tc.cols) {
					t.Fatalf("[%s] invalid post-paste case %s must fail closed", aw.name, tc.name)
				}
			}
		})
	}

	// 4. Verify afree: script byte size stays well under 118,784 bytes (116 KiB).
	cmd := convoGatedCommand("afree:"+strings.Repeat("a", 64), "herdr", "", "w1:p1", "/run/herdr.sock", 123, 456, "11111111-1111-4111-8111-111111111111", 100, nil, 60)
	t.Logf("afree: convoGatedCommand size = %d bytes (limit 118784)", len(cmd))
	if len(cmd) >= 118784 {
		t.Fatalf("afree: convoGatedCommand exceeded 116 KiB budget: %d", len(cmd))
	}
}

// TestAgyClassfixV4PostPasteBlankFrameRetrySSH verifies that the SSH convoGated
// script retries transiently blank mid-redraw post-paste screens (exit 0 + Enter
// when "> hello" appears on retry) and refuses persistent blank screens with
// exit 5 + 0 Enter keys.
func TestAgyClassfixV4PostPasteBlankFrameRetrySSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only /proc test")
	}
	for _, bin := range []string{"sh", "python3", "awk", "sha256sum"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("missing " + bin)
		}
	}

	home := t.TempDir()
	paneID := "w1:p9"
	sockPath := filepath.Join(home, "fake.sock")
	agySID := "77777777-7777-4777-8777-777777777777"
	presDir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	if err := os.MkdirAll(presDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(presDir, agySID+".lock")
	if err := os.WriteFile(lockPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Start a dummy process named "agy" in its own PTY holding presence/<sid>.lock.
	child := exec.Command("python3", "-c", `
import ctypes, fcntl, os, pty, signal, sys, termios, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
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
	child.Env = append(os.Environ(), "HERDR_PANE_ID="+paneID, "HERDR_SOCKET_PATH="+sockPath, "HOME="+home)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	pr.Close()
	if err != nil {
		t.Fatal(err)
	}
	pidInt, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pidInt, syscall.SIGKILL) })
	statBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pidInt))
	if err != nil {
		t.Skip("no /proc")
	}
	rest := strings.Fields(string(statBytes)[strings.LastIndex(string(statBytes), ") ")+2:])
	start, err := strconv.ParseInt(rest[19], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	r40 := strings.Repeat("─", 40)
	idleEmpty := r40 + "\n> \n" + r40 + "\n? for shortcuts   auto · Gemini\n"
	pastedScr := r40 + "\n> hello\n" + r40 + "\n? for shortcuts   auto · Gemini\n"
	idleDig, ok := agyBoxDigestWithCols([]byte(idleEmpty), 40)
	if !ok {
		t.Fatal("failed to compute idleDig")
	}

	shimDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(home, "herdr_state")
	keysLog := filepath.Join(home, "herdr_keys.log")
	idleFile := filepath.Join(home, "idle.scr")
	pastedFile := filepath.Join(home, "pasted.scr")
	if err := os.WriteFile(idleFile, []byte(idleEmpty), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pastedFile, []byte(pastedScr), 0o600); err != nil {
		t.Fatal(err)
	}

	// Fake herdr CLI driven by FAKE_MODE ("transient" | "persistent"):
	// - Before send-text: returns idleEmpty.
	// - After send-text:
	//   * "transient": first capture returns "" (both recent and visible), subsequent captures return pastedScr.
	//   * "persistent": every capture returns "".
	herdrShim := fmt.Sprintf(`#!/bin/sh
state=%q
keyslog=%q
idle=%q
pasted=%q
sub=$2
case "$sub" in
  layout)
    printf '{"type":"pane_layout","layout":{"panes":[{"pane_id":"%s","focused":true,"rect":{"x":0,"y":0,"width":40,"height":24}}]}}\n'
    exit 0 ;;
  process-info)
    exit 1 ;;
  get)
    printf '{"pane":{"pane_id":"%s","cols":40}}\n'
    exit 0 ;;
  send-text)
    printf 'post0\n' >"$state"
    exit 0 ;;
  send-keys)
    shift 3
    printf '%%s\n' "$*" >>"$keyslog"
    exit 0 ;;
  read)
    src=visible
    while [ $# -gt 0 ]; do
      if [ "$1" = "--source" ]; then src=$2; fi
      shift
    done
    st=$(cat "$state" 2>/dev/null)
    case "$st" in
      post0)
        if [ "$FAKE_MODE" = "transient" ] && [ "$src" = "visible" ]; then
          printf 'post1\n' >"$state"
        fi
        exit 0 ;;
      post1)
        cat "$pasted"
        exit 0 ;;
      *)
        cat "$idle"
        exit 0 ;;
    esac ;;
esac
exit 0
`, stateFile, keysLog, idleFile, pastedFile, paneID, paneID)
	if err := os.WriteFile(filepath.Join(shimDir, "herdr"), []byte(herdrShim), 0o755); err != nil {
		t.Fatal(err)
	}

	origSysRunBase := convoSystemRunBase
	convoSystemRunBase = filepath.Join(home, "no-sys-run")
	t.Cleanup(func() { convoSystemRunBase = origSysRunBase })

	runSSH := func(mode string) (int, string) {
		_ = os.Remove(stateFile)
		_ = os.Remove(keysLog)
		cmdStr := convoGated("afree:"+idleDig, "herdr", "", paneID, sockPath, int64(pidInt), start, agySID, "5", nil, 0)
		c := exec.Command("sh", "-c", cmdStr)
		c.Env = append(os.Environ(),
			"HOME="+home,
			"PATH="+shimDir+":"+os.Getenv("PATH"),
			"XDG_RUNTIME_DIR="+home,
			"FAKE_MODE="+mode,
		)
		c.Stdin = strings.NewReader("hello")
		_, err := c.Output()
		exitCode := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exitCode = ee.ExitCode()
			} else {
				t.Fatalf("ssh script err (%s): %v", mode, err)
			}
		}
		kb, _ := os.ReadFile(keysLog)
		return exitCode, strings.TrimSpace(string(kb))
	}

	t.Run("transient_blank_then_draft_succeeds", func(t *testing.T) {
		code, keys := runSSH("transient")
		if code != 0 || keys != "enter" {
			t.Fatalf("SSH transient blank frame = (exit=%d, keys=%q), want exit 0 + enter", code, keys)
		}
	})

	t.Run("persistent_blank_refuses_exit_5_no_enter", func(t *testing.T) {
		code, keys := runSSH("persistent")
		if code != 5 || keys != "" {
			t.Fatalf("SSH persistent blank frame = (exit=%d, keys=%q), want exit 5 + empty keys", code, keys)
		}
	})
}

func TestAgyNarrowTruncatedActiveAgentFooterNoFalseNoInput(t *testing.T) {
	rule := strings.Repeat("─", 56)
	baseLines := func(agentRow string) string {
		return strings.Join([]string{
			"● Ran (git -C /home/dev/projects/app/...)",
			"● Spawned 1 subagent",
			"○ Scheduling 1 timer (ctrl+o to expand)",
			"",
			"  正在等待子智能体完成 corpId: null",
			"  归一化修复与回归单测。",
			"",
			rule,
			"> ",
			rule,
			"  ● [20:38:04] 4m timer running",
			agentRow,
			"",
			"? for shortcuts          auto · Gemini Carbon · high",
		}, "\n") + "\n"
	}

	cases := []struct {
		name string
		row  string
	}{
		{"ascii_ellipsis_after_paren", "  ● Agent(self: DingTalk Null CorpId Normalizer) ..."},
		{"unicode_ellipsis_after_paren", "  ● Agent(self: DingTalk Null CorpId Normalizer) …"},
		{"ascii_ellipsis_mid_paren", "  ● Agent(self: DingTalk Null ..."},
		{"unicode_ellipsis_mid_paren", "  ● Agent(self: DingTalk Null …"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scr := baseLines(tc.row)
			if !agyActiveItemRowRe.MatchString(tc.row) {
				t.Fatalf("agyActiveItemRowRe failed to match %q", tc.row)
			}
			if _, ok := agyBoxDigestWithCols([]byte(scr), 56); !ok {
				t.Fatalf("agyBoxDigestWithCols returned ok=false for %s", tc.name)
			}
			if b := inspectScreenBlocker("agy", scr, false); b.Code != "" {
				t.Fatalf("inspectScreenBlocker returned %+v, want empty blocker", b)
			}
			idle, intr := agyScreenIdleBoxState(scr, 56)
			if !idle || intr {
				t.Fatalf("agyScreenIdleBoxState = (%v, %v), want (true, false)", idle, intr)
			}
		})
	}

	// Negative guard: col-0 assistant markdown starting with "● Agent(foo) ..."
	// MUST NOT match agyActiveItemRowRe and MUST NOT be accepted as an active footer.
	col0Line := "● Agent(foo) explained below"
	if agyActiveItemRowRe.MatchString(col0Line) {
		t.Fatalf("col-0 assistant line %q must NOT match agyActiveItemRowRe", col0Line)
	}
	nonBoxed := strings.Join([]string{
		rule,
		"> ",
		rule,
		col0Line,
		"? for shortcuts          auto · Gemini Carbon · high",
	}, "\n") + "\n"
	if _, ok := agyBoxDigestWithCols([]byte(nonBoxed), 56); ok {
		t.Fatalf("col-0 assistant output below divider must NOT be accepted as an active box footer")
	}
	if b := inspectScreenBlocker("agy", nonBoxed, false); b.Code != "no_input" {
		t.Fatalf("expected no_input when col-0 assistant output sits below box divider, got %+v", b)
	}
}
