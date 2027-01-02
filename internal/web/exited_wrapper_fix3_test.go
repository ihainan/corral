package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func fix3OpenTmuxSession(t *testing.T, h *harness, me *client, sshPort int, uid int64, tmuxSID, srvPID, sock string) (int64, string) {
	t.Helper()
	rHost := me.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshPort,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hid := int64(rHost.json()["id"].(float64))

	rSess := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
	mustStatus(t, rSess, http.StatusCreated, "create session")
	sessID := rSess.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	sess.SetPersistence(store.PersistTmux)
	sess.SetTmuxSession("dev")
	sess.SetTmuxIdentity(tmuxSID, srvPID, sock)
	return hid, sessID
}

// Joint Regression 1 (Codex §5 #1, P1-新1, P2-新1, P2-新2):
//   - Subtest A: Watcher verifies Path-R native child during HTTP startup poll,
//     then agent exits with code 7 before poll finishes (outcome=exited_fast with
//     .exit in protocol receipt) -> MUST adopt Path-R exit_code:7 abnormal alert
//     instead of swallowing it as Path-Q unknown!
//   - Subtest B: outcome=unconfirmed for Devin with initial prompt MUST NOT call
//     devinSendInitialPrompt and MUST preserve the uncertain duplicate guard.
//   - Subtest C: launchfail with missing boot_id or shellStart degrades uniformly
//     to HTTP 200 unconfirmed (NOT 422 start_failed + "launch status unconfirmed").
func TestFix3_Joint1_HTTPPathRFastExitAndUnconfirmedGuards(t *testing.T) {
	tokRe := regexp.MustCompile(`c[0-9a-f]{16}`)

	t.Run("watcher_verified_path_r_not_swallowed_by_exited_fast", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		proj := filepath.Join(home, "sample-project")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "j1.sock")
		const bootID = "boot-j1"
		hid, sessID := fix3OpenTmuxSession(t, h, me, sshSrv.Addr.Port, uid, "$1", "910", sock)

		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "---CORRAL-PROTO-BEGIN-") {
					tok := tokRe.FindString(cmd)
					if tok != "" {
						// Simulate watcher completing a live Path-R native scan of the child
						// BEFORE the HTTP startup poll finishes!
						h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
							ownerID: uid, hostID: hid, serverKey: "910:1700000000",
							muxSession: "dev", sessionID: "$1", paneID: "%5",
							panePID: 5100, paneStart: 20000, shellPID: 5100, shellStart: 20000,
							childPID: 5101, childStart: 20010, bootID: bootID,
							cacheDir: home, state: store.PendingStateBound,
							verifiedKind: string(wrapperBodyNative), agent: "codex",
							title: "j1-codex", cwd: proj, exitTok: tok,
							launchedAt: exitedNow().UnixMilli(),
						})
						nowSec := exitedNow().Unix()
						proto := fmt.Sprintf(
							"---CORRAL-PROTO-BEGIN-%s---\n"+
								"outcome exited_fast\n"+
								"created v9\tcreated\t%s\t%%5\t5100\t20000\t%s\t910\t1700000000\t19990\t%d\t%s\n"+
								"claimed v9\tclaimed\t%s\t5100\t20000\n"+
								"exit v9\texit\t%s\t5100\t20000\t%s\t5101\t7\t0\t%d\t20050\t20010\n"+
								"session $1\n"+
								"pane %%5 5100\n"+
								"---CORRAL-PROTO-END-%s---\n"+
								"exited_fast\n",
							tok, tok, bootID, nowSec, home, tok, tok, bootID, nowSec+1, tok,
						)
						_, _ = ch.Write([]byte(proto))
					}
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					return
				}
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})

		resp := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": proj, "kind": "codex", "label": "j1-codex", "key": "j1-path-r-fast7",
		})
		if resp.Status != http.StatusOK {
			t.Fatalf("P1-新1: expected 200 OK, got %d body=%s", resp.Status, string(resp.Body))
		}
		j := resp.json()
		if j["exited"] != true || j["exit_abnormal"] != true {
			t.Fatalf("P1-新1: expected exited=true exit_abnormal=true, got %+v", j)
		}
		if code, ok := j["exit_code"].(float64); !ok || int(code) != 7 {
			t.Fatalf("P1-新1: expected exit_code=7 in HTTP response, got %+v", j)
		}
		if j["exit_unknown"] == true {
			t.Fatalf("P1-新1: Path-R verified fast exit 7 must NOT be downgraded to exit_unknown: %+v", j)
		}
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || !recs[0].ExitAbnormal || recs[0].Seen || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || recs[0].Source != "wrapper:path_r" {
			t.Fatalf("P1-新1: expected persisted Path-R exit_code:7 unseen abnormal alert, got %+v", recs)
		}
	})

	t.Run("unconfirmed_blocks_devin_prompt_and_preserves_dedup_guard", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		home := t.TempDir()
		proj := filepath.Join(home, "sample-project")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		sshSrv := h.sshServer(home)
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		sock := filepath.Join(home, "j1b.sock")
		_, sessID := fix3OpenTmuxSession(t, h, me, sshSrv.Addr.Port, uid, "$1", "911", sock)

		var sendKeysCalls atomic.Int32
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "send-keys") || strings.Contains(cmd, "paste-buffer") {
					sendKeysCalls.Add(1)
				}
				if strings.Contains(cmd, "---CORRAL-PROTO-BEGIN-") {
					tok := tokRe.FindString(cmd)
					nowSec := exitedNow().Unix()
					proto := fmt.Sprintf(
						"---CORRAL-PROTO-BEGIN-%s---\n"+
							"outcome unconfirmed\n"+
							"created v9\tcreated\t%s\t%%5\t5100\t20000\tboot-j1b\t911\t1700000000\t19990\t%d\t%s\n"+
							"session $1\n"+
							"pane %%5 5100\n"+
							"---CORRAL-PROTO-END-%s---\n"+
							"unconfirmed\n",
						tok, tok, nowSec, home, tok,
					)
					_, _ = ch.Write([]byte(proto))
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					return
				}
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		})

		resp := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": proj, "kind": "devin", "label": "j1-devin", "prompt": "do sensitive task", "key": "j1-unconf-devin-1",
		})
		if resp.Status != http.StatusOK {
			t.Fatalf("P2-新1: expected 200 OK for unconfirmed, got %d body=%s", resp.Status, string(resp.Body))
		}
		j := resp.json()
		if j["unconfirmed"] != true || j["prompt_sent"] != false || j["prompt"] != "do sensitive task" {
			t.Fatalf("P2-新1: unconfirmed Devin must return unconfirmed=true, prompt_sent=false, prompt preserved, got %+v", j)
		}
		if sendKeysCalls.Load() != 0 {
			t.Fatalf("P2-新1: unconfirmed Devin MUST NOT invoke send-keys/paste-buffer, got %d calls", sendKeysCalls.Load())
		}
		// Repeat request with a NEW key for the same (dir, kind) MUST be guarded by recent_uncertain (409)!
		dup := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"dir": proj, "kind": "devin", "label": "j1-devin", "key": "j1-unconf-devin-2",
		})
		if dup.Status != http.StatusConflict || dup.json()["error"] != "recent_uncertain" {
			t.Fatalf("P2-新1: unconfirmed launch must preserve recent_uncertain duplicate guard, got code=%d body=%s", dup.Status, string(dup.Body))
		}
	})

	t.Run("launchfail_missing_boot_id_or_shell_start_degrades_to_unconfirmed", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			shellStart string
			bootID     string
		}{
			{"missing-boot-id", "20000", "-"},
			{"missing-shell-start", "-", "boot-j1c"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
				me := h.admin()
				home := t.TempDir()
				proj := filepath.Join(home, "sample-project")
				if err := os.MkdirAll(proj, 0o755); err != nil {
					t.Fatal(err)
				}
				sshSrv := h.sshServer(home)
				uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
				sock := filepath.Join(home, "j1c.sock")
				_, sessID := fix3OpenTmuxSession(t, h, me, sshSrv.Addr.Port, uid, "$1", "912", sock)

				sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
					return func(ch ssh.Channel) {
						defer ch.Close()
						if strings.Contains(cmd, "---CORRAL-PROTO-BEGIN-") {
							tok := tokRe.FindString(cmd)
							nowSec := exitedNow().Unix()
							proto := fmt.Sprintf(
								"---CORRAL-PROTO-BEGIN-%s---\n"+
									"outcome launchfail\n"+
									"created v9\tcreated\t%s\t%%5\t5100\t%s\t%s\t912\t1700000000\t19990\t%d\t%s\n"+
									"launchfail v9\tlaunchfail\t%s\t5100\t20000\t%s\tnot_found\tdevin\tnot_found\t%d\n"+
									"session $1\n"+
									"pane %%5 5100\n"+
									"---CORRAL-PROTO-END-%s---\n"+
									"launchfail\n",
								tok, tok, tc.shellStart, tc.bootID, nowSec, home, tok, tc.bootID, nowSec, tok,
							)
							_, _ = ch.Write([]byte(proto))
							_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 3})
							return
						}
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				})

				resp := me.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
					"dir": proj, "kind": "devin", "label": "j1c-devin", "key": "j1c-" + tc.name,
				})
				if resp.Status != http.StatusOK || resp.json()["unconfirmed"] != true {
					t.Fatalf("P2-新2 (%s): incomplete launchfail identity must degrade uniformly to 200 unconfirmed, got code=%d body=%s", tc.name, resp.Status, string(resp.Body))
				}
				if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
					t.Fatalf("P2-新2 (%s): incomplete launchfail must NOT persist launch_failed record, got %+v", tc.name, recs)
				}
			})
		}
	})
}

// Joint Regression 2 (Codex §5 #2, P1-7):
// Wrapper shell SIGKILLed (NO .exit file!), child agent stays alive -> gateway
// restarts -> child still alive (still NO premature exit) -> child finally exits
// (still NO .exit file!) -> recorded as ONE unknown non-abnormal exit
// (wrapper_invalidated) and pending launch transitioned to ended.
func TestFix3_Joint2_WrapperKilledChildAliveNoExitRestartThenChildExits(t *testing.T) {
	for _, serverGone := range []bool{false, true} {
		name := "server_alive_no_exit"
		if serverGone {
			name = "server_failed_no_exit"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
			me := h.admin()
			uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
			hid := mustCreateTestHost(t, me, "devbox", "10.33.2.1")
			now := exitedTestNow()
			sock := filepath.Join(t.TempDir(), "j2.sock")
			const tok = "cj200011112222333"
			const bootID = "boot-j2"
			us := "\x1f"
			anchor := strings.Join([]string{sock, "920", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)

			sess := &term.Session{ID: "tmux-j2", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
			sess.SetTmuxIdentity("$1", "920", sock)
			tr := newTmuxSessionTracker()
			tr.exitedAgentsEnabled = true
			tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
			tr.primed = true
			tr.serverPID, tr.serverStart = "920", "1700000000"
			tr.panes["%1"] = &tmuxPaneState{
				occupantID: "codex:7201:20010",
				serverPID:  "920", serverStart: "1700000000",
				panePID: 7200, pid: 7201, start: 20010,
				agent: "codex", status: herdr.StatusWorking, round: 1,
				exitTok: tok, lastTitle: "j2-codex", lastCwd: "/home/dev/sample-project",
			}
			w := &tmuxHostWatcher{
				mgr: &h.srv.tmuxWatch,
				key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
				sessions: map[string]*tmuxWatchedSession{
					sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
				},
			}
			h.srv.tmuxWatch.nowFn = func() time.Time { return now }
			h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
				ownerID: uid, hostID: hid, serverKey: "920:1700000000", muxSession: "dev", sessionID: "$1",
				paneID: "%1", panePID: 7200, paneStart: 20000, shellPID: 7200, shellStart: 20000,
				childPID: 7201, childStart: 20010, bootID: bootID, state: store.PendingStateBound,
				verifiedKind: string(wrapperBodyNative), agent: "codex", title: "j2-codex",
				cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
			})

			// Scan 1: Wrapper shell SIGKILLed -> pane %1 gone, NO .exit file, child 7201 STILL ALIVE!
			wrapChildAlive := strings.Join([]string{
				fmt.Sprintf("v9\tcpid\t%s\t7201\t20010", tok),
				fmt.Sprintf("v9\tcprobe\t%s\t7201\t1\t20010\t/home/dev/.local/bin/codex\tcodex\t-\t%s\t0.118.0", tok, bootID),
			}, "\n") + "\n"
			panesField := "tmuxpanes_v2=" + anchor
			if serverGone {
				panesField = "tmuxpanes_err=failed"
			}
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
				return []byte(fmt.Sprintf("hostnow=%d\x00%s\x00tmuxwrap=%s\x00", now.Unix(), panesField, wrapChildAlive)), nil
			}
			w.pendingLoaded = true
			w.scanOnce(context.Background())

			if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
				t.Fatalf("P1-7: wrapper SIGKILLed while child alive must NOT emit exit, got %+v", recs)
			}
			rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
			if err != nil || len(rows) != 1 || !rows[0].Invalidated {
				t.Fatalf("P1-7: expected invalidated=true persisted in SQLite, got %+v err=%v", rows, err)
			}

			// Gateway restart!
			h.restart()
			tr2 := newTmuxSessionTracker()
			tr2.exitedAgentsEnabled = true
			tr2.ownerID, tr2.hostID, tr2.srv = uid, hid, h.srv
			tr2.serverPID, tr2.serverStart = "920", "1700000000"
			w2 := &tmuxHostWatcher{
				mgr: &h.srv.tmuxWatch,
				key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
				sessions: map[string]*tmuxWatchedSession{
					sess.ID: {sess: sess, tracker: tr2, removed: make(chan struct{})},
				},
			}
			h.srv.tmuxWatch.nowFn = func() time.Time { return now.Add(3 * time.Second) }

			// Scan 2 (post-restart): child 7201 STILL ALIVE, still no .exit -> still ZERO exits!
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
				return []byte(fmt.Sprintf("hostnow=%d\x00%s\x00tmuxwrap=%s\x00", now.Unix()+3, panesField, wrapChildAlive)), nil
			}
			w2.scanOnce(context.Background())
			if recs := h.srv.exitedAgents.listForOwner(context.Background(), uid); len(recs) != 0 {
				t.Fatalf("P1-7: after restart while child still alive must NOT emit exit, got %+v", recs)
			}

			// Scan 3 (post-restart): child 7201 finally exits (NO .exit file, cprobe absent)!
			wrapChildGone := fmt.Sprintf("v9\tcpid\t%s\t7201\t20010\n", tok)
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
				return []byte(fmt.Sprintf("hostnow=%d\x00%s\x00tmuxwrap=%s\x00", now.Unix()+6, panesField, wrapChildGone)), nil
			}
			w2.scanOnce(context.Background())

			recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
			if len(recs) != 1 {
				t.Fatalf("P1-7: expected 1 unknown exit once surviving child finally terminated, got %+v", recs)
			}
			if recs[0].ExitAbnormal || recs[0].ExitCode != nil || recs[0].ExitReason != "wrapper_invalidated" {
				t.Fatalf("P1-7: expected non-abnormal wrapper_invalidated exit, got %+v", recs[0])
			}
			rowsAfter, _ := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
			if len(rowsAfter) != 0 {
				t.Fatalf("P1-7: pending launch must transition to ended after child exit persisted, got %+v", rowsAfter)
			}
		})
	}
}

// Joint Regression 3 (Codex §5 #3, P1-新3, P1-8):
// Two tmux servers on the same host share identical session ID ($0) and pane ID (%1).
// Closing Server A's session MUST NOT invalidate or consume Server B's active launch;
// and a failed tmux probe (liveCheckOK == false) MUST NOT invalidate any launch even
// when non-terminal wrapper bundle data is returned.
func TestFix3_Joint3_TwoTmuxServersCloseIsolationAndFailedProbeNoInvalidate(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.33.3.1")
	now := exitedTestNow()
	const tokA = "cj3a0011112222333"
	const tokB = "cj3b0011112222333"
	const bootID = "boot-j3"

	sockA := filepath.Join(t.TempDir(), "srvA.sock")
	sockB := filepath.Join(t.TempDir(), "srvB.sock")

	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "910:1700000100", muxSession: "dev", sessionID: "$0",
		paneID: "%1", panePID: 1100, paneStart: 20000, shellPID: 1100, shellStart: 20000,
		childPID: 1101, childStart: 20010, bootID: bootID, state: store.PendingStateBound,
		verifiedKind: string(wrapperBodyNative), agent: "codex", title: "srvA-codex",
		cwd: "/home/dev/sample-project", exitTok: tokA, launchedAt: now.UnixMilli(),
	})
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "920:1700000200", muxSession: "dev", sessionID: "$0",
		paneID: "%1", panePID: 1200, paneStart: 30000, shellPID: 1200, shellStart: 30000,
		childPID: 1201, childStart: 30010, bootID: bootID, state: store.PendingStateBound,
		verifiedKind: string(wrapperBodyNative), agent: "claude", title: "srvB-claude",
		cwd: "/home/dev/sample-project", exitTok: tokB, launchedAt: now.UnixMilli(),
	})

	home := t.TempDir()
	sshSrv := h.sshServer(home)
	var probeMode atomic.Int32 // 0 = close Server A (liveCheckOK=1); 1 = failed tmux probe (liveCheckOK=0) with non-terminal wrap
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "tmuxlive_ok=1") {
				if probeMode.Load() == 0 {
					// Server A closed cleanly, tokA exited 7, tokB's child is alive on Server B!
					wrapOut := fmt.Sprintf("v9\texit\t%s\t1100\t20000\t%s\t1101\t7\t0\t%d\t20050\t20010\n", tokA, bootID, now.Unix()+2) +
						fmt.Sprintf("v9\tcprobe\t%s\t1201\t1200\t30010\t/home/dev/.local/share/claude/versions/2.1.76\tclaude\t30000\t%s\t-\n", tokB, bootID)
					payload := fmt.Sprintf("tmuxlive_ok=1\x00tmuxlive_srv=910:1700000100\x00tmuxwrap=%s\x00", wrapOut)
					_, _ = ch.Write([]byte(payload))
				} else {
					// Tmux probe FAILED (no tmuxlive_ok=1), yet non-terminal cprobe returned for tokB!
					wrapOut := fmt.Sprintf("v9\tcprobe\t%s\t1201\t1200\t30010\t/home/dev/.local/share/claude/versions/2.1.76\tclaude\t30000\t%s\t-\n", tokB, bootID)
					payload := fmt.Sprintf("tmuxwrap=%s\x00", wrapOut)
					_, _ = ch.Write([]byte(payload))
				}
			}
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	cli, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer cli.Close()

	// Wire watcher trackers for Server A and Server B so full serverStart is known.
	sessA := &term.Session{ID: "tmux-j3-A", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sessA.SetTmuxIdentity("$0", "910", sockA)
	trA := newTmuxSessionTracker()
	trA.exitedAgentsEnabled = true
	trA.serverPID, trA.serverStart, trA.sessionID, trA.sessionName, trA.socketPath = "910", "1700000100", "$0", "dev", sockA

	sessB := &term.Session{ID: "tmux-j3-B", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sessB.SetTmuxIdentity("$0", "920", sockB)
	trB := newTmuxSessionTracker()
	trB.exitedAgentsEnabled = true
	trB.serverPID, trB.serverStart, trB.sessionID, trB.sessionName, trB.socketPath = "920", "1700000200", "$0", "dev", sockB

	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{
			sessA.ID: {sess: sessA, tracker: trA, removed: make(chan struct{})},
			sessB.ID: {sess: sessB, tracker: trB, removed: make(chan struct{})},
		},
	}
	h.srv.tmuxWatch.mu.Lock()
	if h.srv.tmuxWatch.sessToHost == nil {
		h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
	}
	h.srv.tmuxWatch.sessToHost[sessA.ID] = w
	h.srv.tmuxWatch.sessToHost[sessB.ID] = w
	h.srv.tmuxWatch.mu.Unlock()

	// 1. Close Server A: tokA recorded as exit_code:7; tokB MUST stay bound & NOT invalidated!
	h.srv.onSessionBeforeClose(sessA, term.StateExited, cli)

	plB, okB := h.srv.tmuxWatch.snapshotPendingLaunch(tokB)
	if !okB || plB.invalidated || plB.state != store.PendingStateBound {
		t.Fatalf("P1-新3: closing Server A must NOT touch or invalidate Server B's pending launch, got ok=%v pl=%+v", okB, plB)
	}
	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 || recs[0].Agent != "codex" || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 {
		t.Fatalf("P1-新3: expected only Server A's codex exit_code:7, got %+v", recs)
	}

	// 2. Simulate failed tmux probe (liveCheckOK == false) on Server B with non-terminal cprobe:
	// MUST NOT invalidate tokB!
	probeMode.Store(1)
	h.srv.onSessionBeforeClose(sessB, term.StateExited, cli)
	plBAfter, okBAfter := h.srv.tmuxWatch.snapshotPendingLaunch(tokB)
	if !okBAfter || plBAfter.invalidated || plBAfter.state != store.PendingStateBound {
		t.Fatalf("P1-新3: failed tmux probe with non-terminal wrap MUST NOT invalidate tokB, got ok=%v pl=%+v", okBAfter, plBAfter)
	}
}

// Joint Regression 4 (Codex §5 #4, P1-新2, P1-新4, P1-新5, P1-新6, P1-4, P1-9, P1-10, N3):
// SQLite identity atomicity, unknown->native upgrade, pre-INSERT ended tombstone
// UPSERT, invalidatedGen race protection, npm Codex single-record dedup + N3
// unknown reason sync, whitelist ancestor version/prefix rejection, and 7-day
// cleanup gating when DB load fails.
func TestFix3_Joint4_SQLiteTombstonesUpgradeDedupAndWhitelist(t *testing.T) {
	t.Run("sqlite_unknown_upgrade_and_no_mixed_shell_child_identity", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.33.4.1")
		ctx := context.Background()
		nowMs := exitedNow().UnixMilli()

		// 1. P1-新2: unknown -> native upgrade for the SAME (shell, child) must succeed!
		const tok1 = "cj4u0011112222333"
		base := store.ExitedPendingLaunch{
			ExitTok: tok1, OwnerID: uid, HostID: hid, ServerKey: "910:1700000000",
			PaneID: "%1", PanePID: 100, PaneStart: 1000, ShellPID: 100, ShellStart: 1000,
			BootID: "boot-1", ChildPID: 101, ChildStart: 1001, VerifiedKind: "unknown",
			State: store.PendingStateBound, Agent: "codex", LaunchedAt: nowMs, LastSeenAt: nowMs,
		}
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, base); err != nil {
			t.Fatalf("upsert unknown: %v", err)
		}
		upgraded := base
		upgraded.VerifiedKind = "native"
		upgraded.LastSeenAt = nowMs + 500
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, upgraded); err != nil {
			t.Fatalf("upsert native upgrade: %v", err)
		}
		// Verified native MUST NOT downgrade back to unknown or be overwritten by another child!
		downgrade := base
		downgrade.VerifiedKind = "unknown"
		downgrade.ChildPID = 999
		downgrade.ChildStart = 9999
		_ = h.srv.store.UpsertExitedPendingLaunch(ctx, downgrade)

		rows, err := h.srv.store.ListExitedPendingLaunches(ctx, uid, hid)
		if err != nil || len(rows) != 1 || rows[0].VerifiedKind != "native" || rows[0].ChildPID != 101 || rows[0].ChildStart != 1001 {
			t.Fatalf("P1-新2: expected verified_kind upgraded unknown->native and locked on (101,1001), got %+v err=%v", rows, err)
		}

		// 2. P1-10: Existing shell (100, 1000) with child=0 MUST reject child from different shell (200, 2000)!
		const tok2 = "cj4m0011112222333"
		shellOnly := store.ExitedPendingLaunch{
			ExitTok: tok2, OwnerID: uid, HostID: hid, ServerKey: "910:1700000000",
			PaneID: "%2", PanePID: 100, PaneStart: 1000, ShellPID: 100, ShellStart: 1000,
			BootID: "boot-1", State: store.PendingStateBound, Agent: "codex",
			LaunchedAt: nowMs, LastSeenAt: nowMs,
		}
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, shellOnly); err != nil {
			t.Fatalf("upsert shellOnly: %v", err)
		}
		wrongShell := shellOnly
		wrongShell.ShellPID = 200
		wrongShell.ShellStart = 2000
		wrongShell.PanePID = 200
		wrongShell.PaneStart = 2000
		wrongShell.ChildPID = 201
		wrongShell.ChildStart = 2001
		wrongShell.VerifiedKind = "native"
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, wrongShell); err != nil {
			t.Fatalf("upsert wrongShell: %v", err)
		}
		rows2, err := h.srv.store.ListExitedPendingLaunches(ctx, uid, hid)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows2 {
			if r.ExitTok == tok2 {
				if r.ShellPID != 100 || r.ChildPID != 0 || r.ChildStart != 0 || r.VerifiedKind != "" {
					t.Fatalf("P1-10: different shell mixed child identity into existing row: %+v", r)
				}
			}
		}
	})

	t.Run("tombstone_upsert_before_late_insert_and_load_race_P1New6", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.33.4.2")
		ctx := context.Background()
		nowMs := exitedNow().UnixMilli()
		const tok = "cj4t0011112222333"

		// End BEFORE initial UpsertExitedPendingLaunch ever landed in SQLite!
		if !h.srv.tmuxWatch.endPendingLaunchScoped(ctx, uid, hid, tok) {
			t.Fatalf("P1-新6: endPendingLaunchScoped must persist UPSERT tombstone")
		}
		// Delayed initial UPSERT arrives later with state=bound -> MUST NOT resurrect!
		late := store.ExitedPendingLaunch{
			ExitTok: tok, OwnerID: uid, HostID: hid, ServerKey: "910:1700000000",
			PaneID: "%1", PanePID: 100, PaneStart: 1000, ShellPID: 100, ShellStart: 1000,
			State: store.PendingStateBound, Agent: "codex", LaunchedAt: nowMs, LastSeenAt: nowMs + 100,
		}
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, late); err != nil {
			t.Fatalf("late upsert: %v", err)
		}
		rows, err := h.srv.store.ListExitedPendingLaunches(ctx, uid, hid)
		if err != nil || len(rows) != 0 {
			t.Fatalf("P1-新6: late UPSERT after pre-INSERT tombstone resurrected pending row: %+v err=%v", rows, err)
		}

		// Also verify loadPendingLaunchesFromStore skips tokens already in in-memory endedToks.
		const tok2 = "cj4r0011112222333"
		late2 := late
		late2.ExitTok = tok2
		if err := h.srv.store.UpsertExitedPendingLaunch(ctx, late2); err != nil {
			t.Fatal(err)
		}
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.endedToks == nil {
			h.srv.tmuxWatch.endedToks = map[string]int64{}
		}
		h.srv.tmuxWatch.endedToks[tok2] = nowMs
		h.srv.tmuxWatch.mu.Unlock()
		h.srv.tmuxWatch.loadPendingLaunchesFromStore(ctx, uid, hid)
		if _, exists := h.srv.tmuxWatch.snapshotPendingLaunch(tok2); exists {
			t.Fatalf("P1-新6: loadPendingLaunchesFromStore resurrected token present in endedToks")
		}
	})

	t.Run("invalidated_dirty_gen_survives_stale_write_ack_P1New5", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.33.4.3")
		const tok = "cj4g0011112222333"
		nowMs := exitedNow().UnixMilli()

		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "910:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 100, paneStart: 1000, shellPID: 100, shellStart: 1000,
			state: store.PendingStateBound, agent: "codex", exitTok: tok, launchedAt: nowMs,
		})
		// Watcher A takes stale snapshot before invalidation (invalidated=false, invGen=0).
		h.srv.tmuxWatch.mu.Lock()
		pl := h.srv.tmuxWatch.pendingLaunches[tok]
		staleReq := pendingPersistReq{rec: pl.toStoreRecord(), invalidated: pl.invalidated, invGen: pl.invalidatedGen}
		// Close callback concurrently marks invalidated=true, invalidatedDirty=true, gen++ (=1).
		pl.invalidated = true
		pl.invalidatedDirty = true
		pl.invalidatedGen++
		h.srv.tmuxWatch.mu.Unlock()

		// Stale write succeeds -> MUST NOT clear invalidatedDirty!
		if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), staleReq.rec); err != nil {
			t.Fatal(err)
		}
		if staleReq.invalidated {
			t.Fatal("expected staleReq.invalidated == false")
		}
		h.srv.tmuxWatch.mu.Lock()
		if livePL := h.srv.tmuxWatch.pendingLaunches[tok]; livePL != nil && staleReq.invalidated && livePL.invalidatedGen == staleReq.invGen {
			livePL.invalidatedDirty = false
		}
		stillDirty := h.srv.tmuxWatch.pendingLaunches[tok].invalidatedDirty
		h.srv.tmuxWatch.mu.Unlock()
		if !stillDirty {
			t.Fatalf("P1-新5: stale non-invalidated UPSERT ack cleared newer invalidatedDirty!")
		}
	})

	t.Run("npm_launcher_single_exit_record_and_n3_reason_sync_P1New4_N3", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.33.4.4")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "j4npm.sock")
		const tok = "cj4n0011112222333"
		const bootID = "boot-j4n"
		us := "\x1f"

		sess := &term.Session{ID: "tmux-j4-npm", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "930", sock)
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr: &h.srv.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})},
			},
		}
		h.srv.tmuxWatch.mu.Lock()
		if h.srv.tmuxWatch.hosts == nil {
			h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{}
		}
		if h.srv.tmuxWatch.sessToHost == nil {
			h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{}
		}
		h.srv.tmuxWatch.hosts[w.key] = w
		h.srv.tmuxWatch.sessToHost[sess.ID] = w
		h.srv.tmuxWatch.mu.Unlock()
		t.Cleanup(func() {
			h.srv.tmuxWatch.mu.Lock()
			delete(h.srv.tmuxWatch.hosts, w.key)
			delete(h.srv.tmuxWatch.sessToHost, sess.ID)
			h.srv.tmuxWatch.mu.Unlock()
		})
		h.srv.tmuxWatch.nowFn = func() time.Time { return now }

		// sh (5100) -> node (5101, npm_launcher) -> codex (5102, tracked by watcher!)
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, serverKey: "930:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 5100, paneStart: 20000, shellPID: 5100, shellStart: 20000,
			childPID: 5101, childStart: 20010, bootID: bootID, state: store.PendingStateBound,
			verifiedKind: string(wrapperBodyLauncher), agent: "codex", title: "npm-codex",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
		})
		anchor := strings.Join([]string{sock, "930", "$1", "dev", "1", "@0", "0", "sh", "0", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "0", "0", "0", "devbox", "1700000000", "sh"}, us)
		paneCodex := strings.Join([]string{sock, "930", "$1", "dev", "1", "@1", "1", "codex", "1", "0", "0", "%1", "0", "5100", "/dev/pts/1", "sh", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "npm-codex"}, us)
		procCodex := fmt.Sprintf("pid=5102\nstart=20020\nbtime=1700000000\nhz=100\nfg=1\nprocstart=20020\nsid=33333333-3333-3333-3333-333333333333\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/dev/sample-project\nanc=\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=working\nwaitingfor=\nTMUX=%s,930,0\nTMUX_PANE=%%1", now.Unix(), sock)

		scanStep := 0
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
			scanStep++
			if scanStep == 1 {
				return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\n%s\x00%s", now.Unix(), anchor, paneCodex, procCodex)), nil
			}
			// Scan 2: pane %1 exits (anchor %0 stays alive!), wrapper .exit arrives with code 7.
			wrapExit := fmt.Sprintf("v9\texit\t%s\t5100\t20000\t%s\t5101\t7\t0\t%d\t20050\t20010\n", tok, bootID, now.Unix()+2)
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+2, anchor, wrapExit)), nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())
		now = now.Add(2 * time.Second)
		w.scanOnce(context.Background())

		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 {
			t.Fatalf("P1-新4: npm Codex launcher (sh->node->codex) MUST produce exactly 1 exit record (no duplicate!), got %d: %+v", len(recs), recs)
		}
		if recs[0].ExitAbnormal || recs[0].ExitCode != nil || recs[0].ExitReason != "npm_launcher" {
			t.Fatalf("P1-新4: expected single non-abnormal npm_launcher unknown exit, got %+v", recs[0])
		}

		// N3: Verify syncExitedRecord propagates ExitReason on same confidence/seq into tracker summary!
		w.mu.Lock()
		exTracker := tr.exited[recs[0].InstanceID]
		if exTracker == nil {
			w.mu.Unlock()
			t.Fatalf("expected tracker exited record for %s", recs[0].InstanceID)
		}
		exTracker.exitReason = ""
		w.mu.Unlock()
		h.srv.tmuxWatch.syncExitedRecord(uid, hid, recs[0])
		w.mu.Lock()
		gotReason := tr.exited[recs[0].InstanceID].exitReason
		w.mu.Unlock()
		if gotReason != "npm_launcher" {
			t.Fatalf("N3: syncExitedRecord failed to sync ExitReason on same confidence/seq, got %q", gotReason)
		}
	})

	t.Run("whitelist_rejects_arbitrary_ancestor_version_and_untrusted_prefix_P1_4", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			agent   string
			exe     string
			cmdline []string
			ver     string
			want    wrapperBodyClass
		}{
			{"tmp_ancestor_version_rejected", "codex", "/tmp/v0.118.0/usr/local/bin/codex", []string{"codex"}, "", wrapperBodyUnknown},
			{"tmp_prefix_local_bin_rejected", "opencode", "/tmp/fake/.local/bin/opencode", []string{"opencode"}, "0.9.0", wrapperBodyUnknown},
			{"var_tmp_usr_bin_rejected", "codex", "/var/tmp/spoof/usr/bin/codex", []string{"codex"}, "0.118.0", wrapperBodyUnknown},
			{"nvm_node_version_not_treated_as_claude_ver", "claude", "/home/dev/.nvm/versions/node/v22.12.0/bin/node", []string{"node", "/home/dev/.nvm/versions/node/v22.12.0/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "", wrapperBodyUnknown},
			{"tmp_node_modules_claude_rejected", "claude", "/usr/bin/node", []string{"node", "/tmp/fake/node_modules/@anthropic-ai/claude-code/cli.js"}, "2.1.76", wrapperBodyUnknown},
			{"genuine_home_versions_claude_accepted", "claude", "/home/dev/.local/share/claude/versions/2.1.76", []string{"claude"}, "", wrapperBodyNative},
			{"genuine_nvm_claude_with_pkg_ver_accepted", "claude", "/home/dev/.nvm/versions/node/v22.12.0/bin/node", []string{"node", "/home/dev/.nvm/versions/node/v22.12.0/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "2.1.76", wrapperBodyNative},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := classifyWrapperChildBody(tc.agent, tc.exe, tc.cmdline, tc.ver); got != tc.want {
					t.Fatalf("P1-4 %s: classifyWrapperChildBody = %q, want %q", tc.name, got, tc.want)
				}
			})
		}
	})

	t.Run("skip_7day_cleanup_when_sqlite_load_fails_P1_9", func(t *testing.T) {
		snNoCleanup := wrapperReadAndProbeTokenSpecsSnippetWithCleanup([]wrapperTokenSpec{{Token: "cj4c0011112222333"}}, nil, nil, false)
		if strings.Contains(snNoCleanup, "-mmin +10080") {
			t.Fatalf("P1-9: allowOrphanCleanup=false must skip 7-day find cleanup:\n%s", snNoCleanup)
		}
		snWithCleanup := wrapperReadAndProbeTokenSpecsSnippetWithCleanup([]wrapperTokenSpec{{Token: "cj4c0011112222333"}}, nil, []string{"cj4c0011112222333"}, true)
		if !strings.Contains(snWithCleanup, "-mmin +10080") {
			t.Fatalf("P1-9: allowOrphanCleanup=true must include 7-day orphan cleanup with keep protection:\n%s", snWithCleanup)
		}
	})
}

// Sanity check that JSON marshal of exited_fast Path-R response keeps expected fields.
func TestFix3_ProtoParserRejectsMalformedCases(t *testing.T) {
	const tok = "cj4p0011112222333"
	created := fmt.Sprintf("created v9\tcreated\t%s\t%%1\t500\t1000\tboot1\t900\t1700000000\t990\t1700000000\t/home/dev/.cache/corral/exits\n", tok)
	// Duplicate created line must fail.
	dupCreated := fmt.Sprintf("---CORRAL-PROTO-BEGIN-%s---\noutcome started\n%s%s---CORRAL-PROTO-END-%s---\n", tok, created, created, tok)
	if _, ok := parseTmuxWrapperProto(dupCreated, tok); ok {
		t.Fatal("P1-2: duplicate created line must be rejected")
	}
	// Valid exit line inside sentinel must parse into proto.Exit with ChildStart.
	withExit := fmt.Sprintf("---CORRAL-PROTO-BEGIN-%s---\noutcome exited_fast\n%sexit v9\texit\t%s\t500\t1000\tboot1\t501\t7\t0\t1700000001\t1050\t1010\n---CORRAL-PROTO-END-%s---\n", tok, created, tok, tok)
	p, ok := parseTmuxWrapperProto(withExit, tok)
	if !ok || p.Exit == nil || p.Exit.Code != 7 || p.Exit.ChildStart != 1010 {
		b, _ := json.Marshal(p)
		t.Fatalf("expected parsed exit with code=7 childStart=1010, got ok=%v proto=%s", ok, string(b))
	}
}
