package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// pivot-v8 §2 / pivot-v9 §1: Lock the exact inner sh handoff script text so no
// extra logic can creep in between PID+starttime recording and exec "$@".
func TestWrapperV9_ChildScriptLocked(t *testing.T) {
	const want = `_t=$(set -f; IFS=' '; _s=$(tr '\n' ' ' < "/proc/$$/stat" 2>/dev/null) && case "$_s" in *') '*) set -- ${_s##*) }; shift 19 2>/dev/null && printf '%s' "$1" ;; esac); printf '%s\t%s\n' "$$" "${_t:-0}" > "$1" 2>/dev/null || true; shift; exec "$@"`
	if exitedWrapperChildScript != want {
		t.Fatalf("exitedWrapperChildScript drifted:\ngot:  %q\nwant: %q", exitedWrapperChildScript, want)
	}
	wrapper := buildExitedWrapperScript("")
	if !strings.Contains(wrapper, sshx.QuoteShell(want)) {
		t.Fatalf("buildExitedWrapperScript does not embed locked inner child script %q", want)
	}
	for _, forbidden := range []string{"remain-on-exit", "pane-died", "@corral_", "kill-pane", "set -m"} {
		if strings.Contains(wrapper, forbidden) {
			t.Fatalf("buildExitedWrapperScript must NOT contain %q", forbidden)
		}
	}
}

// pivot-v9 §2 + GPT Bash-as-sh warning:
//   - Missing command -> explicit .launchfail (not_found), inner sh NOT invoked.
//   - Non-executable file -> explicit .launchfail (not_executable + path), inner sh NOT invoked.
//   - Bash exported function (`BASH_FUNC_codex%%`) MUST NOT fool preflight when no
//     external binary exists, and MUST NOT hijack execution when a real binary exists.
func TestWrapperV9_PreflightAndBashExportedFunction(t *testing.T) {
	shells := []struct {
		name string
		bin  string
	}{
		{"posix_sh", "/bin/sh"},
	}
	if bashPath, err := exec.LookPath("bash"); err == nil {
		shells = append(shells, struct {
			name string
			bin  string
		}{"bash", bashPath})
	}

	runWrapper := func(t *testing.T, shellBin, exitsDir, tok string, extraEnv []string, args ...string) (string, error) {
		t.Helper()
		if err := os.MkdirAll(exitsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(exitsDir, tok+".ticket"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString("set -- ")
		sb.WriteString(quoteShellFixed(tok))
		sb.WriteByte(' ')
		sb.WriteString(quoteShellFixed(exitsDir))
		for _, a := range args {
			sb.WriteByte(' ')
			sb.WriteString(quoteShellFixed(a))
		}
		sb.WriteByte('\n')
		sb.WriteString(buildExitedWrapperScript(""))

		cmd := exec.Command(shellBin, "-c", sb.String())
		cmd.Env = extraEnv
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, sh := range shells {
		t.Run(sh.name, func(t *testing.T) {
			t.Run("missing_command_writes_launchfail_without_inner_sh", func(t *testing.T) {
				tmp := t.TempDir()
				exitsDir := filepath.Join(tmp, "exits")
				tok := "c9001111222233334"
				env := []string{
					"HOME=" + tmp,
					"PATH=/usr/bin:/bin",
					"BASH_FUNC_nonexistent_corral_agent%%=() { echo EXPORTED_FN_RAN; exit 99; }",
				}
				out, _ := runWrapper(t, sh.bin, exitsDir, tok, env, "nonexistent_corral_agent")
				if strings.Contains(out, "EXPORTED_FN_RAN") {
					t.Fatalf("Bash exported function was executed instead of failing preflight! out=%q", out)
				}
				lfBytes, err := os.ReadFile(filepath.Join(exitsDir, tok+".launchfail"))
				if err != nil {
					t.Fatalf("expected .launchfail file, got err=%v out=%q", err, out)
				}
				lf, ok := parseWrapperLaunchFailLine(string(lfBytes))
				if !ok || lf.Cmd != "nonexistent_corral_agent" || lf.Reason != "not_found" || lf.Path != "not_found" {
					t.Fatalf("unexpected .launchfail record: %+v raw=%q", lf, string(lfBytes))
				}
				if _, err := os.Stat(filepath.Join(exitsDir, tok+".cpid")); !os.IsNotExist(err) {
					t.Fatalf("inner sh must NOT run on preflight failure, found .cpid")
				}
				if _, err := os.Stat(filepath.Join(exitsDir, tok+".exit")); !os.IsNotExist(err) {
					t.Fatalf("preflight failure must NOT write .exit")
				}
				dec := evaluateWrapperExit(lf.ShellPID, lf.ShellStart, lf.BootID, 0, 0, "", false, &lf, nil)
				if !dec.Ready || !dec.ExitAbnormal || dec.FailKind != "launch_failed" || !strings.Contains(dec.ExitReason, "nonexistent_corral_agent") {
					t.Fatalf("unexpected evaluateWrapperExit for launchfail: %+v", dec)
				}
			})

			t.Run("non_executable_file_writes_launchfail_with_path", func(t *testing.T) {
				tmp := t.TempDir()
				exitsDir := filepath.Join(tmp, "exits")
				binDir := filepath.Join(tmp, "bin")
				if err := os.MkdirAll(binDir, 0o755); err != nil {
					t.Fatal(err)
				}
				nonExec := filepath.Join(binDir, "codex")
				if err := os.WriteFile(nonExec, []byte("#!/bin/sh\necho bad\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				tok := "c9002111222233334"
				env := []string{
					"HOME=" + tmp,
					"PATH=" + binDir + ":/usr/bin:/bin",
				}
				out, _ := runWrapper(t, sh.bin, exitsDir, tok, env, nonExec)
				lfBytes, err := os.ReadFile(filepath.Join(exitsDir, tok+".launchfail"))
				if err != nil {
					t.Fatalf("expected .launchfail for non-executable path, err=%v out=%q", err, out)
				}
				lf, ok := parseWrapperLaunchFailLine(string(lfBytes))
				if !ok || lf.Reason != "not_executable" || lf.Path != nonExec {
					t.Fatalf("unexpected .launchfail: %+v raw=%q", lf, string(lfBytes))
				}
				if _, err := os.Stat(filepath.Join(exitsDir, tok+".cpid")); !os.IsNotExist(err) {
					t.Fatalf("inner sh must NOT run on non-executable preflight failure")
				}
			})

			t.Run("bash_exported_function_cannot_hijack_real_external_binary", func(t *testing.T) {
				tmp := t.TempDir()
				exitsDir := filepath.Join(tmp, "exits")
				binDir := filepath.Join(tmp, "bin")
				if err := os.MkdirAll(binDir, 0o755); err != nil {
					t.Fatal(err)
				}
				marker := filepath.Join(tmp, "external-ran")
				realBin := filepath.Join(binDir, "myagent")
				if err := os.WriteFile(realBin, []byte(fmt.Sprintf("#!/bin/sh\necho ok > %s\nexit 0\n", quoteShellFixed(marker))), 0o755); err != nil {
					t.Fatal(err)
				}
				tok := "c9003111222233334"
				env := []string{
					"HOME=" + tmp,
					"PATH=" + binDir + ":/usr/bin:/bin",
					"BASH_FUNC_myagent%%=() { echo HIJACKED; exit 99; }",
				}
				out, err := runWrapper(t, sh.bin, exitsDir, tok, env, "myagent")
				if err != nil {
					t.Fatalf("expected real external binary to succeed, err=%v out=%q", err, out)
				}
				if strings.Contains(out, "HIJACKED") {
					t.Fatalf("exported Bash function hijacked real external binary! out=%q", out)
				}
				if _, statErr := os.Stat(marker); statErr != nil {
					t.Fatalf("expected external binary to run and touch marker: %v", statErr)
				}
				exBytes, err := os.ReadFile(filepath.Join(exitsDir, tok+".exit"))
				if err != nil {
					t.Fatalf("expected .exit file: %v", err)
				}
				exRec, ok := parseWrapperExitLine(string(exBytes))
				if !ok || exRec.Code != 0 || exRec.Survivors != "0" {
					t.Fatalf("unexpected .exit record: %+v raw=%q", exRec, string(exBytes))
				}
			})
		})
	}
}

// pivot-v9 §1, §2, §3 + GPT 126/127 matrix:
// Exhaustively tests Path R vs Path Q, 126/127 when scanned vs unscanned,
// preflight-passed-then-deleted, inner-sh SIGKILL/OOM(2), npm Codex launcher,
// custom shell wrapper, unverified version, survivors=1/?, and persisted invalidation.
func TestWrapperV9_PathRVsPathQAdoptionMatrix(t *testing.T) {
	const (
		shellPID   int64 = 5000
		shellStart int64 = 123456
		childPID   int64 = 5001
		bootID           = "boot-matrix-1"
		tok              = "c9004111222233334"
	)

	mkExit := func(code int, survivors string) *wrapperExitRecord {
		return &wrapperExitRecord{
			Token:      tok,
			Code:       code,
			Survivors:  survivors,
			ChildPID:   childPID,
			ChildStart: shellStart + 10,
			ShellPID:   shellPID,
			ShellStart: shellStart,
			BootID:     bootID,
			TS:         1700000000,
		}
	}

	t.Run("adoption_rules", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			verifiedKind wrapperBodyClass
			invalidated  bool
			exitRec      *wrapperExitRecord
			wantCode     *int
			wantAbnormal bool
			wantFailKind string
		}{
			{"path_r_native_exit0", wrapperBodyNative, false, mkExit(0, "0"), intPtr(0), false, ""},
			{"path_r_native_exit7", wrapperBodyNative, false, mkExit(7, "0"), intPtr(7), true, "exit_code:7"},
			{"path_r_native_sigkill_137", wrapperBodyNative, false, mkExit(137, "0"), intPtr(137), true, "exit_code:137"},
			// GPT explicit scenario: scanned native body exiting 126/127 -> adopts 126/127, NOT launch_failed!
			{"path_r_native_exit126_not_launch_failed", wrapperBodyNative, false, mkExit(126, "0"), intPtr(126), true, "exit_code:126"},
			{"path_r_native_exit127_not_launch_failed", wrapperBodyNative, false, mkExit(127, "0"), intPtr(127), true, "exit_code:127"},
			// Path Q (never observed in any live scan) -> ALWAYS unknown, NO alert!
			{"path_q_fast_exit0_unknown", "", false, mkExit(0, "0"), nil, false, "exit_unknown"},
			{"path_q_inner_sh_oom_exit2_unknown", "", false, mkExit(2, "0"), nil, false, "exit_unknown"},
			{"path_q_fast_exit7_unknown", "", false, mkExit(7, "0"), nil, false, "exit_unknown"},
			{"path_q_deleted_before_exec_126_unknown", "", false, mkExit(126, "0"), nil, false, "exit_unknown"},
			{"path_q_deleted_before_exec_127_unknown", "", false, mkExit(127, "0"), nil, false, "exit_unknown"},
			{"path_q_inner_sh_sigkill_137_unknown", "", false, mkExit(137, "0"), nil, false, "exit_unknown"},
			// Forwarding launcher (npm Codex) -> ALWAYS unknown, NO alert!
			{"launcher_npm_codex_exit0_unknown", wrapperBodyLauncher, false, mkExit(0, "0"), nil, false, "exit_unknown"},
			{"launcher_npm_codex_exit7_unknown", wrapperBodyLauncher, false, mkExit(7, "0"), nil, false, "exit_unknown"},
			{"launcher_npm_codex_sigkill_unknown", wrapperBodyLauncher, false, mkExit(137, "0"), nil, false, "exit_unknown"},
			// Unknown form / unverified version / custom script -> ALWAYS unknown, NO alert!
			{"unknown_body_exit7_unknown", wrapperBodyUnknown, false, mkExit(7, "0"), nil, false, "exit_unknown"},
			// Foreground group survivors != "0" -> ALWAYS unknown, NO alert!
			{"path_r_survivors_1_unknown", wrapperBodyNative, false, mkExit(7, "1"), nil, false, "exit_unknown"},
			{"path_r_survivors_qmark_unknown", wrapperBodyNative, false, mkExit(7, "?"), nil, false, "exit_unknown"},
			// Persisted invalidation (wrapper exited while agent still ran) -> ALWAYS unknown, NO alert!
			{"path_r_invalidated_unknown", wrapperBodyNative, true, mkExit(7, "0"), nil, false, "exit_unknown"},
			// Identity mismatch (wrong bootID / shellStart / shellPID / childStart) -> ALWAYS unknown, NO alert!
			{"mismatched_boot_id_unknown", wrapperBodyNative, false, &wrapperExitRecord{
				Token: tok, Code: 7, Survivors: "0", ChildPID: childPID, ChildStart: shellStart + 10, ShellPID: shellPID, ShellStart: shellStart, BootID: "other-boot",
			}, nil, false, "exit_unknown"},
			{"mismatched_child_start_unknown", wrapperBodyNative, false, &wrapperExitRecord{
				Token: tok, Code: 7, Survivors: "0", ChildPID: childPID, ChildStart: shellStart + 999, ShellPID: shellPID, ShellStart: shellStart, BootID: bootID,
			}, nil, false, "exit_unknown"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dec := evaluateWrapperExit(shellPID, shellStart, bootID, childPID, shellStart+10, tc.verifiedKind, tc.invalidated, nil, tc.exitRec)
				if !dec.Ready {
					t.Fatalf("expected Ready=true, got %+v", dec)
				}
				if (dec.ExitCode == nil) != (tc.wantCode == nil) || (dec.ExitCode != nil && *dec.ExitCode != *tc.wantCode) {
					t.Fatalf("ExitCode = %v, want %v (dec=%+v)", dec.ExitCode, tc.wantCode, dec)
				}
				if dec.ExitAbnormal != tc.wantAbnormal || dec.FailKind != tc.wantFailKind {
					t.Fatalf("abnormal=%v failKind=%q, want abnormal=%v failKind=%q (dec=%+v)",
						dec.ExitAbnormal, dec.FailKind, tc.wantAbnormal, tc.wantFailKind, dec)
				}
			})
		}
	})

	t.Run("whitelist_classification", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			agent   string
			exe     string
			cmdline string
			ver     string
			want    wrapperBodyClass
		}{
			{"claude_native_v2", "claude", "/home/dev/.local/share/claude/versions/2.1.76", "claude\x1f--model\x1fsonnet", "", wrapperBodyNative},
			{"claude_unverified_v9_unknown", "claude", "/home/dev/.local/share/claude/versions/9.0.0", "claude", "", wrapperBodyUnknown},
			{"claude_node_inprocess_cli_js", "claude", "/usr/bin/node", "node\x1f/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "2.1.76", wrapperBodyNative},
			{"claude_node_missing_ver_unknown", "claude", "/usr/bin/node", "node\x1f/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "", wrapperBodyUnknown},
			{"codex_native_elf_versioned", "codex", "/home/dev/.local/bin/codex", "codex", "0.118.0", wrapperBodyNative},
			{"codex_native_elf_no_ver_unknown", "codex", "/home/dev/.local/bin/codex", "codex", "", wrapperBodyUnknown},
			{"codex_npm_forwarding_launcher", "codex", "/usr/bin/node", "node\x1f/usr/lib/node_modules/@openai/codex/bin/codex.js", "0.118.0", wrapperBodyLauncher},
			{"codex_custom_shell_wrapper", "codex", "/usr/bin/dash", "/bin/sh\x1f/home/dev/bin/codex", "0.118.0", wrapperBodyUnknown},
			{"opencode_native_versioned", "opencode", "/home/dev/.local/bin/opencode", "opencode", "0.9.0", wrapperBodyNative},
			{"opencode_tmp_path_rejected", "opencode", "/tmp/opencode", "opencode", "0.9.0", wrapperBodyUnknown},
			{"devin_native_versioned", "devin", "/home/dev/.local/bin/devin", "devin", "1.2.0", wrapperBodyNative},
			{"agy_native_versioned", "agy", "/home/dev/.local/bin/agy", "agy", "1.2.0", wrapperBodyNative},
			{"shell_interpreter_never_native", "claude", "/bin/bash", "bash\x1f-c\x1fclaude", "2.1.76", wrapperBodyUnknown},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := classifyWrapperChildBody(tc.agent, tc.exe, strings.Split(tc.cmdline, "\x1f"), tc.ver)
				if got != tc.want {
					t.Fatalf("classifyWrapperChildBody(%q, %q, %q, %q) = %q, want %q", tc.agent, tc.exe, tc.cmdline, tc.ver, got, tc.want)
				}
			})
		}
	})
}

// End-to-end watcher tests for:
//   - SSH disconnect before receipt (state="requested" -> binds via .created+.claimed -> Path R -> exit 7)
//   - 500ms budget exceeded (.created with shell_start=- -> never binds or adopts exit code)
//   - Wrapper exited while child alive -> persisted invalidated=1 survives restart -> exit recorded as unknown
//   - Per-server needs_probe (scanning server A must NOT consume server B's upgrade probe)
func TestWrapperV9_WatcherEndToEndLifecycle(t *testing.T) {
	us := "\x1f"

	t.Run("ssh_disconnect_requested_binds_then_path_r_adopts_exit7", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.30.1.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "v9-req.sock")
		const tok = "c9010111222233334"
		const bootID = "boot-v9-req"

		sess := &term.Session{ID: "tmux-v9-req", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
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
		// Pre-registered BEFORE sshx.Exec (simulating SSH disconnect before creation receipt arrived!).
		h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
			ownerID: uid, hostID: hid, muxSession: "dev", agent: "codex",
			title: "req-codex", cwd: "/home/dev/sample-project", exitTok: tok,
			launchedAt: now.UnixMilli(), state: store.PendingStateRequested,
		})

		// Scan 1: sees .created + .claimed + .child + .cpid + live child probe (Path R native ELF codex).
		paneLine := strings.Join([]string{sock, "910", "$1", "dev", "1", "@1", "0", "main", "1", "0", "0", "%1", "0", "5100", "/dev/pts/1", "codex", "/home/dev/sample-project", "1", "0", "0", "devbox", "1700000000", "req-codex"}, us)
		wrap1 := strings.Join([]string{
			fmt.Sprintf("v9\tcreated\t%s\t%%1\t5100\t20000\t%s\t910\t1700000000\t19990\t%d\t/home/dev/.cache/corral/exits", tok, bootID, now.Unix()),
			fmt.Sprintf("v9\tclaimed\t%s\t5100\t20000", tok),
			fmt.Sprintf("v9\tchild\t%s\t5100\t20000\t%s\tcodex\t/home/dev/.local/bin/codex\t/home/dev/.local/bin/codex\t7f454c46\t-\t%d\t20005\t0.118.0", tok, bootID, now.Unix()),
			fmt.Sprintf("v9\tcpid\t%s\t5101\t20010", tok),
			fmt.Sprintf("v9\tcprobe\t%s\t5101\t5100\t20010\t/home/dev/.local/bin/codex\tcodex\t20000\t%s\t0.118.0", tok, bootID),
		}, "\n") + "\n"
		scanIdx := 0
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			scanIdx++
			if scanIdx == 1 {
				return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix(), paneLine, wrap1)), nil
			}
			// Scan 2: pane gone, .exit written with code=7, survivors=0.
			anchor := strings.Join([]string{sock, "910", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
			wrap2 := fmt.Sprintf("v9\texit\t%s\t5100\t20000\t%s\t5101\t7\t0\t%d\t20050\t20010\n", tok, bootID, now.Unix()+2)
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+2, anchor, wrap2)), nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())

		// Verify state upgraded to bound + Path R verifiedKind="native"!
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 || rows[0].State != store.PendingStateBound || rows[0].VerifiedKind != string(wrapperBodyNative) || rows[0].ChildPID != 5101 {
			t.Fatalf("expected bound + native verified pending row after scan 1, got %+v err=%v", rows, err)
		}

		// Scan 2: agent exited with code 7 -> Path R adopts exit_code=7 and alerts!
		w.scanOnce(context.Background())
		recs := h.srv.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || recs[0].ExitCode == nil || *recs[0].ExitCode != 7 || !recs[0].ExitAbnormal || recs[0].FailKind != "exit_code:7" {
			t.Fatalf("expected Path R exit_code:7 record after scan 2, got %+v", recs)
		}
	})

	t.Run("wrapper_exited_while_child_alive_persists_invalidation_across_restart", func(t *testing.T) {
		h, dbPath := newDiskHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.30.2.1")
		now := exitedTestNow()
		sock := filepath.Join(t.TempDir(), "v9-inv.sock")
		const tok = "c9020111222233334"
		const bootID = "boot-v9-inv"

		sess := &term.Session{ID: "tmux-v9-inv", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "devbox"}
		sess.SetTmuxIdentity("$1", "920", sock)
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
			ownerID: uid, hostID: hid, serverKey: "920:1700000000", muxSession: "dev", sessionID: "$1",
			paneID: "%1", panePID: 5200, paneStart: 20000, agent: "codex", title: "inv-codex",
			cwd: "/home/dev/sample-project", exitTok: tok, launchedAt: now.UnixMilli(),
			state: store.PendingStateBound, bootID: bootID, shellPID: 5200, shellStart: 20000,
			childPID: 5201, childStart: 20010, verifiedKind: string(wrapperBodyNative),
		})

		// Scan 1: wrapper shell (pane %1) is GONE, while child PID 5201 is STILL ALIVE in /proc!
		anchor := strings.Join([]string{sock, "920", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
		// Emit cprobe proving child 5201 (start 20010) is still alive after wrapper vanished!
		wrapStillAlive := fmt.Sprintf("v9\tcprobe\t%s\t5201\t1\t20010\t/home/dev/.local/bin/codex\tcodex\n", tok)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+1, anchor, wrapStillAlive)), nil
		}
		w.pendingLoaded = true
		w.scanOnce(context.Background())

		// Verify invalidated=true was persisted to SQLite!
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil || len(rows) != 1 || !rows[0].Invalidated {
			t.Fatalf("expected persisted invalidated=true when wrapper exited while child still lived, got %+v err=%v", rows, err)
		}

		// Simulate gateway restart opening the same SQLite database!
		h.srv.Close()
		h.terms.Shutdown()
		h.store.Close()

		st2, err := store.Open(filepath.Dir(dbPath))
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		t.Cleanup(func() { _ = st2.Close() })
		srv2 := New(Deps{Config: h.cfg, Store: st2, Auth: h.auth, Vault: h.vault, Terms: term.NewManager(h.cfg.DetachTimeout, h.cfg.MaxSessionsPerUser)})
		t.Cleanup(srv2.Close)

		tr2 := newTmuxSessionTracker()
		tr2.exitedAgentsEnabled = true
		tr2.ownerID, tr2.hostID, tr2.srv = uid, hid, srv2
		w2 := &tmuxHostWatcher{
			mgr: &srv2.tmuxWatch,
			key: tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{
				sess.ID: {sess: sess, tracker: tr2, removed: make(chan struct{})},
			},
		}
		srv2.tmuxWatch.nowFn = func() time.Time { return now.Add(5 * time.Second) }
		// Now child is finally gone AND a .exit file with code=7 appears.
		wrapExit := fmt.Sprintf("v9\texit\t%s\t5200\t20000\t%s\t5201\t7\t0\t%d\t20050\t20010\n", tok, bootID, now.Unix()+5)
		srv2.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00tmuxwrap=%s\x00", now.Unix()+5, anchor, wrapExit)), nil
		}
		w2.scanOnce(context.Background())

		// Because invalidated=true survived restart, exit MUST be unknown & non-abnormal (NO alert)!
		recs := srv2.exitedAgents.listForOwner(context.Background(), uid)
		if len(recs) != 1 || recs[0].ExitAbnormal || recs[0].ExitCode != nil || recs[0].Source != "wrapper:unknown" || recs[0].ExitReason != "wrapper_invalidated" {
			t.Fatalf("invalidated launch must record unknown non-abnormal exit after restart, got %+v", recs)
		}
	})

	t.Run("per_server_needs_probe_does_not_consume_other_server", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "devbox", "10.30.3.1")
		now := exitedTestNow()
		old25hMs := now.Add(-25 * time.Hour).UnixMilli()
		sockA := filepath.Join(t.TempDir(), "srvA.sock")

		// Seed two 25h-old needs_probe rows on two DIFFERENT tmux servers (980 vs 990).
		for _, r := range []store.ExitedPendingLaunch{
			{
				ExitTok: "c903a111122223333", OwnerID: uid, HostID: hid, ServerKey: "980:1700000000",
				MuxSession: "devA", SessionID: "$1", PaneID: "%1", PanePID: 981, PaneStart: 1000,
				Agent: "codex", Title: "srvA", Cwd: "/home/dev/sample-project",
				LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true, State: store.PendingStateBound,
			},
			{
				ExitTok: "c903b111122223333", OwnerID: uid, HostID: hid, ServerKey: "990:1700000000",
				MuxSession: "devB", SessionID: "$1", PaneID: "%1", PanePID: 991, PaneStart: 1000,
				Agent: "codex", Title: "srvB", Cwd: "/home/dev/sample-project",
				LaunchedAt: old25hMs, LastSeenAt: old25hMs, NeedsProbe: true, State: store.PendingStateBound,
			},
		} {
			if err := h.srv.store.UpsertExitedPendingLaunch(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		}

		// Scan returns ONLY server A (980) with anchor %0; server B (990) was NOT scanned!
		sessA := &term.Session{ID: "tmux-v9-srvA", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "devbox"}
		sessA.SetTmuxIdentity("$0", "980", sockA)
		trA := newTmuxSessionTracker()
		trA.exitedAgentsEnabled = true
		trA.ownerID, trA.hostID, trA.srv = uid, hid, h.srv
		w := &tmuxHostWatcher{
			mgr:      &h.srv.tmuxWatch,
			key:      tmuxHostKey{ownerID: uid, hostID: hid, hostConfig: "devbox"},
			sessions: map[string]*tmuxWatchedSession{sessA.ID: {sess: sessA, tracker: trA, removed: make(chan struct{})}},
		}
		anchorA := strings.Join([]string{sockA, "980", "$0", "anchor", "1", "@0", "0", "sh", "1", "0", "0", "%0", "0", "100", "/dev/pts/0", "sh", "/home/dev", "1", "0", "0", "devbox", "1700000000", "sh"}, us)
		h.srv.tmuxWatch.scanFn = func(ctx context.Context, client *ssh.Client) ([]byte, error) {
			return []byte(fmt.Sprintf("hostnow=%d\x00tmuxpanes_v2=%s\x00", now.Unix(), anchorA)), nil
		}
		w.scanOnce(context.Background())

		// Server A's gone 25h-old row must be expired, while Server B's row MUST STILL have NeedsProbe=true!
		rows, err := h.srv.store.ListExitedPendingLaunches(context.Background(), uid, hid)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].ExitTok != "c903b111122223333" || !rows[0].NeedsProbe {
			t.Fatalf("per-server needs_probe violated: expected only srvB with NeedsProbe=true, got %+v", rows)
		}
	})
}

// Real isolated tmux integration test covering:
//   - All 5 agents (claude, codex, devin, opencode, agy) launched via v9 wrapper
//   - Live Path R cprobe + whitelist classification + matchTmuxPaneProcs recognition under sh wrapper
//   - Foreground-group survivor detection (survivors=1 -> downgraded to unknown, NO alert)
//   - tmuxCopyCodexSh multi-level BFS finding codex under sh -> codex
func TestWrapperV9_RealTmuxAllFiveAgentsAndSurvivors(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	fakeAgentBin := filepath.Join(t.TempDir(), "agent-v9-elf")
	buildRound3FakeAgent(t, fakeAgentBin)

	subDir := t.TempDir()
	sockDir := mkV2TmuxDir(t)
	sockPath := filepath.Join(sockDir, "v9-all5.sock")
	cacheDir := filepath.Join(subDir, "cache")
	trigBase := filepath.Join(subDir, "trig")
	fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigBase)
	// Place native ELF test binaries under a versioned directory (like
	// ~/.local/share/claude/versions/2.1.76) and symlink from fakeBin so P1-4
	// strict version + realpath cross-checking exercises the real production path.
	verDir := filepath.Join(subDir, "versions", "1.0.0")
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(registerWrapperWhitelistTestDir(verDir))

	for _, kind := range []string{"claude", "codex", "devin", "opencode", "agy"} {
		realDst := filepath.Join(verDir, kind)
		if err := os.Link(fakeAgentBin, realDst); err != nil {
			b, rerr := os.ReadFile(fakeAgentBin)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if werr := os.WriteFile(realDst, b, 0o755); werr != nil {
				t.Fatal(werr)
			}
		}
		if err := os.Symlink(realDst, filepath.Join(fakeBin, kind)); err != nil {
			t.Fatal(err)
		}
	}
	startRound3IsolatedTmuxServer(t, sockPath, env)

	for _, tc := range []struct {
		kind     string
		action   string
		wantCode int
		wantAbn  bool
	}{
		{"claude", "sigkill", 137, true},
		{"codex", "code7", 7, true},
		{"devin", "code0", 0, false},
		{"opencode", "sigterm", 143, true},
		{"agy", "code7", 7, true},
	} {
		t.Run("agent_"+tc.kind, func(t *testing.T) {
			trig := filepath.Join(subDir, "trig-"+tc.kind)
			// Per-agent trigger env so tests are independent.
			agentEnv := make([]string, 0, len(env))
			for _, kv := range env {
				if strings.HasPrefix(kv, "CORRAL_TEST_TRIGGER=") {
					agentEnv = append(agentEnv, "CORRAL_TEST_TRIGGER="+trig)
				} else {
					agentEnv = append(agentEnv, kv)
				}
			}
			setTrig := exec.Command("tmux", "-S", sockPath, "set-environment", "-g", "CORRAL_TEST_TRIGGER", trig)
			setTrig.Env = agentEnv
			_ = setTrig.Run()

			sessName := "v9-" + tc.kind
			tok := fmt.Sprintf("c9all5%011d", len(tc.kind)*1000+tc.wantCode)
			cmdStr := agentTmuxCmdWithSocket(sessName, subDir, tc.kind, "", agentStart{exitTok: tok}, sockPath)
			run := exec.Command("/bin/sh", "-c", cmdStr)
			run.Env = agentEnv
			out, err := run.CombinedOutput()
			proto, okP := parseTmuxWrapperProto(string(out), tok)
			if err != nil || !okP || proto.Outcome != "started" {
				t.Fatalf("launch %s failed: err=%v okP=%v proto=%+v\n%s", tc.kind, err, okP, proto, out)
			}
			created, ok := tmuxMadeWrapperCreated(string(out))
			if !ok || created.Token != tok || created.ShellStart <= 0 || created.BootID == "" {
				t.Fatalf("expected valid v9 created receipt for %s, got %+v\n%s", tc.kind, created, out)
			}

			// 1. Live scan with cprobe: confirm Path R observes child alive, classifies as native,
			//    AND tmux agent detection sees the agent even though pane_pid is wrapper sh!
			scanCmd := convoLocateTmuxAllWithSocketAndExitsTokens(sockPath, true, []string{created.Token}, nil)
			var liveLoc convoLocated
			var wb *wrapperTokenBundle
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) {
				sc := exec.Command("/bin/sh", "-c", scanCmd)
				sc.Env = agentEnv
				so, _ := sc.CombinedOutput()
				liveLoc = parseConvoLocate(string(so))
				wb = liveLoc.tmuxWraps[created.Token]
				if wb != nil && wb.Claimed != nil && wb.ChildProbe != nil {
					break
				}
				time.Sleep(40 * time.Millisecond)
			}
			if wb == nil || wb.Claimed == nil || wb.ChildProbe == nil {
				t.Fatalf("%s: Path R cprobe did not observe live child, wb=%+v", tc.kind, wb)
			}
			if !wrapperBindingMatchesCreatedAndClaimed(created.Token, &created, wb.Claimed) {
				t.Fatalf("%s: created/claimed binding mismatch: created=%+v claimed=%+v", tc.kind, created, wb.Claimed)
			}
			if wb.ChildProbe.PPID != created.PanePID {
				t.Fatalf("%s: expected cprobe ppid=%d (shell), got %d", tc.kind, created.PanePID, wb.ChildProbe.PPID)
			}
			if wb.ChildMeta == nil {
				t.Fatalf("%s: expected .child metadata alongside live cprobe", tc.kind)
			}
			cls := verifyWrapperChildBodyWithMeta(tc.kind, wb.ChildProbe, wb.ChildMeta)
			if cls != wrapperBodyNative {
				t.Fatalf("%s: expected Path R native body, got %q (exe=%q cmd=%q meta=%+v)", tc.kind, cls, wb.ChildProbe.ExeReal, wb.ChildProbe.Cmdline, wb.ChildMeta)
			}

			// Verify live agent recognition via matchTmuxPaneProcs finds the agent under sh wrapper!
			livePanes, _ := parseTmuxListPanesOptsChecked(liveLoc.tmuxPanesRaw, true, liveLoc.tmuxPanesV2)
			procsForMatch := liveLoc.procs
			if tc.kind == "claude" {
				// Claude Code is discovered via $HOME/.claude/sessions/<pid>.json matching procStart.
				clSessDir := filepath.Join(subDir, "home", ".claude", "sessions")
				if err := os.MkdirAll(clSessDir, 0o700); err != nil {
					t.Fatal(err)
				}
				clSessFile := filepath.Join(clSessDir, fmt.Sprintf("%d.json", wb.ChildProbe.ChildPID))
				clBody := fmt.Sprintf(`{"sessionId":"11111111-2222-3333-4444-555555555555","procStart":%d}`, wb.ChildProbe.ChildStart)
				if err := os.WriteFile(clSessFile, []byte(clBody), 0o600); err != nil {
					t.Fatal(err)
				}
				sc2 := exec.Command("/bin/sh", "-c", scanCmd)
				sc2.Env = agentEnv
				so2, _ := sc2.CombinedOutput()
				liveLoc2 := parseConvoLocate(string(so2))
				procsForMatch = liveLoc2.procs
			} else if tc.kind == "opencode" {
				// OpenCode requires an open opencode.db fd in real runtime; verify matchTmuxPaneProcs
				// maps an opencode child process under the live wrapper sh pane cleanly.
				var paneTTY string
				for _, p := range livePanes {
					if p.PaneID == created.PaneID {
						paneTTY = p.PaneTTY
						break
					}
				}
				procsForMatch = append(procsForMatch, convoProc{
					pid:   wb.ChildProbe.ChildPID,
					start: wb.ChildProbe.ChildStart,
					tty:   paneTTY,
					agent: "opencode",
					anc:   []convoAnc{{pid: created.PanePID, comm: "sh"}},
				})
			}
			matched := matchTmuxPaneProcs(livePanes, procsForMatch)
			foundAgent := false
			for _, p := range livePanes {
				if p.PaneID == created.PaneID {
					if pr := matched[tmuxPaneMatchKey(p.ServerPID, p.PaneID)]; pr != nil && pr.agent == tc.kind {
						foundAgent = true
					}
				}
			}
			if !foundAgent {
				t.Fatalf("%s: matchTmuxPaneProcs failed to recognize live agent under sh wrapper!", tc.kind)
			}

			// For codex, also verify tmuxCopyCodexSh's multi-level BFS finds the codex child under sh!
			if tc.kind == "codex" {
				bfsCmd := fmt.Sprintf(`_pp=%d; _q="$_pp"; _d=0; _found=""; while [ -n "$_q" ] && [ "$_d" -lt 4 ]; do _nq=""; for _p in $_q; do for _c in $(pgrep -P "$_p" 2>/dev/null); do [ -r "/proc/$_c/comm" ] || continue; _cm=$(tr -d '\n' < "/proc/$_c/comm" 2>/dev/null || true); if [ "$_cm" = "codex" ]; then _found="$_found $_c"; fi; _nq="$_nq $_c"; done; done; _q="$_nq"; _d=$((_d + 1)); done; echo $_found`, created.PanePID)
				bo, berr := exec.Command("/bin/sh", "-c", bfsCmd).CombinedOutput()
				if berr != nil || strings.TrimSpace(string(bo)) != strconv.FormatInt(wb.ChildProbe.ChildPID, 10) {
					t.Fatalf("multi-level BFS failed to find codex child %d under sh %d: out=%q err=%v", wb.ChildProbe.ChildPID, created.PanePID, string(bo), berr)
				}
			}

			// 2. Trigger exit and verify wrapper writes exact .exit with survivors=0 -> Path R adopts!
			if err := os.WriteFile(trig, []byte(tc.action+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var finalWB *wrapperTokenBundle
			exitDeadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(exitDeadline) {
				sc := exec.Command("/bin/sh", "-c", scanCmd)
				sc.Env = agentEnv
				so, _ := sc.CombinedOutput()
				loc := parseConvoLocate(string(so))
				if b := loc.tmuxWraps[created.Token]; b != nil && b.Exit != nil {
					finalWB = b
					break
				}
				time.Sleep(40 * time.Millisecond)
			}
			if finalWB == nil || finalWB.Exit == nil {
				t.Fatalf("%s: timed out waiting for .exit file", tc.kind)
			}
			dec := evaluateWrapperExit(created.PanePID, created.ShellStart, created.BootID, wb.ChildProbe.ChildPID, wb.ChildProbe.ChildStart, cls, false, finalWB.LaunchFail, finalWB.Exit)
			if !dec.Ready || dec.ExitCode == nil || *dec.ExitCode != tc.wantCode || dec.ExitAbnormal != tc.wantAbn {
				t.Fatalf("%s: Path R evaluateWrapperExit = %+v, want code=%d abnormal=%v (exit=%+v)",
					tc.kind, dec, tc.wantCode, tc.wantAbn, finalWB.Exit)
			}
		})
	}

	t.Run("foreground_group_survivor_reports_survivors_1_and_downgrades_to_unknown", func(t *testing.T) {
		exitsDir := filepath.Join(subDir, "surv-exits")
		if err := os.MkdirAll(exitsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		tok := "c9050111222233334"
		if err := os.WriteFile(filepath.Join(exitsDir, tok+".ticket"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Helper script spawns a background sleeper in the same process group and exits 7!
		survBin := filepath.Join(subDir, "spawn-survivor")
		survScript := "#!/bin/sh\nsleep 2 &\nexit 7\n"
		if err := os.WriteFile(survBin, []byte(survScript), 0o755); err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString("set -- ")
		sb.WriteString(quoteShellFixed(tok))
		sb.WriteByte(' ')
		sb.WriteString(quoteShellFixed(exitsDir))
		sb.WriteByte(' ')
		sb.WriteString(quoteShellFixed(survBin))
		sb.WriteByte('\n')
		sb.WriteString(buildExitedWrapperScript(""))

		cmd := exec.Command("/bin/sh", "-c", sb.String())
		cmd.Env = []string{"HOME=" + subDir, "PATH=/usr/bin:/bin"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pgid := cmd.Process.Pid
		t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
		if err := cmd.Wait(); err == nil {
			t.Fatalf("expected non-zero exit 7 from spawn-survivor")
		}
		exBytes, err := os.ReadFile(filepath.Join(exitsDir, tok+".exit"))
		if err != nil {
			t.Fatalf("expected .exit file: %v", err)
		}
		exRec, ok := parseWrapperExitLine(string(exBytes))
		if !ok {
			t.Fatalf("parse .exit failed: %q", string(exBytes))
		}
		if exRec.Survivors != "1" {
			t.Fatalf("expected survivors=1 when foreground-group child survived, got %+v raw=%q", exRec, string(exBytes))
		}
		dec := evaluateWrapperExit(exRec.ShellPID, exRec.ShellStart, exRec.BootID, exRec.ChildPID, exRec.ChildStart, wrapperBodyNative, false, nil, &exRec)
		if dec.ExitAbnormal || dec.ExitCode != nil || dec.FailKind != "exit_unknown" {
			t.Fatalf("survivors=1 MUST downgrade to unknown non-abnormal exit, got %+v", dec)
		}
	})
}
