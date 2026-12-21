//go:build linux

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestAgyBoxContextDividerAndHasText(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctx14 := "────── 14% · 28k/200k ctx ──────────────"
	ctx18 := "────── 18% · 36k/200k ctx ──────────────"
	ctx1m := "── 5% · 50k/1m ctx ──"

	// 1. contextDivider tick (14% -> 18%) yields identical digest for same box.
	empty14 := ctx14 + "\n> \n" + rule + "\n"
	empty18 := ctx18 + "\n> \n" + rule + "\n"
	d14, ok1 := agyBoxDigest(empty14)
	d18, ok2 := agyBoxDigest(empty18)
	if !ok1 || !ok2 || d14 != d18 {
		t.Fatalf("empty contextDivider digests differ: (%q,%v) vs (%q,%v)", d14, ok1, d18, ok2)
	}
	if box, _ := agyBox(empty14); agyBoxHasText(box) {
		t.Fatalf("empty box must report agyBoxHasText=false")
	}

	// 2. P0-2: literal placeholder text in plain box is NEVER stripped from digest.
	literal14 := ctx14 + "\n> Type your message or @path/to/file\n" + rule + "\n"
	literal18 := ctx18 + "\n> Type your message or @path/to/file\n" + rule + "\n"
	dl14, ok3 := agyBoxDigest(literal14)
	dl18, ok4 := agyBoxDigest(literal18)
	if !ok3 || !ok4 || dl14 != dl18 {
		t.Fatalf("literal draft contextDivider digests differ: (%q,%v) vs (%q,%v)", dl14, ok3, dl18, ok4)
	}
	if dl14 == d14 {
		t.Fatalf("P0-2 violation: literal placeholder text collided with empty box digest")
	}
	if box, _ := agyBox(literal14); !agyBoxHasText(box) {
		t.Fatalf("literal draft must report agyBoxHasText=true")
	}

	// 3. Auxiliary header lines before ">": "⎿ Interrupted" alone is empty,
	//    while folded draft lines ("↑ N more lines") or attachments ("📎") MUST
	//    mark agyBoxHasText=true so hidden drafts/media are never overwritten (P0-2).
	auxNoticeOnly := strings.Join([]string{
		ctx1m,
		"  ⎿ Interrupted",
		">   ",
		rule,
	}, "\n")
	boxAuxNotice, ok := agyBox(auxNoticeOnly)
	if !ok {
		t.Fatalf("agyBox(auxNoticeOnly) = false, want true")
	}
	if agyBoxHasText(boxAuxNotice) {
		t.Fatalf("agyBoxHasText(auxNoticeOnly) = true, want false")
	}

	auxFoldedAttachEmptyPrompt := strings.Join([]string{
		ctx1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (12 KB)",
		"  ⎿ Interrupted",
		">   ",
		rule,
	}, "\n")
	boxAuxHidden, ok := agyBox(auxFoldedAttachEmptyPrompt)
	if !ok {
		t.Fatalf("agyBox(auxFoldedAttachEmptyPrompt) = false, want true")
	}
	if !agyBoxHasText(boxAuxHidden) {
		t.Fatalf("agyBoxHasText(auxFoldedAttachEmptyPrompt) = false, want true (P0-2)")
	}

	auxDraft := strings.Join([]string{
		ctx1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (12 KB)",
		"  ⎿ Interrupted",
		"> fix parser",
		rule,
	}, "\n")
	boxAuxDraft, ok := agyBox(auxDraft)
	if !ok || !agyBoxHasText(boxAuxDraft) {
		t.Fatalf("agyBox(auxDraft) = (ok=%v, hasText=%v), want (true, true)", ok, agyBoxHasText(boxAuxDraft))
	}

	// 4. ParseGate handles abox:<digest> cleanly.
	pg := parseGate("abox:" + dl14)
	if pg.gate != "abox" || pg.agy != dl14 || pg.approvalDisabled {
		t.Fatalf("parseGate(abox) = %+v", pg)
	}
	if got := ActionCapForGate("abox:" + dl14); got == "" {
		t.Fatalf("ActionCapForGate(abox) returned empty")
	}
}

func TestAgyNonInterFromArgs(t *testing.T) {
	for _, args := range [][]string{
		{"agy", "server", "status"},
		{"agy", "usage"},
		{"agy", "models"},
		{"agy", "conversations", "list"},
		{"agy", "agentview"},
		{"agy", "login"},
		{"agy", "logout"},
		{"agy", "--hub"},
		{"agy", "--hub=true"},
		{"agy", "--hub-port", "4400", "--hub"},
		{"agy", "-p", "hello"},
	} {
		if !agyNonInterFromArgs(args) {
			t.Errorf("agyNonInterFromArgs(%v) = false, want true", args)
		}
	}
	for _, args := range [][]string{
		{"agy"},
		{"agy", "--mode", "auto", "--effort", "xhigh", "--sandbox"},
		{"agy", "-r", "11111111-2222-4333-8444-555555555555"},
		{"agy", "--model", "gemini-api:custom-v1"},
	} {
		if agyNonInterFromArgs(args) {
			t.Errorf("agyNonInterFromArgs(%v) = true, want false", args)
		}
	}
}

func TestAgyBoxRound2SecurityAndParity(t *testing.T) {
	rule := strings.Repeat("─", 48)
	ctx14 := "────── 14% · 28k/200k ctx ──────────────"

	// P0-1: Stale scrollback box above permission prompt or picker must NOT match.
	stalePerm := strings.Join([]string{
		ctx14,
		"> old draft",
		rule,
		"Requesting permission for:",
		"> 1. Allow once",
		"  2. Deny",
		"enter Confirm · esc Skip",
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	if _, ok := agyBox(stalePerm); ok {
		t.Fatalf("P0-1: corrald agyBox matched stale box above permission prompt")
	}
	stalePicker := strings.Join([]string{
		rule,
		"> /model",
		rule,
		"Choose a model",
		"> Gemini 4 Neon (High)",
		"↑/↓ Navigate · Enter Select · Esc Back",
	}, "\n")
	if _, ok := agyBox(stalePicker); ok {
		t.Fatalf("P0-1: corrald agyBox matched stale box above picker")
	}

	// P1-1 & P1-5: Grey placeholder vs non-grey same-text draft (colon-SGR truecolor).
	greyPlaceholder := ctx14 + "\n> \x1b[38:2::132:130:128mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	emptyPlain := ctx14 + "\n> \n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	realDraft := ctx14 + "\n> \x1b[38:2::255:255:255mType your message or @path/to/file\x1b[0m\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	dGrey, okG := agyBoxDigest(greyPlaceholder)
	dEmpty, okE := agyBoxDigest(emptyPlain)
	dReal, okR := agyBoxDigest(realDraft)
	if !okG || !okE || !okR {
		t.Fatalf("digests failed: grey=%v empty=%v real=%v", okG, okE, okR)
	}
	if dGrey != dEmpty {
		t.Fatalf("grey placeholder digest %q != empty digest %q", dGrey, dEmpty)
	}
	if dReal == dGrey {
		t.Fatalf("P1-1: non-grey real draft collided with grey placeholder digest %q", dGrey)
	}
	if box, _ := agyBox(greyPlaceholder); agyBoxHasText(box) {
		t.Fatalf("grey placeholder must have agyBoxHasText=false")
	}
	if box, _ := agyBox(realDraft); !agyBoxHasText(box) {
		t.Fatalf("non-grey real draft must have agyBoxHasText=true")
	}

	// P1-2: Multi-line draft with pasted indented and column-0 horizontal rules.
	pastedA := rule + "\n> first\n  " + strings.Repeat("─", 24) + "\n  second\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	pastedB := strings.Replace(pastedA, "  second", "  second changed", 1)
	da, oka := agyBoxDigest(pastedA)
	db, okb := agyBoxDigest(pastedB)
	if !oka || !okb || da == db {
		t.Fatalf("P1-2 indented rule: da=(%q,%v) db=(%q,%v)", da, oka, db, okb)
	}
	col0A := rule + "\n> first\n" + strings.Repeat("─", 24) + "\nsecond\n" + rule + "\n? for shortcuts   auto · Gemini 4 Neon · high\n"
	col0B := strings.Replace(col0A, "\nsecond\n", "\nsecond changed\n", 1)
	ca, okca := agyBoxDigest(col0A)
	cb, okcb := agyBoxDigest(col0B)
	if !okca || !okcb || ca == cb {
		t.Fatalf("P1-2 col-0 pasted rule: ca=(%q,%v) cb=(%q,%v)", ca, okca, cb, okcb)
	}

	// P2-5: 65-line draft box (> 60, <= 88) must match.
	tall := []string{ctx14, "> line 1"}
	for i := 2; i <= 65; i++ {
		tall = append(tall, "  line body")
	}
	tall = append(tall, rule, "? for shortcuts   auto · Gemini 4 Neon · high")
	boxTall, okTall := agyBox(strings.Join(tall, "\n"))
	if !okTall || !agyBoxHasText(boxTall) {
		t.Fatalf("P2-5 tall 65-line box: ok=%v hasText=%v", okTall, agyBoxHasText(boxTall))
	}
}

func TestAgyPhase1GeometricLocatorParity(t *testing.T) {
	r100 := strings.Repeat("─", 100)
	r60 := strings.Repeat("─", 60)
	r58 := strings.Repeat("─", 58)
	r48 := strings.Repeat("─", 48)
	r46 := strings.Repeat("─", 46)
	padDiv := func(left, mid string, total int) string {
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
	}{
		{
			name: "01_dingtalk_live_active_items",
			scr: strings.Join([]string{
				"● Investigating Wave 3 diff...",
				r100,
				">",
				r100,
				"  ● Agent(research: Adversarial Wave 3 Diff Reviewer) · Gemini 4 Carbon  Running command · 12m11s",
				r100,
				"auto · Gemini 4 Neon · xhigh",
			}, "\n"),
			cols: 100, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "02_active_items_multiline_scroll_hints",
			scr: strings.Join([]string{
				r100,
				"> \x1b[90mAsk anything...\x1b[0m",
				r100,
				"  ↑ 2 more",
				"  ● Agent(research: Audit A) · Gemini 4 Carbon  Reading files · 4m05s",
				"  ↓ 3 more",
				r100,
				"esc to cancel   auto · Gemini 4 Neon · xhigh",
			}, "\n"),
			cols: 100, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "03_two_shift_alert_plus_active_items",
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
			cols: 100, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "04_bottom_ctx_0_percent",
			scr:  r48 + "\n> \n" + padDiv("────", " ctx 0% ", 48) + "\n? for shortcuts   auto · Gemini 4 Neon · high",
			cols: 48, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "05_bottom_ctx_42_percent",
			scr:  r48 + "\n> \n" + padDiv("────", " ctx 42% · 84k/200k ", 48) + "\n? for shortcuts   auto · Gemini 4 Neon · high",
			cols: 48, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "06_halloween_themed",
			scr:  padDiv("──────────────────", " /^v^\\ ", 48) + "\n> \n" + padDiv("──────────────────", " /^v^\\ ", 48) + "\n? for shortcuts",
			cols: 48, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "07_history_cols_48",
			scr:  r46 + "\n> old 1\n" + r46 + "\n> old 2",
			cols: 48, wantOK: false,
		},
		{
			name: "08_history_cols_60",
			scr:  r58 + "\n> old 1\n" + r58 + "\nesc to cancel",
			cols: 60, wantOK: false,
		},
		{
			name: "09_real_prompt_cols_60",
			scr:  r58 + "\n> old 1\n" + r60 + "\n> \n" + r60 + "\n? for shortcuts",
			cols: 60, wantOK: true, wantHasText: false, wantChev: '>',
		},
		{
			name: "10_history_cols_62",
			scr:  r60 + "\n> old 1\n" + r60 + "\nesc to cancel",
			cols: 62, wantOK: false,
		},
		{
			name: "11_history_cols_100",
			scr:  r60 + "\n> old 1\n" + r60 + "\nesc to cancel",
			cols: 100, wantOK: false,
		},
		{
			name: "12_expanded_view",
			scr:  r60 + "\n  Full Command\n" + r60 + "\n> rm -rf /tmp/foo\n  pgup/pgdn scroll Full Command · enter confirm · esc back",
			cols: 60, wantOK: false,
		},
		{
			name: "13_autocomplete_slash_mo",
			scr:  r60 + "\n> /mo\n" + r60 + "\n  > /model  Switch\n  ↑/↓ Navigate · enter Select · tab Complete\n  esc to cancel",
			cols: 60, wantOK: true, wantHasText: true, wantChev: '>',
		},
		{
			name: "14_autocomplete_at_file",
			scr:  r60 + "\n> @src/main.go\n" + r60 + "\n  > src/main.go\n  ↑/↓ Navigate · enter Select · tab Complete\n  esc to cancel",
			cols: 60, wantOK: true, wantHasText: true, wantChev: '>',
		},
		{
			name: "15_autocomplete_empty_rejected",
			scr:  r60 + "\n> \x1b[90mAsk anything...\x1b[0m\n" + r60 + "\n  > /model\n  ↑/↓ Navigate · enter Select · tab Complete",
			cols: 60, wantOK: false,
		},
		{
			name: "16_empty_bang",
			scr:  r48 + "\n! \n" + r48 + "\nbash mode",
			cols: 48, wantOK: true, wantHasText: false, wantChev: '!',
		},
		{
			name: "17_empty_colon",
			scr:  r48 + "\n: \n" + r48 + "\nreverse-i-search",
			cols: 48, wantOK: true, wantHasText: false, wantChev: ':',
		},
		{
			name: "18_bang_draft_and_compaction_cancelled",
			scr:  r48 + "\n  ⎿ Compaction cancelled\n! ls -la\n" + r48 + "\nbash mode",
			cols: 48, wantOK: true, wantHasText: true, wantChev: '!',
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			box, ok := agyBoxWithCols(tc.scr, tc.cols)
			if ok != tc.wantOK {
				t.Fatalf("corrald agyBoxWithCols ok=%v, want %v (box=%q)", ok, tc.wantOK, box)
			}
			if tc.wantOK {
				if got := agyBoxHasText(box); got != tc.wantHasText {
					t.Fatalf("agyBoxHasText=%v, want %v", got, tc.wantHasText)
				}
				if got := agyBoxChevron(box); got != tc.wantChev {
					t.Fatalf("agyBoxChevron=%q, want %q", got, tc.wantChev)
				}
			}
		})
	}

	// Bottom ctx 0% -> 15% tick digest identity.
	d0, ok0 := agyBoxDigestWithCols(r48+"\n> \n"+padDiv("────", " ctx 0% ", 48)+"\n? for shortcuts", 48)
	d15, ok15 := agyBoxDigestWithCols(r48+"\n> \n"+padDiv("────", " ctx 15% · 30k/200k ", 48)+"\n? for shortcuts", 48)
	if !ok0 || !ok15 || d0 != d15 {
		t.Fatalf("corrald bottom ctx tick digest mismatch: (%q,%v) vs (%q,%v)", d0, ok0, d15, ok15)
	}

	// P0-3: Unicode NBSP (\u00A0) and CJK space (\u3000) are NOT ASCII whitespace.
	nbspBox, okNBSP := agyBoxWithCols(r48+"\n> \u00a0\n"+r48+"\n? for shortcuts", 48)
	if !okNBSP || !agyBoxHasText(nbspBox) {
		t.Fatalf("corrald NBSP must be treated as non-empty text: ok=%v box=%q", okNBSP, nbspBox)
	}

	// P1-4: 100-col CJK ("── 上下文 12% ──") and BMP emoji ("── ✨ ctx 5% ──") themed dividers.
	cjkDiv := "── 上下文 12% " + strings.Repeat("─", 86) // 2 + 1 + 6 + 5 + 86 = 100
	if w, _, ok := agyDividerMetrics(cjkDiv); !ok || w != 100 {
		t.Fatalf("cjkDiv width=%d ok=%v, want 100", w, ok)
	}
	if _, ok := agyBoxWithCols(cjkDiv+"\n> \n"+strings.Repeat("─", 100)+"\n? for shortcuts", 100); !ok {
		t.Fatalf("corrald failed to match 100-col CJK divider")
	}
	emojiDiv := "── ✨ ctx 5% " + strings.Repeat("─", 87) // 2 + 1 + 2 + 8 + 87 = 100
	if w, _, ok := agyDividerMetrics(emojiDiv); !ok || w != 100 {
		t.Fatalf("emojiDiv width=%d ok=%v, want 100", w, ok)
	}
	if _, ok := agyBoxWithCols(emojiDiv+"\n> \n"+strings.Repeat("─", 100)+"\n? for shortcuts", 100); !ok {
		t.Fatalf("corrald failed to match 100-col BMP emoji divider")
	}

	// P1-1: Folded "↑ 25 more lines" + 10 visible lines => agyBoxDraftLineCount >= 37.
	folded := []string{r48, "  ↑ 25 more lines", "> line 26"}
	for i := 27; i <= 35; i++ {
		folded = append(folded, "  line")
	}
	folded = append(folded, r48)
	if got := agyBoxDraftLineCount(folded); got < 37 {
		t.Fatalf("agyBoxDraftLineCount(folded 25+10) = %d, want >= 37", got)
	}
}

func spawnTestPTYChild(t *testing.T, cols int) int {
	t.Helper()
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("no /proc")
	}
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
		t.Fatalf("read pty child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || childPID <= 0 {
		t.Fatalf("bad pty child pid %q: %v", string(buf[:n]), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(childPID, syscall.SIGKILL) })
	return childPID
}

func TestHerdrExecutorGetPaneColsPTY(t *testing.T) {
	pid150 := spawnTestPTYChild(t, 150)
	pid94 := spawnTestPTYChild(t, 94)
	pid44 := spawnTestPTYChild(t, 44)

	home := t.TempDir()
	sockPath := filepath.Join(home, "herdr.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var mu sync.Mutex
	mode := "shell_pid"
	var methods []string
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				sc := bufio.NewScanner(conn)
				if !sc.Scan() {
					return
				}
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &req) != nil {
					return
				}
				mu.Lock()
				curMode := mode
				methods = append(methods, req.Method)
				mu.Unlock()
				var resp map[string]any
				switch req.Method {
				case "pane.layout":
					// Wrong UI outer layout width (151 vs real PTY 150) must NEVER be used.
					resp = map[string]any{"id": req.ID, "result": map[string]any{
						"type": "pane_layout",
						"layout": map[string]any{
							"panes": []map[string]any{
								{"pane_id": "p1", "rect": map[string]any{"x": 0, "y": 0, "width": 151, "height": 40}},
							},
						},
					}}
				case "pane.process_info":
					switch curMode {
					case "shell_pid":
						resp = map[string]any{"id": req.ID, "result": map[string]any{
							"process_info": map[string]any{
								"pane_id":   "p1",
								"shell_pid": pid150,
								"foreground_processes": []map[string]any{
									{"pid": pid94, "name": "agy"},
								},
							},
						}}
					case "fg_pid":
						resp = map[string]any{"id": req.ID, "result": map[string]any{
							"process_info": map[string]any{
								"pane_id":   "p1",
								"shell_pid": 0,
								"foreground_processes": []map[string]any{
									{"pid": pid94, "name": "agy"},
								},
							},
						}}
					default:
						resp = map[string]any{"id": req.ID, "error": map[string]any{"code": "unknown_method", "message": "not supported"}}
					}
				case "pane.get":
					switch curMode {
					case "fallback_get":
						resp = map[string]any{"id": req.ID, "result": map[string]any{
							"pane": map[string]any{"pane_id": "p1", "cols": 84},
						}}
					case "small_cols":
						resp = map[string]any{"id": req.ID, "result": map[string]any{
							"pane": map[string]any{"pane_id": "p1", "cols": 8},
						}}
					default:
						resp = map[string]any{"id": req.ID, "result": map[string]any{
							"pane": map[string]any{"pane_id": "p1"},
						}}
					}
				}
				b, _ := json.Marshal(resp)
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()

	uid := uint32(os.Geteuid())
	val := NewPathValidator(home, uid, "/proc")
	val.UpdateHerdrSockets("test", []string{sockPath})
	exec := NewHerdrExecutorForTest(uid, "/proc", val)

	// 1. Primary path: pane.process_info -> real PTY TIOCGWINSZ (150), never calling pane.layout or pane.get.
	if got := exec.GetPaneCols(context.Background(), sockPath, "p1"); got != 150 {
		t.Fatalf("GetPaneCols(shell_pid) = %d, want 150", got)
	}
	mu.Lock()
	if len(methods) != 1 || methods[0] != "pane.process_info" {
		t.Fatalf("expected single pane.process_info RPC, got %v", methods)
	}
	mode = "fg_pid"
	methods = nil
	mu.Unlock()

	// 2. Primary path via foreground_processes[].pid when shell_pid is absent (94).
	if got := exec.GetPaneCols(context.Background(), sockPath, "p1"); got != 94 {
		t.Fatalf("GetPaneCols(fg_pid) = %d, want 94", got)
	}
	mu.Lock()
	if len(methods) != 1 || methods[0] != "pane.process_info" {
		t.Fatalf("expected single pane.process_info RPC for fg_pid, got %v", methods)
	}
	mode = "fallback_get"
	methods = nil
	mu.Unlock()

	// 3. Fallback path: pane.process_info errors -> dials fresh connection for pane.get and returns 84.
	if got := exec.GetPaneCols(context.Background(), sockPath, "p1"); got != 84 {
		t.Fatalf("GetPaneCols(fallback_get) = %d, want 84", got)
	}
	mu.Lock()
	if len(methods) != 2 || methods[0] != "pane.process_info" || methods[1] != "pane.get" {
		t.Fatalf("expected [pane.process_info pane.get], got %v", methods)
	}
	mode = "none"
	methods = nil
	mu.Unlock()

	// 4. Both unavailable -> returns 0 (never falls back to pane.layout).
	if got := exec.GetPaneCols(context.Background(), sockPath, "p1"); got != 0 {
		t.Fatalf("GetPaneCols(none) = %d, want 0", got)
	}
	mu.Lock()
	if len(methods) != 2 || methods[0] != "pane.process_info" || methods[1] != "pane.get" {
		t.Fatalf("expected [pane.process_info pane.get], got %v", methods)
	}
	mode = "small_cols"
	methods = nil
	mu.Unlock()

	// 5. pane.get cols < 12 is ignored -> returns 0.
	if got := exec.GetPaneCols(context.Background(), sockPath, "p1"); got != 0 {
		t.Fatalf("GetPaneCols(small_cols) = %d, want 0", got)
	}

	// 6. gatedRun.agyPaneCols falls back to r.p.PID PTY TIOCGWINSZ when GetPaneCols returns 0.
	loc, err := NewLocator(LocatorOptions{Home: home, UID: &uid})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, NewTmuxExecutor(home), exec)
	gr := &gatedRun{
		ps:  ps,
		ctx: context.Background(),
		p: proto.PaneSendParams{
			Mode:   "herdr",
			Pane:   "p1",
			Socket: sockPath,
			PID:    int64(pid44),
		},
	}
	if got := gr.agyPaneCols(); got != 44 {
		t.Fatalf("gatedRun.agyPaneCols(pid44 fallback) = %d, want 44", got)
	}
}

func TestAgyRealHerdrCapturesPTYColsRegression(t *testing.T) {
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
			}, "\n")

			// Real PTY column width succeeds and recognizes empty ">" input box.
			box, ok := agyBoxWithCols(scr, tc.ptyCols)
			if !ok {
				t.Fatalf("corrald agyBoxWithCols(ptyCols=%d) = false, want true", tc.ptyCols)
			}
			if agyBoxHasText(box) {
				t.Fatalf("corrald agyBoxHasText = true, want false (box=%q)", box)
			}
			if got := agyBoxChevron(box); got != '>' {
				t.Fatalf("corrald agyBoxChevron = %q, want '>'", got)
			}
			dig, okDig := agyBoxDigestWithCols(scr, tc.ptyCols)
			if !okDig || dig == "" {
				t.Fatalf("corrald agyBoxDigestWithCols(ptyCols=%d) = (%q, %v)", tc.ptyCols, dig, okDig)
			}

			// Wrong pane.layout rect.width reproduces the regression and fails.
			if _, okWrong := agyBoxWithCols(scr, tc.wrongLayoutW); okWrong {
				t.Fatalf("expected wrong layout width %d to fail matching %d-col dividers", tc.wrongLayoutW, tc.ptyCols)
			}

			// Stale history divider alone is STILL rejected when real PTY cols are supplied.
			histOnly := strings.Join([]string{
				rHist,
				"> stale history prompt",
				rHist,
				"? for shortcuts   auto · Gemini Neon · high",
			}, "\n")
			if _, okHist := agyBoxWithCols(histOnly, tc.ptyCols); okHist {
				t.Fatalf("stale %d-col history divider must be rejected at ptyCols=%d", tc.histCols, tc.ptyCols)
			}
		})
	}
}

func TestCorraldAgyProactiveFeedbackSurveyVirtualBox(t *testing.T) {
	wantDigest := sha256Hex([]byte(agyCanonicalTopRule + "\n?\n" + agyCanonicalTopRule + "\n"))

	survey80 := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n")
	survey48 := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good   [2] Fine",
		"[3] Bad   [0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n")
	surveyAfterNumberedList := strings.Join([]string{
		"● Done. Summary:",
		"1. Update docs",
		"2. Add tests",
		"",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n")
	survey48PTYHardWrap := strings.Join([]string{
		"  SURVEY_ANCHOR_READY_9921",
		"",
		"How's the CLI experience so far? Help us improve",
		":",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n")
	survey32NarrowWithNumberedList := strings.Join([]string{
		"● Done. Summary:",
		"  1. First item",
		"How's the CLI experience so",
		"far? Help us improve:",
		"[1] Good  [2] Fine  [3] Bad",
		"[0] Skip",
		"",
		"? for shortcuts   auto · Gemini Carbon · high",
	}, "\n")
	survey47WrappedAcceptEdits := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"? for shortcuts   accept edits · Gemini Carbon",
		"· high",
	}, "\n")
	survey47NarrowAcceptEdits := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   accept edits · Gemini Carbon · high",
	}, "\n")
	survey47NarrowAgentBadge := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   ⚑ 1 needs you · alt+[ agents",
	}, "\n")
	survey47AltAgentsOnly := strings.Join([]string{
		"● Done.",
		"",
		"How's the CLI experience so far? Help us",
		"improve:",
		"[1] Good  [2] Fine  [3] Bad  [0] Skip",
		"",
		"   alt+[ agents",
	}, "\n")

	for _, tc := range []struct {
		name string
		scr  string
		cols int
	}{
		{"80col", survey80, 80},
		{"48col_wrapped", survey48, 48},
		{"after_numbered_list", surveyAfterNumberedList, 80},
		{"48col_pty_hard_wrap_colon", survey48PTYHardWrap, 48},
		{"32col_narrow_wrap_after_numbered_list", survey32NarrowWithNumberedList, 32},
		{"47col_wrapped_accept_edits_space", survey47WrappedAcceptEdits, 47},
		{"47col_narrow_accept_edits_space", survey47NarrowAcceptEdits, 47},
		{"47col_narrow_agent_badge", survey47NarrowAgentBadge, 47},
		{"47col_alt_agents_only", survey47AltAgentsOnly, 47},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, ok := agyBoxWithCols(tc.scr, tc.cols)
			if !ok {
				t.Fatalf("corrald agyBoxWithCols(%s) = false, want true", tc.name)
			}
			if got := agyBoxChevron(box); got != '?' {
				t.Fatalf("corrald agyBoxChevron = %q, want '?'", got)
			}
			if agyBoxHasText(box) {
				t.Fatalf("corrald agyBoxHasText = true, want false")
			}
			if dig, okDig := agyBoxDigestWithCols(tc.scr, tc.cols); !okDig || dig != wantDigest {
				t.Fatalf("corrald agyBoxDigest = (%q, %v), want %q", dig, okDig, wantDigest)
			}
		})
	}

	// Running turn with "esc to cancel", subagent views, and transcript views quoting
	// survey text MUST NOT match as an idle feedback survey.
	runningWithFeedback := strings.Join([]string{
		"● Running (cd /srv/workspace/app && node scripts/check.mjs)",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"esc to cancel                                          auto · Gemini Carbon · high",
	}, "\n")
	subagentQuotingSurvey := strings.Join([]string{
		"Viewing subagent (research-1)",
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"esc to return · ctrl+o",
	}, "\n")
	transcriptQuotingSurvey := strings.Join([]string{
		"transcript · (1–40 of 120 lines)",
		"● Example:",
		"  How's the CLI experience so far? Help us improve:",
		"  [1] Good  [2] Fine  [3] Bad  [0] Skip",
		"ctrl+o to return · ↑/↓ scroll",
	}, "\n")
	bareColonPrompt := strings.Join([]string{
		"● Done.",
		":",
		"? for shortcuts           auto · Gemini Carbon · high",
	}, "\n")
	runningWithAgentBadge := strings.Join([]string{
		"● Running command...",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good   [2] Fine   [3] Bad   [0] Skip",
		"",
		"esc to cancel      ⚑ 1 needs you · alt+[ agents",
	}, "\n")
	for _, tc := range []struct {
		name string
		scr  string
	}{
		{"running_with_esc_to_cancel", runningWithFeedback},
		{"running_with_esc_to_cancel_and_agent_badge", runningWithAgentBadge},
		{"subagent_quoting_survey", subagentQuotingSurvey},
		{"transcript_quoting_survey", transcriptQuotingSurvey},
		{"bare_colon_line_not_survey", bareColonPrompt},
	} {
		if _, ok := agyBoxWithCols(tc.scr, 80); ok {
			t.Fatalf("corrald agyBoxWithCols matched %s, want false", tc.name)
		}
	}
}

func wrapAgyTextAt(prefix, contIndent, body string, cols int, hard bool) []string {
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

func TestAgyClassfixV3CorraldMatrixAndGates(t *testing.T) {
	widths := []int{36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 57, 58, 59, 60, 80, 120}

	// 1. 36-48, 57-60, 80, 120 col soft & hard wrapped aux headers + expanded attachments.
	for _, cols := range widths {
		rule := strings.Repeat("─", cols)
		for _, hard := range []bool{false, true} {
			// Interrupted notice wrapped.
			intLines := wrapAgyTextAt("  ⎿ ", "    ", "Interrupted · What should Antigravity CLI do instead?", cols, hard)
			scrInt := strings.Join(append(append([]string{rule}, intLines...), "> ", rule, "? for shortcuts"), "\n")
			box, ok := agyBoxWithCols(scrInt, cols)
			if !ok || agyBoxHasText(box) || agyBoxChevron(box) != '>' {
				t.Fatalf("cols=%d hard=%v interrupted: ok=%v hasText=%v chev=%q", cols, hard, ok, agyBoxHasText(box), agyBoxChevron(box))
			}

			// Compaction cancelled. notice wrapped.
			cmpLines := wrapAgyTextAt("  ⎿ ", "    ", "Compaction cancelled. Conversation was not compacted.", cols, hard)
			scrCmp := strings.Join(append(append([]string{rule}, cmpLines...), "> ", rule, "? for shortcuts"), "\n")
			boxCmp, okCmp := agyBoxWithCols(scrCmp, cols)
			if !okCmp || agyBoxHasText(boxCmp) || agyBoxChevron(boxCmp) != '>' {
				t.Fatalf("cols=%d hard=%v compaction: ok=%v hasText=%v chev=%q", cols, hard, okCmp, agyBoxHasText(boxCmp), agyBoxChevron(boxCmp))
			}

			// Expanded attachment header + numbered attachment detail row MUST mark hasText=true.
			attHdr := wrapAgyTextAt("  ▾ 📎 ", "    ", "1 media attached (ctrl+o to collapse)", cols, hard)
			attRow := wrapAgyTextAt("    1. ", "      ", "demo.png · image/png · 24 KB", cols, hard)
			attAll := append([]string{rule}, attHdr...)
			attAll = append(attAll, attRow...)
			attAll = append(attAll, "> ", rule, "? for shortcuts")
			boxAtt, okAtt := agyBoxWithCols(strings.Join(attAll, "\n"), cols)
			if !okAtt || !agyBoxHasText(boxAtt) {
				t.Fatalf("cols=%d hard=%v expanded attach: ok=%v hasText=%v", cols, hard, okAtt, agyBoxHasText(boxAtt))
			}
		}

		// Negative: arbitrary 3 indented lines MUST be rejected.
		arb := strings.Join([]string{
			rule,
			"    arbitrary line one",
			"    arbitrary line two",
			"    arbitrary line three",
			"> ",
			rule,
			"? for shortcuts",
		}, "\n")
		if _, ok := agyBoxWithCols(arb, cols); ok {
			t.Fatalf("cols=%d arbitrary indented aux lines must be rejected", cols)
		}

		// Negative: numbered attachment detail row after COLLAPSED ▸ 📎 MUST be rejected.
		badCollapsed := strings.Join([]string{
			rule,
			"  ▸ 📎 1 media attached (ctrl+o to expand)",
			"    1. demo.png · image/png · 24 KB",
			"> ",
			rule,
			"? for shortcuts",
		}, "\n")
		if _, ok := agyBoxWithCols(badCollapsed, cols); ok {
			t.Fatalf("cols=%d numbered row after collapsed attachment must be rejected", cols)
		}
	}

	// 2. Hidden folded lines (↑/↓ N more lines, even grey ↓ line) MUST report agyBoxHasText=true.
	r48 := strings.Repeat("─", 48)
	foldedDownGrey := strings.Join([]string{
		r48,
		"> \x1b[90mType a message\x1b[0m",
		"  \x1b[90m↓ 4 more lines\x1b[0m",
		r48,
		"? for shortcuts",
	}, "\n")
	boxFD, okFD := agyBoxWithCols(foldedDownGrey, 48)
	if !okFD || !agyBoxHasText(boxFD) {
		t.Fatalf("folded ↓ 4 more lines (grey): ok=%v hasText=%v", okFD, agyBoxHasText(boxFD))
	}

	// 3. Strict 14-line validated active footer passes; unknown footer line rejects.
	r80 := strings.Repeat("─", 80)
	valid14 := []string{
		r80, "> ", r80,
		"  ↑ 2 more",
		"  ● Agent(a) running",
		"  ● Agent(b) running",
		"  ● Agent(c) running",
		"  ● Agent(d) running",
		"  ● Agent(e) running",
		"  ● Agent(f) running",
		"  ↓ 3 more",
		"  2 subagents · /agents",
		"  AI Credits: 420",
		"  Press Ctrl+C again to exit",
		"  Press ↑ to edit queued messages",
		"accept edits · Gemini Carbon",
		"· high",
	}
	if _, ok := agyBoxWithCols(strings.Join(valid14, "\n"), 80); !ok {
		t.Fatalf("valid 14-line active footer should match")
	}
	invalidFoot := strings.Join([]string{
		r80, "> ", r80,
		"Some unexpected modal body line",
		"accept edits · Gemini Carbon · high",
	}, "\n")
	if _, ok := agyBoxWithCols(invalidFoot, 80); ok {
		t.Fatalf("unknown non-active footer line must reject box")
	}

	// 4. New approvals, 2-line wrapped approval/trust, Esc later, /btw, subagent views excluded.
	for _, tc := range []struct {
		name string
		foot []string
	}{
		{"tool_call", []string{"Allow calling this tool?", "> 1. Yes"}},
		{"url_access", []string{"Allow access to this URL?", "> 1. Yes"}},
		{"remote_debug", []string{"Allow remote debugging?", "> 1. Yes"}},
		{"wrapped_trust_36", []string{"Do you trust the contents of this", "project?"}},
		{"wrapped_bypass_38", []string{"Allow sandbox bypass for command", "execution?"}},
		{"esc_later", []string{"Esc later"}},
		{"btw_card", []string{"Quick answer", "Press Enter/Esc to dismiss"}},
		{"subagent_readonly", []string{"Trajectory — Worker (3 steps)", "Read-only trajectory view · use /bots to return"}},
	} {
		scr := strings.Join(append([]string{r48, "> ", r48}, tc.foot...), "\n")
		if _, ok := agyBoxWithCols(scr, 48); ok {
			t.Fatalf("exclusion %s should reject box", tc.name)
		}
	}

	// 5. astop and aescp gate state classification + parseGate.
	if pg := parseGate("astop"); pg.gate != "astop" || pg.agy != "stop" {
		t.Fatalf("parseGate(astop) = %+v", pg)
	}
	if pg := parseGate("aescp"); pg.gate != "aescp" || pg.agy != "escp" {
		t.Fatalf("parseGate(aescp) = %+v", pg)
	}
	dig64 := strings.Repeat("a", 64)
	if pg := parseGate("aescp:" + dig64); pg.gate != "aescp" || pg.agy != dig64 {
		t.Fatalf("parseGate(aescp:<dig>) = %+v", pg)
	}

	workingScr := "● Running tests...\nesc to cancel   auto · Gemini Carbon · high\n"
	approvalScr := "Allow access to this URL?\n  https://example.com\n> 1. Allow once\n  2. Deny\n"
	pickerScr := "Quota limit reached\n> 1. Upgrade\n  2. Dismiss\nEsc to close\n"
	btwScr := "BTW note\nPress Enter/Esc to dismiss\n"
	subScr := "Trajectory — research (4 steps)\nRead-only trajectory view\nuse /bots to return\n"
	idleBoxScr := r48 + "\n> \n" + r48 + "\n? for shortcuts\n"

	if got := agyStopGateState(workingScr, 80); got != "ok" {
		t.Fatalf("agyStopGateState(working) = %q, want ok", got)
	}
	if got := agyStopGateState(approvalScr, 80); got != "waiting" {
		t.Fatalf("agyStopGateState(approval) = %q, want waiting", got)
	}
	for _, tc := range []struct {
		name, scr string
	}{{"picker", pickerScr}, {"btw", btwScr}, {"subagent", subScr}} {
		if got := agyStopGateState(tc.scr, 80); got != "dialog" {
			t.Fatalf("agyStopGateState(%s) = %q, want dialog", tc.name, got)
		}
		if !agyEscPanelSafe(tc.scr, 80) {
			t.Fatalf("agyEscPanelSafe(%s) = false, want true", tc.name)
		}
	}
	for _, tc := range []struct {
		name, scr string
	}{{"idle_box", idleBoxScr}, {"working", workingScr}, {"approval", approvalScr}} {
		if agyEscPanelSafe(tc.scr, 80) {
			t.Fatalf("agyEscPanelSafe(%s) = true, want false", tc.name)
		}
	}

	// 6. Round 2 (P1-1, P1-2, P2-1): cumulative footer whitelist, active-item col-0 ●,
	//    second status-bar wrap form, numbered Q&A exclusion, and wrapped subagent view.
	for _, cols := range []int{36, 40, 48} {
		r := strings.Repeat("─", cols)
		for _, mid := range []string{"Quota limit reached", "Esc cancel", "Esc to return", "Unknown modal notice"} {
			bad := r + "\n>\n" + r + "\n" + mid + "\n" + r + "\n"
			if box, ok := agyBoxWithCols(bad, cols); ok {
				t.Fatalf("P1-1 cols=%d mid=%q: agyBoxWithCols must reject abnormal footer, got %q", cols, mid, box)
			}
		}
		// Valid col-0 ● ActiveItemsModel row and trailing-dot wrapped status bar MUST pass.
		okActive := r + "\n>\n" + r + "\n● [00:12] Worker 1 running\n"
		if _, ok := agyBoxWithCols(okActive, cols); !ok {
			t.Fatalf("P2-1 cols=%d: col-0 ● active item row must pass agyBoxWithCols", cols)
		}
		okWrap2 := r + "\n>\n" + r + "\naccept edits · Gemini Carbon ·\nhigh\n"
		if _, ok := agyBoxWithCols(okWrap2, cols); !ok {
			t.Fatalf("P2-1 cols=%d: trailing-dot wrapped status bar must pass agyBoxWithCols", cols)
		}
	}
	// Cumulative > 14 non-blank footer lines across upward shift MUST be rejected.
	var manyFooter []string
	manyFooter = append(manyFooter, r48, ">", r48)
	for i := 0; i < 10; i++ {
		manyFooter = append(manyFooter, fmt.Sprintf("  ● [00:%02d] Worker %d running", i, i))
	}
	manyFooter = append(manyFooter, r48)
	for i := 0; i < 5; i++ {
		manyFooter = append(manyFooter, fmt.Sprintf("  ● [01:%02d] Task %d running", i, i))
	}
	if _, ok := agyBoxWithCols(strings.Join(manyFooter, "\n")+"\n", 48); ok {
		t.Fatalf("P1-1: >14 cumulative footer lines across shift must be rejected")
	}

	// P1-2: AskQuestionModel without strong heading -> waiting (not closable picker!).
	qaNoHeading := "Which color?\n› 1. Red\n  2. Blue\nEnter confirm · Esc cancel\n"
	if agyEscPanelSafe(qaNoHeading, 48) {
		t.Fatalf("P1-2: numbered Q&A menu with Enter confirm · Esc cancel must NOT be agyEscPanelSafe")
	}
	if got := agyStopGateState(qaNoHeading, 48); got != "waiting" {
		t.Fatalf("P1-2: agyStopGateState(numbered Q&A) = %q, want waiting", got)
	}
	// P1-2: Subagent view + working cancel -> astop=dialog, aescp=false.
	subWorking := "Viewing subagent: Researcher\nesc to cancel\n"
	if agyEscPanelSafe(subWorking, 48) {
		t.Fatalf("P1-2: subagent + esc to cancel must NOT be agyEscPanelSafe")
	}
	if got := agyStopGateState(subWorking, 48); got != "dialog" {
		t.Fatalf("P1-2: agyStopGateState(subagent+working) = %q, want dialog", got)
	}
	// P1-2: Long subagent trajectory with wrapped read-only footer -> astop=dialog.
	wrappedSub := "step 40: reading file\nstep 41: done\nRead-only trajectory\nview · use /bots\nto return\n"
	if got := agyStopGateState(wrappedSub, 40); got != "dialog" {
		t.Fatalf("P1-2: agyStopGateState(wrapped subagent) = %q, want dialog", got)
	}
	// P1-2: Unknown non-working non-boxed screen -> astop=dialog (refuse blind Esc).
	if got := agyStopGateState("Unrecognized panel\nPlease choose an action\n", 48); got != "dialog" {
		t.Fatalf("P1-2: agyStopGateState(unknown non-working) = %q, want dialog", got)
	}

	// P1-2 Round 3 + acceptance review: col-0 wrapped continuation, '?' continuation,
	// 5-line continuation, and historical "Quota limit reached" above "Which color?".
	for name, scr := range map[string]string{
		"indented_cont":   "Quota limit reached\nWhich color?\n› 1. Red for all of the primary buttons\n     and links\n  2. Blue\nEnter confirm · Esc cancel\n",
		"col0_cont":       "Which color?\n› 1. Red for all of the primary buttons\nand links\n  2. Blue\nEnter confirm · Esc cancel\n",
		"qmark_cont":      "Which color?\n› 1. Red for all of the primary buttons\n   ?\n  2. Blue\nEnter confirm · Esc cancel\n",
		"five_line_cont":  "Which color?\n› 1. Red for all of the primary buttons\n  cont 1\n  cont 2\n  cont 3\n  cont 4\n  cont 5\n  2. Blue\nEnter confirm · Esc cancel\n",
		"hist_quota_col0": "Quota limit reached\nWhich color?\n› 1. Red for all of the primary buttons\nand links\n  2. Blue\nEnter confirm · Esc cancel\n",
		"quota_cont_opt2": "Which error?\n  1. Retry after\nQuota limit reached\n› 2. Skip\nEnter confirm · Esc cancel\n",
	} {
		if agyEscPanelSafe(scr, 40) {
			t.Fatalf("P1-A %s: numbered Q&A must NOT be agyEscPanelSafe", name)
		}
		if got := agyStopGateState(scr, 40); got != "waiting" {
			t.Fatalf("P1-A %s: agyStopGateState = %q, want waiting", name, got)
		}
	}
	wrappedRealPicker40 := "Quota limit reached\n› 1. Upgrade your plan for higher\n     monthly limits\n  2. Dismiss\nEsc cancel\n"
	if !agyEscPanelSafe(wrappedRealPicker40, 40) {
		t.Fatalf("P1-2 R3: real wrapped picker directly under Quota limit reached should remain agyEscPanelSafe")
	}

	// P1-A R3: ALL numbered menus with any Esc/confirm footer MUST start at "1.".
	for name, foot := range map[string]string{
		"enter_confirm": "Enter confirm · Esc cancel",
		"esc_cancel":    "Esc cancel",
		"esc_to_close":  "Esc to close",
		"enter_select":  "Enter select · Esc cancel",
	} {
		truncScr := "Quota limit reached\n> 2. Upgrade to keep going\n" + foot + "\n"
		if agyEscPanelSafe(truncScr, 40) {
			t.Fatalf("P1-A R3 %s (> 2.): must NOT be agyEscPanelSafe", name)
		}
		if got := agyStopGateState(truncScr, 40); got != "waiting" {
			t.Fatalf("P1-A R3 %s (> 2.): agyStopGateState = %q, want waiting", name, got)
		}
		truncNoCur := "Quota limit reached\n  2. Upgrade to keep going\n" + foot + "\n"
		if agyEscPanelSafe(truncNoCur, 40) {
			t.Fatalf("P1-A R3 %s (  2. no cursor): must NOT be agyEscPanelSafe", name)
		}
		if got := agyStopGateState(truncNoCur, 40); got != "waiting" {
			t.Fatalf("P1-A R3 %s (  2. no cursor): agyStopGateState = %q, want waiting", name, got)
		}
		validScr := "Quota limit reached\n> 1. Upgrade to keep going\n" + foot + "\n"
		if !agyEscPanelSafe(validScr, 40) {
			t.Fatalf("P1-A R3 %s (> 1.): should be agyEscPanelSafe", name)
		}
		if got := agyStopGateState(validScr, 40); got != "dialog" {
			t.Fatalf("P1-A R3 %s (> 1.): agyStopGateState = %q, want dialog", name, got)
		}
	}

	// P0-9 Round 3: active queue digest must never silently drop attachment bullets,
	// must fail closed on (ctrl+o to expand/collapse), and must preserve literal "(alt+m to send immediately)".
	r40 := strings.Repeat("─", 40)
	idleBox40 := r40 + "\n> \n" + r40 + "\nesc to cancel\n"
	qBase := "▸ one (alt+m to send immediately)\n" + idleBox40
	dBase, okBase := agyActiveQueuedDigestWithCols(qBase, 40)
	if !okBase || dBase != sha256Hex([]byte("one\n")) {
		t.Fatalf("P0-9 R3 baseline digest = (%q, %v), want sha256(one\\n)", dBase, okBase)
	}
	qAttachOld := "▸ 📎 old.txt\n▸ one (alt+m to send immediately)\n" + idleBox40
	qAttachNew := "▸ 📎 new.txt\n▸ one (alt+m to send immediately)\n" + idleBox40
	dOld, okOld := agyActiveQueuedDigestWithCols(qAttachOld, 40)
	dNew, okNew := agyActiveQueuedDigestWithCols(qAttachNew, 40)
	if !okOld || !okNew || dOld != sha256Hex([]byte("📎 old.txt\none\n")) || dNew != sha256Hex([]byte("📎 new.txt\none\n")) || dOld == dNew {
		t.Fatalf("P0-9 R3 attachment queue digests mismatch: old=(%q,%v) new=(%q,%v)", dOld, okOld, dNew, okNew)
	}
	for name, scr := range map[string]string{
		"ctrl_o_expand":   "▸ Explain (ctrl+o to expand)\n▸ one (alt+m to send immediately)\n" + idleBox40,
		"ctrl_o_collapse": "▸ Explain (ctrl+o to collapse)\n▸ one (alt+m to send immediately)\n" + idleBox40,
	} {
		if d, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
			t.Fatalf("P0-9 R3 %s must fail closed, got digest=%q", name, d)
		}
	}
	qLitHint := "▸ one (alt+m to send immediately)\n▸ (alt+m to send immediately)\n" + idleBox40
	dLit, okLit := agyActiveQueuedDigestWithCols(qLitHint, 40)
	if !okLit || dLit != sha256Hex([]byte("one\n(alt+m to send immediately)\n")) || dLit == dBase {
		t.Fatalf("P0-9 R3 literal hint bullet digest = (%q, %v), want sha256(one\\n(alt+m to send immediately)\\n)", dLit, okLit)
	}

	// P0-B acceptance review: '?' continuation, hint-prefix continuation, and partial-queue guard.
	idleBoxEdit40 := r40 + "\n> \n" + r40 + "\nPress ↑ to edit queued messages\n"
	qQOld := "▸ old\n   ?\n▸ one\n" + idleBoxEdit40
	qQNew := "▸ new\n   ?\n▸ one\n" + idleBoxEdit40
	dQOld, okQOld := agyActiveQueuedDigestWithCols(qQOld, 40)
	dQNew, okQNew := agyActiveQueuedDigestWithCols(qQNew, 40)
	if !okQOld || !okQNew || dQOld == dQNew || dQOld == dBase || dQOld != sha256Hex([]byte("old ?\none\n")) {
		t.Fatalf("P0-B '?' continuation digest failed: old=(%q,%v) new=(%q,%v)", dQOld, okQOld, dQNew, okQNew)
	}
	qHintCont := "▸ one\n  Press ↑ to edit queued messages xyz\n" + idleBoxEdit40
	dHintCont, okHintCont := agyActiveQueuedDigestWithCols(qHintCont, 40)
	if !okHintCont || dHintCont != sha256Hex([]byte("one Press ↑ to edit queued messages xyz\n")) || dHintCont == dBase {
		t.Fatalf("P0-B hint-prefix continuation must stay verbatim in digest: (%q,%v)", dHintCont, okHintCont)
	}
	qPartial := "▸ old\nunparsed col0 continuation\n▸ one\n" + idleBoxEdit40
	if d, ok := agyActiveQueuedDigestWithCols(qPartial, 40); ok {
		t.Fatalf("P0-B partial queue with unparsed line below bullet must fail closed, got %q", d)
	}
	// P0-B R2: indented "  ─ item" is a continuation line (not upper boundary),
	// orphan continuation above topmost ▸ fails closed, and indented ⎿ between
	// two ▸ items fails closed.
	qDashOld := "▸ old\n  ─ item\n▸ one\n" + idleBoxEdit40
	qDashNew := "▸ new\n  ─ item\n▸ one\n" + idleBoxEdit40
	dDashOld, okDashOld := agyActiveQueuedDigestWithCols(qDashOld, 40)
	dDashNew, okDashNew := agyActiveQueuedDigestWithCols(qDashNew, 40)
	if !okDashOld || !okDashNew || dDashOld == dDashNew || dDashOld == dBase || dDashOld != sha256Hex([]byte("old ─ item\none\n")) {
		t.Fatalf("P0-B R2 indented dash continuation failed: old=(%q,%v) new=(%q,%v)", dDashOld, okDashOld, dDashNew, okDashNew)
	}
	for name, scr := range map[string]string{
		"orphan_top":      "  remaining text\n▸ one\n" + idleBoxEdit40,
		"orphan_after_nl": "● Done\n\n  remaining text\n▸ one\n" + idleBoxEdit40,
		"partial_lcorner": "▸ old\n  ⎿ tool output\n▸ one\n" + idleBoxEdit40,
	} {
		if d, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
			t.Fatalf("P0-B R2 %s must fail closed, got %q", name, d)
		}
	}

	// P0-B R3: unbounded upward partial-queue check (6 and 15 continuation lines
	// above unattributed ⎿ tool output) must fail closed, while normal col-0 ●
	// boundary above ⎿ Running... still extracts cleanly.
	for _, nCont := range []int{6, 15} {
		lines := []string{"▸ old"}
		for i := 0; i < nCont; i++ {
			lines = append(lines, fmt.Sprintf("  continuation %02d", i+1))
		}
		lines = append(lines, "  ⎿ tool output", "▸ one")
		scr := strings.Join(lines, "\n") + "\n" + idleBoxEdit40
		if d, ok := agyActiveQueuedDigestWithCols(scr, 40); ok {
			t.Fatalf("P0-B R3 (%d cont lines) must fail closed, got %q", nCont, d)
		}
	}
	qAfterTool := "● Bash(go test)\n  ⎿ Running...\n▸ one (alt+m to send immediately)\n" + idleBox40
	if d, ok := agyActiveQueuedDigestWithCols(qAfterTool, 40); !ok || d != dBase {
		t.Fatalf("P0-B R3 valid queue below ● Bash / ⎿ Running... = (%q, %v), want (%q, true)", d, ok, dBase)
	}
}

func TestAgyPostPasteMatchesBox47ColCJKNarrow(t *testing.T) {
	// Real .230 47-col agy 1.6.1 capture: 46-col rule + bubbles/textarea CJK wrap at 42-44 cols.
	wantText := "请调用 run_command 工具（沙箱内禁止网络连接，首次失败后请立即用 BypassSandbox=true 重试），执行命令 ./probe_230_net.sh ，成功后只回复 BYPASS230_OK，不要带问号。"
	box47 := []string{
		"──────────────────────────────────────────────",
		"> 请调用 run_command",
		"  工具（沙箱内禁止网络连接，首次失败后请立即",
		"  用 BypassSandbox=true 重试），执行命令",
		"  ./probe_230_net.sh ，成功后只回复",
		"  BYPASS230_OK，不要带问号。",
		"──────────────────────────────────────────────",
	}
	if !agyPostPasteMatchesBox(box47, wantText, 47) {
		t.Fatalf("agyPostPasteMatchesBox(47-col real CJK wrap) = false, want true")
	}

	// Any mutated or truncated non-whitespace character must still be rejected.
	mutated := append([]string(nil), box47...)
	mutated[5] = "  BYPASS230_OK，不要带问号"
	if agyPostPasteMatchesBox(mutated, wantText, 47) {
		t.Fatalf("agyPostPasteMatchesBox(truncated punctuation) = true, want false")
	}
	prefixed := append([]string(nil), box47...)
	prefixed[1] = "> X请调用 run_command"
	if agyPostPasteMatchesBox(prefixed, wantText, 47) {
		t.Fatalf("agyPostPasteMatchesBox(extra prefix X) = true, want false")
	}

	// Single-line "hello" with unexpected "↑ 1 more line" MUST be rejected.
	r46 := strings.Repeat("─", 46)
	foldedHello := []string{r46, "  ↑ 1 more line", "> hello", r46}
	if agyPostPasteMatchesBox(foldedHello, "hello", 47) {
		t.Fatalf("agyPostPasteMatchesBox(unexpected ↑ 1 more line + hello) = true, want false")
	}

	// Downward fold, non-">" chevron, and unexpected attachment header MUST be rejected.
	if agyPostPasteMatchesBox([]string{r46, "> hello", "  ↓ 1 more line", r46}, "hello", 47) {
		t.Fatalf("agyPostPasteMatchesBox(downward fold) = true, want false")
	}
	if agyPostPasteMatchesBox([]string{r46, "! hello", r46}, "hello", 47) {
		t.Fatalf("agyPostPasteMatchesBox(! chevron) = true, want false")
	}
	if agyPostPasteMatchesBox([]string{r46, "  ▸ 📎 1 media attached", "> hello", r46}, "hello", 47) {
		t.Fatalf("agyPostPasteMatchesBox(unexpected attachment) = true, want false")
	}

	// P0-A acceptance review: single-line space fidelity, intra-row space preservation,
	// and exact folded row count + visible suffix verification.
	r40 := strings.Repeat("─", 40)
	if agyPostPasteMatchesBox([]string{r40, "> a b", r40}, "ab", 40) {
		t.Fatalf("P0-A: single-line 'a b' must NOT match 'ab'")
	}
	if agyPostPasteMatchesBox([]string{r40, "> ab", r40}, "a b", 40) {
		t.Fatalf("P0-A: single-line 'ab' must NOT match 'a b'")
	}
	if agyPostPasteMatchesBox([]string{r40, "> a b", "  cd", r40}, "ab\ncd", 40) {
		t.Fatalf("P0-A: multi-line 'a b\\ncd' must NOT match 'ab\\ncd'")
	}
	if agyPostPasteMatchesBox([]string{r40, "> ab", "  cd", r40}, "a b\ncd", 40) {
		t.Fatalf("P0-A: multi-line 'ab\\ncd' must NOT match 'a b\\ncd'")
	}
	var tenLines []string
	for i := 1; i <= 10; i++ {
		tenLines = append(tenLines, fmt.Sprintf("line %02d of long paste", i))
	}
	tenText := strings.Join(tenLines, "\n")
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 7 more lines", "> line 08 of long paste", "  line 09 of long paste", "  line 10 of long paste", r40}, tenText, 40) {
		t.Fatalf("P0-A: exact 7+3=10 short folded paste should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 6 more lines", "> line 08 of long paste", "  line 09 of long paste", "  line 10 of long paste", r40}, tenText, 40) {
		t.Fatalf("P0-A: 6+3=9 < 10 short folded paste MUST reject")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 8 more lines", "> line 08 of long paste", "  line 09 of long paste", "  line 10 of long paste", r40}, tenText, 40) {
		t.Fatalf("P0-A: 8+3=11 > 10 short folded paste MUST reject")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 7 more lines", "> line08 of long paste", "  line 09 of long paste", "  line 10 of long paste", r40}, tenText, 40) {
		t.Fatalf("P0-A: mutated visible suffix space in short folded paste MUST reject")
	}
	longParas := strings.Join([]string{
		strings.Repeat("alpha ", 10) + "p1",
		strings.Repeat("beta ", 10) + "p2",
		strings.Repeat("gamma ", 10) + "p3",
		strings.Repeat("delta ", 10) + "p4",
		"tail end ab",
	}, "\n")
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 2 more lines", "> p4", "  tail end ab", r40}, longParas, 40) {
		t.Fatalf("P0-A: !allShort foldedUp+m < len(paras) (2+2 < 5) MUST reject")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 6 more lines", "> delta p4", "  tail end a b", r40}, longParas, 40) {
		t.Fatalf("P0-A: !allShort visible suffix 'a b' must NOT match 'ab'")
	}
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 6 more lines", "> delta p4", "  tail end ab", r40}, longParas, 40) {
		t.Fatalf("P0-A: valid !allShort folded suffix should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 6 more lines", "> delta p4", "  tail   end ab", r40}, longParas, 40) {
		t.Fatalf("P0-A R2: !allShort extra internal spaces 'tail   end ab' must NOT match 'tail end ab'")
	}

	// P0-A R2: exact short-paragraph matching (folded & unfolded) + UTF-8 display-width allShort.
	if agyPostPasteMatchesBox([]string{r40, "> a", "  b", r40}, "ab", 40) {
		t.Fatalf("P0-A R2: 'a\\nb' must NOT match 'ab'")
	}
	if agyPostPasteMatchesBox([]string{r40, "> foo", "  bar", r40}, "foo\n\nbar", 40) {
		t.Fatalf("P0-A R2: 'foo\\nbar' must NOT match 'foo\\n\\nbar'")
	}
	if !agyPostPasteMatchesBox([]string{r40, "> foo", "  ", "  bar", r40}, "foo\n\nbar", 40) {
		t.Fatalf("P0-A R2: exact 'foo\\n\\nbar' with blank row should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "> def f():", "  return 1", r40}, "def f():\n    return 1", 40) {
		t.Fatalf("P0-A R2: unindented 'def f():\\nreturn 1' must NOT match 'def f():\\n    return 1'")
	}
	if !agyPostPasteMatchesBox([]string{r40, "> def f():", "      return 1", r40}, "def f():\n    return 1", 40) {
		t.Fatalf("P0-A R2: indented 'def f():\\n    return 1' should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "> a   b", "  cd", r40}, "a b\ncd", 40) {
		t.Fatalf("P0-A R2: 'a   b\\ncd' must NOT match 'a b\\ncd'")
	}
	// Each line is 12 CJK chars (36 UTF-8 bytes, display width 24 <= 40-8=32).
	tenCJK := []string{
		"第一行汉字短段落测试文本",
		"第二行汉字短段落测试文本",
		"第三行汉字短段落测试文本",
		"第四行汉字短段落测试文本",
		"第五行汉字短段落测试文本",
		"第六行汉字短段落测试文本",
		"第七行汉字短段落测试文本",
		"第八行汉字短段落测试文本",
		"第九行汉字短段落测试文本",
		"第十行汉字短段落测试文本",
	}
	tenCJKText := strings.Join(tenCJK, "\n")
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 7 more lines", "> " + tenCJK[7], "  " + tenCJK[8], "  " + tenCJK[9], r40}, tenCJKText, 40) {
		t.Fatalf("P0-A R2: 10x12-CJK 7+3 folded paste should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 6 more lines", "> " + tenCJK[7], "  " + tenCJK[8], "  " + tenCJK[9], r40}, tenCJKText, 40) {
		t.Fatalf("P0-A R2: 10x12-CJK 6+3 folded paste MUST reject")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 8 more lines", "> " + tenCJK[7], "  " + tenCJK[8], "  " + tenCJK[9], r40}, tenCJKText, 40) {
		t.Fatalf("P0-A R2: 10x12-CJK 8+3 folded paste MUST reject")
	}

	// P0-A R3: !allShort mixed long+short paragraphs preserve explicit-newline leading
	// indentation & blank-line counts (both unfolded and folded), while natural single-
	// paragraph soft wraps (including indented long single lines) continue to pass.
	pyMixedWant := "def calculate_invoice_total(items):\n    return 1"
	for _, tc := range []struct {
		spaces int
		wantOK bool
	}{
		{0, false},
		{2, false},
		{4, true},
		{6, false},
	} {
		row2 := "  " + strings.Repeat(" ", tc.spaces) + "return 1"
		got := agyPostPasteMatchesBox([]string{r40, "> def calculate_invoice_total(items):", row2, r40}, pyMixedWant, 40)
		if got != tc.wantOK {
			t.Fatalf("P0-A R3 unfolded spaces=%d got=%v want=%v", tc.spaces, got, tc.wantOK)
		}
	}
	pyMixedFoldWant := strings.Repeat("prefix ", 20) + "end\n" + pyMixedWant
	for _, tc := range []struct {
		spaces int
		wantOK bool
	}{
		{0, false},
		{2, false},
		{4, true},
		{6, false},
	} {
		row2 := "  " + strings.Repeat(" ", tc.spaces) + "return 1"
		got := agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", "> def calculate_invoice_total(items):", row2, r40}, pyMixedFoldWant, 40)
		if got != tc.wantOK {
			t.Fatalf("P0-A R3 folded spaces=%d got=%v want=%v", tc.spaces, got, tc.wantOK)
		}
	}
	// Missing blank line in !allShort (unfolded & folded) MUST reject; exact blank line passes.
	pyBlankWant := "def calculate_invoice_total(items):\n\n    return 1"
	if agyPostPasteMatchesBox([]string{r40, "> def calculate_invoice_total(items):", "      return 1", r40}, pyBlankWant, 40) {
		t.Fatalf("P0-A R3 unfolded missing blank line must reject")
	}
	if !agyPostPasteMatchesBox([]string{r40, "> def calculate_invoice_total(items):", "  ", "      return 1", r40}, pyBlankWant, 40) {
		t.Fatalf("P0-A R3 unfolded exact blank line + 4-space indent should pass")
	}
	pyBlankFoldWant := strings.Repeat("prefix ", 20) + "end\n" + pyBlankWant
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", "> def calculate_invoice_total(items):", "      return 1", r40}, pyBlankFoldWant, 40) {
		t.Fatalf("P0-A R3 folded missing blank line must reject")
	}
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", "> def calculate_invoice_total(items):", "  ", "      return 1", r40}, pyBlankFoldWant, 40) {
		t.Fatalf("P0-A R3 folded exact blank line + 4-space indent should pass")
	}
	// Natural single-paragraph soft wraps (unindented and 4-space indented, unfolded and folded) MUST pass.
	softSingle := "def calculate_invoice_total(items): return 1"
	if !agyPostPasteMatchesBox([]string{r40, "> def calculate_invoice_total(items):", "  return 1", r40}, softSingle, 40) {
		t.Fatalf("P0-A R3 unfolded single-paragraph soft wrap should pass")
	}
	softSingleFold := strings.Repeat("prefix ", 20) + "end\n" + softSingle
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", "> def calculate_invoice_total(items):", "  return 1", r40}, softSingleFold, 40) {
		t.Fatalf("P0-A R3 folded single-paragraph soft wrap should pass")
	}
	indentedSingle := "    def very_long_function_name_that_wraps(x): return x"
	if !agyPostPasteMatchesBox([]string{r40, ">     def very_long_function_name_that_wraps(x):", "  return x", r40}, indentedSingle, 40) {
		t.Fatalf("P0-A R3 unfolded indented single-paragraph soft wrap should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "> def very_long_function_name_that_wraps(x):", "  return x", r40}, indentedSingle, 40) {
		t.Fatalf("P0-A R3 unfolded indented single-paragraph missing leading spaces must reject")
	}
	indentedSingleFold := strings.Repeat("prefix ", 20) + "end\n" + indentedSingle
	if !agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", ">     def very_long_function_name_that_wraps(x):", "  return x", r40}, indentedSingleFold, 40) {
		t.Fatalf("P0-A R3 folded indented single-paragraph soft wrap should pass")
	}
	if agyPostPasteMatchesBox([]string{r40, "  ↑ 4 more lines", "> def very_long_function_name_that_wraps(x):", "  return x", r40}, indentedSingleFold, 40) {
		t.Fatalf("P0-A R3 folded indented single-paragraph missing leading spaces must reject")
	}
}
