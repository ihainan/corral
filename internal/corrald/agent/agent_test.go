//go:build linux

package agent

import (
	"bufio"
	"context"
	"encoding/json"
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

	// 3. Auxiliary header lines before ">" are supported and do not count as user text on an empty prompt.
	auxEmpty := strings.Join([]string{
		ctx1m,
		"  ↑ 3 more lines",
		"  📎 1 image(s) (12 KB)",
		"  ⎿ Interrupted",
		">   ",
		rule,
	}, "\n")
	boxAuxEmpty, ok := agyBox(auxEmpty)
	if !ok {
		t.Fatalf("agyBox(auxEmpty) = false, want true")
	}
	if agyBoxHasText(boxAuxEmpty) {
		t.Fatalf("agyBoxHasText(auxEmpty) = true, want false")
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
				"  Subagent finished with warnings",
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
