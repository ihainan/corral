package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
	"golang.org/x/crypto/ssh"
)

// P0-1: Empty / incomplete cmdline during live /proc probe must NEVER panic,
// and w.mgr.mu must always be released via defer on any scanOnce path.
func TestFix1_P0_1_EmptyCmdlineNoPanicAndWatcherLockSafety(t *testing.T) {
	// Direct classification with nil / empty cmdline for Node-hosted agents (Claude, Codex).
	for _, agent := range []string{"claude", "codex", "opencode", "devin", "agy"} {
		if got := classifyWrapperChildBody(agent, "/usr/bin/node", nil, "2.1.76"); got != wrapperBodyUnknown {
			t.Fatalf("P0-1: %s nil cmdline = %q, want unknown", agent, got)
		}
		if got := classifyWrapperChildBody(agent, "/usr/bin/node", []string{}, "0.118.0"); got != wrapperBodyUnknown {
			t.Fatalf("P0-1: %s empty cmdline = %q, want unknown", agent, got)
		}
		if got := classifyWrapperChildBody(agent, "/home/dev/.local/share/claude/versions/2.1.76", nil, "2.1.76"); got != wrapperBodyUnknown {
			t.Fatalf("P0-1: %s native exe with nil cmdline = %q, want unknown", agent, got)
		}
	}

	// Watcher scan receiving a live cprobe with "-" (empty cmdline) for /usr/bin/node
	// must NOT panic and must NOT leave w.mgr.mu locked.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.31.0.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "p01.sock")
	const tok = "c9p01011122223333"
	const bootID = "boot-p01"

	sess := &term.Session{ID: "tmux-p01", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "910", sock)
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
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "910:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 5100, paneStart: 20000, agent: "claude", title: "p01-claude",
		cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
		state: store.PendingStateBound, bootID: bootID, shellPID: 5100, shellStart: 20000,
	})
	us := "\x1f"
	paneLine := strings.Join([]string{sock, "910", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "5100", "/dev/pts/1", "node", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "p01-claude"}, us)
	wrapRaw := strings.Join([]string{
		fmt.Sprintf("v9\tchild\t%s\t5100\t20000\t%s\tclaude\t/usr/bin/claude\t/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js\t23212f75\t#!/usr/bin/env node\t%d\t20005\t2.1.76", tok, bootID, now.Unix()),
		fmt.Sprintf("v9\tcpid\t%s\t5101\t20010", tok),
		// Empty cmdline encoded as "-" (exact race when process exits between reading exe and cmdline).
		fmt.Sprintf("v9\tcprobe\t%s\t5101\t5100\t20010\t/usr/bin/node\t-\t20000\t%s\t2.1.76", tok, bootID),
	}, "\n") + "\n"
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix(), paneLine, wrapRaw)), nil
	}
	w.pendingLoaded = true
	w.scanOnce(context.Background())

	// Lock must be free (no deadlock).
	if !h.srv.tmuxWatch.mu.TryLock() {
		t.Fatalf("P0-1: w.mgr.mu remained locked after scanOnce!")
	}
	h.srv.tmuxWatch.mu.Unlock()

	rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if err != nil || len(rows) != 1 || rows[0].VerifiedKind != "" {
		t.Fatalf("P0-1: empty-cmdline probe must remain unverified, got %+v err=%v", rows, err)
	}
}

// P1-1 & P1-2: Joint E2E test exercising real HTTP POST /api/agents + real SSH exec
// + real isolated tmux + v9 wrapper + SQLite persistence + protocol channel security.
func TestFix1_P1_1_P1_2_JointHTTPLaunchWatcherSQLite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc required")
	}
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}

	home := t.TempDir()
	projDir := filepath.Join(home, "sample-project")
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmuxTmp := mkTestTmuxTmpDir(t)
	sockPath := filepath.Join(tmuxTmp, "joint.sock")
	t.Cleanup(func() {
		_ = exec.Command(realTmux, "-S", sockPath, "kill-server").Run()
		_ = os.RemoveAll(tmuxTmp)
	})
	cleanEnv := []string{
		"HOME=" + home,
		"PATH=" + binDir + ":/usr/local/bin:/usr/bin:/bin",
		"SHELL=/bin/sh",
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
	// Start isolated anchor session with clean env (never inheriting host PATH/SHELL!).
	anchorCmd := exec.Command(realTmux, "-S", sockPath, "-f", "/dev/null", "new-session", "-d", "-s", "anchor", "sleep", "60")
	anchorCmd.Env = cleanEnv
	if out, err := anchorCmd.CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux: %v\n%s", err, out)
	}

	// Build real fake SSH host environment with our isolated tmux wrapper:
	// keep interactive session attach (`new-session -A` without `-d` / `attach-session`)
	// alive on stdin while forwarding detached `new-session -d` / `list-panes` to real tmux.
	tmuxWrap := fmt.Sprintf("#!/bin/sh\nis_d=0\nis_attach=0\nfor a in \"$@\"; do\n  case \"$a\" in\n    -d) is_d=1 ;;\n    attach-session|new-session) is_attach=1 ;;\n  esac\ndone\nif [ \"$is_attach\" = 1 ] && [ \"$is_d\" = 0 ]; then\n  read x\n  exit 0\nfi\nexec %q -S %q \"$@\"\n", realTmux, sockPath)
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxWrap), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fast-exiting codex (exit 7 immediately -> Path Q fast exit, NOT launch_failed!).
	fastCodex := "#!/bin/sh\nexit 7\n"
	if err := os.WriteFile(filepath.Join(binDir, "codex"), []byte(fastCodex), 0o755); err != nil {
		t.Fatal(err)
	}
	// Do NOT install `devin` so `devin` hits real preflight `.launchfail` (command not found)!

	h, _ := newDiskHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sshSrv := h.sshServer(home)
	baseExec := testutil.ShellExec(home, func(cmd string) bool { return true }, cleanEnv...)
	sshSrv.HandleExec(baseExec)

	rHost := admin.do("POST", "/api/hosts", map[string]any{
		"name": "devbox", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hid := int64(rHost.json()["id"].(float64))

	// Create an open tmux session on that host to act as originating session for /api/agents.
	rSess := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hid,
		"open":    map[string]any{"kind": "tmux", "name": "anchor"},
	})
	mustStatus(t, rSess, http.StatusCreated, "create anchor session")
	sessID := rSess.json()["id"].(string)

	// Subtest 1 (P1-1): Path Q fast exit 7 -> HTTP 200 (exited=true, exit_unknown=true),
	// persisted non-abnormal seen record in SQLite, pending launch marked 'ended', NOT 422 start_failed!
	t.Run("fast_exit_7_path_q_http200_unknown_no_alert", func(t *testing.T) {
		r := admin.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"kind": "codex", "dir": projDir, "key": "fix1-fast-codex",
		})
		if r.Status != http.StatusOK {
			t.Fatalf("P1-1: Path Q fast exit 7 must return HTTP 200 (NOT 422 start_failed), got %d body=%s", r.Status, string(r.Body))
		}
		j := r.json()
		if j["exited"] != true || j["exit_unknown"] != true {
			t.Fatalf("P1-1: expected exited=true exit_unknown=true, got %+v", j)
		}
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		var found *store.ExitedAgent
		for i := range recs {
			if recs[i].Agent == "codex" {
				found = &recs[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("P1-1: expected persisted unknown exited record for fast-exit codex, got %+v", recs)
		}
		if found.ExitAbnormal || found.ExitCode != nil || !found.Seen || found.Source != "wrapper:path_q_unknown" {
			t.Fatalf("P1-1: fast exit 7 must be non-abnormal seen unknown exit, got %+v", *found)
		}
		// Pending launch must be ended (not returned by ListExitedPendingLaunches).
		pRows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(pRows) != 0 {
			t.Fatalf("P1-1: expected pending launch marked ended, got %+v err=%v", pRows, err)
		}
	})

	// Subtest 2 (P1-1): Real preflight .launchfail (missing devin binary) -> HTTP 422 start_failed,
	// AND persists abnormal unseen launch_failed record in SQLite so it stays in "Needs you"!
	t.Run("preflight_launchfail_http422_and_persists_needs_you", func(t *testing.T) {
		r := admin.do("POST", "/api/sessions/"+sessID+"/agents", map[string]any{
			"kind": "devin", "dir": projDir, "key": "fix1-missing-devin",
		})
		if r.Status != http.StatusUnprocessableEntity {
			t.Fatalf("P1-1: preflight launchfail must return HTTP 422, got %d body=%s", r.Status, string(r.Body))
		}
		j := r.json()
		extra, _ := j["extra"].(map[string]any)
		if extra == nil || extra["launch_failed"] != true {
			t.Fatalf("P1-1: expected extra.launch_failed=true in 422 response, got %+v", j)
		}
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		var found *store.ExitedAgent
		for i := range recs {
			if recs[i].Agent == "devin" {
				found = &recs[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("P1-1: expected persisted launch_failed record in SQLite for devin, got %+v", recs)
		}
		if !found.ExitAbnormal || found.Seen || found.FailKind != "launch_failed" || !strings.Contains(found.ExitReason, "devin") {
			t.Fatalf("P1-1: preflight launchfail must stay unseen abnormal in Needs you, got %+v", *found)
		}
	})

	// Subtest 3 (P1-2): Strict protocol channel parser rejects forged launchfail outside
	// sentinel, wrong token, missing created receipt, or duplicate outcome lines.
	t.Run("strict_proto_rejects_forged_lines_and_handles_unconfirmed", func(t *testing.T) {
		const tok = "c9012011122223333"
		createdLine := "created v9\tcreated\t" + tok + "\t%1\t500\t1000\tboot1\t900\t1700000000\t990\t1700000000\t/home/dev/.cache/corral/exits\n"
		// Forged launchfail (with valid production field order: reason, cmd, path) printed OUTSIDE sentinel must be ignored!
		forged := "v9\tlaunchfail\t" + tok + "\t500\t1000\tboot1\tnot_found\tcodex\tnot_found\t1700000000\n" +
			"---CORRAL-PROTO-BEGIN-" + tok + "---\n" +
			"outcome unconfirmed\n" +
			createdLine +
			"---CORRAL-PROTO-END-" + tok + "---\n"
		p, ok := parseTmuxWrapperProto(forged, tok)
		if !ok || p.Outcome != "unconfirmed" || p.LaunchFail != nil || p.Created == nil {
			t.Fatalf("P1-2: forged launchfail outside sentinel must be ignored, got ok=%v p=%+v", ok, p)
		}
		// Missing created receipt inside sentinel must be rejected!
		missingCreated := "---CORRAL-PROTO-BEGIN-" + tok + "---\noutcome unconfirmed\n---CORRAL-PROTO-END-" + tok + "---\n"
		if _, ok := parseTmuxWrapperProto(missingCreated, tok); ok {
			t.Fatalf("P1-2: sentinel missing created receipt must be rejected")
		}
		// Duplicate outcome lines inside sentinel must be rejected!
		dupOutcome := "---CORRAL-PROTO-BEGIN-" + tok + "---\noutcome unconfirmed\noutcome started\n" + createdLine + "---CORRAL-PROTO-END-" + tok + "---\n"
		if _, ok := parseTmuxWrapperProto(dupOutcome, tok); ok {
			t.Fatalf("P1-2: sentinel with duplicate outcome must be rejected")
		}
		// Wrong token inside sentinel must also be rejected!
		wrongTok := "---CORRAL-PROTO-BEGIN-c9000000000000000---\noutcome launchfail\ncreated v9\tcreated\tc9000000000000000\t%1\t500\t1000\tboot1\t900\t1700000000\t990\t1700000000\t/home/dev/.cache/corral/exits\nlaunchfail v9\tlaunchfail\tc9000000000000000\t500\t1000\tboot1\tnot_found\tcodex\tnot_found\t1700000000\n---CORRAL-PROTO-END-c9000000000000000---\n"
		if _, ok := parseTmuxWrapperProto(wrongTok, tok); ok {
			t.Fatalf("P1-2: sentinel with wrong token must not parse")
		}
	})
}

// P1-3: Binding requires .created + .claimed + matching token; Path R requires
// .child + .cpid + live shell starttime + host boot_id + childStart bounds;
// 500ms budget wraps strictly /proc/$pane_pid/stat and fails closed without clock.
func TestFix1_P1_3_BindingAndPathRIdentityVerification(t *testing.T) {
	const tok = "c9p13011122223333"
	created := &wrapperCreatedRecord{
		Token: tok, PaneID: "%1", PanePID: 5100, ShellStart: 20000, BootID: "boot-1",
	}
	claimed := &wrapperClaimedRecord{
		Token: tok, ShellPID: 5100, ShellStart: 20000,
	}
	if !wrapperBindingMatchesCreatedAndClaimed(tok, created, claimed) {
		t.Fatalf("valid created+claimed must match")
	}
	if wrapperBindingMatchesCreatedAndClaimed(tok, created, nil) {
		t.Fatalf("P1-3: .created without .claimed MUST NOT bind")
	}
	if wrapperBindingMatchesCreatedAndClaimed("c9other0000000000", created, claimed) {
		t.Fatalf("P1-3: mismatched expected token MUST NOT bind")
	}
	badClaimed := &wrapperClaimedRecord{Token: tok, ShellPID: 5100, ShellStart: 99999}
	if wrapperBindingMatchesCreatedAndClaimed(tok, created, badClaimed) {
		t.Fatalf("P1-3: mismatched shell_start between created and claimed MUST NOT bind")
	}

	// Path R childStart > exitRec.PostStart or mismatched exitRec.ChildStart must reject exit code.
	ex := &wrapperExitRecord{
		Token: tok, ShellPID: 5100, ShellStart: 20000, BootID: "boot-1",
		ChildPID: 5101, ChildStart: 20010, Code: 7, Survivors: "0", PostStart: 20050,
	}
	decBadStart := evaluateWrapperExit(5100, 20000, "boot-1", 5101, 20099, wrapperBodyNative, false, nil, ex)
	if decBadStart.ExitCode != nil || decBadStart.ExitAbnormal {
		t.Fatalf("P1-3: childStart > postStart must NOT adopt exit code, got %+v", decBadStart)
	}
	decGood := evaluateWrapperExit(5100, 20000, "boot-1", 5101, 20010, wrapperBodyNative, false, nil, ex)
	if decGood.ExitCode == nil || *decGood.ExitCode != 7 || !decGood.ExitAbnormal {
		t.Fatalf("P1-3: valid childStart <= postStart must adopt exit 7, got %+v", decGood)
	}

	// Verify watcher rejects Path R when .child is missing, or when ShellStart/BootID mismatch.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.31.3.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "p13.sock")
	sess := &term.Session{ID: "tmux-p13", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "913", sock)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})}},
	}
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "913:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 5100, paneStart: 20000, agent: "codex", title: "p13",
		cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
		state: store.PendingStateBound, bootID: "boot-1", shellPID: 5100, shellStart: 20000,
	})
	us := "\x1f"
	paneLine := strings.Join([]string{sock, "913", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "5100", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "p13"}, us)
	// Mismatched boot_id in cprobe -> must NOT verify Path R!
	wrapBadBoot := strings.Join([]string{
		fmt.Sprintf("v9\tchild\t%s\t5100\t20000\tboot-1\tcodex\t/home/dev/.local/bin/codex\t/home/dev/.local/bin/codex\t7f454c46\t-\t%d\t20005\t0.118.0", tok, now.Unix()),
		fmt.Sprintf("v9\tcpid\t%s\t5101\t20010", tok),
		fmt.Sprintf("v9\tcprobe\t%s\t5101\t5100\t20010\t/home/dev/.local/bin/codex\tcodex\t20000\tother-boot\t0.118.0", tok),
	}, "\n") + "\n"
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix(), paneLine, wrapBadBoot)), nil
	}
	w.pendingLoaded = true
	w.scanOnce(context.Background())
	rows, _ := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if len(rows) != 1 || rows[0].VerifiedKind != "" {
		t.Fatalf("P1-3: mismatched host boot_id must NOT verify Path R, got %+v", rows)
	}

	// Verify launch script places t0_ms AFTER tmux creation and fails closed when clock unavailable.
	script := agentTmuxCmdWithSocket("s-p13", "/home/dev/sample-project", "codex", "", agentStart{exitTok: tok}, "")
	idxNew := strings.Index(script, "new-session")
	idxT0 := strings.Index(script, "t0_ms=$(corral_now_ms)")
	idxStat := strings.Index(script, `corral_proc_start "$pane_pid"`)
	idxT1 := strings.Index(script, "t1_ms=$(corral_now_ms)")
	if idxNew < 0 || idxT0 < idxNew || idxStat < idxT0 || idxT1 < idxStat {
		t.Fatalf("P1-3: 500ms budget must bracket strictly corral_proc_start (new=%d t0=%d stat=%d t1=%d)", idxNew, idxT0, idxStat, idxT1)
	}
	if !strings.Contains(script, `[ "$t0_ms" -gt 0 ] && [ "$t1_ms" -ge "$t0_ms" ] && [ "$t0" -gt 0 ]`) {
		t.Fatalf("P1-3: missing clock-unavailable refusal guard in launch script")
	}
}

// P1-4: Strict whitelist directory boundaries, Node entrypoint-only parsing,
// required version range, and .child Magic/RealPath/Shebang cross-check.
func TestFix1_P1_4_WhitelistBoundariesAndMetaCrossCheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agent   string
		exe     string
		cmdline []string
		ver     string
		want    wrapperBodyClass
	}{
		{"tmp_opencode_rejected", "opencode", "/tmp/opencode", []string{"opencode"}, "0.9.0", wrapperBodyUnknown},
		{"codex_non_boundary_pkg_rejected", "codex", "/usr/bin/node", []string{"node", "/opt/@openai/codex-fake/bin/codex.js"}, "0.118.0", wrapperBodyUnknown},
		{"node_custom_script_with_cli_arg_rejected", "claude", "/usr/bin/node", []string{"node", "/tmp/mytool.js", "--ref", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "2.1.76", wrapperBodyUnknown},
		{"node_eval_flag_rejected", "claude", "/usr/bin/node", []string{"node", "-e", "console.log('/@anthropic-ai/claude-code/cli.js')"}, "2.1.76", wrapperBodyUnknown},
		{"claude_node_missing_version_rejected", "claude", "/usr/bin/node", []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "", wrapperBodyUnknown},
		{"claude_node_valid_version_accepted", "claude", "/usr/bin/node", []string{"node", "--no-warnings", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, "2.1.76", wrapperBodyNative},
		{"codex_npm_launcher_always_launcher", "codex", "/usr/bin/node", []string{"node", "/usr/lib/node_modules/@openai/codex/bin/codex.js"}, "0.118.0", wrapperBodyLauncher},
		{"codex_versioned_path_accepted", "codex", "/home/dev/.local/share/codex/versions/0.118.0/codex", []string{"codex"}, "", wrapperBodyNative},
		{"codex_out_of_range_version_rejected", "codex", "/home/dev/.local/bin/codex", []string{"codex"}, "9.0.0", wrapperBodyUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyWrapperChildBody(tc.agent, tc.exe, tc.cmdline, tc.ver); got != tc.want {
				t.Fatalf("classifyWrapperChildBody = %q, want %q", got, tc.want)
			}
		})
	}

	// Cross-check with .child metadata: ELF realpath mismatch MUST fail.
	probeELF := &wrapperChildLiveProbe{
		ExeReal: "/home/dev/.local/bin/codex",
		Cmdline: []string{"codex"},
	}
	metaMismatch := &wrapperChildMetaRecord{
		RealPath: "/home/dev/.local/bin/other-codex",
		Magic:    "7f454c46",
		Version:  "0.118.0",
	}
	if got := verifyWrapperChildBodyWithMeta("codex", probeELF, metaMismatch); got != wrapperBodyUnknown {
		t.Fatalf("P1-4: mismatched ELF realpath must return unknown, got %q", got)
	}
	metaMatch := &wrapperChildMetaRecord{
		RealPath: "/home/dev/.local/bin/codex",
		Magic:    "7f454c46",
		Version:  "0.118.0",
	}
	if got := verifyWrapperChildBodyWithMeta("codex", probeELF, metaMatch); got != wrapperBodyNative {
		t.Fatalf("P1-4: matching ELF realpath + version must return native, got %q", got)
	}

	// Shebang script with non-node shebang MUST fail even if exe is node.
	probeNode := &wrapperChildLiveProbe{
		ExeReal:    "/usr/bin/node",
		Cmdline:    []string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"},
		PkgVersion: "2.1.76",
	}
	metaBadShebang := &wrapperChildMetaRecord{
		RealPath: "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js",
		Magic:    "23212f62",
		Shebang:  "#!/bin/sh",
	}
	if got := verifyWrapperChildBodyWithMeta("claude", probeNode, metaBadShebang); got != wrapperBodyUnknown {
		t.Fatalf("P1-4: non-node shebang must return unknown, got %q", got)
	}
	metaGoodShebang := &wrapperChildMetaRecord{
		RealPath: "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js",
		Magic:    "23212f75",
		Shebang:  "#!/usr/bin/env node",
	}
	if got := verifyWrapperChildBodyWithMeta("claude", probeNode, metaGoodShebang); got != wrapperBodyNative {
		t.Fatalf("P1-4: matching node shebang + entry + version must return native, got %q", got)
	}
}

// P1-5: corral_scan_survivors MUST return "?" when /proc globbing/enumeration fails
// (e.g., under `set -f`), and accurately return "0" / "1" under normal enumeration.
func TestFix1_P1_5_SurvivorsEnumFailureReturnsQMark(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc required")
	}
	for _, shName := range []string{"/bin/sh", "bash"} {
		shPath, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(filepath.Base(shPath)+"_noglob_returns_qmark", func(t *testing.T) {
			// Under `set -f`, `/proc/[0-9]*/stat` is never expanded -> MUST return "?", NEVER "0"!
			script := wrapperScanSurvivorsSh + "\nset -f\ncorral_scan_survivors\nprintf '%s\\n' \"$surv\"\n"
			out, err := exec.Command(shPath, "-c", script).CombinedOutput()
			if err != nil {
				t.Fatalf("script error: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "?" {
				t.Fatalf("P1-5: corral_scan_survivors under set -f returned %q, want \"?\"", got)
			}
		})
		t.Run(filepath.Base(shPath)+"_clean_returns_0", func(t *testing.T) {
			cmd := exec.Command(shPath, "-c", wrapperScanSurvivorsSh+"\ncorral_scan_survivors\nprintf '%s\\n' \"$surv\"\n")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("script error: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "0" {
				t.Fatalf("P1-5: clean corral_scan_survivors returned %q, want \"0\"", got)
			}
		})
	}
}

// P1-6: User remain-on-exit pane_dead_status must NEVER be adopted as an explicit
// agent exit code, and onSessionBeforeClose must parse tmuxwrap= via evaluateWrapperExit
// while ignoring requested/empty-session pending launches.
func TestFix1_P1_6_RemainOnExitAndSessionBeforeCloseV9(t *testing.T) {
	// Part A: applyScanFull with user remain-on-exit pane_dead_status=7 -> inferred unknown, NOT explicit!
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	now := exitedTestNow()
	paneLive := tmuxPaneRecord{
		SocketPath: "/tmp/s.sock", ServerPID: "700", ServerStart: "1700000000",
		SessionID: "$1", SessionName: "dev", WindowID: "@1", WindowIndex: 0, WindowName: "main",
		WindowActive: true, PaneID: "%1", PaneIndex: 0, PanePID: 1001, PaneTTY: "/dev/pts/1",
		CurrentCmd: "sh", PaneActive: true, PaneDead: false,
	}
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("700", "%1"): {agent: "codex", pid: 1002, start: 500, fg: true, fgKnown: true, procStatus: "busy"},
	}
	tr.applyScanFull("dev", "$1", "700", "/tmp/s.sock", []tmuxPaneRecord{paneLive}, matched, nil, now.Unix(), now, nil, nil, nil, nil)

	code7 := 7
	paneDead := paneLive
	paneDead.PaneDead = true
	paneDead.DeadStatus = &code7
	res := tr.applyScanFull("dev", "$1", "700", "/tmp/s.sock", []tmuxPaneRecord{paneDead}, nil, nil, now.Unix()+1, now.Add(time.Second), nil, nil, nil, nil)
	if len(res.exitedPersists) != 1 {
		t.Fatalf("expected 1 dead_pane inferred persist, got %+v", res.exitedPersists)
	}
	ex := res.exitedPersists[0]
	if ex.exitCode != nil || ex.exitAbnormal || ex.confidence >= exitConfExplicit {
		t.Fatalf("P1-6: remain-on-exit pane_dead_status=7 MUST NOT be adopted as explicit abnormal exit, got code=%v abn=%v conf=%d", ex.exitCode, ex.exitAbnormal, ex.confidence)
	}

	// Part B: onSessionBeforeClose parses tmuxwrap= (Path R exit 7), ignores requested & empty-sessionID launches,
	// and never adopts remain-on-exit pane_dead_status=7.
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.31.6.1")
	const tokBound = "c9p16b11122223333"
	const tokReq = "c9p16r11122223333"
	const tokEmptySID = "c9p16e11122223333"
	const bootID = "boot-p16"

	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "916:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 6100, paneStart: 20000, agent: "codex", title: "bound-codex",
		cwd: "/home/dev/sample-project", exitTok: tokBound, launchedAt: now.UnixMilli(),
		state: store.PendingStateBound, bootID: bootID, shellPID: 6100, shellStart: 20000,
		childPID: 6101, childStart: 20010, verifiedKind: string(wrapperBodyNative),
	})
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, muxSession: "dev", sessionID: "$1",
		agent: "claude", title: "req-only", cwd: "/home/dev/sample-project", exitTok: tokReq,
		launchedAt: now.UnixMilli(), state: store.PendingStateRequested,
	})
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "916:1700000000", muxSession: "other", sessionID: "",
		paneID: "%9", panePID: 6900, paneStart: 20000, agent: "devin", title: "empty-sid",
		cwd: "/home/dev/sample-project", exitTok: tokEmptySID, launchedAt: now.UnixMilli(),
		state: store.PendingStateBound, bootID: bootID, shellPID: 6900, shellStart: 20000,
	})

	home := t.TempDir()
	sshSrv := h.sshServer(home)
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "tmuxlive_ok=1") {
				wrapOut := fmt.Sprintf("v9\texit\t%s\t6100\t20000\t%s\t6101\t7\t0\t%d\t20050\t20010\n", tokBound, bootID, now.Unix()+2)
				payload := fmt.Sprintf("tmuxlive_ok=1\x00tmuxwrap=%s\x00", wrapOut)
				_, _ = ch.Write([]byte(payload))
			}
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	cli, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer cli.Close()

	sess := &term.Session{ID: "tmux-p16", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "916", "/tmp/p16.sock")

	h.srv.onSessionBeforeClose(sess, term.StateExited, cli)

	recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
	if len(recs) != 1 || recs[0].Agent != "codex" || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || !recs[0].ExitAbnormal {
		t.Fatalf("P1-6: onSessionBeforeClose must adopt bound Path R exit 7 and ignore requested/empty-sid launches, got %+v", recs)
	}
	// tokBound must now be ended; tokReq and tokEmptySID must remain untouched.
	pRows, _ := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	for _, r := range pRows {
		if r.ExitTok == tokBound {
			t.Fatalf("P1-6: consumed tokBound should be ended, still listed: %+v", r)
		}
	}
}

// P1-7: When wrapper shell exits early while bound child agent is still alive,
// tracker MUST NOT emit premature exited record across normal scan or list-panes failure,
// and invalidated=1 must be persisted (and retried on transient DB errors).
func TestFix1_P1_7_WrapperEarlyExitChildAliveNoPrematureExit(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.31.7.1")
	now := exitedTestNow()
	sock := filepath.Join(t.TempDir(), "p17.sock")
	const tok = "c9p17011122223333"
	const bootID = "boot-p17"

	sess := &term.Session{ID: "tmux-p17", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
	sess.SetTmuxIdentity("$1", "917", sock)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	tr.ownerID, tr.hostID, tr.srv = uid, hid, h.srv
	// Pre-populate live tracker pane so disappearance would normally emit an inferred exit!
	tr.primed = true
	tr.sessionID = "$1"
	tr.serverPID = "917"
	tr.serverStart = "1700000000"
	tr.socketPath = sock
	tr.panes["%1"] = &tmuxPaneState{
		agent: "codex", pid: 7101, start: 20010, panePID: 7100, serverPID: "917", serverStart: "1700000000",
		status: herdr.StatusWorking, exitTok: tok, instanceID: "inst-p17", lastWindow: "main",
	}

	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, tracker: tr, removed: make(chan struct{})}},
	}
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "917:1700000000", muxSession: "dev", sessionID: "$1",
		paneID: "%1", panePID: 7100, paneStart: 20000, agent: "codex", title: "p17-codex",
		cwd: "/home/dev/sample-project", exitTok: tok, instanceID: "inst-p17", launchedAt: now.UnixMilli(),
		state: store.PendingStateBound, bootID: bootID, shellPID: 7100, shellStart: 20000,
		childPID: 7101, childStart: 20010, verifiedKind: string(wrapperBodyNative),
	})

	us := "\x1f"
	anchor := strings.Join([]string{sock, "917", "$1", "dev", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
	// Wrapper pane %1 is GONE, .exit already written, BUT child PID 7101 (start 20010) is STILL ALIVE!
	wrapAliveChild := strings.Join([]string{
		fmt.Sprintf("v9\tcprobe\t%s\t7101\t1\t20010\t/home/dev/.local/bin/codex\tcodex\t0\t%s\t0.118.0", tok, bootID),
		fmt.Sprintf("v9\texit\t%s\t7100\t20000\t%s\t7101\t7\t0\t%d\t20020\t20010", tok, bootID, now.Unix()+1),
	}, "\n") + "\n"

	scanMode := 0
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		scanMode++
		if scanMode == 1 {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+1, anchor, wrapAliveChild)), nil
		}
		// Scan 2: list-panes failed (tmux server exited), yet child 7101 is STILL alive!
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_err=failed\x00tmuxwrap=%s\x00", now.Unix()+2, wrapAliveChild)), nil
	}
	w.pendingLoaded = true
	w.scanOnce(context.Background())

	// Neither tracker nor central exitedAgents may have recorded an exit while child lives!
	if len(h.srv.exitedAgents.listForOwner(context.Background(), uid)) != 0 {
		t.Fatalf("P1-7: premature exit recorded while bound child was still alive!")
	}
	if tr.panes["%1"] == nil {
		t.Fatalf("P1-7: tracker prematurely deleted pane %%1 while bound child was still alive!")
	}
	rows, _ := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if len(rows) != 1 || !rows[0].Invalidated {
		t.Fatalf("P1-7: expected invalidated=true persisted, got %+v", rows)
	}

	// Scan 2 (list-panes failed): child still alive -> STILL no premature exit!
	w.scanOnce(context.Background())
	if len(h.srv.exitedAgents.listForOwner(context.Background(), uid)) != 0 {
		t.Fatalf("P1-7: list-panes failed branch recorded premature exit while child was still alive!")
	}
}

// P1-8: Multi-server isolation with colliding server PID + different start times +
// same %1 pane_id, cross-host expiry isolation, and child-PID dedup isolation.
func TestFix1_P1_8_MultiServerSamePIDAndHostIsolation(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hidA := mustCreateTestHost(t, me, "devbox-a", "10.31.8.1")
	hidB := mustCreateTestHost(t, me, "devbox-b", "10.31.8.2")
	now := exitedTestNow()
	old25hMs := now.Add(-25 * time.Hour).UnixMilli()
	sockA := filepath.Join(t.TempDir(), "srvA.sock")

	// Two tmux servers on host A with the SAME PID 980, DIFFERENT start times, SAME pane %1!
	for _, r := range []store.ExitedPendingLaunch{
		{
			ExitTok: "c9p18a11122223333", OwnerID: uid, HostID: hidA, ServerKey: "980:1700000000",
			MuxSession: "devA", SessionID: "$1", PaneID: "%1", PanePID: 981, PaneStart: 1000,
			ShellPID: 981, ShellStart: 1000, Agent: "codex", Title: "srvA", Cwd: "/home/dev/sample-project",
			LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true, State: store.PendingStateBound,
		},
		{
			ExitTok: "c9p18b11122223333", OwnerID: uid, HostID: hidA, ServerKey: "980:1700009999",
			MuxSession: "devB", SessionID: "$1", PaneID: "%1", PanePID: 991, PaneStart: 2000,
			ShellPID: 991, ShellStart: 2000, ChildPID: 992, ChildStart: 2010,
			Agent: "codex", Title: "srvB", Cwd: "/home/dev/sample-project",
			LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true, State: store.PendingStateBound,
		},
		// Expired pending launch on Host B: watcher for Host A MUST NOT touch or queue deletes for it!
		{
			ExitTok: "c9p18h11122223333", OwnerID: uid, HostID: hidB, ServerKey: "777:1700000000",
			MuxSession: "devH", SessionID: "$1", PaneID: "%1", PanePID: 778, PaneStart: 1000,
			ShellPID: 778, ShellStart: 1000, Agent: "codex", Title: "hostB", Cwd: "/home/dev/sample-project",
			LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: false, State: store.PendingStateBound,
		},
	} {
		if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	// Preload host B's token into memory too so host A's scan iterates over it.
	h.srv.tmuxWatch.loadPendingLaunchesFromStore(context.Background(), uid, hidB)
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hidB, serverKey: "777:1700000000", muxSession: "devH", sessionID: "$1",
		paneID: "%1", panePID: 778, paneStart: 1000, agent: "codex", title: "hostB-live",
		cwd: "/home/dev/sample-project", exitTok: "c9p18h22233334444",
		launchedAt: old25hMs, lastSeenAt: old25hMs, state: store.PendingStateBound,
	})

	sessA := &term.Session{ID: "tmux-p18-A", OwnerID: uid, HostID: hidA, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "devbox-a"}
	sessA.SetTmuxIdentity("$0", "980", sockA)
	trA := newTmuxSessionTracker()
	trA.exitedAgentsEnabled = true
	trA.ownerID, trA.hostID, trA.srv = uid, hidA, h.srv
	wA := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: hidA, hostConfig: "devbox-a"},
		sessions: map[string]*tmuxWatchedSession{sessA.ID: {sess: sessA, tracker: trA, removed: make(chan struct{})}},
	}
	us := "\x1f"
	// Scan ONLY server 980:1700000000 (with anchor %0); server 980:1700009999 was NOT scanned!
	anchorA := strings.Join([]string{sockA, "980", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox-a", "1700000000", "sh"}, us)
	// Child 992 of server 980:1700009999 is still alive; scanning 980:1700000000 must NOT invalidate it!
	wrapB := "v9\tcprobe\tc9p18b11122223333\t992\t991\t2010\t/home/dev/.local/bin/codex\tcodex\t2000\tbootB\t0.118.0\n"
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
		return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix(), anchorA, wrapB)), nil
	}
	wA.scanOnce(context.Background())

	// 1. Server 980:1700000000's gone row expired, while 980:1700009999 MUST keep NeedsProbe=true AND Invalidated=false!
	rowsA, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hidA)
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsA) != 1 || rowsA[0].ExitTok != "c9p18b11122223333" || !rowsA[0].NeedsProbe || rowsA[0].Invalidated {
		t.Fatalf("P1-8: same-PID different-start server violated: got %+v", rowsA)
	}
	// 2. Host B's expired pending launch MUST NOT have been ended by Host A's watcher!
	rowsB, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hidB)
	if err != nil {
		t.Fatal(err)
	}
	foundHostB := false
	for _, r := range rowsB {
		if r.ExitTok == "c9p18h22233334444" {
			foundHostB = true
		}
	}
	if !foundHostB {
		t.Fatalf("P1-8: Host A watcher expired Host B's pending launch! rowsB=%+v", rowsB)
	}
	// 3. tmuxPendingMatchesIdentity rejects different child PID on the same pane!
	if tmuxPendingMatchesIdentity(
		tmuxPendingIdentity{ServerKey: "980:1700000000", PaneID: "%1", PanePID: 981, PaneStart: 1000, ChildPID: 1111, ChildStart: 1050},
		tmuxRecordIdentity{ServerKey: "980:1700000000", PaneID: "%1", PanePID: 981, PaneStart: 1000, ProcPID: 2222, ProcStart: 1090},
	) {
		t.Fatalf("P1-8: tmuxPendingMatchesIdentity must reject mismatched child PID on same pane")
	}
}

// P1-9: Cache dir safety (never chmod 700 on symlink / unsafe dir) +
// saved cache_dir read/delete + 7-day cleanup preserves active >7d-old token files.
func TestFix1_P1_9_CacheDirSafetyAndActiveTokenRetention(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux required")
	}
	t.Run("symlink_cache_dir_rejected_without_chmod", func(t *testing.T) {
		tmp := t.TempDir()
		target := filepath.Join(tmp, "victim")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o755); err != nil {
			t.Fatal(err)
		}
		xdg := filepath.Join(tmp, "xdg")
		if err := os.MkdirAll(filepath.Join(xdg, "corral"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Plant symlink at $XDG_CACHE_HOME/corral/exits -> victim (0755).
		if err := os.Symlink(target, filepath.Join(xdg, "corral", "exits")); err != nil {
			t.Fatal(err)
		}
		// Run exact cache-dir verification snippet from launch script.
		script := wrapperDirVerifySh + `
cdir="${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits"
if [ -e "$cdir" ] || [ -L "$cdir" ]; then
  if ! corral_dir_safe "$cdir"; then cdir="-"; fi
else
  ( umask 077; mkdir -p "$cdir" ) 2>/dev/null || cdir="-"
  if [ "$cdir" != "-" ] && ! corral_dir_safe "$cdir"; then cdir="-"; fi
fi
printf '%s\n' "$cdir"
`
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"HOME=" + tmp, "XDG_CACHE_HOME=" + xdg, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script failed: %v\n%s", err, out)
		}
		if strings.TrimSpace(string(out)) != "-" {
			t.Fatalf("P1-9: symlink cache dir MUST be rejected as '-', got %q", string(out))
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("P1-9: symlink target permissions were modified! got %#o, want 0755", info.Mode().Perm())
		}
	})

	t.Run("saved_cache_dir_and_7day_prune_keeps_active_tokens", func(t *testing.T) {
		tmp := t.TempDir()
		oldCache := filepath.Join(tmp, "saved-cache", "corral", "exits")
		newCache := filepath.Join(tmp, "new-cache", "corral", "exits")
		if err := os.MkdirAll(oldCache, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(newCache, 0o700); err != nil {
			t.Fatal(err)
		}
		const activeTok = "c9019a11122223333"
		const orphanTok = "c9019b11122223333"
		const delTok = "c9019d11122223333"

		// Write an 8-day-old active token in oldCache + an 8-day-old orphan in newCache + a delete token in oldCache.
		activeCPID := filepath.Join(oldCache, activeTok+".cpid")
		orphanFile := filepath.Join(newCache, orphanTok+".exit")
		delFile := filepath.Join(oldCache, delTok+".exit")
		for _, f := range []struct {
			p, body string
		}{
			{activeCPID, "4242\n"},
			{orphanFile, "v9\texit\t" + orphanTok + "\t1\t2\tb\t3\t0\t0\t1\n"},
			{delFile, "v9\texit\t" + delTok + "\t1\t2\tb\t3\t0\t0\t1\n"},
		} {
			if err := os.WriteFile(f.p, []byte(f.body), 0o600); err != nil {
				t.Fatal(err)
			}
			oldTime := time.Now().Add(-8 * 24 * time.Hour)
			if err := os.Chtimes(f.p, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}

		// Also plant an 8-day-old active file in newCache to verify find skips activeKeepTokens!
		activeNewCPID := filepath.Join(newCache, activeTok+".cpid")
		if err := os.WriteFile(activeNewCPID, []byte("5252\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().Add(-8 * 24 * time.Hour)
		if err := os.Chtimes(activeNewCPID, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		sn := wrapperReadAndProbeTokenSpecsSnippet(
			[]wrapperTokenSpec{{Token: activeTok, CacheDir: oldCache}},
			[]wrapperTokenSpec{{Token: delTok, CacheDir: oldCache}},
			[]string{activeTok},
		)
		cmd := exec.Command("/bin/sh", "-c", sn)
		// Environment now points XDG_CACHE_HOME to new-cache (different from saved oldCache!).
		cmd.Env = []string{"HOME=" + tmp, "XDG_CACHE_HOME=" + filepath.Join(tmp, "new-cache"), "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("snippet failed: %v\n%s", err, out)
		}
		loc := parseConvoLocate(string(out))
		if wb := loc.tmuxWraps[activeTok]; wb == nil || wb.ChildPID != 4242 {
			t.Fatalf("P1-9: expected activeTok read from saved oldCache (cpid=4242), got %+v out=%q", wb, string(out))
		}
		if _, err := os.Stat(delFile); !os.IsNotExist(err) {
			t.Fatalf("P1-9: expected delTok deleted from saved oldCache")
		}
		if _, err := os.Stat(orphanFile); !os.IsNotExist(err) {
			t.Fatalf("P1-9: expected 8-day-old orphan file pruned")
		}
		if _, err := os.Stat(activeNewCPID); err != nil {
			t.Fatalf("P1-9: 8-day-old active token file MUST NOT be pruned! err=%v", err)
		}
	})
}

// P1-10: SQLite UPSERT keeps identity fields monotonic (stale requested UPSERT
// cannot overwrite bound shell/child/boot/verified identity), and ended state
// prevents late UPSERT from resurrecting rows or clearing invalidated.
func TestFix1_P1_10_SQLiteMonotonicIdentityAndEndedTombstone(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "devbox", "10.31.10.1")
	nowMs := exitedTestNow().UnixMilli()
	const tok = "c9p10011122223333"

	// 1. Write bound + verified + invalidated row.
	orig := store.ExitedPendingLaunch{
		ExitTok: tok, OwnerID: uid, HostID: hid, ServerKey: "910:1700000000",
		MuxSession: "dev", SessionID: "$1", PaneID: "%1", PanePID: 5100, PaneStart: 20000,
		Agent: "codex", Title: "p10", Cwd: "/home/dev/sample-project", InstanceID: "inst-good",
		LaunchedAt: nowMs, LastSeenAt: nowMs, State: store.PendingStateBound,
		CacheDir: "/home/dev/.cache/corral/exits", BootID: "boot-good",
		ShellPID: 5100, ShellStart: 20000, ChildPID: 5101, ChildStart: 20010,
		VerifiedKind: string(wrapperBodyNative), Invalidated: true,
	}
	if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), orig); err != nil {
		t.Fatal(err)
	}

	// 2. Late stale UPSERT with requested state, bogus identity, and invalidated=false.
	stale := store.ExitedPendingLaunch{
		ExitTok: tok, OwnerID: uid, HostID: hid, ServerKey: "999:9999999",
		MuxSession: "stale", SessionID: "$9", PaneID: "%9", PanePID: 9999, PaneStart: 99999,
		Agent: "codex", Title: "p10", Cwd: "/home/dev/sample-project", InstanceID: "inst-bad",
		LaunchedAt: nowMs, LastSeenAt: nowMs, State: store.PendingStateRequested,
		CacheDir: "/tmp/bad", BootID: "boot-bad",
		ShellPID: 9999, ShellStart: 99999, ChildPID: 8888, ChildStart: 88888,
		VerifiedKind: string(wrapperBodyUnknown), Invalidated: false,
	}
	if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), stale); err != nil {
		t.Fatal(err)
	}

	rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 row, got %+v err=%v", rows, err)
	}
	got := rows[0]
	if got.State != store.PendingStateBound || !got.Invalidated ||
		got.ShellPID != 5100 || got.ShellStart != 20000 ||
		got.ChildPID != 5101 || got.ChildStart != 20010 ||
		got.BootID != "boot-good" || got.InstanceID != "inst-good" ||
		got.VerifiedKind != string(wrapperBodyNative) {
		t.Fatalf("P1-10: stale UPSERT corrupted monotonic identity fields: %+v", got)
	}

	// 3. Transition to terminal 'ended', then attempt late UPSERT -> MUST NOT resurrect!
	if err := h.srv.store.MarkExitedPendingLaunchEnded(context.Background(), tok, nowMs+1000); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	rowsAfter, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsAfter) != 0 {
		t.Fatalf("P1-10: late UPSERT resurrected ended pending launch! got %+v", rowsAfter)
	}
}

// P1-12, N1, N4:
//   - P1-12: tmuxPaneEnvironScript reads verified agent child's environ under wrapper sh;
//     applyScanFull clears focusedAgent on transient /proc miss and non-fg process.
//   - N1: tmuxCopyCodexSh uses 1-level scan when Flag-OFF and 4-level BFS when Flag-ON.
//   - N4: corral_resolve_external does not expand globs in $PATH.
func TestFix1_P1_12_N1_N4_PaneEnvFocusedAgentCodexBFSAndPathGlob(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc required")
	}

	t.Run("P1_12_pane_env_reads_child_under_wrapper_sh", func(t *testing.T) {
		realTmux, err := exec.LookPath("tmux")
		if err != nil {
			t.Skip("tmux not installed")
		}
		tmp := t.TempDir()
		tmuxTmp := mkTestTmuxTmpDir(t)
		sockPath := filepath.Join(tmuxTmp, "env.sock")
		t.Cleanup(func() {
			_ = exec.Command(realTmux, "-S", sockPath, "kill-server").Run()
			_ = os.RemoveAll(tmuxTmp)
		})
		// Build a tiny native binary (sleep copy) so comm is "fakeagent" (not a plain shell).
		sleepBin, err := exec.LookPath("sleep")
		if err != nil {
			t.Skip("sleep not found")
		}
		fakeAgent := filepath.Join(tmp, "fakeagent")
		sb, err := os.ReadFile(sleepBin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fakeAgent, sb, 0o755); err != nil {
			t.Fatal(err)
		}
		// Start a tmux pane whose root process is non-interactive `sh` (like our v9 wrapper),
		// spawning `fakeagent` with CODEX_HOME set ONLY on the child!
		wrapperCmd := fmt.Sprintf("CODEX_HOME=/home/dev/child-codex-home %q 30; true", fakeAgent)
		startCmd := exec.Command(realTmux, "-S", sockPath, "-f", "/dev/null", "new-session", "-d", "-s", "envtest", "/bin/sh", "-c", wrapperCmd)
		startCmd.Env = []string{"HOME=" + tmp, "PATH=/usr/local/bin:/usr/bin:/bin"}
		if out, err := startCmd.CombinedOutput(); err != nil {
			t.Fatalf("new-session: %v\n%s", err, out)
		}
		// Poll until fakeagent child appears in /proc under pane_pid.
		paneIDOut, err := exec.Command(realTmux, "-S", sockPath, "display-message", "-p", "-t", "=envtest:", "#{pane_id} #{session_id}").CombinedOutput()
		if err != nil {
			t.Fatalf("display-message: %v\n%s", err, paneIDOut)
		}
		fields := strings.Fields(string(paneIDOut))
		paneID, sessID := fields[0], fields[1]

		// Flag ON (descendWrapper=true): descends under wrapper sh to read child fakeagent's CODEX_HOME.
		cmdStr := tmuxPaneEnvironCommandWithSocketAndWrapper("envtest", sessID, paneID, sockPath, true)
		// Flag OFF (descendWrapper=false): stays on wrapper sh (baseline b2267e81 behavior, N1).
		offOut, _ := exec.Command("/bin/sh", "-c", tmuxPaneEnvironCommandWithSocket("envtest", sessID, paneID, sockPath)).CombinedOutput()
		_, _, offProc, _, offReason, _ := parseEnvExecOutput(offOut)
		if offReason != "" || offProc == "fakeagent" {
			t.Fatalf("N1: Flag-OFF pane_env must NOT descend into wrapper child, got proc=%q reason=%q", offProc, offReason)
		}
		var gotVars []rawEnvVar
		var gotProc string
		var lastReason string
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			runEnv := exec.Command("/bin/sh", "-c", cmdStr)
			runEnv.Env = []string{"HOME=" + tmp, "PATH=/usr/local/bin:/usr/bin:/bin"}
			out, _ := runEnv.CombinedOutput()
			_, _, procName, vars, reason, _ := parseEnvExecOutput(out)
			lastReason = fmt.Sprintf("proc=%q reason=%q nvars=%d", procName, reason, len(vars))
			if reason == "" && procName == "fakeagent" {
				gotVars = vars
				gotProc = procName
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if gotProc != "fakeagent" {
			t.Fatalf("P1-12: expected tmuxPaneEnvironScript to descend to child 'fakeagent' under wrapper sh, got %q (%s)", gotProc, lastReason)
		}
		foundCodexHome := false
		for _, v := range gotVars {
			if v.Name == "CODEX_HOME" && v.Value == "/home/dev/child-codex-home" {
				foundCodexHome = true
				break
			}
		}
		if !foundCodexHome {
			t.Fatalf("P1-12: expected child CODEX_HOME=/home/dev/child-codex-home, got %+v", gotVars)
		}
	})

	t.Run("P1_12_focusedAgent_cleared_on_proc_miss_and_background_proc", func(t *testing.T) {
		tr := newTmuxSessionTracker()
		tr.exitedAgentsEnabled = true
		now := exitedTestNow()
		pane := tmuxPaneRecord{
			SocketPath: "/tmp/s.sock", ServerPID: "700", ServerStart: "1700000000",
			SessionID: "$1", SessionName: "dev", WindowID: "@1", WindowIndex: 0, WindowName: "main",
			WindowActive: true, PaneID: "%1", PaneIndex: 0, PanePID: 1001, PaneTTY: "/dev/pts/1",
			CurrentCmd: "sh", PaneActive: true, PaneDead: false,
		}
		// 1. Live foreground agent (fg=true, fgKnown=true) -> focusedAgent = "claude".
		res1 := tr.applyScanFull("dev", "$1", "700", "/tmp/s.sock", []tmuxPaneRecord{pane}, map[string]*convoProc{
			tmuxPaneMatchKey("700", "%1"): {agent: "claude", pid: 1002, start: 500, fg: true, fgKnown: true, procStatus: "idle"},
		}, nil, now.Unix(), now, nil, nil, nil, nil)
		if res1.summary.FocusedAgent != "claude" {
			t.Fatalf("expected focusedAgent=claude when fg=true, got %q", res1.summary.FocusedAgent)
		}
		// 2. Backgrounded agent (fg=false, fgKnown=true) -> focusedAgent MUST be ""!
		res2 := tr.applyScanFull("dev", "$1", "700", "/tmp/s.sock", []tmuxPaneRecord{pane}, map[string]*convoProc{
			tmuxPaneMatchKey("700", "%1"): {agent: "claude", pid: 1002, start: 500, fg: false, fgKnown: true, procStatus: "idle"},
		}, nil, now.Unix()+1, now.Add(time.Second), nil, nil, nil, nil)
		if res2.summary.FocusedAgent != "" {
			t.Fatalf("P1-12: backgrounded agent (fg=false) MUST NOT set focusedAgent, got %q", res2.summary.FocusedAgent)
		}
		// 3. Transient /proc miss while bound wrapper alive -> focusedAgent MUST be ""!
		tr.boundWrapperAlive = map[string]bool{tmuxPaneMatchKey("700", "%1"): true}
		res3 := tr.applyScanFull("dev", "$1", "700", "/tmp/s.sock", []tmuxPaneRecord{pane}, nil, nil, now.Unix()+2, now.Add(2*time.Second), nil, nil, nil, nil)
		if res3.summary.FocusedAgent != "" {
			t.Fatalf("P1-12: transient /proc miss MUST NOT carry forward stale focusedAgent, got %q", res3.summary.FocusedAgent)
		}
	})

	t.Run("N1_tmuxCopyCodexSh_flag_off_1level_vs_flag_on_4level", func(t *testing.T) {
		shBin, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("no sh")
		}
		tmp := t.TempDir()
		codex := filepath.Join(tmp, "codex")
		b, err := os.ReadFile(shBin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codex, b, 0o755); err != nil {
			t.Fatal(err)
		}
		const id = "01a1e301-0b3e-7b40-8617-af7d350a7eb7"
		// 2-level tree: outer sh -> inner sh -> codex (mirrors v9 wrapper!).
		outer := exec.Command(shBin, "-c", `sh -c '"$0" -c "sleep 10" fork `+id+`' "$0"`, codex)
		if err := outer.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = outer.Process.Kill()
			_, _ = outer.Process.Wait()
		})
		pp := strconv.Itoa(outer.Process.Pid)
		// Poll until Flag-ON 4-level BFS finds the codex grandchild!
		var onOut string
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			o, err := exec.Command(shBin, "-c", tmuxCopyCodexSh(pp, true)).Output()
			if err == nil && len(strings.Fields(string(o))) == 3 {
				onOut = strings.TrimSpace(string(o))
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		if f := strings.Fields(onOut); len(f) != 3 || f[2] != id {
			t.Fatalf("N1: Flag-ON 4-level BFS must find grandchild codex, got %q", onOut)
		}
		// Flag-OFF 1-level scan MUST NOT descend past direct children (parity with baseline)!
		offOut, offErr := exec.Command(shBin, "-c", tmuxCopyCodexSh(pp, false)).Output()
		if offErr == nil || strings.TrimSpace(string(offOut)) != "" {
			t.Fatalf("N1: Flag-OFF 1-level scan must NOT find 2-level grandchild, got out=%q err=%v", string(offOut), offErr)
		}
	})

	t.Run("N4_path_glob_metacharacters_not_expanded", func(t *testing.T) {
		tmp := t.TempDir()
		globDir := filepath.Join(tmp, "match_a")
		if err := os.MkdirAll(globDir, 0o755); err != nil {
			t.Fatal(err)
		}
		decoy := filepath.Join(globDir, "myagent")
		if err := os.WriteFile(decoy, []byte("#!/bin/sh\necho decoy\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		// PATH contains literal glob pattern `tmp/match_*` — MUST NOT expand to `match_a`!
		script := wrapperResolveExternalSh + "\ncorral_resolve_external myagent\n[ -n \"$_res\" ] && printf '%s\\n' \"$_res\" || echo NOTFOUND\n"
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"PATH=" + filepath.Join(tmp, "match_*") + ":/usr/bin:/bin", "HOME=" + tmp}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script err: %v\n%s", err, out)
		}
		if got := strings.TrimSpace(string(out)); got != "NOTFOUND" {
			t.Fatalf("N4: glob in PATH expanded to %q, want NOTFOUND", got)
		}
	})
}

// Sanity check: JSON output of exitedRecordToHerdrAgent exposes exit_unknown_reason
// ONLY for unknown non-abnormal exits (N3) and omits it for explicit exits.
func TestFix1_N3_ExitUnknownReasonJSON(t *testing.T) {
	code7 := 7
	rAbn := store.ExitedAgent{Agent: "codex", ExitCode: &code7, ExitAbnormal: true, FailKind: "exit_code:7", Source: "wrapper:path_r"}
	bAbn, _ := json.Marshal(exitedRecordToHerdrAgent(rAbn))
	if strings.Contains(string(bAbn), "exit_unknown_reason") {
		t.Fatalf("explicit abnormal exit must NOT emit exit_unknown_reason: %s", bAbn)
	}
	rFast := store.ExitedAgent{Agent: "codex", ExitAbnormal: false, Source: "wrapper:path_q_unknown", ExitReason: "fast_exit"}
	bFast, _ := json.Marshal(exitedRecordToHerdrAgent(rFast))
	if !strings.Contains(string(bFast), `"exit_unknown_reason":"fast_exit"`) {
		t.Fatalf("Path Q unknown exit must emit exit_unknown_reason=fast_exit: %s", bFast)
	}
	rNpm := store.ExitedAgent{Agent: "codex", ExitAbnormal: false, Source: "wrapper:unknown", ExitReason: "npm_launcher"}
	bNpm, _ := json.Marshal(exitedRecordToHerdrAgent(rNpm))
	if !strings.Contains(string(bNpm), `"exit_unknown_reason":"npm_launcher"`) {
		t.Fatalf("npm launcher unknown exit must emit exit_unknown_reason=npm_launcher: %s", bNpm)
	}
}
