package web

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestNoIDPhaseAHerdrReplyRefusesAgyDevinAndOpenCodeStandalone tests that
// POST /api/sessions/{id}/herdr/panes/{pane}/reply refuses agy, devin,
// OpenCode 2.0-2.4 standalone, and unverified OpenCode versions with HTTP 409
// approval_terminal_only and sends zero keys, while GET .../screen returns
// approval_readonly=true.
func TestNoIDPhaseAHerdrReplyRefusesAgyDevinAndOpenCodeStandalone(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	agyAsk := strings.Join([]string{
		"──────────────────────────────",
		"Run this command?",
		"  echo hi",
		"> 1. Yes, run command",
		"  2. No, cancel",
		"esc to cancel",
	}, "\n")
	devinAsk := strings.Join([]string{
		"● Allow Exec(echo hi)?",
		"  ❭ Allow",
		"    Deny",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n")
	ocPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ echo needs-ok\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocAllowOnceAnsi := strings.Replace(ocPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)

	cases := []struct {
		name       string
		agent      string
		screen     string
		keys       []string
		choice     string
		ocSchema   string
		ocService  bool
		wantReason string
	}{
		{
			name:       "agy_herdr",
			agent:      "agy",
			screen:     agyAsk,
			keys:       []string{"1"},
			choice:     "Yes, run command",
			wantReason: "missing_call_id",
		},
		{
			name:       "devin_herdr",
			agent:      "devin",
			screen:     devinAsk,
			keys:       []string{"enter"},
			choice:     "Allow",
			wantReason: "devin",
		},
		{
			name:       "opencode_v20_24_standalone_herdr",
			agent:      "opencode",
			screen:     ocAllowOnceAnsi,
			keys:       []string{"enter"},
			choice:     "Allow once",
			ocSchema:   "v20_24",
			ocService:  false,
			wantReason: "opencode_standalone_v20_24",
		},
		{
			name:       "opencode_unverified_version_herdr",
			agent:      "opencode",
			screen:     ocAllowOnceAnsi,
			keys:       []string{"enter"},
			choice:     "Allow once",
			ocSchema:   "",
			ocService:  false,
			wantReason: "unverified_version",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.setScreen(tc.screen)
			hd.setRecent(tc.screen)
			hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": tc.agent, "agent_status": "blocked"}}
			hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": tc.agent, "agent_status": "blocked"}}
			base, id := herdrReplyEnv(t, h, admin, hd)
			pane := herdr.Pane{ID: "w1:p1", Agent: tc.agent, AgentStatus: herdr.StatusBlocked}
			if tc.agent == "opencode" && tc.ocSchema != "" {
				pane.TerminalID = "term-oc-2024"
				pane.AgentSession = &herdr.AgentSessionInfo{Agent: "opencode", Value: "ses_oc2024test"}
			}
			h.srv.herdrSocks.setServer(id, "noid-phasea-"+tc.name, 1, func() (*herdr.Snapshot, time.Time) {
				return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
			}, nil)

			if tc.agent == "opencode" && tc.ocSchema != "" {
				me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
				sess, err := h.srv.terms.Get(me, id)
				if err != nil {
					t.Fatal(err)
				}
				st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
				st.mu.Lock()
				st.agent = "opencode"
				st.sid = "ses_oc2024test"
				st.ocService = tc.ocService
				st.bind = &convoBind{
					Pane:       "w1:p1",
					TerminalID: "term-oc-2024",
					PID:        400,
					Start:      500,
					Session:    "ses_oc2024test",
					Agent:      "opencode",
				}
				oc := convo.NewOpenCode()
				if tc.ocSchema == "v20_24" {
					oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v20_24"}` + "\n"))
				}
				st.parser = oc
				st.mu.Unlock()
			}

			scrResp := admin.do("GET", base+"screen", nil)
			mustStatus(t, scrResp, 200, tc.name+" GET screen")
			scr := scrResp.json()
			if ro, _ := scr["approval_readonly"].(bool); !ro {
				t.Fatalf("%s GET screen approval_readonly = %v, want true (body=%v)", tc.name, scr["approval_readonly"], scr)
			}
			if reason, _ := scr["approval_readonly_reason"].(string); reason != tc.wantReason {
				t.Fatalf("%s GET screen approval_readonly_reason = %q, want %q", tc.name, reason, tc.wantReason)
			}
			dig, _ := scr["digest"].(string)

			rep := admin.do("POST", base+"reply", map[string]any{
				"digest": dig,
				"keys":   tc.keys,
				"choice": tc.choice,
			})
			mustStatus(t, rep, 409, tc.name+" POST herdr reply must refuse")
			if rep.code() != "approval_terminal_only" {
				t.Fatalf("%s POST herdr reply code = %q, want approval_terminal_only (body=%s)", tc.name, rep.code(), rep.Body)
			}
			if got := hd.typed(); len(got) != 0 {
				t.Fatalf("%s POST herdr reply typed keys = %v, want 0", tc.name, got)
			}
		})
	}
}

// TestNoIDPhaseASSHFallbackScriptRejectsAgyAndDevinApprovalGates verifies that
// the SSH fallback convoGated shell script refuses areply: and dreply: without
// sending any keys in both tmux and herdr modes, while preserving afree:,
// amode, and dfree:.
func TestNoIDPhaseASSHFallbackScriptRejectsAgyAndDevinApprovalGates(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh missing")
	}
	dig := strings.Repeat("a", 64)
	wantHex := hex.EncodeToString([]byte("Allow"))

	for _, mode := range []string{"tmux", "herdr"} {
		for _, tc := range []struct {
			name string
			gate string
		}{
			{"areply", "areply:" + dig},
			{"dreply", "dreply:" + dig + ":" + wantHex},
		} {
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				binDir := t.TempDir()
				logFile := filepath.Join(t.TempDir(), "calls.log")
				stub := "#!/bin/sh\necho \"$0 $*\" >> " + logFile + "\nexit 0\n"
				for _, cmdName := range []string{"tmux", "herdr"} {
					p := filepath.Join(binDir, cmdName)
					if err := os.WriteFile(p, []byte(stub), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				pane := "%1"
				if mode == "herdr" {
					pane = "w1:p1"
				}
				script := convoGatedWithTmux(tc.gate, mode, "$1", pane, "/tmp/h.sock", 12345, 99999, "cuddly-dime", "0", []string{"1"}, 0, tmuxTargetID{SessionID: "$1"})
				cmd := exec.Command("sh", "-c", script)
				cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
				out, err := cmd.CombinedOutput()
				if err == nil {
					t.Fatalf("%s %s unexpectedly exited 0 (out=%q)", mode, tc.name, string(out))
				}
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitApprovalTerminalOnly {
					t.Fatalf("%s %s exit = %v, want exit code %d (out=%q)", mode, tc.name, err, exitApprovalTerminalOnly, string(out))
				}
				logged, _ := os.ReadFile(logFile)
				if strings.Contains(string(logged), "send-keys") || strings.Contains(string(logged), "send-text") || strings.Contains(string(logged), "paste-buffer") {
					t.Fatalf("%s %s sent keys/text despite gate refusal: %s", mode, tc.name, string(logged))
				}
			})
		}
	}

	// Verify normal chat (afree/dfree) and mode switching (amode) still pass
	// through the SSH fallback script in both tmux and herdr modes.
	pyPath := ""
	for _, c := range []string{"/usr/bin/python3", "/bin/python3"} {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			pyPath = c
			break
		}
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil && pyPath != "" {
		agyIdle := strings.Join([]string{
			"  /repo  main",
			"──────────────────────────────────────────────────────────",
			"> Type your message or /help",
			"──────────────────────────────────────────────────────────",
			"  Shift+Tab to switch mode · ? for shortcuts",
		}, "\n") + "\n"
		agyDig, ok := agyBoxDigest([]byte(agyIdle))
		if !ok {
			t.Fatalf("failed to compute agyBoxDigest for test fixture")
		}
		devinIdle := readDevinScreenFixture(t, "01-start.txt")
		dvDig, ok := convo.DevinBoxDigest(devinIdle)
		if !ok {
			t.Fatalf("failed to compute DevinBoxDigest for test fixture")
		}
		ptySleepPy := `import os, pty, sys
pid_file = sys.argv[1]
bin_path = sys.argv[2]
pid, fd = pty.fork()
if pid == 0:
    os.execv(bin_path, [bin_path])
with open(pid_file, 'w') as f:
    f.write(str(pid))
try:
    os.waitpid(pid, 0)
except OSError:
    pass
`
		for _, mode := range []string{"tmux", "herdr"} {
			pane := "%1"
			if mode == "herdr" {
				pane = "w1:p1"
			}
			for _, tc := range []struct {
				name    string
				comm    string
				gate    string
				screen  []byte
				lenSpec string
				stdin   string
				keys    []string
			}{
				{"agy_chat", "agy", "afree:" + agyDig, []byte(agyIdle), "2", "hi", []string{"Enter"}},
				{"agy_mode", "agy", "amode:" + agyDig, []byte(agyIdle), "keys", "", []string{"BTab"}},
				{"devin_chat", "devin", "dfree:" + dvDig, devinIdle, "0", "", []string{"Enter"}},
			} {
				t.Run(mode+"_"+tc.name, func(t *testing.T) {
					binDir := t.TempDir()
					agentBin := filepath.Join(binDir, tc.comm)
					if err := os.Symlink("/bin/cat", agentBin); err != nil {
						t.Fatal(err)
					}
					pidFile := filepath.Join(t.TempDir(), "child.pid")
					child := exec.Command(pyPath, "-c", ptySleepPy, pidFile, agentBin)
					if mode == "tmux" {
						child.Env = []string{"PATH=/usr/bin:/bin", "TMUX=/tmp/tmux,12345,0", "TMUX_PANE=" + pane}
					} else {
						child.Env = []string{"PATH=/usr/bin:/bin", "HERDR_PANE_ID=" + pane, "HERDR_SOCKET_PATH=/tmp/h.sock"}
					}
					if err := child.Start(); err != nil {
						t.Fatal(err)
					}
					var ptyPID int
					deadline := time.Now().Add(5 * time.Second)
					for ptyPID == 0 && time.Now().Before(deadline) {
						if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
							if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
								ptyPID = n
								break
							}
						}
						time.Sleep(20 * time.Millisecond)
					}
					defer func() {
						if ptyPID > 0 {
							if p, err := os.FindProcess(ptyPID); err == nil {
								_ = p.Kill()
							}
						}
						_ = child.Process.Kill()
						_ = child.Wait()
					}()
					if ptyPID == 0 {
						t.Fatal("pty child pid not written in time")
					}
					statBytes, err := os.ReadFile("/proc/" + strconv.Itoa(ptyPID) + "/stat")
					if err != nil {
						t.Fatal(err)
					}
					s := string(statBytes)
					fields := strings.Fields(s[strings.LastIndex(s, ") ")+2:])
					startTick, err := strconv.ParseInt(fields[19], 10, 64)
					if err != nil {
						t.Fatal(err)
					}

					logFile := filepath.Join(t.TempDir(), "calls.log")
					screenDir := t.TempDir()
					screenFile := filepath.Join(screenDir, "screen.txt")
					pastedFile := filepath.Join(screenDir, "screen_pasted.txt")
					if err := os.WriteFile(screenFile, tc.screen, 0o600); err != nil {
						t.Fatal(err)
					}
					pastedScreen := strings.Replace(string(tc.screen), "> Type your message or /help", "> hi", 1)
					if err := os.WriteFile(pastedFile, []byte(pastedScreen), 0o600); err != nil {
						t.Fatal(err)
					}
					ptyTTY, _ := os.Readlink("/proc/" + strconv.Itoa(ptyPID) + "/fd/0")
					if ptyTTY == "" {
						ptyTTY = "/dev/pts/0"
					}
					tmuxStub := `#!/bin/sh
echo "tmux $*" >> ` + logFile + `
case "$*" in
  *"#{pane_tty}"*) printf '%s\n' '` + ptyTTY + `' ;;
  *display-message*) printf '%s\n' '12345 $1 %1' ;;
  *capture-pane*) cat ` + screenFile + ` ;;
  *paste-buffer*) cp ` + pastedFile + ` ` + screenFile + ` ;;
esac
exit 0
`
					herdrStub := `#!/bin/sh
echo "herdr $*" >> ` + logFile + `
case "$*" in
  *"pane read"*) cat ` + screenFile + `; exit 0 ;;
  *send-text*) cp ` + pastedFile + ` ` + screenFile + ` ;;
esac
exit 0
`
					if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxStub), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(herdrStub), 0o755); err != nil {
						t.Fatal(err)
					}
					script := convoGatedWithTmux(tc.gate, mode, "$1", pane, "/tmp/h.sock", int64(ptyPID), startTick, convoNoSession, tc.lenSpec, tc.keys, 0, tmuxTargetID{SessionID: "$1", ServerPID: "12345"})
					cmd := exec.Command("sh", "-c", script)
					if tc.stdin != "" {
						cmd.Stdin = strings.NewReader(tc.stdin)
					}
					cmd.Env = []string{"PATH=" + binDir + ":/usr/bin:/bin", "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%s %s failed: %v (out=%q)", mode, tc.name, err, string(out))
					}
					logged, _ := os.ReadFile(logFile)
					if !strings.Contains(string(logged), "send-keys") && !strings.Contains(string(logged), "send-text") {
						t.Fatalf("%s %s did not send normal chat/mode key: %s", mode, tc.name, string(logged))
					}
				})
			}
		}
	}
}

// TestNoIDPhaseATrustedSummaryExtraction verifies that trustworthy A+ card
// details come strictly from the agent log / read-only Devin SQLite DB and
// never backfill from other calls when ambiguous or incomplete.
func TestNoIDPhaseATrustedSummaryExtraction(t *testing.T) {
	t.Run("agy_log_single_pending", func(t *testing.T) {
		raw := strings.Join([]string{
			`{"step_index":1,"type":"USER_INPUT","content":"<USER_REQUEST>run tests</USER_REQUEST>"}`,
			`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./internal/web","Cwd":"/srv/corral"}}]}`,
		}, "\n") + "\n"
		got := convo.ExtractAgyPendingApproval([]byte(raw))
		if !got.Complete || got.ToolName != "Bash" || got.Command != "go test ./internal/web" || got.CWD != "/srv/corral" {
			t.Fatalf("ExtractAgyPendingApproval(single) = %+v, want complete Bash /srv/corral", got)
		}
	})

	t.Run("agy_log_multiple_pending_refuses_backfill", func(t *testing.T) {
		raw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo 1"}},{"name":"run_command","args":{"CommandLine":"echo 2"}}]}` + "\n"
		got := convo.ExtractAgyPendingApproval([]byte(raw))
		if got.Complete {
			t.Fatalf("ExtractAgyPendingApproval(multiple) = %+v, want Complete=false", got)
		}
		if len(got.Candidates) != 2 || got.Candidates[0].ToolName != "Bash" || got.Candidates[0].Command != "echo 1" || got.Candidates[1].Command != "echo 2" {
			t.Fatalf("ExtractAgyPendingApproval(multiple) Candidates = %+v, want [echo 1, echo 2]", got.Candidates)
		}
	})

	t.Run("agy_log_double_encoded_ask_and_mcp", func(t *testing.T) {
		raw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./internal/convo\"","Cwd":"\"/srv/corral\""}}]}` + "\n"
		got := convo.ExtractAgyPendingApproval([]byte(raw))
		if !got.Complete || got.ToolName != "Bash" || got.Command != "go test ./internal/convo" || got.CWD != "/srv/corral" {
			t.Fatalf("ExtractAgyPendingApproval(double-encoded) = %+v", got)
		}
		askRaw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Deploy now?","options":["Yes","No"]}]}}]}` + "\n"
		gotAsk := convo.ExtractAgyPendingApproval([]byte(askRaw))
		if !gotAsk.Complete || gotAsk.ToolName != "AskUserQuestion" || gotAsk.Command != "Deploy now?" {
			t.Fatalf("ExtractAgyPendingApproval(ask_question) = %+v", gotAsk)
		}
		mcpRaw := `{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"playwright","ToolName":"browser_click","Arguments":{"ref":"ok"}}}]}` + "\n"
		gotMCP := convo.ExtractAgyPendingApproval([]byte(mcpRaw))
		if !gotMCP.Complete || gotMCP.ToolName != "mcp__playwright__browser_click" || !strings.Contains(gotMCP.Command, `"ref":"ok"`) {
			t.Fatalf("ExtractAgyPendingApproval(call_mcp_tool) = %+v", gotMCP)
		}
	})

	t.Run("agy_log_already_completed_or_malformed_returns_incomplete", func(t *testing.T) {
		completed := strings.Join([]string{
			`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo 1"}}]}`,
			`{"step_index":3,"type":"GENERIC","content":"done"}`,
		}, "\n") + "\n"
		if got := convo.ExtractAgyPendingApproval([]byte(completed)); got.Complete {
			t.Fatalf("ExtractAgyPendingApproval(completed) = %+v, want Complete=false", got)
		}
		malformed := strings.Join([]string{
			`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo 1"}}]}`,
			`{"step_index":3,"type":"GENERIC", truncated`,
		}, "\n") + "\n"
		if got := convo.ExtractAgyPendingApproval([]byte(malformed)); got.Complete {
			t.Fatalf("ExtractAgyPendingApproval(malformed tail) = %+v, want Complete=false", got)
		}
	})

	t.Run("devin_db_readonly_tool_calls", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no python3")
		}
		runQuery := func(t *testing.T, nodes []dvNode, tip int, sessCwd string) readonlyApprovalSummary {
			t.Helper()
			db := filepath.Join(t.TempDir(), "sessions.db")
			dvMake(t, db, nodes, tip, map[string]any{"cwd": sessCwd})
			if err := os.Chmod(db, 0o444); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("sh", "-c", dvPendingToolCommand(db, dvSID)).CombinedOutput()
			if err != nil {
				t.Fatalf("dvPendingToolCommand failed: %v (%s)", err, string(out))
			}
			var got readonlyApprovalSummary
			if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &got); err != nil {
				t.Fatalf("unmarshal %q: %v", string(out), err)
			}
			return got
		}

		// Single pending exec with explicit workdir.
		single := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "check status"),
			asst(2, 1, "", "tool_calls", call("c1", "exec", map[string]any{"command": "git status --short", "workdir": "/repo/sub"})),
		}, 2, "/repo")
		if !single.Complete || single.ToolName != "Bash" || single.Command != "git status --short" || single.CWD != "/repo/sub" {
			t.Fatalf("devin single pending = %+v, want complete Bash /repo/sub", single)
		}

		// Falls back to sessions.working_directory when tool call has no workdir.
		fallbackCWD := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "run tests"),
			asst(2, 1, "", "tool_calls", call("c1", "exec", map[string]any{"command": "go test ./..."})),
		}, 2, "/srv/devin-work")
		if !fallbackCWD.Complete || fallbackCWD.CWD != "/srv/devin-work" || fallbackCWD.Command != "go test ./..." {
			t.Fatalf("devin fallback cwd = %+v, want complete /srv/devin-work", fallbackCWD)
		}

		// Two pending calls -> incomplete (must not backfill).
		twoPending := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "do two things"),
			asst(2, 1, "", "tool_calls",
				call("c1", "exec", map[string]any{"command": "echo 1"}),
				call("c2", "exec", map[string]any{"command": "echo 2"}),
			),
		}, 2, "/repo")
		if twoPending.Complete {
			t.Fatalf("devin two pending = %+v, want Complete=false", twoPending)
		}

		// First call already has tool result, second is sole pending -> complete with second only.
		secondOnly := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "two calls sequentially"),
			asst(2, 1, "", "tool_calls",
				call("c1", "exec", map[string]any{"command": "echo first"}),
				call("c2", "exec", map[string]any{"command": "echo second"}),
			),
			result(3, 2, "c1", "first", nil),
		}, 3, "/repo")
		if !secondOnly.Complete || secondOnly.Command != "echo second" {
			t.Fatalf("devin second pending only = %+v, want complete 'echo second'", secondOnly)
		}

		// All calls finished -> incomplete.
		allDone := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "done"),
			asst(2, 1, "", "tool_calls", call("c1", "exec", map[string]any{"command": "echo done"})),
			result(3, 2, "c1", "done", nil),
		}, 3, "/repo")
		if allDone.Complete {
			t.Fatalf("devin all done = %+v, want Complete=false", allDone)
		}
	})

	t.Run("opencode_schema_version_policy", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no python3")
		}
		makeOCDB := func(t *testing.T, schema string) string {
			t.Helper()
			db := filepath.Join(t.TempDir(), "opencode.db")
			py := `import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
sc = sys.argv[2]
if sc == 'v1':
    c.execute('create table session (id text primary key, title text, revert text, directory text)')
    c.execute('create table message (id text primary key, session_id text, time_created int, time_updated int, data text)')
    c.execute('create table part (id text primary key, message_id text, session_id text, time_created int, time_updated int, data text)')
    c.execute('insert into session values (?,?,?,?)', ('ses_schema1234', 'demo', None, '/repo'))
else:
    c.execute('create table session_v2 (id text primary key, title text, revert text, time_busy int, time_idle int, model text, agent text, directory text)')
    c.execute('create table session_message (id text primary key, session_id text, time_created int, time_updated int, data text, type text, seq int)')
    c.execute('create table session_inbox (id text primary key, session_id text, type text, time_created int, payload text)')
    if sc == 'v25':
        c.execute('create table session_part (id text primary key, message_id text, session_id text, ordinal int, time_created int, time_updated int, data text)')
    c.execute('insert into session_v2 values (?,?,?,?,?,?,?,?)', ('ses_schema1234', 'demo', None, 10, 5, None, 'build', '/repo'))
c.commit()
`
			if out, err := exec.Command("python3", "-c", py, db, schema).CombinedOutput(); err != nil {
				t.Fatalf("makeOCDB(%s): %v (%s)", schema, err, string(out))
			}
			return db
		}

		for _, tc := range []struct {
			schema     string
			wantRO     bool
			wantReason string
		}{
			{"v20_24", true, "opencode_standalone_v20_24"},
			{"v25", false, ""},
			{"v1", false, ""},
		} {
			db := makeOCDB(t, tc.schema)
			out, err := exec.Command("sh", "-c", ocQueryCommand(db, "tail", "ses_schema1234", "10")).CombinedOutput()
			if err != nil {
				t.Fatalf("ocQueryCommand(%s): %v (%s)", tc.schema, err, string(out))
			}
			oc := convo.NewOpenCode()
			oc.Feed(out)
			if oc.Schema() != tc.schema {
				t.Fatalf("oc.Schema() for %s = %q, want %q (out=%s)", tc.schema, oc.Schema(), tc.schema, string(out))
			}
			srv := &Server{}
			sess := &term.Session{ID: "web-oc-schema", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
			st := srv.convos.get(convoStateKey(sess, "w1:p1"))
			st.mu.Lock()
			st.agent = "opencode"
			st.sid = "ses_schema1234"
			st.bind = &convoBind{Pane: "w1:p1", PID: 100, Start: 200, Session: "ses_schema1234", Agent: "opencode"}
			st.parser = oc
			st.mu.Unlock()
			ro, reason := srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_schema1234")
			if ro != tc.wantRO || reason != tc.wantReason {
				t.Fatalf("readonlyApprovalPolicy(%s) = (%v, %q), want (%v, %q)", tc.schema, ro, reason, tc.wantRO, tc.wantReason)
			}
		}
	})
}

// TestNoIDPhaseAOpenCodeBridgeStructuredRPCUnchanged verifies that OpenCode
// sessions with an answerable Bridge structured permission request continue to
// use the structured RPC path unchanged.
func TestNoIDPhaseAOpenCodeBridgeStructuredRPCUnchanged(t *testing.T) {
	srv := &Server{permHooks: permHookStore{signer: testPermVault(t, 0x73)}}
	refs := []gw.HostUserRef{{UserID: 10, HostID: 100}}
	srv.onCorraldPermissionRequest(refs, proto.PermissionRequestInfo{
		ID:          "oc:perm:bridge-keep-1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_bridgekeep1",
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"bridge-keep-1","action":"shell","resources":["git status"],"save":["git *"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})
	sess := &term.Session{ID: "web-oc-1", OwnerID: 10, HostID: 100, Persistence: store.PersistHerdr}
	st := srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "opencode"
	st.sid = "ses_bridgekeep1"
	st.ocService = true
	st.bind = &convoBind{Pane: "w1:p1", PID: 100, Start: 200, Session: "ses_bridgekeep1", Agent: "opencode"}
	oc := convo.NewOpenCode()
	oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v20_24"}` + "\n"))
	st.parser = oc
	st.mu.Unlock()

	var ans convoAnswer
	srv.attachConversationPermission(sess, "w1:p1", st, &ans)
	if len(ans.PermissionRequests) != 1 || ans.PermissionRequests[0].ID != "oc:perm:bridge-keep-1" {
		t.Fatalf("OpenCode Bridge structured request must remain attached unchanged, got %+v", ans.PermissionRequests)
	}
	if ro, reason := srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_bridgekeep1"); ro {
		t.Fatalf("OpenCode with active Bridge request should not downgrade to A+, got readonly=%v reason=%q", ro, reason)
	}
	if !srv.shouldRefuseOpenCodeHerdrReply(sess, "w1:p1", "ses_bridgekeep1") {
		t.Fatalf("OpenCode with active Bridge request must still refuse raw herdr terminal key replay")
	}
}

func TestNoIDPhaseAReadonlySummarySerializesAsks(t *testing.T) {
	raw := []byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Which environment?","options":[{"label":"Test","description":"Testing cluster"},{"label":"Prod","description":"Production cluster"}]}]}}]}` + "\n")
	got := convo.ExtractAgyPendingApproval(raw)
	sum := readonlyApprovalSummary{
		Complete: got.Complete,
		ToolName: got.ToolName,
		Command:  got.Command,
		Asks:     got.Asks,
		Source:   "agy_log",
	}
	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal readonlyApprovalSummary: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	asks, ok := decoded["asks"].([]any)
	if !ok || len(asks) != 1 {
		t.Fatalf("expected serialized asks array with 1 question, got %s", string(b))
	}
}
