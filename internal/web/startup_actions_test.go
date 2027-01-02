package web

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/term"
)

func sentKeySlices(events []map[string]any) [][]string {
	out := make([][]string, 0, len(events))
	for _, ev := range events {
		rawKeys, _ := ev["keys"].([]any)
		row := make([]string, 0, len(rawKeys))
		for _, k := range rawKeys {
			if s, ok := k.(string); ok {
				row = append(row, s)
			}
		}
		out = append(out, row)
	}
	return out
}

func TestWorkspaceTrustClaudeAndCodexEndToEnd(t *testing.T) {
	prevPoll := startupActionPollInterval
	startupActionPollInterval = time.Millisecond
	t.Cleanup(func() { startupActionPollInterval = prevPoll })

	claudeTrustRow0 := strings.Join([]string{
		strings.Repeat("─", 80),
		" Accessing workspace:",
		"",
		" /home/user/tmp/corral-v2-real-e2e-repo",
		"",
		" Quick safety check: Is this a project you created or one you trust?",
		"",
		" Claude Code'll be able to read, edit, and execute files here.",
		"",
		" Security guide",
		"",
		" ❯ No, exit",
		"   Yes, I trust this folder",
		"",
		" Enter to confirm · Esc to cancel",
	}, "\n")
	claudeTrustRow1 := strings.Replace(claudeTrustRow0, " ❯ No, exit\n   Yes, I trust this folder", "   No, exit\n ❯ Yes, I trust this folder", 1)
	claudeIdle := strings.Repeat("─", 80) + "\n> \n" + strings.Repeat("─", 80) + "\n"

	codexTrustRow0 := strings.Join([]string{
		"Folder access",
		"/home/user/tmp/corral-v2-real-e2e-repo",
		"",
		"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
		"",
		"> 1. Trust and continue",
		"  2. Back to Agent Command Center",
		"",
		"  enter continue · esc back · ^c quit",
	}, "\n")
	codexIdle := "› Ask Codex to do anything\n"

	t.Run("claude_trust_navigates_down_then_enter_and_exit_sends_esc", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{
			"pane_id":      "w1:p1",
			"agent":        "claude",
			"agent_status": "blocked",
			"terminal_id":  "term-cl-trust",
		}}
		hd.panes = hd.agents
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "herdr claude pane discovered", func() bool {
			hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && hp.Agent == "claude"
		})

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{
				probed: true,
				scanAt: time.Now(),
				fgClaudeNoSess: &convoProc{
					pid:         4001,
					start:       88001,
					fg:          true,
					agent:       "claude",
					herdrPane:   pane,
					herdrSocket: sock,
				},
			}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		})

		hd.setScreen(claudeTrustRow0)
		hd.mu.Lock()
		hd.onKeys = func(keys []any) {
			if len(keys) == 1 && keys[0] == "down" && hd.screen == claudeTrustRow0 {
				hd.screen = claudeTrustRow1
			} else if len(keys) == 1 && keys[0] == "enter" && hd.screen == claudeTrustRow1 {
				hd.screen = claudeIdle
			} else if len(keys) == 1 && keys[0] == "esc" {
				hd.screen = "$ "
			}
		}
		hd.mu.Unlock()

		// 1) GET /screen returns structured workspace trust prompt (not readonly).
		scr := admin.do("GET", base+"screen", nil)
		mustStatus(t, scr, http.StatusOK, "claude trust screen")
		body := scr.json()
		if body["prompt_kind"] != "agy_workspace_trust" || body["approval_readonly"] != false {
			t.Fatalf("got body=%+v, want prompt_kind=agy_workspace_trust approval_readonly=false", body)
		}
		wsPath, _ := body["workspace_path"].(string)
		trustDig, _ := body["trust_digest"].(string)
		if wsPath != "/home/user/tmp/corral-v2-real-e2e-repo" || len(trustDig) != 16 {
			t.Fatalf("unexpected workspace_path=%q trust_digest=%q", wsPath, trustDig)
		}

		// 2) Negative: missing pid/start -> 400 with 0 keys.
		rBad := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "workspace_path": wsPath, "trust_digest": trustDig, "action": "trust",
		})
		mustStatus(t, rBad, http.StatusBadRequest, "missing pid/start")
		if len(hd.typed()) != 0 {
			t.Fatalf("expected 0 keys on 400, got %v", hd.typed())
		}

		// 3) Negative: wrong pid -> 409 agent_changed with 0 keys.
		rWrongPID := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": 9999, "start": 88001, "workspace_path": wsPath, "trust_digest": trustDig, "action": "trust",
		})
		mustStatus(t, rWrongPID, http.StatusConflict, "wrong pid")
		if rWrongPID.code() != "agent_changed" || len(hd.typed()) != 0 {
			t.Fatalf("wrong pid: code=%q keys=%v", rWrongPID.code(), hd.typed())
		}

		// 4) Negative: wrong digest -> 409 screen_changed with 0 keys.
		rWrongDig := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": 4001, "start": 88001, "workspace_path": wsPath, "trust_digest": "0000000000000000", "action": "trust",
		})
		mustStatus(t, rWrongDig, http.StatusConflict, "wrong digest")
		if rWrongDig.code() != "screen_changed" || len(hd.typed()) != 0 {
			t.Fatalf("wrong digest: code=%q keys=%v", rWrongDig.code(), hd.typed())
		}

		// 5) Happy path: trust navigates Down (row 0 -> row 1) then Enter.
		rTrust := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": body["pid"], "start": body["start"], "session": body["session"],
			"workspace_path": wsPath, "trust_digest": trustDig, "action": "trust",
		})
		mustStatus(t, rTrust, http.StatusOK, "claude trust confirm")
		wantTrustKeys := [][]string{{"down"}, {"enter"}}
		if got := sentKeySlices(hd.typed()); !reflect.DeepEqual(got, wantTrustKeys) {
			t.Fatalf("claude trust keys = %v, want %v", got, wantTrustKeys)
		}

		// 6) Happy path: exit sends Esc only.
		hd.setScreen(claudeTrustRow0)
		hd.mu.Lock()
		hd.sent = nil
		hd.mu.Unlock()
		rExit := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": 4001, "start": 88001, "session": convoNoSession,
			"workspace_path": wsPath, "trust_digest": trustDig, "action": "exit",
		})
		mustStatus(t, rExit, http.StatusOK, "claude trust exit")
		wantExitKeys := [][]string{{"esc"}}
		if got := sentKeySlices(hd.typed()); !reflect.DeepEqual(got, wantExitKeys) {
			t.Fatalf("claude exit keys = %v, want %v", got, wantExitKeys)
		}
	})

	t.Run("codex_trust_sends_enter_directly_and_exit_sends_esc", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.agents = []any{map[string]any{
			"pane_id":      "w1:p1",
			"agent":        "codex",
			"agent_status": "blocked",
			"terminal_id":  "term-cx-trust",
		}}
		hd.panes = hd.agents
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "herdr codex pane discovered", func() bool {
			hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && hp.Agent == "codex"
		})

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{
				probed:       true,
				scanAt:       time.Now(),
				otherFGAgent: "codex",
				otherFGPID:   5002,
				otherFGStart: 99002,
			}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		})

		hd.setScreen(codexTrustRow0)
		hd.mu.Lock()
		hd.onKeys = func(keys []any) {
			if len(keys) == 1 && (keys[0] == "enter" || keys[0] == "esc") {
				hd.screen = codexIdle
			}
		}
		hd.mu.Unlock()

		scr := admin.do("GET", base+"screen", nil)
		mustStatus(t, scr, http.StatusOK, "codex trust screen")
		body := scr.json()
		if body["prompt_kind"] != "agy_workspace_trust" || body["approval_readonly"] != false {
			t.Fatalf("codex screen got body=%+v, want prompt_kind=agy_workspace_trust", body)
		}
		wsPath, _ := body["workspace_path"].(string)
		trustDig, _ := body["trust_digest"].(string)

		// Trust on row 0 sends Enter directly without arrow navigation.
		rTrust := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": body["pid"], "start": body["start"], "session": body["session"],
			"workspace_path": wsPath, "trust_digest": trustDig, "action": "trust",
		})
		mustStatus(t, rTrust, http.StatusOK, "codex trust confirm")
		if got := sentKeySlices(hd.typed()); !reflect.DeepEqual(got, [][]string{{"enter"}}) {
			t.Fatalf("codex trust keys = %v, want [[enter]]", got)
		}

		// Exit sends Esc.
		hd.setScreen(codexTrustRow0)
		hd.mu.Lock()
		hd.sent = nil
		hd.mu.Unlock()
		rExit := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "pid": 5002, "start": 99002, "session": convoNoSession,
			"workspace_path": wsPath, "trust_digest": trustDig, "action": "exit",
		})
		mustStatus(t, rExit, http.StatusOK, "codex trust exit")
		if got := sentKeySlices(hd.typed()); !reflect.DeepEqual(got, [][]string{{"esc"}}) {
			t.Fatalf("codex exit keys = %v, want [[esc]]", got)
		}
	})
}

func TestStartupUpdateSkipEndToEnd(t *testing.T) {
	prevPoll := startupActionPollInterval
	startupActionPollInterval = time.Millisecond
	t.Cleanup(func() { startupActionPollInterval = prevPoll })

	updRow0 := strings.Join([]string{
		"Update available! 0.163.0 -> 0.180.0",
		"",
		"› 1. Update now (runs `npm install -g @openai/codex`)",
		"  2. Skip",
		"  3. Skip until next version",
		"",
		"enter continue · esc skip",
	}, "\n")
	updRow1 := strings.Replace(strings.Replace(updRow0, "› 1. Update now", "  1. Update now", 1), "  2. Skip", "› 2. Skip", 1)

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":      "w1:p1",
		"agent":        "codex",
		"agent_status": "blocked",
		"terminal_id":  "term-cx-upd",
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr codex pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "codex"
	})

	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			probed:       true,
			scanAt:       time.Now(),
			otherFGAgent: "codex",
			otherFGPID:   6003,
			otherFGStart: 77003,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	hd.setScreen(updRow0)
	hd.mu.Lock()
	hd.onKeys = func(keys []any) {
		if len(keys) == 1 && keys[0] == "down" && hd.screen == updRow0 {
			hd.screen = updRow1
		} else if len(keys) == 1 && keys[0] == "enter" && hd.screen == updRow1 {
			hd.screen = "› Ask Codex to do anything\n"
		}
	}
	hd.mu.Unlock()

	scr := admin.do("GET", base+"screen", nil)
	mustStatus(t, scr, http.StatusOK, "codex update screen")
	body := scr.json()
	if body["prompt_kind"] != "startup_update" || body["approval_readonly"] != false {
		t.Fatalf("got body=%+v, want prompt_kind=startup_update", body)
	}
	updDig, _ := body["update_digest"].(string)
	if len(updDig) != 16 {
		t.Fatalf("update_digest=%q, want 16-hex", updDig)
	}

	// Wrong digest refuses with 409 and 0 keys.
	rWrong := admin.do("POST", "/api/sessions/"+id+"/conversation/skip-update", map[string]any{
		"pane": "w1:p1", "pid": 6003, "start": 77003, "update_digest": "deadbeefdeadbeef",
	})
	mustStatus(t, rWrong, http.StatusConflict, "wrong update digest")
	if len(hd.typed()) != 0 {
		t.Fatalf("wrong update digest must send 0 keys, got %v", hd.typed())
	}

	// Happy path navigates Down to Skip and presses Enter.
	rSkip := admin.do("POST", "/api/sessions/"+id+"/conversation/skip-update", map[string]any{
		"pane": "w1:p1", "pid": body["pid"], "start": body["start"], "session": body["session"], "update_digest": updDig,
	})
	mustStatus(t, rSkip, http.StatusOK, "skip-update confirm")
	wantKeys := [][]string{{"down"}, {"enter"}}
	if got := sentKeySlices(hd.typed()); !reflect.DeepEqual(got, wantKeys) {
		t.Fatalf("skip-update keys = %v, want %v", got, wantKeys)
	}
}

func TestOpenCodeAndAgyCommandsResolveNonDefaultNVMPath(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh available")
	}

	home := t.TempDir()
	// Default NVM alias points to v22, while opencode and agy are installed ONLY
	// under non-default NVM v24.21.0 (reproducing .230 layout).
	aliasDir := filepath.Join(home, ".nvm", "alias")
	v22Bin := filepath.Join(home, ".nvm", "versions", "node", "v22.14.0", "bin")
	v24Bin := filepath.Join(home, ".nvm", "versions", "node", "v24.21.0", "bin")
	for _, d := range []string{aliasDir, v22Bin, v24Bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(aliasDir, "default"), []byte("22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v24Bin, "opencode"), []byte("#!/bin/sh\nprintf 'OPENCODE_OK %s %s\\n' \"$1\" \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v24Bin, "agy"), []byte("#!/bin/sh\nprintf 'gemini-4-neon-high\\tGemini 4 Neon (High)\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin"}

	// 1) ocAPICommand finds opencode under non-default NVM v24.21.0.
	cOC := exec.Command(sh, "-c", ocAPICommand("GET", "/api/model", ""))
	cOC.Env = env
	outOC, err := cOC.CombinedOutput()
	if err != nil {
		t.Fatalf("ocAPICommand failed: %v (%s)", err, outOC)
	}
	if got := strings.TrimSpace(string(outOC)); got != "OPENCODE_OK api GET" {
		t.Fatalf("ocAPICommand output = %q, want %q", got, "OPENCODE_OK api GET")
	}

	// 2) ocAPICommand with body preserves -d argument.
	if err := os.WriteFile(filepath.Join(v24Bin, "opencode"), []byte("#!/bin/sh\nprintf '%s|%s|%s|%s|%s\\n' \"$1\" \"$2\" \"$3\" \"$4\" \"$5\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cOCBody := exec.Command(sh, "-c", ocAPICommand("POST", "/api/session/s1/agent", `{"agent":"plan"}`))
	cOCBody.Env = env
	outBody, err := cOCBody.CombinedOutput()
	if err != nil {
		t.Fatalf("ocAPICommand(body) failed: %v (%s)", err, outBody)
	}
	if got := strings.TrimSpace(string(outBody)); got != `api|POST|/api/session/s1/agent|-d|{"agent":"plan"}` {
		t.Fatalf("ocAPICommand(body) output = %q", got)
	}

	// 3) agyModelsCommand finds agy under non-default NVM v24.21.0.
	cAgy := exec.Command(sh, "-c", agyModelsCommand)
	cAgy.Env = env
	outAgy, err := cAgy.CombinedOutput()
	if err != nil {
		t.Fatalf("agyModelsCommand failed: %v (%s)", err, outAgy)
	}
	if !strings.Contains(string(outAgy), "gemini-4-neon-high\tGemini 4 Neon (High)") {
		t.Fatalf("agyModelsCommand output = %q", outAgy)
	}
}

func TestTmuxCodexNoLogStartupTrustAndUpdateEndToEnd(t *testing.T) {
	prevPoll := startupActionPollInterval
	startupActionPollInterval = time.Millisecond
	t.Cleanup(func() { startupActionPollInterval = prevPoll })

	codexTrust := strings.Join([]string{
		"Folder access",
		"/home/user/tmp/corral-v2-real-e2e-repo",
		"",
		"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings.",
		"",
		"> 1. Trust and continue",
		"  2. Back to Agent Command Center",
		"",
		"  enter continue · esc back · ^c quit",
	}, "\n")
	codexUpdateRow0 := strings.Join([]string{
		"Update available! 0.163.0 -> 0.180.0",
		"",
		"› 1. Update now (runs `npm install -g @openai/codex`)",
		"  2. Skip",
		"  3. Skip until next version",
		"",
		"enter continue · esc skip",
	}, "\n")
	codexUpdateRow1 := strings.Replace(strings.Replace(codexUpdateRow0, "› 1. Update now", "  1. Update now", 1), "  2. Skip", "› 2. Skip", 1)
	codexIdle := "› Ask Codex to do anything\n"

	nowSec := time.Now().Unix()
	procRec := convoRec(
		"pid=7001", "start=66001", "fg=1", "procstart=66001",
		"sid="+convoNoSession, "log=", "tty=/dev/pts/1",
		"cwd=/home/user/tmp/corral-v2-real-e2e-repo",
		"anc=50:zsh,", "agent=codex",
		"TMUX=/tmp/tmux-1000/default,99,0", "TMUX_PANE=%0",
	)
	locateOut := "tmux=%0 99 /dev/pts/1 codex\x00" +
		"panetty=/dev/pts/1\x00" +
		"panetitle=codex\x00" +
		"hostnow=" + strconv.FormatInt(nowSec, 10) + "\x00" +
		procRec
	tmuxAllOut := "tmuxpanes=" + tmuxPaneLine("/tmp/tmux-1000/default", "99", "$0", "main", 1, "@0", 0, "main", 1, "%0", 0, 50, "/dev/pts/1", "codex", "/home/user/tmp/corral-v2-real-e2e-repo", 1, 0, 0, "codex") + "\x00" +
		"hostnow=" + strconv.FormatInt(nowSec, 10) + "\x00" +
		procRec

	runScenario := func(t *testing.T, name, initialScreen string, onSendKey func(key string) string, wantPromptKind string, act func(admin *client, id string, scr map[string]any, bind map[string]any), wantKeys []string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			curScreen := initialScreen
			var sentKeys []string

			h := newHarness(t)
			admin := h.admin()
			srv := h.sshServer(t.TempDir())
			srv.HandleExec(func(cmd string) func(ssh.Channel) {
				switch {
				case strings.Contains(cmd, "send-keys -t \"$pane\" \"$key\""):
					return func(ch ssh.Channel) {
						defer ch.Close()
						var key string
						for _, k := range []string{"Escape", "Up", "Down", "Enter"} {
							if strings.HasSuffix(cmd, " '"+k+"'") {
								key = k
								break
							}
						}
						mu.Lock()
						sentKeys = append(sentKeys, key)
						if next := onSendKey(key); next != "" {
							curScreen = next
						}
						mu.Unlock()
						_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
					}
				case strings.Contains(cmd, "capture-pane -p -J"):
					return func(ch ssh.Channel) {
						defer ch.Close()
						mu.Lock()
						s := curScreen
						mu.Unlock()
						_, _ = ch.Write([]byte(strconv.Itoa(len(s)) + "\n" + s + s))
						_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
					}
				case strings.Contains(cmd, "capture-pane -p"):
					return func(ch ssh.Channel) {
						defer ch.Close()
						mu.Lock()
						s := curScreen
						mu.Unlock()
						_, _ = ch.Write([]byte(s))
						_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
					}
				case strings.Contains(cmd, ` corral 'tmux_all' `) || strings.Contains(cmd, ` corral 'host_observe' `):
					return sshExecReply(tmuxAllOut, 0)
				case strings.Contains(cmd, ` corral 'tmux' 'main'`):
					return sshExecReply(locateOut, 0)
				case cmd == tmuxResolveSessionIDCommand("main"):
					return sshExecReply("$0 99 /tmp/tmux-1000/default\n", 0)
				case strings.Contains(cmd, "OPENAI_RE"):
					return sshExecReply("", 0)
				}
				return nil
			})

			hostRes := admin.do("POST", "/api/hosts", map[string]any{
				"name": "tmux-box", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass",
				"persistence": "tmux", "tmux_session": "main",
			})
			mustStatus(t, hostRes, http.StatusCreated, "create host")
			hostID := int64(hostRes.json()["id"].(float64))

			sessRes := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
			mustStatus(t, sessRes, http.StatusCreated, "open session")
			id := sessRes.json()["id"].(string)

			me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			sess, err := h.srv.terms.Get(me, id)
			if err != nil {
				t.Fatal(err)
			}
			sess.SetTmuxIdentity("$0", "99", "/tmp/tmux-1000/default")

			// 1) GET /conversation?pane=%0 returns reason=no_log, agent_status=waiting,
			//    waiting_for="permission prompt" (accepted by frontend answerable()), and valid bind.
			convRes := admin.do("GET", "/api/sessions/"+id+"/conversation?pane=%250", nil)
			mustStatus(t, convRes, http.StatusOK, "GET conversation")
			conv := convRes.json()
			if conv["reason"] != convoNoLog {
				t.Fatalf("reason = %v, want %q (body=%+v)", conv["reason"], convoNoLog, conv)
			}
			if conv["agent_status"] != "waiting" || conv["waiting_for"] != "permission prompt" {
				t.Fatalf("agent_status=%v waiting_for=%v, want waiting / permission prompt (body=%+v)", conv["agent_status"], conv["waiting_for"], conv)
			}
			bind, _ := conv["bind"].(map[string]any)
			if bind == nil || bind["pid"] != float64(7001) || bind["start"] != float64(66001) || bind["session"] != convoNoSession {
				t.Fatalf("unexpected bind: %+v", bind)
			}

			// 2) POST /conversation/screen returns structured prompt_kind with approval_readonly=false.
			scrRes := admin.do("POST", "/api/sessions/"+id+"/conversation/screen", map[string]any{
				"pane":    "%0",
				"pid":     bind["pid"],
				"start":   bind["start"],
				"session": bind["session"],
			})
			mustStatus(t, scrRes, http.StatusOK, "POST conversation/screen")
			scr := scrRes.json()
			if scr["prompt_kind"] != wantPromptKind || scr["approval_readonly"] != false {
				t.Fatalf("screen got prompt_kind=%v approval_readonly=%v, want %q / false (body=%+v)", scr["prompt_kind"], scr["approval_readonly"], wantPromptKind, scr)
			}

			// 3) POST /conversation/agy-trust or /skip-update succeeds and sends exact tmux keys.
			act(admin, id, scr, bind)
			mu.Lock()
			gotKeys := append([]string(nil), sentKeys...)
			mu.Unlock()
			if !reflect.DeepEqual(gotKeys, wantKeys) {
				t.Fatalf("tmux keys = %v, want %v", gotKeys, wantKeys)
			}

			// 4) Subsequent GET /conversation clears waiting status immediately (codexPressed invalidated cache).
			convAfter := admin.do("GET", "/api/sessions/"+id+"/conversation?pane=%250", nil)
			mustStatus(t, convAfter, http.StatusOK, "GET conversation after action")
			if convAfter.json()["agent_status"] == "waiting" {
				t.Fatalf("expected waiting status to clear after action, got %+v", convAfter.json())
			}
		})
	}

	runScenario(
		t,
		"folder_access_trust",
		codexTrust,
		func(key string) string {
			if key == "Enter" {
				return codexIdle
			}
			return ""
		},
		"agy_workspace_trust",
		func(admin *client, id string, scr, bind map[string]any) {
			res := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
				"pane":           "%0",
				"pid":            bind["pid"],
				"start":          bind["start"],
				"session":        bind["session"],
				"workspace_path": scr["workspace_path"],
				"trust_digest":   scr["trust_digest"],
				"action":         "trust",
			})
			mustStatus(t, res, http.StatusOK, "tmux codex agy-trust")
		},
		[]string{"Enter"},
	)

	var sawDown bool
	runScenario(
		t,
		"startup_update_skip",
		codexUpdateRow0,
		func(key string) string {
			if key == "Down" {
				sawDown = true
				return codexUpdateRow1
			}
			if key == "Enter" && sawDown {
				return codexIdle
			}
			return ""
		},
		"startup_update",
		func(admin *client, id string, scr, bind map[string]any) {
			res := admin.do("POST", "/api/sessions/"+id+"/conversation/skip-update", map[string]any{
				"pane":          "%0",
				"pid":           bind["pid"],
				"start":         bind["start"],
				"session":       bind["session"],
				"update_digest": scr["update_digest"],
			})
			mustStatus(t, res, http.StatusOK, "tmux codex skip-update")
		},
		[]string{"Down", "Enter"},
	)
}

func TestCodexStartupMenusAreAgentWaitingNotDraft(t *testing.T) {
	folderAccessScreen := strings.Join([]string{
		"Folder access",
		"/home/user/tmp/corral-v2-real-e2e-repo",
		"",
		"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
		"",
		"› 1. Trust and continue",
		"  2. Back to Agent Command Center",
		"",
		"  enter continue · esc back · ^c quit",
	}, "\n")
	updateAvailScreen := strings.Join([]string{
		"Update available! 0.163.0 -> 0.180.0",
		"",
		"› 1. Update now (runs `npm install -g @openai/codex`)",
		"  2. Skip",
		"  3. Skip until next version",
		"",
		"  enter continue · esc skip",
	}, "\n")

	if got := inspectScreenBlocker("codex", folderAccessScreen, false); got.Code != "agent_waiting" {
		t.Fatalf("inspectScreenBlocker(codex, folderAccess) = %+v, want Code=\"agent_waiting\"", got)
	}
	if got := inspectScreenBlocker("codex", updateAvailScreen, false); got.Code != "agent_waiting" {
		t.Fatalf("inspectScreenBlocker(codex, updateAvail) = %+v, want Code=\"agent_waiting\"", got)
	}

	// HTTP-level check: POST /api/sessions/{id}/conversation/send against a Codex
	// pane showing Folder access (`› 1. Trust and continue`) returns 409 agent_waiting,
	// NOT 409 draft.
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{name: "folder_access", screen: folderAccessScreen},
		{name: "update_available", screen: updateAvailScreen},
	} {
		t.Run("send_"+tc.name, func(t *testing.T) {
			nowSec := time.Now().Unix()
			procRec := convoRec(
				"pid=7001", "start=66001", "fg=1", "procstart=66001",
				"sid="+convoNoSession, "log=", "tty=/dev/pts/1",
				"cwd=/home/user/tmp/corral-v2-real-e2e-repo",
				"anc=50:zsh,", "agent=codex",
				"TMUX=/tmp/tmux-1000/default,99,0", "TMUX_PANE=%0",
			)
			locateOut := "tmux=%0 99 /dev/pts/1 codex\x00" +
				"panetty=/dev/pts/1\x00" +
				"panetitle=codex\x00" +
				"hostnow=" + strconv.FormatInt(nowSec, 10) + "\x00" +
				procRec
			tmuxAllOut := "tmuxpanes=" + tmuxPaneLine("/tmp/tmux-1000/default", "99", "$0", "main", 1, "@0", 0, "main", 1, "%0", 0, 50, "/dev/pts/1", "codex", "/home/user/tmp/corral-v2-real-e2e-repo", 1, 0, 0, "codex") + "\x00" +
				"hostnow=" + strconv.FormatInt(nowSec, 10) + "\x00" +
				procRec

			codexFreshRec := strings.Join([]string{
				"%0", "7001", "66001", "1000", "/home/user/tmp/corral-v2-real-e2e-repo",
				"", "", "", "", "", "1", "1", "", "0", "", "0", "\x02",
			}, "\x1f")

			h := newHarness(t)
			admin := h.admin()
			srv := h.sshServer(t.TempDir())
			srv.HandleExec(func(cmd string) func(ssh.Channel) {
				switch {
				case strings.Contains(cmd, "capture-pane -p"):
					return sshExecReply(tc.screen, 0)
				case strings.Contains(cmd, ` corral 'tmux_all' `) || strings.Contains(cmd, ` corral 'host_observe' `):
					return sshExecReply(tmuxAllOut, 0)
				case strings.Contains(cmd, ` corral 'tmux' 'main'`):
					return sshExecReply(locateOut, 0)
				case cmd == tmuxResolveSessionIDCommand("main"):
					return sshExecReply("$0 99 /tmp/tmux-1000/default\n", 0)
				case strings.Contains(cmd, "exec python3 -I -c") && strings.Contains(cmd, "HERDR_SOCKET_PATH"):
					return sshExecReply(codexFreshRec+"\x00", 0)
				case strings.Contains(cmd, "OPENAI_RE"):
					return sshExecReply("", 0)
				}
				return nil
			})

			hostRes := admin.do("POST", "/api/hosts", map[string]any{
				"name": "tmux-box", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass",
				"persistence": "tmux", "tmux_session": "main",
			})
			mustStatus(t, hostRes, http.StatusCreated, "create host")
			hostID := int64(hostRes.json()["id"].(float64))

			sessRes := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
			mustStatus(t, sessRes, http.StatusCreated, "open session")
			id := sessRes.json()["id"].(string)

			me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			sess, err := h.srv.terms.Get(me, id)
			if err != nil {
				t.Fatal(err)
			}
			sess.SetTmuxIdentity("$0", "99", "/tmp/tmux-1000/default")

			convRes := admin.do("GET", "/api/sessions/"+id+"/conversation?pane=%250", nil)
			mustStatus(t, convRes, http.StatusOK, "GET conversation before send")
			bind, _ := convRes.json()["bind"].(map[string]any)
			if bind == nil {
				t.Fatalf("missing bind from GET /conversation: %+v", convRes.json())
			}

			sendRes := admin.do("POST", "/api/sessions/"+id+"/conversation/send", map[string]any{
				"pane":    "%0",
				"pid":     bind["pid"],
				"start":   bind["start"],
				"session": bind["session"],
				"text":    "hello codex",
			})
			mustStatus(t, sendRes, http.StatusConflict, "send on codex startup menu")
			if sendRes.code() != "agent_waiting" {
				t.Fatalf("POST /conversation/send error code = %q, want \"agent_waiting\" (body=%s)", sendRes.code(), string(sendRes.Body))
			}
		})
	}
}
