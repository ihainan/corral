//go:build linux

package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

type fakeTmuxReq struct {
	Args  []string `json:"args"`
	Stdin []byte   `json:"stdin"`
}

type fakeTmuxResp struct {
	Out    []byte `json:"out"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
}

var (
	fakeTmuxBinOnce sync.Once
	fakeTmuxBinPath string
	fakeTmuxBinErr  error
)

func buildFakeTmuxClient(t *testing.T) string {
	t.Helper()
	fakeTmuxBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ftmux-bin-")
		if err != nil {
			fakeTmuxBinErr = err
			return
		}
		src := filepath.Join(dir, "main.go")
		bin := filepath.Join(dir, "tmux")
		code := `package main
import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
)
type req struct {
	Args  []string ` + "`json:\"args\"`" + `
	Stdin []byte   ` + "`json:\"stdin\"`" + `
}
type resp struct {
	Out    []byte ` + "`json:\"out\"`" + `
	Stderr string ` + "`json:\"stderr\"`" + `
	Exit   int    ` + "`json:\"exit\"`" + `
}
func main() {
	sock := os.Getenv("TMUX_TMPDIR") + "/ctl.sock"
	var in []byte
	for _, a := range os.Args[1:] {
		if a == "load-buffer" {
			in, _ = io.ReadAll(os.Stdin)
			break
		}
	}
	body, _ := json.Marshal(req{Args: os.Args[1:], Stdin: in})
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
	res, err := client.Post("http://fake/tmux", "application/json", bytes.NewReader(body))
	if err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	defer res.Body.Close()
	var r resp
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	if len(r.Out) > 0 {
		_, _ = os.Stdout.Write(r.Out)
	}
	if r.Stderr != "" {
		_, _ = os.Stderr.WriteString(r.Stderr)
	}
	os.Exit(r.Exit)
}
`
		if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
			fakeTmuxBinErr = err
			return
		}
		if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
			fakeTmuxBinErr = fmt.Errorf("build fake tmux client: %v %s", err, out)
			return
		}
		fakeTmuxBinPath = bin
	})
	if fakeTmuxBinErr != nil {
		t.Fatal(fakeTmuxBinErr)
	}
	return fakeTmuxBinPath
}

type fakeTerminalHarness struct {
	t        *testing.T
	home     string
	procRoot string
	pidDir   string
	sessFile string
	sockDir  string
	ps       *PaneSender
	tmuxExec *TmuxExecutor
	pid      int64
	start    int64
	sid      string
	tty      string

	mu           sync.Mutex
	screen       string
	buffers      map[string][]byte
	pasted       []string
	keys         []string
	queries      []string
	queryCount   int
	onQuery      func(qNum int, kind string, reqCtx context.Context) (override *fakeTmuxResp)
	onAfterPaste func(text string)
	onAfterKey   func(key string)
}

func newFakeTerminalHarness(t *testing.T, sid string) *fakeTerminalHarness {
	t.Helper()
	srcBin := buildFakeTmuxClient(t)

	home := t.TempDir()
	t.Cleanup(daemon.SetTrustedTmuxCheckRootForTest(home))
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		_ = os.Chmod(d, 0o700)
	}
	fakeTmux := filepath.Join(binDir, "tmux")
	binBytes, err := os.ReadFile(srcBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeTmux, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "fk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	const pid = int64(4244)
	const start = int64(987656)
	const fakeTTY = "/dev/pts/91"

	procRoot := t.TempDir()
	pidDir := filepath.Join(procRoot, strconv.FormatInt(pid, 10))
	if err := os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("claude\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("claude\x00"), 0o644)
	statLine := fmt.Sprintf("%d (claude) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", pid, pid, pid, pid, start)
	_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "environ"), []byte("TMUX=/tmp/tmux-1000/default,505,0\x00TMUX_PANE=%1\x00"), 0o644)
	_ = os.Symlink(fakeTTY, filepath.Join(pidDir, "fd", "0"))

	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, strconv.FormatInt(pid, 10)+".json")
	_ = os.WriteFile(sessFile, []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, start)), 0o644)

	h := &fakeTerminalHarness{
		t:        t,
		home:     home,
		procRoot: procRoot,
		pidDir:   pidDir,
		sessFile: sessFile,
		sockDir:  sockDir,
		pid:      pid,
		start:    start,
		sid:      sid,
		tty:      fakeTTY,
		screen:   claudeBoxScreen(""),
		buffers:  make(map[string][]byte),
	}

	ln, err := net.Listen("unix", filepath.Join(sockDir, "ctl.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(h.handleTmux)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	uid := uint32(os.Geteuid())
	tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
	tmuxExec.tmuxTmpDir = sockDir
	val := NewPathValidator(home, uid, procRoot)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid, Tmux: tmuxExec})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(ctx context.Context, _ time.Duration) error {
		return ctx.Err()
	}
	h.tmuxExec = tmuxExec
	h.ps = ps
	return h
}

func (h *fakeTerminalHarness) reset(sid, status, waitingFor, scr string) {
	h.setProgram("claude")
	h.setSessionStatus(sid, status, waitingFor)
	h.mu.Lock()
	h.sid = sid
	h.screen = scr
	h.buffers = make(map[string][]byte)
	h.pasted = nil
	h.keys = nil
	h.queries = nil
	h.queryCount = 0
	h.onQuery = nil
	h.onAfterPaste = nil
	h.onAfterKey = nil
	h.mu.Unlock()
}

func (h *fakeTerminalHarness) setOnQuery(fn func(qNum int, kind string, reqCtx context.Context) *fakeTmuxResp) {
	h.mu.Lock()
	h.onQuery = fn
	h.mu.Unlock()
}

func (h *fakeTerminalHarness) setOnAfterPaste(fn func(text string)) {
	h.mu.Lock()
	h.onAfterPaste = fn
	h.mu.Unlock()
}

func (h *fakeTerminalHarness) setOnAfterKey(fn func(key string)) {
	h.mu.Lock()
	h.onAfterKey = fn
	h.mu.Unlock()
}

func (h *fakeTerminalHarness) dispatchTmux(reqCtx context.Context, req fakeTmuxReq) fakeTmuxResp {
	joined := strings.Join(req.Args, " ")
	var resp fakeTmuxResp

	switch {
	case strings.Contains(joined, "#{pane_tty}"):
		resp = h.handleQuery(reqCtx, "pane_tty", []byte(h.tty+"\n"))
	case strings.Contains(joined, "#{session_id}"):
		resp = h.handleQuery(reqCtx, "pane_identity", []byte("505 $1 %1\n"))
	case strings.Contains(joined, "#{pane_title}"):
		resp = h.handleQuery(reqCtx, "pane_title", []byte("claude\n"))
	case strings.Contains(joined, "capture-pane"):
		h.mu.Lock()
		scr := h.screen
		h.mu.Unlock()
		resp = h.handleQuery(reqCtx, "capture_pane", []byte(scr))
	case strings.Contains(joined, "load-buffer"):
		bufName := ""
		for i, a := range req.Args {
			if a == "-b" && i+1 < len(req.Args) {
				bufName = req.Args[i+1]
				break
			}
		}
		h.mu.Lock()
		h.buffers[bufName] = append([]byte(nil), req.Stdin...)
		h.mu.Unlock()
	case strings.Contains(joined, "delete-buffer"):
	case strings.Contains(joined, "paste-buffer"):
		bufName := ""
		for i, a := range req.Args {
			if a == "-b" && i+1 < len(req.Args) {
				bufName = req.Args[i+1]
				break
			}
		}
		h.mu.Lock()
		txt := string(h.buffers[bufName])
		h.pasted = append(h.pasted, txt)
		cb := h.onAfterPaste
		h.mu.Unlock()
		if cb != nil {
			cb(txt)
		}
	case strings.Contains(joined, "send-keys"):
		key := req.Args[len(req.Args)-1]
		h.mu.Lock()
		h.keys = append(h.keys, key)
		cb := h.onAfterKey
		h.mu.Unlock()
		if cb != nil {
			cb(key)
		}
	}
	return resp
}

func (h *fakeTerminalHarness) enableInProcess() {
	h.tmuxExec.testRun = func(ctx context.Context, args []string, stdin io.Reader, _ int) ([]byte, error) {
		var in []byte
		if stdin != nil {
			in, _ = io.ReadAll(stdin)
		}
		resp := h.dispatchTmux(ctx, fakeTmuxReq{Args: args, Stdin: in})
		if resp.Exit != 0 {
			err := errors.New("fake tmux exit 1")
			if resp.Stderr != "" {
				return nil, &tmuxExecError{err: err, stderr: resp.Stderr}
			}
			return nil, err
		}
		return resp.Out, nil
	}
}

func (h *fakeTerminalHarness) handleTmux(w http.ResponseWriter, r *http.Request) {
	var req fakeTmuxReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	resp := h.dispatchTmux(r.Context(), req)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *fakeTerminalHarness) handleQuery(reqCtx context.Context, kind string, okOut []byte) fakeTmuxResp {
	h.mu.Lock()
	h.queryCount++
	qNum := h.queryCount
	h.queries = append(h.queries, kind)
	cb := h.onQuery
	h.mu.Unlock()
	if cb != nil {
		if ov := cb(qNum, kind, reqCtx); ov != nil {
			return *ov
		}
	}
	return fakeTmuxResp{Out: okOut}
}

func (h *fakeTerminalHarness) setScreen(s string) {
	h.mu.Lock()
	h.screen = s
	h.mu.Unlock()
}

func (h *fakeTerminalHarness) setSessionStatus(sid, status, waitingFor string) {
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"sessionId":%q,"procStart":%d,"status":%q`, sid, h.start, status)
	if waitingFor != "" {
		fmt.Fprintf(&b, `,"waitingFor":%q`, waitingFor)
	}
	b.WriteString("}")
	_ = os.WriteFile(h.sessFile, b.Bytes(), 0o644)
}

func (h *fakeTerminalHarness) setProgram(comm string) {
	_ = os.WriteFile(filepath.Join(h.pidDir, "comm"), []byte(comm+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(h.pidDir, "cmdline"), []byte(comm+"\x00"), 0o644)
	// When another program (e.g. bash/vim) takes the pane foreground, the
	// bound agent process is no longer in the terminal foreground process
	// group (tpgid != pgrp) and/or has a different start time.
	tpgid := h.pid
	start := h.start
	if comm != "claude" {
		tpgid = h.pid + 100
		start = h.start + 99
	}
	statLine := fmt.Sprintf("%d (%s) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", h.pid, comm, h.pid, h.pid, tpgid, start)
	_ = os.WriteFile(filepath.Join(h.pidDir, "stat"), []byte(statLine), 0o644)
}

func (h *fakeTerminalHarness) writes() (pasted []string, keys []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.pasted...), append([]string(nil), h.keys...)
}

func (h *fakeTerminalHarness) querySnapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.queries...)
}

func (h *fakeTerminalHarness) baseTextParams(text, gate string) proto.PaneSendParams {
	h.mu.Lock()
	sid := h.sid
	h.mu.Unlock()
	return proto.PaneSendParams{
		Mode:      "tmux",
		Session:   "$1",
		ServerPID: "505",
		Pane:      "%1",
		PID:       h.pid,
		Start:     h.start,
		SID:       sid,
		Gate:      gate,
		LenSpec:   strconv.Itoa(len(text)),
		Text:      []byte(text),
	}
}

func (h *fakeTerminalHarness) baseKeysParams(keys []string, gate string) proto.PaneSendParams {
	h.mu.Lock()
	sid := h.sid
	h.mu.Unlock()
	return proto.PaneSendParams{
		Mode:      "tmux",
		Session:   "$1",
		ServerPID: "505",
		Pane:      "%1",
		PID:       h.pid,
		Start:     h.start,
		SID:       sid,
		Gate:      gate,
		LenSpec:   "keys",
		Keys:      keys,
	}
}

func claudeBoxScreen(boxText string) string {
	return "────────────────────\n❯ " + boxText + "\n────────────────────\n"
}

func claudeApprovalScreen(cmd string) string {
	return strings.Join([]string{
		"Bash command",
		"",
		"  " + cmd,
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. Yes, and don't ask again for similar commands",
		"  3. No",
		"",
		"Esc to cancel · Tab to amend",
	}, "\n") + "\n"
}

// Review item 1: last QueryPaneIdentity before paste fails once; during retry
// Claude switches to another conversation while tmux IDs stay identical.
func TestRound2Repro_Item1_SessionSwitchesBeforePaste(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-original")

	lastIDBeforePaste := 0
	h.setOnAfterPaste(func(txt string) {
		qs := h.querySnapshot()
		for i := len(qs) - 1; i >= 0; i-- {
			if qs[i] == "pane_identity" {
				lastIDBeforePaste = i + 1
				break
			}
		}
		h.setScreen(claudeBoxScreen(txt))
	})
	h.setOnAfterKey(func(k string) {
		if k == "Enter" {
			h.setScreen(claudeBoxScreen(""))
		}
	})
	res0 := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
	if res0.Exit != 0 || lastIDBeforePaste == 0 {
		t.Fatalf("baseline send failed: res=%+v lastID=%d", res0, lastIDBeforePaste)
	}

	h.reset("sid-original", "idle", "", claudeBoxScreen(""))
	var failedOnce atomic.Bool
	h.setOnQuery(func(qNum int, kind string, _ context.Context) *fakeTmuxResp {
		if qNum == lastIDBeforePaste && kind == "pane_identity" && failedOnce.CompareAndSwap(false, true) {
			h.setSessionStatus("sid-other", "idle", "")
			return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
		}
		return nil
	})
	res := h.ps.Send(context.Background(), h.baseTextParams("secret-for-original", "free"))
	pasted, keys := h.writes()
	if len(pasted) != 0 || len(keys) != 0 {
		t.Fatalf("Item 1: wrote into switched session! exit=%d pasted=%v keys=%v", res.Exit, pasted, keys)
	}
	if res.Exit != 3 {
		t.Fatalf("Item 1: want exit 3 (agent_changed), got %+v", res)
	}
}

// Review item 2: approval replaced while last QueryPaneIdentity before Enter/digit fails.
func TestRound2Repro_Item2_ApprovalReplacedBeforeConfirmKey(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-appr")
	for _, key := range []string{"Enter", "1"} {
		t.Run("key="+key, func(t *testing.T) {
			scr1 := claudeApprovalScreen("ls -la")
			scr2 := claudeApprovalScreen("rm -rf /important")
			digest1 := steadyDigest([]byte(scr1))
			wantTarget := hex.EncodeToString([]byte("1. Yes"))
			gate := "reply:" + digest1 + ":" + wantTarget

			h.reset("sid-appr", "waiting", "permission prompt", scr1)
			var lastID atomic.Int32
			h.setOnAfterKey(func(string) {
				qs := h.querySnapshot()
				for i := len(qs) - 1; i >= 0; i-- {
					if qs[i] == "pane_identity" {
						lastID.Store(int32(i + 1))
						break
					}
				}
			})
			r0 := h.ps.Send(context.Background(), h.baseKeysParams([]string{key}, gate))
			if r0.Exit != 0 || lastID.Load() == 0 {
				t.Fatalf("baseline approval failed: res=%+v lastID=%d", r0, lastID.Load())
			}

			h.reset("sid-appr", "waiting", "permission prompt", scr1)
			var failedOnce atomic.Bool
			targetQ := int(lastID.Load())
			h.setOnQuery(func(qNum int, kind string, _ context.Context) *fakeTmuxResp {
				if qNum == targetQ && kind == "pane_identity" && failedOnce.CompareAndSwap(false, true) {
					h.setScreen(scr2)
					return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
				}
				return nil
			})
			res := h.ps.Send(context.Background(), h.baseKeysParams([]string{key}, gate))
			_, keys := h.writes()
			if len(keys) != 0 {
				t.Fatalf("Item 2 (%s): sent key into replaced approval! exit=%d keys=%v", key, res.Exit, keys)
			}
			if res.Exit == 0 {
				t.Fatalf("Item 2 (%s): must refuse replaced approval, got exit 0", key)
			}
		})
	}
}

// Review item 3: confirmed draft A rewritten to B while QueryPaneTTY after checkInitialGate fails.
func TestRound2Repro_Item3_DraftRewrittenBeforeSubmit(t *testing.T) {
	scrA := claudeBoxScreen("draft A")
	scrB := claudeBoxScreen("draft B dangerous")
	boxDigA := claudeBoxDigest(strings.TrimRight(scrA, "\n"))
	gate := "box:" + boxDigA

	h := newFakeTerminalHarness(t, "sid-draft")
	h.reset("sid-draft", "idle", "", scrA)
	var lastTTY atomic.Int32
	h.setOnAfterKey(func(string) {
		qs := h.querySnapshot()
		for i := len(qs) - 1; i >= 0; i-- {
			if qs[i] == "pane_tty" {
				lastTTY.Store(int32(i + 1))
				break
			}
		}
	})
	r0 := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, gate))
	if r0.Exit != 0 || lastTTY.Load() == 0 {
		t.Fatalf("baseline box submit failed: res=%+v lastTTY=%d", r0, lastTTY.Load())
	}

	h.reset("sid-draft", "idle", "", scrA)
	var failedOnce atomic.Bool
	targetQ := int(lastTTY.Load())
	h.setOnQuery(func(qNum int, kind string, _ context.Context) *fakeTmuxResp {
		if qNum == targetQ && kind == "pane_tty" && failedOnce.CompareAndSwap(false, true) {
			h.setScreen(scrB)
			return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
		}
		return nil
	})
	res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, gate))
	_, keys := h.writes()
	if len(keys) != 0 {
		t.Fatalf("Item 3: sent Enter on rewritten draft B! exit=%d keys=%v", res.Exit, keys)
	}
	if res.Exit != 10 {
		t.Fatalf("Item 3: want exit 10 (box digest mismatch), got %+v", res)
	}
}

// Review item 4: first Enter already sent; during taken() retry preparation,
// front check fails once and meanwhile first Enter takes effect and another text
// appears in the box. Must NOT send a second Enter!
func TestRound2Repro_Item4_NoDoubleEnterAfterFrontCheckFailure(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-enter")
	h.reset("sid-enter", "idle", "", claudeBoxScreen(""))
	h.setOnAfterPaste(func(txt string) {
		h.setScreen(claudeBoxScreen(txt))
	})

	var enterCount atomic.Int32
	h.setOnAfterKey(func(k string) {
		if k == "Enter" {
			enterCount.Add(1)
		}
	})

	var failedAfterEnter atomic.Bool
	h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
		if enterCount.Load() == 1 && kind == "pane_tty" && failedAfterEnter.CompareAndSwap(false, true) {
			h.setScreen(claudeBoxScreen("unrelated user draft"))
			return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
		}
		return nil
	})

	res := h.ps.Send(context.Background(), h.baseTextParams("first message", "free"))
	_, keys := h.writes()
	if len(keys) != 1 || keys[0] != "Enter" {
		t.Fatalf("Item 4: expected exactly 1 Enter (no resend after post-write unknown), got keys=%v res=%+v", keys, res)
	}
	if res.Exit != exitCheckFailedTyped || res.Stage != "after_enter" {
		t.Fatalf("Item 4: expected exit=%d stage=after_enter, got %+v", exitCheckFailedTyped, res)
	}
}

// After the Enter the box is only read: one read that does not come back says
// nothing about the message, which was taken.
func TestRound2_MissedReadAfterEnterIsReadAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     string
		failFrom int32 // reads after the Enter that fail, from this one ...
		failTo   int32 // ... to this one
		wantExit int
	}{
		{"first capture lost", "capture_pane", 1, 1, 0},
		{"first ownership query lost", "pane_identity", 1, 1, 0},
		{"three captures lost", "capture_pane", 1, 3, 0},
		{"none comes back", "capture_pane", 1, 1 << 20, exitCheckFailedTyped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeTerminalHarness(t, "sid-read")
			h.reset("sid-read", "idle", "", claudeBoxScreen(""))
			var clock atomic.Int64
			base := time.Now()
			h.ps.nowFn = func() time.Time { return base.Add(time.Duration(clock.Load())) }
			h.ps.sleepFn = func(ctx context.Context, d time.Duration) error {
				clock.Add(int64(d))
				return ctx.Err()
			}
			h.setOnAfterPaste(func(txt string) { h.setScreen(claudeBoxScreen(txt)) })
			var entered atomic.Bool
			var enteredAt atomic.Int64
			h.setOnAfterKey(func(k string) {
				if k == "Enter" {
					h.setScreen(claudeBoxScreen(""))
					enteredAt.Store(clock.Load())
					entered.Store(true)
				}
			})
			var reads atomic.Int32
			h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
				if !entered.Load() || kind != tc.kind {
					return nil
				}
				if n := reads.Add(1); n >= tc.failFrom && n <= tc.failTo {
					return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
				}
				return nil
			})
			res := h.ps.Send(context.Background(), h.baseTextParams("first message", "free"))
			pasted, keys := h.writes()
			if len(pasted) != 1 || len(keys) != 1 || keys[0] != "Enter" {
				t.Fatalf("want one paste and one Enter, got pasted=%v keys=%v res=%+v", pasted, keys, res)
			}
			if res.Exit != tc.wantExit {
				t.Fatalf("want exit %d, got %+v", tc.wantExit, res)
			}
			if tc.wantExit != 0 && res.Stage != "after_enter" {
				t.Fatalf("want stage after_enter, got %+v", res)
			}
			if d := time.Duration(clock.Load() - enteredAt.Load()); d > 1500*time.Millisecond {
				t.Fatalf("went on reading for %v after the Enter", d)
			}
		})
	}
}

// Review item 7: slow retry queries (1.25 s and 5 s), cancellation, and persistent unknown.
func TestRound2Repro_Item7_RetryBudgetSlowQueriesCancelAndPersistent(t *testing.T) {
	for _, slowDur := range []time.Duration{1250 * time.Millisecond, 5 * time.Second} {
		t.Run("slow_retry_"+slowDur.String(), func(t *testing.T) {
			h := newFakeTerminalHarness(t, "sid-slow")
			h.ps.sleepFn = contextSleep
			h.reset("sid-slow", "idle", "", claudeBoxScreen(""))

			var idCalls atomic.Int32
			h.setOnQuery(func(_ int, kind string, reqCtx context.Context) *fakeTmuxResp {
				if kind != "pane_identity" {
					return nil
				}
				n := idCalls.Add(1)
				if n == 1 {
					return &fakeTmuxResp{Exit: 1, Stderr: "transient error"}
				}
				if n == 2 {
					select {
					case <-time.After(slowDur):
						return &fakeTmuxResp{Out: []byte("505 $1 %1\n")}
					case <-reqCtx.Done():
						return &fakeTmuxResp{Exit: 1, Stderr: "canceled"}
					}
				}
				return nil
			})

			started := time.Now()
			res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, "free"))
			elapsed := time.Since(started)
			_, keys := h.writes()
			if len(keys) != 0 {
				t.Fatalf("sent keys after 1s retry budget expired! elapsed=%v keys=%v res=%+v", elapsed, keys, res)
			}
			if res.Exit != exitCheckFailed {
				t.Fatalf("want exit %d (check_failed), got %+v", exitCheckFailed, res)
			}
			if elapsed > 1300*time.Millisecond {
				t.Fatalf("took %v, expected <= 1.3s (1s budget must bound slow %v query)", elapsed, slowDur)
			}
		})
	}

	t.Run("cancellation_stops_immediately", func(t *testing.T) {
		h := newFakeTerminalHarness(t, "sid-cancel")
		h.ps.sleepFn = contextSleep
		h.reset("sid-cancel", "idle", "", claudeBoxScreen(""))

		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if kind == "pane_identity" && calls.Add(1) == 1 {
				go func() {
					time.Sleep(25 * time.Millisecond)
					cancel()
				}()
				return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
			}
			return nil
		})
		started := time.Now()
		res := h.ps.Send(ctx, h.baseKeysParams([]string{"Enter"}, "free"))
		elapsed := time.Since(started)
		_, keys := h.writes()
		if len(keys) != 0 {
			t.Fatalf("cancelled send wrote keys: %v", keys)
		}
		if res.Exit != exitCheckFailed {
			t.Fatalf("cancelled after unknown: want exit %d, got %+v", exitCheckFailed, res)
		}
		if elapsed > 400*time.Millisecond {
			t.Fatalf("cancellation did not stop promptly: elapsed=%v", elapsed)
		}
	})

	t.Run("persistent_unknown_refuses_with_zero_writes", func(t *testing.T) {
		h := newFakeTerminalHarness(t, "sid-persist")
		h.reset("sid-persist", "idle", "", claudeBoxScreen(""))
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if kind == "pane_tty" {
				return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
			}
			return nil
		})
		res := h.ps.Send(context.Background(), h.baseTextParams("never sent", "free"))
		pasted, keys := h.writes()
		if len(pasted) != 0 || len(keys) != 0 {
			t.Fatalf("persistent unknown wrote to terminal: pasted=%v keys=%v", pasted, keys)
		}
		if res.Exit != exitCheckFailed || res.Reason != "check_failed" || res.CheckLookup != "tmux_tty" {
			t.Fatalf("persistent unknown res = %+v", res)
		}
	})
}

// Item 10's neighbour in pane_send.go: once KeysSent > 0 in a non-sem key
// sequence, ANY refusal (agent_changed, pane_moved, check_failed) MUST report
// exitPartialSent (23) with KeysSent > 0 rather than "nothing sent".
func TestRound2_KeysSentPartialNeverReportedAsNothingSent(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-partial")
	scr := strings.Join([]string{
		"Bash command",
		"",
		"  ls -la",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n") + "\n"
	scrAfterDown := strings.Join([]string{
		"Bash command",
		"",
		"  ls -la",
		"",
		"Do you want to proceed?",
		"  1. Yes",
		"❯ 2. No",
		"",
		"Esc to cancel",
	}, "\n") + "\n"
	gate := "reply:" + steadyDigest([]byte(scr)) + ":" + hex.EncodeToString([]byte("2. No"))

	for _, tc := range []struct {
		name       string
		mutate     func()
		wantReason string
	}{
		{
			name: "agent_changed_after_down",
			mutate: func() {
				h.setSessionStatus("sid-other", "waiting", "permission prompt")
			},
			wantReason: "agent_changed",
		},
		{
			name: "check_failed_after_down",
			mutate: func() {
				h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
					if kind == "pane_tty" {
						return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
					}
					return nil
				})
			},
			wantReason: "check_failed",
		},
		{
			name: "pane_moved_after_down",
			mutate: func() {
				h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
					if kind == "pane_identity" {
						return &fakeTmuxResp{Out: []byte("505 $9 %1\n")}
					}
					return nil
				})
			},
			wantReason: "pane_moved",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.reset("sid-partial", "waiting", "permission prompt", scr)
			h.setOnAfterKey(func(k string) {
				if k == "Down" {
					h.setScreen(scrAfterDown)
					tc.mutate()
				}
			})
			res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Down", "Enter"}, gate))
			_, keys := h.writes()
			if len(keys) != 1 || keys[0] != "Down" {
				t.Fatalf("keys = %v, want [Down]", keys)
			}
			if res.Exit != exitPartialSent || res.KeysSent != 1 || res.Reason != tc.wantReason {
				t.Fatalf("res = %+v, want Exit=%d KeysSent=1 Reason=%q", res, exitPartialSent, tc.wantReason)
			}
		})
	}
}

// Exhaustive query sweep: for EVERY read-only query n = 1..last in:
//  1. Plain text send (free)
//  2. Confirmed draft submit (box:<digest>, Enter)
//  3. Approval confirmation (reply:<digest>:<target>, Enter and 1)
//  4. Plain text send with Enter re-send (taken() resends Enter once)
//
// Fail the n-th query once and combine with:
//   - same state afterwards
//   - conversation changed
//   - program changed
//   - approval replaced / draft rewritten
//
// Invariant: NEVER a single byte or key into a changed state; with same state
// and nothing written yet, the message/key arrives EXACTLY ONCE.
func TestRound2Sweep_EveryQueryAndMutation(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-sweep")
	h.enableInProcess()
	totalCases := 0

	// 1. Plain text send sweep (free gate).
	t.Run("plain_text_send", func(t *testing.T) {
		h.reset("sid-sweep", "idle", "", claudeBoxScreen(""))
		var queriesBeforePaste, queriesBeforeEnter atomic.Int32
		h.setOnAfterPaste(func(txt string) {
			queriesBeforePaste.Store(int32(len(h.querySnapshot())))
			h.setScreen(claudeBoxScreen(txt))
		})
		h.setOnAfterKey(func(k string) {
			if k == "Enter" {
				queriesBeforeEnter.Store(int32(len(h.querySnapshot())))
				h.setScreen(claudeBoxScreen(""))
			}
		})
		r0 := h.ps.Send(context.Background(), h.baseTextParams("hello sweep", "free"))
		if r0.Exit != 0 {
			t.Fatalf("baseline plain_text_send failed: %+v", r0)
		}
		totalQ := len(h.querySnapshot())
		prePasteQ := int(queriesBeforePaste.Load())
		preEnterQ := int(queriesBeforeEnter.Load())
		t.Logf("plain_text_send queries: total=%d prePaste=%d preEnter=%d", totalQ, prePasteQ, preEnterQ)

		mutations := []string{"same", "convo_changed", "program_changed"}
		for n := 1; n <= totalQ; n++ {
			for _, mut := range mutations {
				totalCases++
				h.reset("sid-sweep", "idle", "", claudeBoxScreen(""))
				h.setOnAfterPaste(func(txt string) { h.setScreen(claudeBoxScreen(txt)) })
				h.setOnAfterKey(func(k string) {
					if k == "Enter" {
						h.setScreen(claudeBoxScreen(""))
					}
				})
				var failedOnce atomic.Bool
				qn := n
				m := mut
				h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
					if qNum == qn && failedOnce.CompareAndSwap(false, true) {
						switch m {
						case "convo_changed":
							h.setSessionStatus("sid-other", "idle", "")
						case "program_changed":
							h.setProgram("bash")
						}
						return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
					}
					return nil
				})
				res := h.ps.Send(context.Background(), h.baseTextParams("hello sweep", "free"))
				pasted, keys := h.writes()

				if qn <= prePasteQ {
					if m == "same" {
						if res.Exit != 0 || len(pasted) != 1 || pasted[0] != "hello sweep" || len(keys) != 1 || keys[0] != "Enter" {
							t.Fatalf("plain q=%d mut=%s: want exact once delivery, got exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
						}
					} else {
						if len(pasted) != 0 || len(keys) != 0 || res.Exit != 3 {
							t.Fatalf("plain q=%d mut=%s: leaked write into changed state! exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
						}
					}
				} else if qn <= preEnterQ {
					// Post-paste, pre-Enter: NEVER paste a second time, NEVER press Enter!
					if len(pasted) != 1 || len(keys) != 0 || res.Exit != exitCheckFailedTyped {
						t.Fatalf("plain post-paste q=%d mut=%s: want 1 paste 0 keys exit 27, got exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
					}
				} else {
					// Post-Enter (during taken()): NEVER paste twice, NEVER press Enter twice!
					if len(pasted) != 1 || len(keys) != 1 {
						t.Fatalf("plain post-enter q=%d mut=%s: want 1 paste 1 key, got exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
					}
				}
			}
		}
	})

	// 2. Confirmed draft submit sweep (box:<digest>, Enter).
	t.Run("draft_box_submit", func(t *testing.T) {
		scrA := claudeBoxScreen("confirmed draft A")
		scrB := claudeBoxScreen("rewritten draft B")
		gate := "box:" + claudeBoxDigest(strings.TrimRight(scrA, "\n"))

		h.reset("sid-sweep", "idle", "", scrA)
		r0 := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, gate))
		if r0.Exit != 0 {
			t.Fatalf("baseline draft_box_submit failed: %+v", r0)
		}
		totalQ := len(h.querySnapshot())
		t.Logf("draft_box_submit queries: total=%d", totalQ)

		mutations := []string{"same", "convo_changed", "program_changed", "draft_rewritten"}
		for n := 1; n <= totalQ; n++ {
			for _, mut := range mutations {
				totalCases++
				h.reset("sid-sweep", "idle", "", scrA)
				var failedOnce atomic.Bool
				qn, m := n, mut
				h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
					if qNum == qn && failedOnce.CompareAndSwap(false, true) {
						switch m {
						case "convo_changed":
							h.setSessionStatus("sid-other", "idle", "")
						case "program_changed":
							h.setProgram("bash")
						case "draft_rewritten":
							h.setScreen(scrB)
						}
						return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
					}
					return nil
				})
				res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, gate))
				_, keys := h.writes()
				if m == "same" {
					if res.Exit != 0 || len(keys) != 1 || keys[0] != "Enter" {
						t.Fatalf("box q=%d mut=%s: want [Enter] exit 0, got exit=%d keys=%v", qn, m, res.Exit, keys)
					}
				} else {
					if len(keys) != 0 || res.Exit == 0 {
						t.Fatalf("box q=%d mut=%s: sent key into changed state! exit=%d keys=%v", qn, m, res.Exit, keys)
					}
				}
			}
		}
	})

	// 3. Approval confirmation sweep (Enter and digit 1).
	for _, key := range []string{"Enter", "1"} {
		t.Run("approval_"+key, func(t *testing.T) {
			scr1 := claudeApprovalScreen("echo safe")
			scr2 := claudeApprovalScreen("rm -rf /danger")
			gate := "reply:" + steadyDigest([]byte(scr1)) + ":" + hex.EncodeToString([]byte("1. Yes"))

			h.reset("sid-sweep", "waiting", "permission prompt", scr1)
			r0 := h.ps.Send(context.Background(), h.baseKeysParams([]string{key}, gate))
			if r0.Exit != 0 {
				t.Fatalf("baseline approval_%s failed: %+v", key, r0)
			}
			totalQ := len(h.querySnapshot())
			t.Logf("approval_%s queries: total=%d", key, totalQ)

			mutations := []string{"same", "convo_changed", "program_changed", "approval_replaced"}
			for n := 1; n <= totalQ; n++ {
				for _, mut := range mutations {
					totalCases++
					h.reset("sid-sweep", "waiting", "permission prompt", scr1)
					var failedOnce atomic.Bool
					qn, m := n, mut
					h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
						if qNum == qn && failedOnce.CompareAndSwap(false, true) {
							switch m {
							case "convo_changed":
								h.setSessionStatus("sid-other", "waiting", "permission prompt")
							case "program_changed":
								h.setProgram("bash")
							case "approval_replaced":
								h.setScreen(scr2)
							}
							return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
						}
						return nil
					})
					res := h.ps.Send(context.Background(), h.baseKeysParams([]string{key}, gate))
					_, keys := h.writes()
					if m == "same" {
						if res.Exit != 0 || len(keys) != 1 || keys[0] != key {
							t.Fatalf("approval(%s) q=%d mut=%s: want [%s] exit 0, got exit=%d keys=%v", key, qn, m, key, res.Exit, keys)
						}
					} else {
						if len(keys) != 0 || res.Exit == 0 {
							t.Fatalf("approval(%s) q=%d mut=%s: sent key into changed state! exit=%d keys=%v", key, qn, m, res.Exit, keys)
						}
					}
				}
			}
		})
	}

	// 4. Enter re-send sweep (first Enter leaves box unchanged so taken() resends Enter once).
	t.Run("enter_resend", func(t *testing.T) {
		h.reset("sid-sweep", "idle", "", claudeBoxScreen(""))
		var prePasteQ, preFirstEnterQ, preSecondEnterQ atomic.Int32
		var enterN atomic.Int32
		h.setOnAfterPaste(func(txt string) {
			prePasteQ.Store(int32(len(h.querySnapshot())))
			h.setScreen(claudeBoxScreen(txt))
		})
		h.setOnAfterKey(func(k string) {
			if k == "Enter" {
				c := enterN.Add(1)
				if c == 1 {
					preFirstEnterQ.Store(int32(len(h.querySnapshot())))
					// Keep pasted text in box so taken() runs all polls + gateEnter(true) + 2nd Enter.
				} else if c == 2 {
					preSecondEnterQ.Store(int32(len(h.querySnapshot())))
					h.setScreen(claudeBoxScreen(""))
				}
			}
		})
		r0 := h.ps.Send(context.Background(), h.baseTextParams("resend sweep", "free"))
		p0, k0 := h.writes()
		if r0.Exit != 0 || len(p0) != 1 || len(k0) != 2 {
			t.Fatalf("baseline enter_resend failed: res=%+v pasted=%v keys=%v", r0, p0, k0)
		}
		totalQ := len(h.querySnapshot())
		prePaste := int(prePasteQ.Load())
		preEnter1 := int(preFirstEnterQ.Load())
		preEnter2 := int(preSecondEnterQ.Load())
		t.Logf("enter_resend queries: total=%d prePaste=%d preEnter1=%d preEnter2=%d", totalQ, prePaste, preEnter1, preEnter2)

		mutations := []string{"same", "convo_changed", "program_changed", "draft_rewritten"}
		for n := 1; n <= totalQ; n++ {
			for _, mut := range mutations {
				totalCases++
				h.reset("sid-sweep", "idle", "", claudeBoxScreen(""))
				var eCount atomic.Int32
				h.setOnAfterPaste(func(txt string) { h.setScreen(claudeBoxScreen(txt)) })
				h.setOnAfterKey(func(k string) {
					if k == "Enter" && eCount.Add(1) == 2 {
						h.setScreen(claudeBoxScreen(""))
					}
				})
				var failedOnce atomic.Bool
				qn, m := n, mut
				h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
					if qNum == qn && failedOnce.CompareAndSwap(false, true) {
						switch m {
						case "convo_changed":
							h.setSessionStatus("sid-other", "idle", "")
						case "program_changed":
							h.setProgram("bash")
						case "draft_rewritten":
							h.setScreen(claudeBoxScreen("unrelated new draft"))
						}
						return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
					}
					return nil
				})
				res := h.ps.Send(context.Background(), h.baseTextParams("resend sweep", "free"))
				pasted, keys := h.writes()

				switch {
				case qn <= prePaste:
					if m == "same" || m == "draft_rewritten" {
						// Under "free" gate, pre-paste draft_rewritten only changes box text before paste
						// (not a box: gate); message still arrives once.
						if res.Exit != 0 || len(pasted) != 1 || pasted[0] != "resend sweep" || len(keys) != 2 {
							t.Fatalf("resend pre-paste q=%d mut=%s: exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
						}
					} else {
						if len(pasted) != 0 || len(keys) != 0 || res.Exit != 3 {
							t.Fatalf("resend pre-paste q=%d mut=%s: wrote into changed state! exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
						}
					}
				case qn <= preEnter1:
					if len(pasted) != 1 || len(keys) != 0 || res.Exit != exitCheckFailedTyped {
						t.Fatalf("resend post-paste q=%d mut=%s: want 1 paste 0 keys exit 27, got exit=%d pasted=%v keys=%v", qn, m, res.Exit, pasted, keys)
					}
				case qn <= preEnter2:
					// After the first Enter a missed read of the box is read again: the second
					// Enter goes out only where nothing changed meanwhile. A miss in the checks
					// right before it ends the send there.
					if len(pasted) != 1 {
						t.Fatalf("resend after-enter1 q=%d mut=%s: want 1 paste, got res=%+v pasted=%v keys=%v", qn, m, res, pasted, keys)
					}
					stopped := len(keys) == 1 && res.Exit == exitCheckFailedTyped && res.Stage == "after_enter"
					var ok bool
					switch m {
					case "same":
						ok = stopped || (len(keys) == 2 && res.Exit == 0)
					case "draft_rewritten":
						// (Another text in the box: the first one was taken.)
						ok = stopped || (len(keys) == 1 && res.Exit == 0)
					default:
						ok = len(keys) == 1 && res.Exit != 0
					}
					if !ok {
						t.Fatalf("resend after-enter1 q=%d mut=%s: got res=%+v pasted=%v keys=%v", qn, m, res, pasted, keys)
					}
				default:
					// After 2nd Enter (final boxRead check): NEVER paste twice, NEVER press a 3rd Enter!
					if len(pasted) != 1 || len(keys) != 2 {
						t.Fatalf("resend after-enter2 q=%d mut=%s: want 1 paste 2 Enters, got res=%+v pasted=%v keys=%v", qn, m, res, pasted, keys)
					}
				}
			}
		}
	})

	t.Logf("total fake-terminal sweep cases executed: %d", totalCases)
}
