package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
)

// Round 5 §3: Consolidated parity test locking Flag-OFF behavior to origin/main
// (23b1b894) across launch command, scan script, local 22/23-col parser, herdr
// summarize, notify event handling, tmux /seen HTTP validation, and 404 on the
// three exited-agent endpoints.
func TestRound5_FlagOffParityWithMainBaseline(t *testing.T) {
	t.Run("F2_launch_command_verbatim_matches_main_when_off", func(t *testing.T) {
		q := sshx.QuoteShell
		buildBaseline := func(name, dir, kind, home string, how agentStart, sock string) string {
			run := "exec " + q(kind)
			if home != "" {
				if kind == "claude" {
					run = "CLAUDE_CONFIG_DIR=" + q(home) + " " + run
				} else {
					run = "CODEX_HOME=" + q(home) + " " + run
				}
			}
			for _, a := range agentArgs(kind, how) {
				run += " " + q(a)
			}
			sock = sanitizeTmuxSocketArg(sock)
			postProfile := agentSupplementPathBody + "\nexport PATH\nunset _corral_run\n" + run
			inner := `/bin/sh -c 'export _corral_run="$1"; exec "${SHELL:-/bin/sh}" -lc "$2"' corral ` + q(postProfile) + ` 'exec /bin/sh -c "$_corral_run"'`
			createSnippet := `made=$(tcmd new-session -d -P -F '#{session_id} #{pane_id} #{pane_pid}' -s ` + q(name) + ` -c ` + q(dir) + ` ` + q(inner) + ` \; set-option -q remain-on-exit on 2>&1) || { printf '%s\n' "$made"; exit 1; }
sid=${made%% *}
pane_info=${made#* }
t="${sid}:"
sh=$(basename "${SHELL:-/bin/sh}")
dead() {
  [ "$(tcmd list-panes -t "$t" -F '#{pane_dead}' 2>/dev/null | head -n 1)" != 0 ] || return 1
  echo exited
  tcmd capture-pane -p -t "$t" 2>/dev/null | grep -v '^$' | tail -n 8
  tcmd kill-session -t "$sid" 2>/dev/null || ! tcmd has-session -t "$sid" 2>/dev/null || exit 4
  exit 3
}`
			if how.inSession && how.targetTmuxSession != "" {
				createSnippet = `made=$(tcmd new-window -P -F '#{window_id} #{session_id} #{pane_id} #{pane_pid}' -t ` + q(how.targetTmuxSession) + ` -c ` + q(dir) + ` ` + q(inner) + ` \; set-option -q remain-on-exit on 2>&1) || { printf '%s\n' "$made"; exit 1; }
wid=${made%% *}
rest=${made#* }
sid=${rest%% *}
pane_info=${rest#* }
t="$wid"
sh=$(basename "${SHELL:-/bin/sh}")
dead() {
  [ "$(tcmd list-panes -t "$t" -F '#{pane_dead}' 2>/dev/null | head -n 1)" != 0 ] || return 1
  echo exited
  tcmd capture-pane -p -t "$t" 2>/dev/null | grep -v '^$' | tail -n 8
  tcmd kill-window -t "$wid" 2>/dev/null || ! tcmd list-panes -t "$wid" >/dev/null 2>&1 || exit 4
  exit 3
}`
			}
			outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + "\n" +
				createSnippet + `
# (Its login shell's profile read first, however long that takes (10 s
# at most): the agent in its place, then a moment for it to fail at once
# — review b2b-4.)
i=0
while [ $i -lt 20 ]; do
  sleep 0.5; dead
  [ "$(tcmd list-panes -t "$t" -F '#{pane_current_command}' 2>/dev/null | head -n 1)" = "$sh" ] || break
  i=$((i + 1))
done
sleep 1.5; dead
tcmd set-option -u -t "$t" remain-on-exit 2>/dev/null
# (The pane it was made with, as tmux said on making it: the one the agent
# runs in, whichever is active there later. Not split by the shell: zsh
# does not split words — review fork4b-4.)
case $sid in '$'[0-9]*) echo "session $sid";; esac
case $pane_info in %*' '*) echo "pane $pane_info";; esac
echo started`
			return "/bin/sh -c " + q(outer)
		}

		cases := []struct {
			name string
			how  agentStart
			sock string
		}{
			{"new_session", agentStart{noExitRecord: true}, ""},
			{"new_session_zero_default", agentStart{}, ""},
			{"new_session_custom_sock", agentStart{noExitRecord: true}, "/tmp/tmux-1000/alt"},
			{"new_window", agentStart{noExitRecord: true, inSession: true, targetTmuxSession: "$0"}, ""},
			{"new_window_zero_default", agentStart{inSession: true, targetTmuxSession: "$0"}, ""},
		}
		for _, tc := range cases {
			got := agentTmuxCmdWithSocket("dev", "/work/dir 'a'", "codex", "/home/u/.codex", tc.how, tc.sock)
			want := buildBaseline("dev", "/work/dir 'a'", "codex", "/home/u/.codex", tc.how, tc.sock)
			if got != want {
				t.Fatalf("%s: Flag-OFF launch command differs from origin/main 23b1b894!\ngot:\n%s\nwant:\n%s", tc.name, got, want)
			}
		}
	})

	t.Run("F6_scan_script_and_local_parser_preserve_title_with_037", func(t *testing.T) {
		offCmd := convoLocateTmuxAllWithSocketAndExits("", false)
		if !strings.Contains(offCmd, `tmuxpanes=%s\0`) {
			t.Fatalf("Flag-OFF scan script must emit tmuxpanes=, got:\n%s", offCmd)
		}
		if strings.Contains(offCmd, "tmuxpanes_v2=") || strings.Contains(offCmd, "start_time") || strings.Contains(offCmd, "pane_dead_status") {
			t.Fatalf("Flag-OFF scan script must not emit v2/start_time/pane_dead_status:\n%s", offCmd)
		}
		onCmd := convoLocateTmuxAllWithSocketAndExits("", true)
		if !strings.Contains(onCmd, `tmuxpanes_v2=%s\0`) {
			t.Fatalf("Flag-ON scan script must emit explicit tmuxpanes_v2=, got:\n%s", onCmd)
		}

		// 22-col line whose pane_title contains literal `123\037title` (reproducing review4 F6).
		line22 := strings.Join([]string{
			"/tmp/tmux-1000/default", "504", "$0", "dev", "1",
			"@0", "0", "main", "1", "0", "0",
			"%0", "0", "100", "/dev/pts/1", "codex", "/repo", "1", "0", "0", "host1",
			`123\037title`,
		}, `\037`)
		loc22 := parseConvoLocate("tmuxpanes=" + line22 + "\x00")
		if loc22.tmuxPanesV2 {
			t.Fatal("tmuxpanes= must set tmuxPanesV2=false")
		}
		p22 := parseTmuxListPanes(loc22.tmuxPanesRaw)
		if len(p22) != 1 || p22[0].ServerStart != "" || p22[0].PaneTitle != "123title" {
			t.Fatalf("F6 OFF 22-col parse = %+v, want ServerStart=\"\" PaneTitle=\"123title\"", p22)
		}

		// 23-col explicit tmuxpanes_v2= line with start_time=1700000000 AND title containing `123\037title`.
		line23 := strings.Join([]string{
			"/tmp/tmux-1000/default", "504", "$0", "dev", "1",
			"@0", "0", "main", "1", "0", "0",
			"%0", "0", "100", "/dev/pts/1", "codex", "/repo", "1", "0", "0", "host1",
			"1700000000",
			`123\037title`,
		}, `\037`)
		loc23 := parseConvoLocate("tmuxpanes_v2=" + line23 + "\x00")
		if !loc23.tmuxPanesV2 {
			t.Fatal("tmuxpanes_v2= must set tmuxPanesV2=true")
		}
		p23 := parseTmuxListPanesOpts(loc23.tmuxPanesRaw, true, loc23.tmuxPanesV2)
		if len(p23) != 1 || p23[0].ServerStart != "1700000000" || p23[0].PaneTitle != "123title" {
			t.Fatalf("F6 ON 23-col parse = %+v, want ServerStart=\"1700000000\" PaneTitle=\"123title\"", p23)
		}
	})

	t.Run("F4_herdr_summarize_terminal_id_backfill_only_when_on", func(t *testing.T) {
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
			Panes: []herdr.Pane{
				{ID: "w1:p1", WorkspaceID: "w1", TerminalID: "termA", Label: "main"},
			},
			Agents: []herdr.Pane{
				{ID: "w1:p1", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusIdle, StateSeq: 2},
			},
		}
		sumOff := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false, false)
		if len(sumOff.Workspaces) != 1 || len(sumOff.Workspaces[0].Agents) != 1 {
			t.Fatalf("sumOff = %+v", sumOff)
		}
		agOff := sumOff.Workspaces[0].Agents[0]
		if agOff.TerminalID != "" || agOff.Mark != "" {
			t.Fatalf("F4 Flag-OFF must not backfill TerminalID or Mark from snapshot.panes: got TerminalID=%q Mark=%q", agOff.TerminalID, agOff.Mark)
		}

		sumOn := summarize("s1", snap, &agentTimes{at: map[string]agentTime{}}, false, true)
		agOn := sumOn.Workspaces[0].Agents[0]
		if agOn.TerminalID != "termA" || agOn.Mark != "termA#2" {
			t.Fatalf("F4 Flag-ON should backfill TerminalID and Mark: got TerminalID=%q Mark=%q", agOn.TerminalID, agOn.Mark)
		}
	})

	t.Run("F5_notify_pane_removed_with_numeric_terminal_id_still_cleans_wait", func(t *testing.T) {
		for _, flagOn := range []bool{false, true} {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = flagOn })
			sessID := "sess-f5-num-tid"
			paneID := "w1:p1"
			h.srv.notePaneInput(sessID, paneID)
			tag := h.srv.paneAlertTagByID(sessID, paneID)
			if h.srv.waitAlerts.lastInputAt(tag).IsZero() {
				t.Fatalf("setup failed: expected lastInput recorded for %q", tag)
			}

			h.srv.noteHerdrPaneEvent(sessID, "pane_removed", json.RawMessage(`{"pane_id":"w1:p1","terminal_id":123}`))

			if !h.srv.waitAlerts.lastInputAt(tag).IsZero() {
				t.Fatalf("F5 (flagOn=%v): numeric terminal_id caused pane_removed to skip forgetPaneWait!", flagOn)
			}
		}
	})

	t.Run("F3_tmux_seen_strict_session_match_when_off_and_404_exited_routes", func(t *testing.T) {
		for _, flagOn := range []bool{false, true} {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = flagOn })
			me := h.admin()
			uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
			sshSrv := h.sshServer(t.TempDir())
			hr := me.do("POST", "/api/hosts", map[string]any{
				"name": fmt.Sprintf("dev-f3-%v", flagOn), "address": "127.0.0.1", "port": sshSrv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
			})
			mustStatus(t, hr, http.StatusCreated, "create host")
			hid := int64(hr.json()["id"].(float64))
			sr := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
			mustStatus(t, sr, http.StatusCreated, "open session")
			sessID := sr.json()["id"].(string)
			sess, err := h.srv.terms.Get(uid, sessID)
			if err != nil {
				t.Fatalf("terms.Get: %v", err)
			}
			sess.SetPersistence(store.PersistTmux)
			sess.TmuxSession = "dev"
			sess.HostConfig = "cfg-f3"
			sess.SetTmuxIdentity("$0", "555", "/tmp/tmux-f3.sock")
			// Wait briefly for the stub SSH session to finish connecting so scanOnce uses it.
			deadline := time.Now().Add(5 * time.Second)
			for sess.Client() == nil && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}

			var nowUnix atomic.Int64
			nowUnix.Store(exitedTestNow().Unix())
			h.srv.tmuxWatch.nowFn = func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() }

			var scanStep atomic.Int32
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
				ps := "idle"
				if scanStep.Add(1) == 1 {
					ps = "busy"
				}
				return []byte(strings.Join([]string{
					"tmuxpanes=/tmp/tmux-f3.sock\x1f555\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1fTask",
					fmt.Sprintf("hostnow=%d", nowUnix.Load()),
					fmt.Sprintf("pid=100\nstart=50\nbtime=1700000000\nhz=100\nfg=1\nprocstart=50\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-f3.sock,555,0\nTMUX_PANE=%%0", nowUnix.Load(), ps),
				}, "\x00")), nil
			}
			h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-f3"})
			t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
			h.srv.tmuxWatch.mu.Lock()
			w := h.srv.tmuxWatch.sessToHost[sess.ID]
			h.srv.tmuxWatch.mu.Unlock()
			w.scanOnce(context.Background())
			nowUnix.Add(1)
			w.scanOnce(context.Background())

			// Read natural done round (working -> idle transition leaves pane in done with non-empty sid).
			var curRound int64
			var curStatus string
			func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if ws := w.sessions[sess.ID]; ws != nil && ws.tracker != nil {
					if st := ws.tracker.panes["%0"]; st != nil {
						curRound = st.round
						curStatus = st.status
					}
				}
			}()
			if curStatus != herdr.StatusDone || curRound <= 0 {
				t.Fatalf("flagOn=%v: expected pane %%0 in done state with round>0, got status=%q round=%d", flagOn, curStatus, curRound)
			}

			r := me.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/%250/seen", map[string]any{
				"round":   curRound,
				"session": "",
			})
			if r.Status != http.StatusOK {
				t.Fatalf("flagOn=%v POST /seen status = %d %s", flagOn, r.Status, r.Body)
			}
			gotSeen := r.json()["seen"].(bool)
			w.mu.Lock()
			gotStatus := w.sessions[sess.ID].tracker.panes["%0"].status
			w.mu.Unlock()

			if !flagOn {
				if gotSeen || gotStatus != herdr.StatusDone {
					t.Fatalf("F3 Flag-OFF must reject empty session when st.sid=\"current\": got seen=%v status=%q", gotSeen, gotStatus)
				}
				// Verify all 4 exited-agent endpoints are unregistered (404) when OFF.
				for _, ep := range []struct{ m, p string }{
					{"GET", "/api/exited-agents"},
					{"POST", "/api/exited-agents/seen"},
					{"POST", "/api/exited-agents/unread"},
					{"POST", "/api/exited-agents/dismiss"},
				} {
					resp := me.do(ep.m, ep.p, nil)
					if resp.Status != http.StatusNotFound {
						t.Fatalf("Flag-OFF %s %s = %d, want 404", ep.m, ep.p, resp.Status)
					}
				}
			} else {
				if !gotSeen || gotStatus != herdr.StatusIdle {
					t.Fatalf("F3 Flag-ON should accept empty session: got seen=%v status=%q", gotSeen, gotStatus)
				}
				if resp := me.do("GET", "/api/exited-agents", nil); resp.Status != http.StatusOK {
					t.Fatalf("Flag-ON GET /api/exited-agents = %d, want 200", resp.Status)
				}
			}
		}
	})
}

// Round 5 F2 (updated for v9 wrapper): Under v9, startup check confirms the
// launched child promptly via .cpid (instead of blocking 11.5s polling
// pane_current_command == sh). Verify on real isolated tmux with SHELL=/bin/sh:
//   - immediate exit (0.1s) reports startup failure (exit 3, "exited")
//   - delayed exit (1.5s exit 7 / SIGTERM) returns "started" promptly AND
//     captures exact exit code (7 / 143) into the wrapper's .exit file.
func TestRound5_F2_FlagOnShStartupDelayedExitAndSigtermReportFailure(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	cases := []struct {
		name         string
		script       string
		wantFail     bool
		wantExitCode int
	}{
		{
			name:     "sh_immediate_exit7_reports_startup_failure",
			script:   "#!/bin/sh\nsleep 0.1\nexit 7\n",
			wantFail: true,
		},
		{
			name:         "sh_exit7_after_1500ms_captured_by_wrapper",
			script:       "#!/bin/sh\nsleep 1.5\nexit 7\n",
			wantFail:     false,
			wantExitCode: 7,
		},
		{
			name:         "sh_sigterm_after_1500ms_captured_by_wrapper",
			script:       "#!/bin/sh\nsleep 1.5\nkill -TERM $$\nsleep 2\n",
			wantFail:     false,
			wantExitCode: 143,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subDir := t.TempDir()
			sockDir := mkShortSockDir(t)
			sockPath := filepath.Join(sockDir, "t.sock")
			cacheDir := filepath.Join(subDir, "cache")
			fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, "")
			if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			startRound3IsolatedTmuxServer(t, sockPath, env)

			cmdStr := agentTmuxCmdWithSocket("f2sess", subDir, "codex", "", agentStart{exitTok: newExitToken()}, sockPath)
			run := exec.Command("/bin/sh", "-c", cmdStr)
			run.Env = env
			out, err := run.CombinedOutput()
			if tc.wantFail {
				// P1-1 (v9 §1): Path Q immediate exit 7 exits 0 with strict protocol
				// outcome=exited_fast (unknown exit, no alert), NOT start_failed!
				if err != nil {
					t.Fatalf("%s: P1-1 Path Q fast exit must exit 0 with exited_fast, got err=%v:\n%s", tc.name, err, out)
				}
				proto, ok := parseTmuxWrapperProto(string(out), "")
				if !ok || proto.Outcome != "exited_fast" {
					t.Fatalf("%s: expected strict protocol outcome=exited_fast, got ok=%v proto=%+v out=%q", tc.name, ok, proto, string(out))
				}
				return
			}
			if err != nil || !strings.Contains(string(out), "started") {
				t.Fatalf("%s: expected prompt 'started', got err=%v out=%q", tc.name, err, string(out))
			}
			created, ok := tmuxMadeWrapperCreated(string(out))
			if !ok || created.Token == "" {
				t.Fatalf("%s: missing v9 created receipt:\n%s", tc.name, out)
			}
			exitPath := filepath.Join(cacheDir, "corral", "exits", created.Token+".exit")
			deadline := time.Now().Add(8 * time.Second)
			var raw []byte
			for time.Now().Before(deadline) {
				if b, rerr := os.ReadFile(exitPath); rerr == nil {
					raw = b
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			rec, ok := parseWrapperExitLine(string(raw))
			if !ok || rec.Code != tc.wantExitCode {
				t.Fatalf("%s: expected wrapper .exit code=%d, got %+v raw=%q", tc.name, tc.wantExitCode, rec, string(raw))
			}
		})
	}
}
