package web

import (
	"context"
	"encoding/json"
	"fmt"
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

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func withFastSendNoInputDelays(t *testing.T) {
	t.Helper()
	origStd := sendNoInputRetryDelays
	origInit := sendInitialNoInputRetryDelays
	t.Cleanup(func() {
		sendNoInputRetryDelays = origStd
		sendInitialNoInputRetryDelays = origInit
	})
	sendNoInputRetryDelays = []time.Duration{
		180 * time.Millisecond,
		320 * time.Millisecond,
		500 * time.Millisecond,
	}
	sendInitialNoInputRetryDelays = []time.Duration{
		200 * time.Millisecond,
		350 * time.Millisecond,
		550 * time.Millisecond,
		800 * time.Millisecond,
		1200 * time.Millisecond,
	}
}

func TestBug2_TransientNoInputRetry(t *testing.T) {
	const agySID = "11111111-2222-4333-8444-555555555555"
	const ocSID = "ses_1234567890abcdef"
	const agyLog = "/home/alice/.gemini/antigravity-cli/brain/" + agySID + "/.system_generated/logs/transcript_full.jsonl"
	const ocDB = "/home/alice/.local/share/opencode/opencode.db"

	agyIdleScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────────",
		"> \x1b[90mAsk anything...\x1b[0m",
		"────────────────────────────────────────────────────────────────────────────────",
		"auto · Gemini Carbon · high",
	}, "\n") + "\n"
	agyBlankScreen := "\n\n\n"
	agyTrustScreen := strings.Join([]string{
		"Accessing workspace:",
		"  /repo",
		"",
		"Do you trust the contents of this project?",
		"> 1. Yes, trust folder",
		"  2. No, exit",
		"",
		"  ↑/↓ Navigate · enter Confirm",
	}, "\n") + "\n"
	agyPermScreen := strings.Join([]string{
		"Requesting permission for:",
		"   ls -la",
		"",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command",
	}, "\n") + "\n"

	ocIdleScreen := strings.Join([]string{
		"┃",
		"┃  Ask anything…",
		"┃",
		"┃  Build · DeepSeek V4.1",
		"╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀",
		"  /repo",
	}, "\n") + "\n"
	ocAskScreen := strings.Join([]string{
		"  Permission required",
		"  Allow once   Always allow   Reject",
		"  enter confirm · esc dismiss",
	}, "\n") + "\n"

	claudeEmptyScreen := "────────────────────\n❯ \n────────────────────\n"
	codexTrustScreen := strings.Join([]string{
		"You are in /repo",
		"",
		"Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.",
		"",
		"› 1. Yes, continue",
		"  2. No, quit",
		"",
		"Press enter to continue",
	}, "\n") + "\n"

	locateRec := func(agent, sid, logPath string, extra ...string) string {
		b := strings.Builder{}
		b.WriteString("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00")
		b.WriteString("pid=100\nstart=200\nprocstart=200\nfg=1\n")
		b.WriteString("btime=1700000000\nhz=100\n")
		b.WriteString("sid=" + sid + "\n")
		b.WriteString("log=" + logPath + "\n")
		b.WriteString("cwd=/repo\n")
		b.WriteString("agent=" + agent + "\n")
		for _, e := range extra {
			b.WriteString(e + "\n")
		}
		b.WriteString("TMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00")
		return b.String()
	}

	t.Run("agy_transient_no_input_then_idle_succeeds", func(t *testing.T) {
		withFastSendNoInputDelays(t)
		mu, _, sleeps := withUXStep2FakeClock(t)
		var reads, sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("agy", agySID, agyLog) },
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					n := reads.Add(1)
					if n <= 2 {
						return "CORRAL_PCOLS=80\n" + agyBlankScreen, 0
					}
					return "CORRAL_PCOLS=80\n" + agyIdleScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello",
		})
		if rec.Code != http.StatusOK || sends.Load() != 1 || reads.Load() != 3 {
			t.Fatalf("got status=%d sends=%d reads=%d body=%s, want 200 sends=1 reads=3", rec.Code, sends.Load(), reads.Load(), rec.Body.String())
		}
		mu.Lock()
		gotSleeps := append([]time.Duration(nil), (*sleeps)...)
		mu.Unlock()
		if len(gotSleeps) != 2 || gotSleeps[0] != 180*time.Millisecond || gotSleeps[1] != 320*time.Millisecond {
			t.Fatalf("sleeps = %v, want [180ms 320ms]", gotSleeps)
		}
	})

	t.Run("agy_workspace_trust_and_permission_abort_retry_immediately", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			scr  string
		}{
			{"workspace_trust", agyTrustScreen},
			{"agent_waiting_permission", agyPermScreen},
		} {
			t.Run(tc.name, func(t *testing.T) {
				withFastSendNoInputDelays(t)
				mu, _, sleeps := withUXStep2FakeClock(t)
				var reads, sends atomic.Int32
				env, lh := newUXStep2TestEnv(
					t,
					func() string { return locateRec("agy", agySID, agyLog) },
					func(cmd string) (string, uint32) {
						if strings.Contains(cmd, "capture-pane") {
							reads.Add(1)
							return "CORRAL_PCOLS=80\n" + tc.scr, 0
						}
						return "", 0
					},
					func(proto.PaneSendParams) proto.PaneSendResult {
						sends.Add(1)
						return proto.PaneSendResult{Exit: 0}
					},
				)
				rec := callUXStep2Press(env, lh, "send", map[string]any{
					"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello",
				})
				code, _, _ := decodeErrResp(t, rec)
				if rec.Code != http.StatusConflict || code != "agent_waiting" || sends.Load() != 0 || reads.Load() != 1 {
					t.Fatalf("%s: status=%d code=%q sends=%d reads=%d, want 409 agent_waiting sends=0 reads=1", tc.name, rec.Code, code, sends.Load(), reads.Load())
				}
				mu.Lock()
				nSleeps := len(*sleeps)
				mu.Unlock()
				if nSleeps != 0 {
					t.Fatalf("%s: slept %d times, want 0", tc.name, nSleeps)
				}
			})
		}
	})

	t.Run("agy_persistent_no_input_fails_closed", func(t *testing.T) {
		withFastSendNoInputDelays(t)
		mu, _, sleeps := withUXStep2FakeClock(t)
		var reads, sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("agy", agySID, agyLog) },
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					reads.Add(1)
					return "CORRAL_PCOLS=80\n" + agyBlankScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello",
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "cannot_verify" || sends.Load() != 0 || reads.Load() != 4 {
			t.Fatalf("persistent no_input: status=%d code=%q sends=%d reads=%d, want 409 cannot_verify sends=0 reads=4", rec.Code, code, sends.Load(), reads.Load())
		}
		mu.Lock()
		gotSleeps := append([]time.Duration(nil), (*sleeps)...)
		mu.Unlock()
		if len(gotSleeps) != 3 || gotSleeps[0] != 180*time.Millisecond || gotSleeps[1] != 320*time.Millisecond || gotSleeps[2] != 500*time.Millisecond {
			t.Fatalf("sleeps = %v, want [180ms 320ms 500ms]", gotSleeps)
		}
	})

	t.Run("opencode_transient_no_input_and_blocker_abort_and_persistent_fail_closed", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			screens    []string
			wantStatus int
			wantCode   string
			wantSends  int32
			wantSleeps int
		}{
			{
				name:       "transient_then_idle",
				screens:    []string{agyBlankScreen, agyBlankScreen, ocIdleScreen},
				wantStatus: http.StatusOK,
				wantSends:  1,
				wantSleeps: 2,
			},
			{
				name:       "asks_aborts_immediately",
				screens:    []string{ocAskScreen},
				wantStatus: http.StatusConflict,
				wantCode:   "agent_waiting",
				wantSends:  0,
				wantSleeps: 0,
			},
			{
				name:       "persistent_fails_closed",
				screens:    []string{agyBlankScreen, agyBlankScreen, agyBlankScreen, agyBlankScreen},
				wantStatus: http.StatusConflict,
				wantCode:   "cannot_verify",
				wantSends:  0,
				wantSleeps: 3,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				withFastSendNoInputDelays(t)
				mu, _, sleeps := withUXStep2FakeClock(t)
				var reads, sends atomic.Int32
				env, lh := newUXStep2TestEnv(
					t,
					func() string { return locateRec("opencode", convoNoSession, ocDB, "via=service") },
					func(cmd string) (string, uint32) {
						if strings.Contains(cmd, "python3") {
							return `{"k":"sid","id":"` + ocSID + `","now":1700000005000}` + "\n", 0
						}
						if strings.Contains(cmd, "capture-pane") {
							idx := int(reads.Add(1)) - 1
							if idx >= len(tc.screens) {
								idx = len(tc.screens) - 1
							}
							return tc.screens[idx], 0
						}
						return "", 0
					},
					func(proto.PaneSendParams) proto.PaneSendResult {
						sends.Add(1)
						return proto.PaneSendResult{Exit: 0}
					},
				)
				rec := callUXStep2Press(env, lh, "send", map[string]any{
					"pane": "%0", "pid": 100, "start": 200, "session": ocSID, "text": "hello",
				})
				if rec.Code != tc.wantStatus || sends.Load() != tc.wantSends {
					t.Fatalf("%s: status=%d sends=%d body=%s, want status=%d sends=%d", tc.name, rec.Code, sends.Load(), rec.Body.String(), tc.wantStatus, tc.wantSends)
				}
				if tc.wantCode != "" {
					code, _, _ := decodeErrResp(t, rec)
					if code != tc.wantCode {
						t.Fatalf("%s: code=%q, want %q", tc.name, code, tc.wantCode)
					}
				}
				mu.Lock()
				nSleeps := len(*sleeps)
				mu.Unlock()
				if nSleeps != tc.wantSleeps {
					t.Fatalf("%s: sleeps=%d, want %d", tc.name, nSleeps, tc.wantSleeps)
				}
			})
		}
	})

	t.Run("initial_no_session_agy_rebinds_when_lock_appears_during_startup_retry", func(t *testing.T) {
		withFastSendNoInputDelays(t)
		mu, _, sleeps := withUXStep2FakeClock(t)
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
			if agent == "agy" && logPath == agyNoLogSentinelPrefix+agySID {
				return []byte(""), true
			}
			return nil, false
		})
		var locates atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string {
				if locates.Add(1) == 1 {
					return locateRec("agy", convoNoSession, "")
				}
				return locateRec("agy", agySID, "")
			},
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return "CORRAL_PCOLS=80\n" + agyBlankScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				t.Fatal("PaneSend must not run when initial session just appeared")
				return proto.PaneSendResult{}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
		})
		code, _, body := decodeErrResp(t, rec)
		ex, _ := body["extra"].(map[string]any)
		if rec.Code != http.StatusConflict || code != "agent_changed" || ex["reason"] != "initial_session_created" || ex["verified_session"] != agySID {
			t.Fatalf("got (%d, %q, %v), want 409 agent_changed reason=initial_session_created verified_session=%s", rec.Code, code, body, agySID)
		}
		mu.Lock()
		gotSleeps := append([]time.Duration(nil), (*sleeps)...)
		mu.Unlock()
		if len(gotSleeps) != 1 || gotSleeps[0] != 200*time.Millisecond {
			t.Fatalf("sleeps = %v, want [200ms]", gotSleeps)
		}
	})

	t.Run("initial_no_session_claude_startup_retry_then_succeeds", func(t *testing.T) {
		withFastSendNoInputDelays(t)
		mu, _, sleeps := withUXStep2FakeClock(t)
		claudeLog := "/home/alice/.claude/projects/p/" + agySID + ".jsonl"
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
			if agent == "claude" && logPath == claudeLog {
				return []byte(""), true
			}
			return nil, false
		})
		var reads, sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("claude", agySID, claudeLog) },
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					if reads.Add(1) <= 2 {
						return agyBlankScreen, 0
					}
					return claudeEmptyScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)
		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello", "require_initial_session": true,
		})
		if rec.Code != http.StatusOK || sends.Load() != 1 || reads.Load() != 3 {
			t.Fatalf("claude startup retry: status=%d sends=%d reads=%d body=%s", rec.Code, sends.Load(), reads.Load(), rec.Body.String())
		}
		mu.Lock()
		gotSleeps := append([]time.Duration(nil), (*sleeps)...)
		mu.Unlock()
		if len(gotSleeps) != 2 || gotSleeps[0] != 200*time.Millisecond || gotSleeps[1] != 350*time.Millisecond {
			t.Fatalf("sleeps = %v, want [200ms 350ms]", gotSleeps)
		}
	})

	t.Run("initial_no_session_codex_workspace_trust_aborts_startup_retry", func(t *testing.T) {
		withFastSendNoInputDelays(t)
		mu, _, sleeps := withUXStep2FakeClock(t)
		codexLog := "/home/alice/.codex/sessions/2026/12/29/rollout-2026-12-29T00-00-00-" + agySID + ".jsonl"
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
			if agent == "codex" && logPath == codexLog {
				return []byte(`{"type":"session_meta","payload":{"id":"` + agySID + `"}}` + "\n"), true
			}
			return nil, false
		})
		var reads, sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("codex", agySID, codexLog) },
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					if reads.Add(1) == 1 {
						return agyBlankScreen, 0
					}
					return codexTrustScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		rec := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello", "require_initial_session": true,
		})
		code, _, _ := decodeErrResp(t, rec)
		if rec.Code != http.StatusConflict || code != "agent_waiting" || sends.Load() != 0 || reads.Load() != 2 {
			t.Fatalf("codex trust abort: status=%d code=%q sends=%d reads=%d body=%s", rec.Code, code, sends.Load(), reads.Load(), rec.Body.String())
		}
		mu.Lock()
		gotSleeps := append([]time.Duration(nil), (*sleeps)...)
		mu.Unlock()
		if len(gotSleeps) != 1 || gotSleeps[0] != 200*time.Millisecond {
			t.Fatalf("sleeps = %v, want [200ms]", gotSleeps)
		}
	})
}

func TestBug3_AgyNoLogAndOpenCodeZeroTurnRebind(t *testing.T) {
	const agySID = "22222222-3333-4444-8555-666666666666"
	const ocSID = "ses_abcdef1234567890"
	const ocDB = "/home/alice/.local/share/opencode/opencode.db"

	agyIdleScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────────",
		"> \x1b[90mAsk anything...\x1b[0m",
		"────────────────────────────────────────────────────────────────────────────────",
		"auto · Gemini Carbon · high",
	}, "\n") + "\n"

	ocIdleScreen := strings.Join([]string{
		"┃",
		"┃  Ask anything…",
		"┃",
		"┃  Build · DeepSeek V4.1",
		"╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀",
		"  /repo",
	}, "\n") + "\n"

	locateRec := func(agent, sid, logPath string, extra ...string) string {
		b := strings.Builder{}
		b.WriteString("tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00")
		b.WriteString("pid=100\nstart=200\nprocstart=200\nfg=1\n")
		b.WriteString("btime=1700000000\nhz=100\n")
		b.WriteString("sid=" + sid + "\n")
		b.WriteString("log=" + logPath + "\n")
		b.WriteString("cwd=/repo\n")
		b.WriteString("agent=" + agent + "\n")
		for _, e := range extra {
			b.WriteString(e + "\n")
		}
		b.WriteString("TMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00")
		return b.String()
	}

	t.Run("agy_nolog_rebind_and_require_initial_session", func(t *testing.T) {
		var hookRaw atomic.Value
		hookRaw.Store("")
		withInitialSessionLogHook(t, func(_ context.Context, _ *term.Session, agent, logPath string) ([]byte, bool) {
			if agent == "agy" && logPath == agyNoLogSentinelPrefix+agySID {
				return []byte(hookRaw.Load().(string)), true
			}
			return nil, false
		})
		var sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("agy", agySID, "") },
			func(cmd string) (string, uint32) {
				if strings.Contains(cmd, "capture-pane") {
					return "CORRAL_PCOLS=80\n" + agyIdleScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		// 1) NO_SESSION -> agy with presence lock UUID and empty front.log -> emits initial_session_created.
		rec1 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
		})
		code1, _, body1 := decodeErrResp(t, rec1)
		ex1, _ := body1["extra"].(map[string]any)
		if rec1.Code != http.StatusConflict || code1 != "agent_changed" || ex1["reason"] != "initial_session_created" || ex1["verified_session"] != agySID || sends.Load() != 0 {
			t.Fatalf("agy nolog rebind: got (%d, %q, %v) sends=%d", rec1.Code, code1, body1, sends.Load())
		}

		// 2) Follow-up with verified_session + require_initial_session=true while front.log is still empty -> succeeds!
		rec2 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": agySID, "text": "hello", "require_initial_session": true,
		})
		if rec2.Code != http.StatusOK || sends.Load() != 1 {
			t.Fatalf("agy nolog require_initial_session: status=%d sends=%d body=%s", rec2.Code, sends.Load(), rec2.Body.String())
		}

		// 3) If a USER_INPUT already landed on disk -> fails closed without initial_session_created.
		hookRaw.Store(`{"step_index":0,"type":"USER_INPUT","content":"hi"}` + "\n")
		rec3 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
		})
		code3, _, body3 := decodeErrResp(t, rec3)
		ex3, _ := body3["extra"].(map[string]any)
		if rec3.Code != http.StatusConflict || code3 != "agent_changed" || ex3["reason"] != nil {
			t.Fatalf("agy nolog non-empty must fail closed: got (%d, %q, %v)", rec3.Code, code3, body3)
		}
	})

	t.Run("agy_nolog_shell_script_real_proc_fd_verification", func(t *testing.T) {
		base := t.TempDir()
		presDir := filepath.Join(base, "presence")
		if err := os.MkdirAll(presDir, 0o700); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(presDir, agySID+".lock")
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()

		myPID := int64(os.Getpid())
		sentinel := agyNoLogSentinelPrefix + agySID

		// 1) Presence lock held, transcript_full.jsonl does not exist yet -> exit 0, empty output -> 0 turns.
		out, err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Output()
		if err != nil || !initialSessionLogHasZeroUserTurns("agy", out) {
			t.Fatalf("absent transcript should verify 0-turn: err=%v out=%q", err, string(out))
		}

		// 2) Create empty transcript_full.jsonl -> still exit 0, empty output -> 0 turns.
		logsDir := filepath.Join(base, "brain", agySID, ".system_generated", "logs")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		tfPath := filepath.Join(logsDir, "transcript_full.jsonl")
		if err := os.WriteFile(tfPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err = exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Output()
		if err != nil || !initialSessionLogHasZeroUserTurns("agy", out) {
			t.Fatalf("empty transcript should verify 0-turn: err=%v out=%q", err, string(out))
		}

		// 3) Write a turn to transcript_full.jsonl -> script returns bytes, Go rejects as non-zero turns.
		if err := os.WriteFile(tfPath, []byte(`{"step_index":0,"type":"USER_INPUT","content":"hi"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err = exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Output()
		if err != nil {
			t.Fatalf("non-empty transcript read failed: %v", err)
		}
		if initialSessionLogHasZeroUserTurns("agy", out) {
			t.Fatalf("non-empty transcript MUST NOT verify as 0-turn: out=%q", string(out))
		}

		// 4) Predated empty transcript_full.jsonl -> exit non-zero (fail closed).
		if err := os.WriteFile(tfPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-24 * time.Hour)
		if fi, err := os.Stat(fmt.Sprintf("/proc/%d", myPID)); err == nil {
			old = fi.ModTime().Add(-120 * time.Second)
		}
		if err := os.Chtimes(tfPath, old, old); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Run(); err == nil {
			t.Fatal("predated transcript MUST fail closed")
		}

		// 5) Symlink transcript_full.jsonl -> exit non-zero (fail closed).
		_ = os.Remove(tfPath)
		target := filepath.Join(base, "real.jsonl")
		_ = os.WriteFile(target, nil, 0o600)
		if err := os.Symlink(target, tfPath); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Run(); err == nil {
			t.Fatal("symlink transcript MUST fail closed")
		}
		_ = os.Remove(tfPath)

		// 6) Close lock FD so PID no longer holds presence/<uuid>.lock -> fail closed.
		_ = f.Close()
		if err := exec.Command("sh", "-c", initialSessionLogCommand(myPID, sentinel, 1024)).Run(); err == nil {
			t.Fatal("missing open lock FD MUST fail closed")
		}
	})

	t.Run("opencode_sqlite_zero_check_v2_and_v1", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not installed")
		}
		dir := t.TempDir()
		v2DB := filepath.Join(dir, "opencode_v2.db")
		v1DB := filepath.Join(dir, "opencode_v1.db")
		const procStartMS = int64(1700000000000)

		setupPy := `
import sqlite3, sys
v2db, v1db = sys.argv[1], sys.argv[2]
c = sqlite3.connect(v2db)
c.execute("create table session_v2 (id text primary key, title text, revert text, time_busy integer, time_idle integer, model text, agent text, directory text, parent_id text, time_created integer, time_updated integer)")
c.execute("create table session_message (id text primary key, session_id text, type text, seq integer, time_created integer, time_updated integer, data text)")
c.execute("create table session_inbox (id text primary key, session_id text, type text, time_created integer, payload text)")
# 1) Fresh 0-turn session
c.execute("insert into session_v2 values ('ses_freshv20001', 'New', null, 0, 0, null, 'build', '/repo', null, 1700000001000, 1700000001000)")
# 2) Session with 1 user message
c.execute("insert into session_v2 values ('ses_nonempty001', 'Used', null, 0, 0, null, 'build', '/repo', null, 1700000001000, 1700000002000)")
c.execute("insert into session_message values ('msg_00000001', 'ses_nonempty001', 'user', 1, 1700000002000, 1700000002000, '{\"text\":\"hi\"}')")
# 3) Session with queued inbox message
c.execute("insert into session_v2 values ('ses_inbox000001', 'Queued', null, 0, 0, null, 'build', '/repo', null, 1700000001000, 1700000002000)")
c.execute("insert into session_inbox values ('inb_00000001', 'ses_inbox000001', 'user', 1700000002000, '{\"text\":\"queued\"}')")
# 4) Predated empty session (created before process start - 5s)
c.execute("insert into session_v2 values ('ses_oldempty001', 'Old', null, 0, 0, null, 'build', '/repo', null, 1699999980000, 1699999980000)")
# 5) Child subagent session
c.execute("insert into session_v2 values ('ses_child000001', 'Sub', null, 0, 0, null, 'build', '/repo', 'ses_freshv20001', 1700000001000, 1700000001000)")
# 6) Reverted session
c.execute("insert into session_v2 values ('ses_reverted001', 'Rev', '{\"messageID\":\"msg_1\"}', 0, 0, null, 'build', '/repo', null, 1700000001000, 1700000001000)")
c.commit(); c.close()

c1 = sqlite3.connect(v1db)
c1.execute("create table session (id text primary key, title text, revert text, directory text, parent_id text, time_created integer, time_updated integer)")
c1.execute("create table message (id text primary key, session_id text, time_created integer, time_updated integer, data text)")
c1.execute("insert into session values ('ses_freshv10001', 'New', null, '/repo', null, 1700000001000, 1700000001000)")
c1.execute("insert into session values ('ses_usedv100001', 'Used', null, '/repo', null, 1700000001000, 1700000002000)")
c1.execute("insert into message values ('msg_v1000001', 'ses_usedv100001', 1700000002000, 1700000002000, '{\"role\":\"user\"}')")
c1.commit(); c1.close()
`
		if out, err := exec.Command("python3", "-c", setupPy, v2DB, v1DB).CombinedOutput(); err != nil {
			t.Fatalf("setup sqlite failed: %v\n%s", err, string(out))
		}

		cases := []struct {
			name string
			db   string
			sid  string
			want bool
		}{
			{"v2_fresh_empty", v2DB, "ses_freshv20001", true},
			{"v2_has_user_msg", v2DB, "ses_nonempty001", false},
			{"v2_has_inbox_msg", v2DB, "ses_inbox000001", false},
			{"v2_predated_empty", v2DB, "ses_oldempty001", false},
			{"v2_child_session", v2DB, "ses_child000001", false},
			{"v2_reverted_session", v2DB, "ses_reverted001", false},
			{"v2_missing_session", v2DB, "ses_missing0001", false},
			{"v1_fresh_empty", v1DB, "ses_freshv10001", true},
			{"v1_has_msg", v1DB, "ses_usedv100001", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				out, err := exec.Command("sh", "-c", ocQueryCommand(tc.db, "zero_check", tc.sid)).Output()
				if err != nil {
					t.Fatalf("ocQueryCommand(zero_check) failed: %v", err)
				}
				if got := parseOpenCodeZeroCheck(out, procStartMS); got != tc.want {
					t.Fatalf("parseOpenCodeZeroCheck(%s) = %v, want %v (raw=%s)", tc.name, got, tc.want, strings.TrimSpace(string(out)))
				}
			})
		}
	})

	t.Run("opencode_http_rebind_and_require_initial_session", func(t *testing.T) {
		// front.started = btime*1000 + start*1000/hz = 1700000000*1000 + 200*1000/100 = 1700000002000
		const procStartedMS = int64(1700000002000)
		var zcJSON atomic.Value
		zcJSON.Store(`{"k":"zc","found":true,"msgs":0,"inbox":0,"reverted":false,"child":false,"created":` + strconv.FormatInt(procStartedMS+500, 10) + `,"updated":` + strconv.FormatInt(procStartedMS+500, 10) + `,"now":` + strconv.FormatInt(procStartedMS+1000, 10) + `}` + "\n")

		var sends atomic.Int32
		env, lh := newUXStep2TestEnv(
			t,
			func() string { return locateRec("opencode", convoNoSession, ocDB, "via=service") },
			func(cmd string) (string, uint32) {
				if strings.HasSuffix(cmd, " 'zero_check' '"+ocSID+"'") {
					return zcJSON.Load().(string), 0
				}
				if strings.Contains(cmd, "python3") {
					return `{"k":"sid","id":"` + ocSID + `","now":1700000003000}` + "\n", 0
				}
				if strings.Contains(cmd, "capture-pane") {
					return ocIdleScreen, 0
				}
				return "", 0
			},
			func(proto.PaneSendParams) proto.PaneSendResult {
				sends.Add(1)
				return proto.PaneSendResult{Exit: 0}
			},
		)

		// 1) NO_SESSION -> fresh 0-turn OpenCode session -> emits initial_session_created.
		rec1 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
		})
		code1, _, body1 := decodeErrResp(t, rec1)
		ex1, _ := body1["extra"].(map[string]any)
		if rec1.Code != http.StatusConflict || code1 != "agent_changed" || ex1["reason"] != "initial_session_created" || ex1["verified_session"] != ocSID || sends.Load() != 0 {
			t.Fatalf("opencode rebind: got (%d, %q, %v) sends=%d", rec1.Code, code1, body1, sends.Load())
		}

		// 2) Follow-up with verified_session + require_initial_session=true -> succeeds!
		rec2 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": ocSID, "text": "hello", "require_initial_session": true,
		})
		if rec2.Code != http.StatusOK || sends.Load() != 1 {
			t.Fatalf("opencode require_initial_session: status=%d sends=%d body=%s", rec2.Code, sends.Load(), rec2.Body.String())
		}

		// 3) Non-empty OpenCode session -> fails closed without initial_session_created.
		zcJSON.Store(`{"k":"zc","found":true,"msgs":1,"inbox":0,"reverted":false,"child":false,"created":` + strconv.FormatInt(procStartedMS+500, 10) + `,"updated":` + strconv.FormatInt(procStartedMS+600, 10) + `,"now":` + strconv.FormatInt(procStartedMS+1000, 10) + `}` + "\n")
		rec3 := callUXStep2Press(env, lh, "send", map[string]any{
			"pane": "%0", "pid": 100, "start": 200, "session": convoNoSession, "text": "hello",
		})
		code3, _, body3 := decodeErrResp(t, rec3)
		ex3, _ := body3["extra"].(map[string]any)
		if rec3.Code != http.StatusConflict || code3 != "agent_changed" || ex3["reason"] != nil {
			t.Fatalf("opencode non-empty must fail closed: got (%d, %q, %v)", rec3.Code, code3, body3)
		}
	})
}

func TestBug5_HostObserverIgnoresClaudeHourlyMtimeTouch(t *testing.T) {
	const (
		sockPath    = "/run/herdr/default.sock"
		paneID      = "p-old-claude"
		claudeSID   = "55555555-6666-4777-8888-999999999999"
		claudeLog   = "/home/alice/.claude/projects/-repo/" + claudeSID + ".jsonl"
		baseNowSec  = int64(1735000000)
		eighteenDay = int64(18 * 24 * 3600)
	)

	var (
		stateMu     sync.Mutex
		nowSec      = baseNowSec
		logMtimeSec = baseNowSec
		logTSSec    = baseNowSec - eighteenDay
		locateCalls []proto.AgentLocateParams
	)

	env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
		if req.Method != proto.MethodAgentLocate {
			return
		}
		var p proto.AgentLocateParams
		_ = json.Unmarshal(req.Params, &p)

		stateMu.Lock()
		locateCalls = append(locateCalls, p)
		curNow := nowSec
		curMtime := logMtimeSec
		curLogTS := logTSSec
		stateMu.Unlock()

		ltField := ""
		if p.Times && curLogTS > 0 {
			ltField = time.Unix(curLogTS, 0).UTC().Format(time.RFC3339Nano)
		}
		rec := fmt.Sprintf(
			"pid=501\nstart=100\nbtime=%d\nhz=100\nfg=1\nprocstart=100\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=%s\ntty=/dev/pts/1\ncwd=/repo/dgx-spark\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nlogstate=\nHERDR_PANE_ID=%s\nHERDR_SOCKET_PATH=%s",
			baseNowSec-eighteenDay-600, claudeSID, claudeLog, curMtime, ltField, paneID, sockPath,
		)
		payload := strings.Join([]string{
			"tmuxpanes=",
			fmt.Sprintf("hostnow=%d", curNow),
			rec,
		}, "\x00") + "\x00"
		resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(payload)})
		_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
	})

	ctx := t.Context()
	credID, err := env.srv.store.ReserveCredential(ctx, env.userID, "bug5-key", store.CredPrivateKey, "ssh-ed25519 AAAA")
	if err != nil {
		t.Fatalf("ReserveCredential: %v", err)
	}
	if err := env.srv.store.FillCredential(ctx, env.userID, credID, []byte("secret"), []byte("wrapped"), "k1"); err != nil {
		t.Fatalf("FillCredential: %v", err)
	}
	hostRow, err := env.srv.store.Host(ctx, env.userID, env.hostID)
	if err != nil {
		t.Fatalf("Host: %v", err)
	}
	hostRow.Auth = "key"
	hostRow.CredentialID = &credID
	hostRow.AutoDiscoverAgents = true
	if err := env.srv.store.UpdateHost(ctx, hostRow, false); err != nil {
		t.Fatalf("UpdateHost: %v", err)
	}
	if err := env.srv.store.PinHostKey(ctx, env.userID, env.hostID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "fp-gated",
	}); err != nil {
		t.Fatalf("PinHostKey: %v", err)
	}

	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	obs := newHostObserverManager(env.srv)
	t.Cleanup(func() { obs.Close() })
	env.srv.observer = obs

	obs.nowFn = func() time.Time {
		stateMu.Lock()
		defer stateMu.Unlock()
		return time.Unix(nowSec, 0)
	}
	obs.dialFn = func(context.Context, int64, int64, *store.Host) (*ssh.Client, error) {
		return nil, nil
	}
	obs.herdrSnapFn = func(context.Context, *ssh.Client, string) (*herdr.Snapshot, error) {
		p := herdr.Pane{
			ID:          paneID,
			WorkspaceID: "w1",
			Agent:       "claude",
			AgentStatus: herdr.StatusIdle,
			Cwd:         "/repo/dgx-spark",
			Title:       "DGX Spark",
			TerminalID:  "t1",
		}
		return &herdr.Snapshot{
			Version:    "0.9.5",
			ServerID:   "srv-bug5",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "dgx", Number: 1}},
			Panes:      []herdr.Pane{p},
			Agents:     []herdr.Pane{p},
		}, nil
	}
	obs.gitLandedFn = func(context.Context, *ssh.Client, []string, time.Time) (map[string]*GitLandedInfo, error) {
		return map[string]*GitLandedInfo{}, nil
	}

	readAgentSince := func() int64 {
		t.Helper()
		infos := obs.ListObservedInfos(env.userID)
		if len(infos) != 1 {
			t.Fatalf("expected 1 observed session, got %d", len(infos))
		}
		var sum herdrSummary
		if err := json.Unmarshal(infos[0].Meta, &sum); err != nil {
			t.Fatalf("unmarshal herdrSummary: %v", err)
		}
		for _, w := range sum.Workspaces {
			for _, ag := range w.Agents {
				if ag.PaneID == paneID {
					return ag.Since
				}
			}
		}
		t.Fatalf("pane %s not found in observed summary", paneID)
		return 0
	}

	takeLocateCalls := func() []proto.AgentLocateParams {
		stateMu.Lock()
		defer stateMu.Unlock()
		out := append([]proto.AgentLocateParams(nil), locateCalls...)
		locateCalls = nil
		return out
	}

	// hostNow = nowSec*1000 + 999, gwNow = nowSec*1000 => clockOff = 999ms.
	wantOldSince := (baseNowSec-eighteenDay)*1000 - 999

	// Scan 1: cold start -> Locate called with Times=true; ag.Since uses logts (now-18d), NOT logmtime (now).
	if err := obs.ObserveHostOnce(ctx, env.userID, env.hostID); err != nil {
		t.Fatalf("ObserveHostOnce #1: %v", err)
	}
	calls1 := takeLocateCalls()
	if len(calls1) != 1 || !calls1[0].Times {
		t.Fatalf("scan #1 locate calls = %+v, want 1 call with Times=true", calls1)
	}
	if got := readAgentSince(); got != wantOldSince {
		t.Fatalf("scan #1 ag.Since = %d, want %d (now-18d, not logmtime=%d)", got, wantOldSince, baseNowSec*1000)
	}

	// Scan 2 (5s later, unchanged logmtime): Locate called once with Times=false; ag.Since stays now-18d via logTSMemo.
	stateMu.Lock()
	nowSec = baseNowSec + 5
	stateMu.Unlock()
	if err := obs.ObserveHostOnce(ctx, env.userID, env.hostID); err != nil {
		t.Fatalf("ObserveHostOnce #2: %v", err)
	}
	calls2 := takeLocateCalls()
	if len(calls2) != 1 || calls2[0].Times {
		t.Fatalf("scan #2 locate calls = %+v, want 1 call with Times=false", calls2)
	}
	if got := readAgentSince(); got != wantOldSince {
		t.Fatalf("scan #2 ag.Since = %d, want %d (preserved via logTSMemo)", got, wantOldSince)
	}

	// Scan 3 (10s later, Claude hourly empty touch bumps logmtime to now+10s while logts stays now-18d):
	// fast scan sees rawMtime change and immediately re-queries Times=true in the same scan -> zero 0m jump!
	stateMu.Lock()
	nowSec = baseNowSec + 10
	logMtimeSec = baseNowSec + 10
	stateMu.Unlock()
	if err := obs.ObserveHostOnce(ctx, env.userID, env.hostID); err != nil {
		t.Fatalf("ObserveHostOnce #3: %v", err)
	}
	calls3 := takeLocateCalls()
	if len(calls3) != 2 || calls3[0].Times || !calls3[1].Times {
		t.Fatalf("scan #3 locate calls = %+v, want [Times=false, Times=true]", calls3)
	}
	if got := readAgentSince(); got != wantOldSince {
		t.Fatalf("scan #3 ag.Since = %d, want %d (hourly empty mtime touch must not reset Since)", got, wantOldSince)
	}

	// Scan 4 (15s later, real turn advances both logmtime and logts to now+15s):
	// fast scan sees rawMtime change, re-queries Times=true, and ag.Since updates immediately to now+15s!
	wantNewSince := (baseNowSec+15)*1000 - 999
	stateMu.Lock()
	nowSec = baseNowSec + 15
	logMtimeSec = baseNowSec + 15
	logTSSec = baseNowSec + 15
	stateMu.Unlock()
	if err := obs.ObserveHostOnce(ctx, env.userID, env.hostID); err != nil {
		t.Fatalf("ObserveHostOnce #4: %v", err)
	}
	calls4 := takeLocateCalls()
	if len(calls4) != 2 || calls4[0].Times || !calls4[1].Times {
		t.Fatalf("scan #4 locate calls = %+v, want [Times=false, Times=true]", calls4)
	}
	if got := readAgentSince(); got != wantNewSince {
		t.Fatalf("scan #4 ag.Since = %d, want %d (real turn must advance Since immediately)", got, wantNewSince)
	}
}
