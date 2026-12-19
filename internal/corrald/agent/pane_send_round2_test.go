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

func (h *fakeTerminalHarness) writeClaudePendingCallLog(sid, callID, cmd string) string {
	h.t.Helper()
	dir := filepath.Join(h.home, ".claude", "projects", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	p := filepath.Join(dir, sid+".jsonl")
	body := `{"type":"user","message":{"content":"run command"}}` + "\n" +
		fmt.Sprintf(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%q}}]}}`, callID, cmd) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
	return p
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
		qName := "capture_pane"
		for _, a := range req.Args {
			if a == "-J" {
				qName = "capture_pane_joined"
				break
			}
		}
		resp = h.handleQuery(reqCtx, qName, []byte(scr))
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

// Item 10's neighbour in pane_send.go: once KeysSent > 0 in a non-sem key
// sequence, ANY refusal (agent_changed, pane_moved, check_failed) MUST report
// exitPartialSent (23) with KeysSent > 0 rather than "nothing sent".
func TestRound2_KeysSentPartialNeverReportedAsNothingSent(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-partial")
	scr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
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
		"────────────────────────────────────────────────────────────",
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
	logPath := h.writeClaudePendingCallLog("sid-partial", "toolu_r2_down", "ls -la")
	gate := "call:claude:" + hex.EncodeToString([]byte("sid-partial")) + ":" + hex.EncodeToString([]byte("toolu_r2_down")) + ":" + hex.EncodeToString([]byte("2. No"))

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
			p := h.baseKeysParams([]string{"Down", "Enter"}, gate)
			p.LogPath = logPath
			res := h.ps.Send(context.Background(), p)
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

func claimsNotSubmitted(exit int, stage string) bool {
	switch exit {
	case 5, 13, 14, 15, 16, 19:
		return true
	case exitCheckFailedTyped, 8:
		return stage != "after_enter"
	default:
		return false
	}
}

// Exhaustive query sweep: fail ONE read-only query at every position n = 1..last
// across:
//  1. Plain text send (free)
//  2. Confirmed draft submit (box:<digest>, Enter)
//  3. Approval confirmation (reply:<digest>:<target>, Enter and 1)
//  4. Plain text send with Enter re-send (taken() resends Enter once)
//
// Invariants:
//   - (a) Pre-write: nothing written, exit 24 (check_failed).
//   - (b) After typing, before first Enter: exactly one paste, zero Enters, exit 27.
//   - (c) After the first Enter: one paste, at most two Enters, NEVER a second
//     Enter after a missed read, and NO result that claims "not submitted".
func TestRound3Sweep_EveryQueryPosition(t *testing.T) {
	h := newFakeTerminalHarness(t, "sid-sweep")
	h.enableInProcess()
	totalCases := 0

	// 1. Plain text send sweep (free gate, Read=5 to also cover readFinalScreen).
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
		p0 := h.baseTextParams("hello sweep", "free")
		p0.Read = 5
		r0 := h.ps.Send(context.Background(), p0)
		if r0.Exit != 0 {
			t.Fatalf("baseline plain_text_send failed: %+v", r0)
		}
		totalQ := len(h.querySnapshot())
		prePasteQ := int(queriesBeforePaste.Load())
		preEnterQ := int(queriesBeforeEnter.Load())
		t.Logf("plain_text_send queries: total=%d prePaste=%d preEnter=%d", totalQ, prePasteQ, preEnterQ)

		for n := 1; n <= totalQ; n++ {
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
			h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
				if qNum == qn && failedOnce.CompareAndSwap(false, true) {
					return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
				}
				return nil
			})
			p := h.baseTextParams("hello sweep", "free")
			p.Read = 5
			res := h.ps.Send(context.Background(), p)
			pasted, keys := h.writes()

			switch {
			case qn <= prePasteQ:
				if len(pasted) != 0 || len(keys) != 0 || res.Exit != exitCheckFailed {
					t.Fatalf("plain pre-write q=%d: want 0 writes exit 24, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
			case qn <= preEnterQ:
				if len(pasted) != 1 || len(keys) != 0 || res.Exit != exitCheckFailedTyped {
					t.Fatalf("plain post-paste q=%d: want 1 paste 0 keys exit 27, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
			default:
				if len(pasted) != 1 || len(keys) != 1 {
					t.Fatalf("plain post-enter q=%d: want 1 paste 1 key, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
				if claimsNotSubmitted(res.Exit, res.Stage) {
					t.Fatalf("plain post-enter q=%d claimed not submitted: res=%+v", qn, res)
				}
			}
		}
	})

	// 2. Confirmed draft submit sweep (box:<digest>, Enter, Read=5).
	t.Run("draft_box_submit", func(t *testing.T) {
		scrA := claudeBoxScreen("confirmed draft A")
		gate := "box:" + claudeBoxDigest(strings.TrimRight(scrA, "\n"))

		h.reset("sid-sweep", "idle", "", scrA)
		var queriesBeforeEnter atomic.Int32
		h.setOnAfterKey(func(k string) {
			if k == "Enter" {
				queriesBeforeEnter.Store(int32(len(h.querySnapshot())))
			}
		})
		p0 := h.baseKeysParams([]string{"Enter"}, gate)
		p0.Read = 5
		r0 := h.ps.Send(context.Background(), p0)
		if r0.Exit != 0 {
			t.Fatalf("baseline draft_box_submit failed: %+v", r0)
		}
		totalQ := len(h.querySnapshot())
		preEnterQ := int(queriesBeforeEnter.Load())
		t.Logf("draft_box_submit queries: total=%d preEnter=%d", totalQ, preEnterQ)

		for n := 1; n <= totalQ; n++ {
			totalCases++
			h.reset("sid-sweep", "idle", "", scrA)
			var failedOnce atomic.Bool
			qn := n
			h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
				if qNum == qn && failedOnce.CompareAndSwap(false, true) {
					return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
				}
				return nil
			})
			p := h.baseKeysParams([]string{"Enter"}, gate)
			p.Read = 5
			res := h.ps.Send(context.Background(), p)
			_, keys := h.writes()
			if qn <= preEnterQ {
				if len(keys) != 0 || res.Exit != exitCheckFailed {
					t.Fatalf("box pre-write q=%d: want 0 keys exit 24, got res=%+v keys=%v", qn, res, keys)
				}
			} else {
				if len(keys) != 1 || res.Exit != 8 || res.Stage != "after_enter" {
					t.Fatalf("box post-enter q=%d: want 1 key exit 8 stage=after_enter, got res=%+v keys=%v", qn, res, keys)
				}
			}
		}
	})

	// 3. Approval confirmation sweep (Enter and digit 1).
	for _, key := range []string{"Enter", "1"} {
		t.Run("approval_"+key, func(t *testing.T) {
			scr1 := claudeApprovalScreen("echo safe")
			logPath := h.writeClaudePendingCallLog("sid-sweep", "toolu_sweep_1", "echo safe")
			gate := "call:claude:" + hex.EncodeToString([]byte("sid-sweep")) + ":" + hex.EncodeToString([]byte("toolu_sweep_1")) + ":" + hex.EncodeToString([]byte("1. Yes"))

			h.reset("sid-sweep", "waiting", "permission prompt", scr1)
			p0 := h.baseKeysParams([]string{key}, gate)
			p0.LogPath = logPath
			r0 := h.ps.Send(context.Background(), p0)
			if r0.Exit != 0 {
				t.Fatalf("baseline approval_%s failed: %+v", key, r0)
			}
			queries := h.querySnapshot()
			totalQ := len(queries)
			t.Logf("approval_%s queries: total=%d", key, totalQ)

			for n := 1; n <= totalQ; n++ {
				if queries[n-1] == "capture_pane_joined" {
					// capture-pane -J is best-effort unwrap enrichment; failing it
					// safely falls back to the verified plain screen capture.
					continue
				}
				totalCases++
				h.reset("sid-sweep", "waiting", "permission prompt", scr1)
				var failedOnce atomic.Bool
				qn := n
				h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
					if qNum == qn && failedOnce.CompareAndSwap(false, true) {
						return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
					}
					return nil
				})
				p := h.baseKeysParams([]string{key}, gate)
				p.LogPath = logPath
				res := h.ps.Send(context.Background(), p)
				_, keys := h.writes()
				if len(keys) != 0 || res.Exit != exitCheckFailed {
					t.Fatalf("approval(%s) pre-write q=%d: want 0 keys exit 24, got res=%+v keys=%v", key, qn, res, keys)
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
				} else if c == 2 {
					preSecondEnterQ.Store(int32(len(h.querySnapshot())))
					h.setScreen(claudeBoxScreen(""))
				}
			}
		})
		p0 := h.baseTextParams("resend sweep", "free")
		p0.Read = 5
		r0 := h.ps.Send(context.Background(), p0)
		p0W, k0 := h.writes()
		if r0.Exit != 0 || len(p0W) != 1 || len(k0) != 2 {
			t.Fatalf("baseline enter_resend failed: res=%+v pasted=%v keys=%v", r0, p0W, k0)
		}
		totalQ := len(h.querySnapshot())
		prePaste := int(prePasteQ.Load())
		preEnter1 := int(preFirstEnterQ.Load())
		preEnter2 := int(preSecondEnterQ.Load())
		t.Logf("enter_resend queries: total=%d prePaste=%d preEnter1=%d preEnter2=%d", totalQ, prePaste, preEnter1, preEnter2)

		for n := 1; n <= totalQ; n++ {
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
			qn := n
			h.setOnQuery(func(qNum int, _ string, _ context.Context) *fakeTmuxResp {
				if qNum == qn && failedOnce.CompareAndSwap(false, true) {
					return &fakeTmuxResp{Exit: 1, Stderr: "transient"}
				}
				return nil
			})
			p := h.baseTextParams("resend sweep", "free")
			p.Read = 5
			res := h.ps.Send(context.Background(), p)
			pasted, keys := h.writes()

			switch {
			case qn <= prePaste:
				if len(pasted) != 0 || len(keys) != 0 || res.Exit != exitCheckFailed {
					t.Fatalf("resend pre-write q=%d: want 0 writes exit 24, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
			case qn <= preEnter1:
				if len(pasted) != 1 || len(keys) != 0 || res.Exit != exitCheckFailedTyped {
					t.Fatalf("resend post-paste q=%d: want 1 paste 0 keys exit 27, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
			case qn <= preEnter2:
				// Any missed read between Enter #1 and Enter #2 MUST NEVER press Enter #2
				// and MUST NEVER return a result claiming "not submitted".
				if len(pasted) != 1 || len(keys) != 1 {
					t.Fatalf("resend after-enter1 q=%d: want 1 paste 1 Enter (never 2nd Enter after missed read), got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
				if claimsNotSubmitted(res.Exit, res.Stage) {
					t.Fatalf("resend after-enter1 q=%d claimed not submitted: res=%+v", qn, res)
				}
			default:
				if len(pasted) != 1 || len(keys) != 2 {
					t.Fatalf("resend after-enter2 q=%d: want 1 paste 2 Enters, got res=%+v pasted=%v keys=%v", qn, res, pasted, keys)
				}
				if claimsNotSubmitted(res.Exit, res.Stage) {
					t.Fatalf("resend after-enter2 q=%d claimed not submitted: res=%+v", qn, res)
				}
			}
		}
	})

	t.Logf("total fake-terminal sweep positions executed: %d", totalCases)
}
