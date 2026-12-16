//go:build linux

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

type frontCheckFixture struct {
	home     string
	procRoot string
	pidDir   string
	sessFile string
	stateDir string
	keyLog   string
	pasteLog string
	tmuxExec *TmuxExecutor
	ps       *PaneSender
	base     proto.PaneSendParams
	pid      int64
	start    int64
	sid      string
	tty      string
}

func newFrontCheckFixture(t *testing.T, comm string, sid string) *frontCheckFixture {
	t.Helper()
	home := t.TempDir()
	t.Cleanup(daemon.SetTrustedTmuxCheckRootForTest(home))
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home, filepath.Join(home, ".local"), binDir} {
		_ = os.Chmod(d, 0o700)
	}
	uid := uint32(os.Geteuid())
	const pid = int64(4244)
	const start = int64(987656)
	const fakeTTY = "/dev/pts/91"

	procRoot := t.TempDir()
	pidDir := filepath.Join(procRoot, strconv.FormatInt(pid, 10))
	if err := os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte(comm+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(comm+"\x00"), 0o644)
	statLine := fmt.Sprintf("%d (%s) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", pid, comm, pid, pid, pid, start)
	_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "environ"), []byte("TMUX=/tmp/tmux-1000/default,505,0\x00TMUX_PANE=%1\x00"), 0o644)
	_ = os.Symlink(fakeTTY, filepath.Join(pidDir, "fd", "0"))

	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessFile := filepath.Join(sessDir, strconv.FormatInt(pid, 10)+".json")
	_ = os.WriteFile(sessFile, []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, start)), 0o644)

	stateDir := t.TempDir()
	keyLog := filepath.Join(stateDir, "keys.log")
	pasteLog := filepath.Join(stateDir, "paste.log")
	fakeTmux := filepath.Join(binDir, "tmux")
	tmuxSrc := filepath.Join(stateDir, "tmux.go")
	tmuxGo := fmt.Sprintf(`package main
import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)
func decFile(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if n <= 0 {
		return false
	}
	if n == 1 {
		_ = os.Remove(path)
	} else {
		_ = os.WriteFile(path, []byte(strconv.Itoa(n-1)), 0o600)
	}
	return true
}
func main() {
	joined := strings.Join(os.Args[1:], " ")
	stateDir := %q
	switch {
	case strings.Contains(joined, "#{pane_tty}"):
		if _, err := os.Stat(stateDir + "/tty_fail_always"); err == nil {
			os.Exit(1)
		}
		if _, err := os.Stat(stateDir + "/tty_empty_always"); err == nil {
			return
		}
		if decFile(stateDir + "/tty_fail_n") {
			os.Exit(1)
		}
		fmt.Println(%q)
	case strings.Contains(joined, "#{session_id}"):
		if _, err := os.Stat(stateDir + "/id_gone"); err == nil {
			fmt.Fprintln(os.Stderr, "can't find pane: %%1")
			os.Exit(1)
		}
		if _, err := os.Stat(stateDir + "/id_moved"); err == nil {
			fmt.Println("505 $9 %%1")
			return
		}
		if _, err := os.Stat(stateDir + "/id_fail_always"); err == nil {
			os.Exit(1)
		}
		if decFile(stateDir + "/id_fail_n") {
			os.Exit(1)
		}
		fmt.Println("505 $1 %%1")
	case strings.Contains(joined, "capture-pane"):
		if b, err := os.ReadFile(stateDir + "/screen.txt"); err == nil {
			fmt.Print(string(b))
		} else {
			fmt.Print("────────────────────\n❯ \n────────────────────\n")
		}
	case strings.Contains(joined, "load-buffer"):
		_, _ = io.ReadAll(os.Stdin)
	case strings.Contains(joined, "paste-buffer"):
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString("paste\n")
		_ = f.Close()
		if _, err := os.Stat(stateDir + "/fail_id_after_paste"); err == nil {
			_ = os.WriteFile(stateDir + "/id_fail_always", []byte("1"), 0o600)
		}
		if _, err := os.Stat(stateDir + "/corrupt_sess_after_paste"); err == nil {
			_ = os.WriteFile(%q, []byte("{\"sessionId\":"), 0o600)
		}
	case strings.Contains(joined, "send-keys"):
		last := os.Args[len(os.Args)-1]
		f, _ := os.OpenFile(%q, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		_, _ = f.WriteString(last + "\n")
		_ = f.Close()
		if _, err := os.Stat(stateDir + "/fail_id_after_key"); err == nil {
			_ = os.WriteFile(stateDir + "/id_fail_always", []byte("1"), 0o600)
		}
	}
}
`, stateDir, fakeTTY, pasteLog, sessFile, keyLog)
	if err := os.WriteFile(tmuxSrc, []byte(tmuxGo), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", fakeTmux, tmuxSrc).CombinedOutput(); err != nil {
		t.Fatalf("build fake tmux: %v %s", err, out)
	}
	if err := os.Chmod(fakeTmux, 0o755); err != nil {
		t.Fatal(err)
	}

	tmuxExec := NewTmuxExecutorWithPath(home, fakeTmux, uid)
	val := NewPathValidator(home, uid, procRoot)
	loc, err := NewLocator(LocatorOptions{ProcRoot: procRoot, Home: home, UID: &uid, Tmux: tmuxExec})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPaneSender(loc, val, tmuxExec, NewHerdrExecutor(uid, newCapReader(procRoot), val))
	ps.SetRuntimeDirForTest(t.TempDir())
	ps.sleepFn = func(context.Context, time.Duration) error { return nil }

	return &frontCheckFixture{
		home:     home,
		procRoot: procRoot,
		pidDir:   pidDir,
		sessFile: sessFile,
		stateDir: stateDir,
		keyLog:   keyLog,
		pasteLog: pasteLog,
		tmuxExec: tmuxExec,
		ps:       ps,
		pid:      pid,
		start:    start,
		sid:      sid,
		tty:      fakeTTY,
		base: proto.PaneSendParams{
			OpID:      proto.NewOpID(time.Now()),
			Mode:      "tmux",
			Session:   "work",
			SessionID: "$1",
			ServerPID: "505",
			Pane:      "%1",
			PID:       pid,
			Start:     start,
			SID:       sid,
			LenSpec:   "keys",
			Keys:      []string{"a"},
		},
	}
}

func (f *frontCheckFixture) sentKeys() []string {
	b, _ := os.ReadFile(f.keyLog)
	return strings.Fields(string(b))
}

func (f *frontCheckFixture) pasteCount() int {
	b, _ := os.ReadFile(f.pasteLog)
	return len(strings.Fields(string(b)))
}

func TestPaneSenderCheckFailedOutcomesAndRetries(t *testing.T) {
	const sid = "33333333-4444-4555-8666-777777777777"
	const otherSID = "99999999-4444-4555-8666-777777777777"

	t.Run("ordinary_send_no_retry_sleep", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		sleeps := 0
		f.ps.sleepFn = func(_ context.Context, _ time.Duration) error {
			sleeps++
			return nil
		}
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != 0 {
			t.Fatalf("ordinary send exit=%d res=%+v, want 0", res.Exit, res)
		}
		if sleeps != 0 {
			t.Fatalf("ordinary send slept %d times, want 0", sleeps)
		}
		if keys := f.sentKeys(); len(keys) != 1 || keys[0] != "a" {
			t.Fatalf("keys = %v, want [a]", keys)
		}
	})

	t.Run("persistent_tmux_tty_failure_returns_check_failed_no_key", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "tty_fail_always"), []byte("1"), 0o600)
		var sleeps []time.Duration
		now := time.Unix(1700000000, 0)
		f.ps.nowFn = func() time.Time { return now }
		f.ps.sleepFn = func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			now = now.Add(d)
			return nil
		}
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != exitCheckFailed || res.Reason != "check_failed" || res.CheckLookup != "tmux_tty" {
			t.Fatalf("res = %+v, want exit=%d reason=check_failed lookup=tmux_tty", res, exitCheckFailed)
		}
		if len(f.sentKeys()) != 0 {
			t.Fatalf("keys sent on persistent failure: %v", f.sentKeys())
		}
		if len(sleeps) != len(frontRetryBackoffs) {
			t.Fatalf("sleeps = %v, want %d bounded retries", sleeps, len(frontRetryBackoffs))
		}
	})

	t.Run("empty_tmux_tty_is_unknown_check_failed", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "tty_empty_always"), []byte("1"), 0o600)
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != exitCheckFailed || res.Reason != "check_failed" || res.CheckLookup != "tmux_tty" {
			t.Fatalf("empty tty res = %+v, want check_failed/tmux_tty", res)
		}
		if len(f.sentKeys()) != 0 {
			t.Fatalf("keys sent: %v", f.sentKeys())
		}
	})

	t.Run("tmux_identity_transient_recovers_persistent_check_failed_gone_pane_moved", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "id_fail_n"), []byte("1"), 0o600)
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != 0 {
			t.Fatalf("transient tmux_identity exit=%d res=%+v, want 0", res.Exit, res)
		}
		if keys := f.sentKeys(); len(keys) != 1 || keys[0] != "a" {
			t.Fatalf("keys = %v, want [a]", keys)
		}

		// Persistent tmux_identity error -> check_failed, no key sent.
		_ = os.Remove(f.keyLog)
		_ = os.WriteFile(filepath.Join(f.stateDir, "id_fail_always"), []byte("1"), 0o600)
		p2 := f.base
		p2.OpID = proto.NewOpID(time.Now())
		res2 := f.ps.Send(context.Background(), p2)
		if res2.Exit != exitCheckFailed || res2.Reason != "check_failed" || res2.CheckLookup != "tmux_identity" {
			t.Fatalf("persistent tmux_identity res = %+v, want check_failed/tmux_identity", res2)
		}
		if len(f.sentKeys()) != 0 {
			t.Fatalf("keys sent: %v", f.sentKeys())
		}

		// Explicit "can't find pane" -> pane_moved immediately with 0 retries.
		_ = os.Remove(filepath.Join(f.stateDir, "id_fail_always"))
		_ = os.WriteFile(filepath.Join(f.stateDir, "id_gone"), []byte("1"), 0o600)
		sleeps := 0
		f.ps.sleepFn = func(context.Context, time.Duration) error { sleeps++; return nil }
		p3 := f.base
		p3.OpID = proto.NewOpID(time.Now())
		res3 := f.ps.Send(context.Background(), p3)
		if res3.Exit != exitTmuxPaneMoved || res3.Reason != "pane_moved" {
			t.Fatalf("gone pane res = %+v, want exit=%d pane_moved", res3, exitTmuxPaneMoved)
		}
		if sleeps != 0 {
			t.Fatalf("changed/gone pane was retried (%d sleeps), want 0", sleeps)
		}
	})

	t.Run("real_change_during_retries_returns_agent_changed_no_key", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "tty_fail_n"), []byte("1"), 0o600)
		sleeps := 0
		f.ps.sleepFn = func(_ context.Context, _ time.Duration) error {
			sleeps++
			// Real session change happens between attempt 1 and attempt 2.
			_ = os.WriteFile(f.sessFile, []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, otherSID, f.start)), 0o644)
			return nil
		}
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != 3 || res.Reason != "agent_changed" {
			t.Fatalf("change during retry res = %+v, want exit=3 agent_changed", res)
		}
		if sleeps != 1 {
			t.Fatalf("expected retry loop to stop immediately on real change (sleeps=%d, want 1)", sleeps)
		}
		if len(f.sentKeys()) != 0 {
			t.Fatalf("keys sent after real change during retries: %v", f.sentKeys())
		}
	})

	t.Run("pane_moved_during_retries_returns_pane_moved_no_key", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "tty_fail_n"), []byte("1"), 0o600)
		sleeps := 0
		f.ps.sleepFn = func(_ context.Context, _ time.Duration) error {
			sleeps++
			_ = os.WriteFile(filepath.Join(f.stateDir, "id_moved"), []byte("1"), 0o600)
			return nil
		}
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != exitTmuxPaneMoved || res.Reason != "pane_moved" {
			t.Fatalf("pane_moved during retry res = %+v, want exit=%d pane_moved", res, exitTmuxPaneMoved)
		}
		if sleeps != 1 || len(f.sentKeys()) != 0 {
			t.Fatalf("sleeps=%d keys=%v, want sleeps=1 keys=[]", sleeps, f.sentKeys())
		}
	})

	t.Run("claude_session_empty_or_half_written_is_unknown_complete_other_is_changed", func(t *testing.T) {
		// 1. Half-written JSON recovers on retry.
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(f.sessFile, []byte(`{"sessionId":"3333`), 0o644)
		f.ps.sleepFn = func(context.Context, time.Duration) error {
			_ = os.WriteFile(f.sessFile, []byte(fmt.Sprintf(`{"sessionId":%q,"procStart":%d,"status":"idle"}`, sid, f.start)), 0o644)
			return nil
		}
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != 0 {
			t.Fatalf("transient half-written session json exit=%d res=%+v, want 0", res.Exit, res)
		}
		if keys := f.sentKeys(); len(keys) != 1 {
			t.Fatalf("keys = %v, want 1", keys)
		}

		// 2. Persistent empty session JSON -> check_failed / claude_session.
		f2 := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(f2.sessFile, []byte(""), 0o644)
		res2 := f2.ps.Send(context.Background(), f2.base)
		if res2.Exit != exitCheckFailed || res2.Reason != "check_failed" || res2.CheckLookup != "claude_session" {
			t.Fatalf("empty session json res = %+v, want check_failed/claude_session", res2)
		}

		// 3. Complete JSON with another sessionId -> agent_changed with 0 retries.
		f3 := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(f3.sessFile, []byte(fmt.Sprintf(`{"sessionId":%q,"status":"idle"}`, otherSID)), 0o644)
		sleeps := 0
		f3.ps.sleepFn = func(context.Context, time.Duration) error { sleeps++; return nil }
		res3 := f3.ps.Send(context.Background(), f3.base)
		if res3.Exit != 3 || res3.Reason != "agent_changed" || sleeps != 0 {
			t.Fatalf("complete other sid res = %+v sleeps=%d, want exit=3 agent_changed sleeps=0", res3, sleeps)
		}
	})

	t.Run("proc_gone_and_start_mismatch_are_changed_unreadable_proc_files_are_unknown", func(t *testing.T) {
		// ENOENT on /proc/<pid> -> agent_changed with 0 retries.
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.RemoveAll(f.pidDir)
		sleeps := 0
		f.ps.sleepFn = func(context.Context, time.Duration) error { sleeps++; return nil }
		res := f.ps.Send(context.Background(), f.base)
		if res.Exit != 3 || res.Reason != "agent_changed" || sleeps != 0 {
			t.Fatalf("ENOENT /proc/PID res = %+v sleeps=%d, want exit=3 agent_changed sleeps=0", res, sleeps)
		}

		// Different start time -> agent_changed with 0 retries.
		fStart := newFrontCheckFixture(t, "claude", sid)
		statOther := fmt.Sprintf("%d (claude) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", fStart.pid, fStart.pid, fStart.pid, fStart.pid, fStart.start+99)
		_ = os.WriteFile(filepath.Join(fStart.pidDir, "stat"), []byte(statOther), 0o644)
		sleeps = 0
		fStart.ps.sleepFn = func(context.Context, time.Duration) error { sleeps++; return nil }
		resStart := fStart.ps.Send(context.Background(), fStart.base)
		if resStart.Exit != 3 || resStart.Reason != "agent_changed" || sleeps != 0 {
			t.Fatalf("start mismatch res = %+v sleeps=%d, want exit=3 agent_changed sleeps=0", resStart, sleeps)
		}

		// Malformed /proc/<pid>/stat -> unknown (proc_stat).
		fMal := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(fMal.pidDir, "stat"), []byte("1234 (truncated"), 0o644)
		resMal := fMal.ps.Send(context.Background(), fMal.base)
		if resMal.Exit != exitCheckFailed || resMal.Reason != "check_failed" || resMal.CheckLookup != "proc_stat" {
			t.Fatalf("malformed stat res = %+v, want check_failed/proc_stat", resMal)
		}

		if os.Geteuid() != 0 {
			// Unreadable /proc/<pid>/environ -> proc_env.
			fEnv := newFrontCheckFixture(t, "claude", sid)
			envPath := filepath.Join(fEnv.pidDir, "environ")
			_ = os.Chmod(envPath, 0o000)
			t.Cleanup(func() { _ = os.Chmod(envPath, 0o644) })
			resEnv := fEnv.ps.Send(context.Background(), fEnv.base)
			if resEnv.Exit != exitCheckFailed || resEnv.Reason != "check_failed" || resEnv.CheckLookup != "proc_env" {
				t.Fatalf("unreadable environ res = %+v, want check_failed/proc_env", resEnv)
			}

			// Unreadable /proc/<pid>/comm -> proc_comm.
			fComm := newFrontCheckFixture(t, "claude", sid)
			commPath := filepath.Join(fComm.pidDir, "comm")
			_ = os.Chmod(commPath, 0o000)
			t.Cleanup(func() { _ = os.Chmod(commPath, 0o644) })
			resComm := fComm.ps.Send(context.Background(), fComm.base)
			if resComm.Exit != exitCheckFailed || resComm.Reason != "check_failed" || resComm.CheckLookup != "proc_comm" {
				t.Fatalf("unreadable comm res = %+v, want check_failed/proc_comm", resComm)
			}

			// Unreadable /proc/<pid>/cmdline for opencode -> proc_cmdline.
			fCmd := newFrontCheckFixture(t, "opencode", sid)
			cmdPath := filepath.Join(fCmd.pidDir, "cmdline")
			_ = os.Chmod(cmdPath, 0o000)
			t.Cleanup(func() { _ = os.Chmod(cmdPath, 0o644) })
			resCmd := fCmd.ps.Send(context.Background(), fCmd.base)
			if resCmd.Exit != exitCheckFailed || resCmd.Reason != "check_failed" || resCmd.CheckLookup != "proc_cmdline" {
				t.Fatalf("unreadable cmdline res = %+v, want check_failed/proc_cmdline", resCmd)
			}

			// Unreadable /proc/<pid>/fd for agy -> proc_fds.
			fFDs := newFrontCheckFixture(t, "agy", zeroSessionID)
			fdDir := filepath.Join(fFDs.pidDir, "fd")
			_ = os.Chmod(fdDir, 0o000)
			t.Cleanup(func() { _ = os.Chmod(fdDir, 0o755) })
			resFDs := fFDs.ps.Send(context.Background(), fFDs.base)
			if resFDs.Exit != exitCheckFailed || resFDs.Reason != "check_failed" || resFDs.CheckLookup != "proc_fds" {
				t.Fatalf("unreadable fd dir (agy) res = %+v, want check_failed/proc_fds", resFDs)
			}

			// Unreadable /proc/<pid>/fd/0 for tmux -> proc_fd0.
			fFD0 := newFrontCheckFixture(t, "claude", sid)
			fdDir0 := filepath.Join(fFD0.pidDir, "fd")
			_ = os.Chmod(fdDir0, 0o000)
			t.Cleanup(func() { _ = os.Chmod(fdDir0, 0o755) })
			resFD0 := fFD0.ps.Send(context.Background(), fFD0.base)
			if resFD0.Exit != exitCheckFailed || resFD0.Reason != "check_failed" || resFD0.CheckLookup != "proc_fd0" {
				t.Fatalf("unreadable fd/0 res = %+v, want check_failed/proc_fd0", resFD0)
			}
		}
	})

	t.Run("retries_bounded_by_context_cancellation", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "tty_fail_always"), []byte("1"), 0o600)
		ctx, cancel := context.WithCancel(context.Background())
		attempts := 0
		f.ps.sleepFn = func(sctx context.Context, _ time.Duration) error {
			attempts++
			cancel()
			return sctx.Err()
		}
		res := f.ps.Send(ctx, f.base)
		if res.Exit != exitCheckFailed || res.Reason != "check_failed" {
			t.Fatalf("canceled during retry res = %+v, want check_failed", res)
		}
		if attempts != 1 {
			t.Fatalf("expected retry loop to stop on cancel (attempts=%d, want 1)", attempts)
		}
	})

	t.Run("failure_after_typing_text_returns_typed_check_failed_without_enter", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		// Corrupt Claude session JSON right when text is pasted so gateEnter/owned fails after typing.
		_ = os.WriteFile(filepath.Join(f.stateDir, "corrupt_sess_after_paste"), []byte("1"), 0o600)
		p := f.base
		p.Gate = "free"
		p.LenSpec = "5"
		p.Keys = nil
		p.Text = []byte("hello")
		res := f.ps.Send(context.Background(), p)
		if res.Exit != exitCheckFailedTyped || res.Reason != "typed_check_failed" {
			t.Fatalf("post-paste session check failure res = %+v, want exit=%d reason=typed_check_failed", res, exitCheckFailedTyped)
		}
		if f.pasteCount() != 1 {
			t.Fatalf("pasteCount = %d, want 1", f.pasteCount())
		}
		if len(f.sentKeys()) != 0 {
			t.Fatalf("Enter must not be sent after post-paste check failure; keys=%v", f.sentKeys())
		}
	})

	t.Run("failure_after_typing_tmux_identity_before_enter_returns_typed_check_failed", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "fail_id_after_paste"), []byte("1"), 0o600)
		p := f.base
		p.Gate = ""
		p.LenSpec = "5"
		p.Keys = nil
		p.Text = []byte("hello")
		res := f.ps.Send(context.Background(), p)
		if res.Exit != exitCheckFailedTyped || res.Reason != "typed_check_failed" || res.CheckLookup != "tmux_identity" {
			t.Fatalf("post-paste tmux_identity failure res = %+v, want exit=%d typed_check_failed/tmux_identity", res, exitCheckFailedTyped)
		}
		if f.pasteCount() != 1 || len(f.sentKeys()) != 0 {
			t.Fatalf("pasteCount=%d keys=%v, want paste=1 keys=[]", f.pasteCount(), f.sentKeys())
		}
	})

	t.Run("failure_after_first_key_returns_partial_sent_check_failed", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		_ = os.WriteFile(filepath.Join(f.stateDir, "fail_id_after_key"), []byte("1"), 0o600)
		p := f.base
		p.Keys = []string{"Down", "Enter"}
		res := f.ps.Send(context.Background(), p)
		if res.Exit != exitPartialSent || res.Reason != "check_failed" || res.KeysSent != 1 {
			t.Fatalf("post-key check failure res = %+v, want exit=%d reason=check_failed keys_sent=1", res, exitPartialSent)
		}
		if keys := f.sentKeys(); len(keys) != 1 || keys[0] != "Down" {
			t.Fatalf("keys = %v, want only [Down]", keys)
		}
	})

	t.Run("concurrent_sends_race_safe", func(t *testing.T) {
		f := newFrontCheckFixture(t, "claude", sid)
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := f.base
				p.OpID = proto.NewOpID(time.Now())
				res := f.ps.Send(context.Background(), p)
				if res.Exit != 0 {
					t.Errorf("concurrent send exit=%d res=%+v", res.Exit, res)
				}
			}()
		}
		wg.Wait()
	})
}
