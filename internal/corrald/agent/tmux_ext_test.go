//go:build linux

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/proto"
)

func TestTmuxExecutorValidateArgsSocketAndInjection(t *testing.T) {
	validSockets := []string{
		"",
		"work",
		"team.sock_1-a",
		"/tmp/tmux-custom.sock",
		"/run/user/1000/my tmux.sock",
		"/" + strings.Repeat("x", 99),
	}
	for _, s := range validSockets {
		if !ValidTmuxSocket(s) {
			t.Errorf("ValidTmuxSocket(%q) = false, want true", s)
		}
	}

	invalidSockets := []string{
		"-f",
		"-Lfoo",
		"--help",
		".",
		"..",
		"foo;id",
		"$(id)",
		"a`id`",
		"sock\nname",
		"sock\rname",
		"has space",
		"rel/path",
		"/tmp/bad\npath",
		"/tmp/bad\x00path",
		"/tmp/bad\x1bpath",
		"/tmp/bad\x7fpath",
		`/tmp/back\slash.sock`,
		`/tmp/\141.sock`,
		"/tmp/team,dev.sock",
		strings.Repeat("a", 65),
		"/" + strings.Repeat("a", 100),
	}
	for _, s := range invalidSockets {
		if ValidTmuxSocket(s) {
			t.Errorf("ValidTmuxSocket(%q) = true, want false", s)
		}
		ex := NewTmuxExecutor(t.TempDir())
		if _, err := ex.WithSocket(s); err == nil {
			t.Errorf("WithSocket(%q) succeeded, want error", s)
		}
	}

	validNames := []string{
		"main",
		"hello world",
		"app.v1:dev",
		"中文会话",
		"-dash",
		"--version",
		"a;b$(id)",
		strings.Repeat("a", 256),
	}
	for _, nm := range validNames {
		if !ValidTmuxSessionName(nm) {
			t.Errorf("ValidTmuxSessionName(%q) = false, want true", nm)
		}
	}

	invalidNames := []string{
		"",
		"line1\nline2",
		"bad\rname",
		"bad\x00name",
		"bad\x1b]0;title\x07",
		"bad\x7fname",
		"bad\u0085name",
		strings.Repeat("a", 257),
		strings.Repeat("中", 86), // 258 UTF-8 bytes
	}
	for _, nm := range invalidNames {
		if ValidTmuxSessionName(nm) {
			t.Errorf("ValidTmuxSessionName(%q) = true, want false", nm)
		}
	}

	// validateTmuxArgs accepts -L name, -S /abs/path, and $N or valid session target,
	// and rejects injection attempts.
	goodArgs := [][]string{
		{"-L", "work", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-S", "/tmp/custom.sock", "-u", "display-message", "-p", "-t", "$12", tmuxFormatSessionPane},
		{"-S", "/tmp/custom.sock", "-u", "display-message", "-p", "-t", "=work_1:", tmuxFormatSessionPane},
		{"-S", "/tmp/custom.sock", "-u", "display-message", "-p", "-t", "%1", tmuxFormatPaneIdentity},
		{"-L", "work", "-u", "capture-pane", "-p", "-t", "%2"},
		{"-S", "/tmp/custom.sock", "send-keys", "-t", "%2", "Enter"},
	}
	for _, args := range goodArgs {
		if err := validateTmuxArgs(args); err != nil {
			t.Errorf("validateTmuxArgs(%v) = %v, want nil", args, err)
		}
	}

	badArgs := [][]string{
		{"-L", "-f", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-L", "..", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-L", "a;id", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-L", "$(id)", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-S", "relative/sock", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-S", "/tmp/a\nb", "-u", "display-message", "-p", "-t", "$0", tmuxFormatSessionPane},
		{"-S", "/tmp/ok", "-u", "display-message", "-p", "-t", "=a;b:", tmuxFormatSessionPane},
		{"-S", "/tmp/ok", "-u", "display-message", "-p", "-t", "=a.b:", tmuxFormatSessionPane},
		{"-S", "/tmp/ok", "-u", "display-message", "-p", "-t", "=bad\nname:", tmuxFormatSessionPane},
		{"-S", "/tmp/ok", "-u", "display-message", "-p", "-t", "$0", "#{#(id)}"},
	}
	for _, args := range badArgs {
		if err := validateTmuxArgs(args); err == nil {
			t.Errorf("validateTmuxArgs(%v) = nil, want error", args)
		}
	}
}

func TestTmuxExecutorRealTmuxCustomSocketAndArbitrarySessionName(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux binary not available")
	}
	tmpDir, err := os.MkdirTemp("", "tx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	sockPath := filepath.Join(tmpDir, "s.sock")

	runTmux := func(args ...string) string {
		t.Helper()
		full := append([]string{"-u", "-S", sockPath}, args...)
		out, err := exec.Command(tmuxBin, full...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v failed: %v\n%s", full, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		_ = exec.Command(tmuxBin, "-u", "-S", sockPath, "kill-server").Run()
	})

	sessID := runTmux("new-session", "-d", "-P", "-F", "#{session_id}", "-s", "my work:1 中文")
	paneID := runTmux("display-message", "-p", "-t", sessID, "#{pane_id}")
	srvPID := runTmux("display-message", "-p", "-t", sessID, "#{pid}")
	if !tmuxSessionIDRe.MatchString(sessID) || !tmuxPaneIDRe.MatchString(paneID) {
		t.Fatalf("unexpected ids: sessID=%q paneID=%q", sessID, paneID)
	}

	// Also create a dash-prefixed session name on the same custom socket.
	dashID := runTmux("new-session", "-d", "-P", "-F", "#{session_id}", "-s", "-dash")
	if !tmuxSessionIDRe.MatchString(dashID) {
		t.Fatalf("unexpected dashID=%q", dashID)
	}

	// Copy tmux binary into a controlled 0755 root so ValidateTmuxBinary does
	// not depend on sandbox/host /usr ownership.
	safeRoot := filepath.Join(t.TempDir(), "trusted-root")
	binDir := filepath.Join(safeRoot, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(safeRoot, 0o755)
	_ = os.Chmod(binDir, 0o755)
	tmuxBytes, err := os.ReadFile(tmuxBin)
	if err != nil {
		t.Fatal(err)
	}
	copiedTmux := filepath.Join(binDir, "tmux")
	if err := os.WriteFile(copiedTmux, tmuxBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(copiedTmux, 0o755)
	t.Cleanup(daemon.SetTrustedTmuxCheckRootForTest(safeRoot))

	baseExec := NewTmuxExecutorWithPath(tmpDir, copiedTmux, uint32(os.Geteuid()))
	customExec, err := baseExec.WithSocket(sockPath)
	if err != nil {
		t.Fatalf("WithSocket(%q): %v", sockPath, err)
	}

	ctx := context.Background()
	raw, err := customExec.QuerySessionPane(ctx, sessID)
	if err != nil {
		t.Fatalf("QuerySessionPane(%q): %v", sessID, err)
	}
	if !strings.Contains(string(raw), paneID) || !strings.Contains(string(raw), srvPID) {
		t.Fatalf("QuerySessionPane output %q missing paneID=%q or srvPID=%q", string(raw), paneID, srvPID)
	}

	gotPID, gotSID, gotPane, err := customExec.QueryPaneIdentity(ctx, paneID)
	if err != nil {
		t.Fatalf("QueryPaneIdentity(%q): %v", paneID, err)
	}
	if gotPID != srvPID || gotSID != sessID || gotPane != paneID {
		t.Fatalf("QueryPaneIdentity = (%q, %q, %q), want (%q, %q, %q)", gotPID, gotSID, gotPane, srvPID, sessID, paneID)
	}

	// Locator.Locate with TmuxSocket and TmuxSessionID finds the pane on the custom socket.
	loc, err := NewLocator(LocatorOptions{Home: tmpDir, Tmux: baseExec})
	if err != nil {
		t.Fatalf("NewLocator: %v", err)
	}
	locOut := string(loc.Locate(ctx, proto.AgentLocateParams{
		Mode:          "tmux",
		TmuxName:      "my work_1 中文",
		TmuxPane:      paneID,
		TmuxSessionID: sessID,
		TmuxServerPID: srvPID,
		TmuxSocket:    sockPath,
	}))
	if !strings.Contains(locOut, "tmux="+paneID+" "+srvPID) {
		t.Fatalf("Locate missing expected tmux= record: %q", locOut)
	}
	if !strings.Contains(locOut, "panetty=/dev/") {
		t.Fatalf("Locate missing panetty= record: %q", locOut)
	}
	if strings.Contains(locOut, "paneother=1") || strings.Contains(locOut, "panemissing=1") {
		t.Fatalf("Locate reported unexpected pane mismatch: %q", locOut)
	}
}

func TestPaneLockFilenameAndLockIsolationAcrossSockets(t *testing.T) {
	defEmpty := PaneLockFilenameWithSocket("tmux", "%0", "")
	defStd := PaneLockFilenameWithSocket("tmux", "%0", "/tmp/tmux-1000/default")
	if defEmpty != PaneLockFilename("tmux", "%0") {
		t.Fatalf("default empty socket filename = %q, want %q", defEmpty, PaneLockFilename("tmux", "%0"))
	}
	if defEmpty != defStd {
		t.Fatalf("default socket path must share lock with empty socket: %q vs %q", defEmpty, defStd)
	}

	sockA := PaneLockFilenameWithSocket("tmux", "%0", "/tmp/tmux-1000/sockA")
	sockB := PaneLockFilenameWithSocket("tmux", "%0", "/tmp/tmux-1000/sockB")
	if sockA == defEmpty || sockB == defEmpty || sockA == sockB {
		t.Fatalf("custom sockets must get distinct lock filenames: default=%q A=%q B=%q", defEmpty, sockA, sockB)
	}
	// herdr ignores tmux socket parameter.
	if got := PaneLockFilenameWithSocket("herdr", "w1:p1", "/tmp/tmux-1000/sockA"); got != PaneLockFilename("herdr", "w1:p1") {
		t.Fatalf("herdr lock filename affected by tmux socket: %q", got)
	}

	// Concurrent locks on "%0" across different tmux sockets must not block each other,
	// while the same socket + pane still serializes.
	runDir := t.TempDir()
	ps := NewPaneSender(nil, nil, nil, nil)
	ps.SetRuntimeDirForTest(runDir)
	ps.SetLockTimeoutForTest(150 * time.Millisecond)

	relA, okA := ps.acquirePaneLockWithSocket(context.Background(), "tmux", "%0", "/tmp/tmux-1000/sockA")
	if !okA {
		t.Fatal("acquire sockA failed")
	}
	defer relA()

	relB, okB := ps.acquirePaneLockWithSocket(context.Background(), "tmux", "%0", "/tmp/tmux-1000/sockB")
	if !okB {
		t.Fatal("acquire sockB blocked by sockA on same pane %0")
	}
	defer relB()

	if relDup, okDup := ps.acquirePaneLockWithSocket(context.Background(), "tmux", "%0", "/tmp/tmux-1000/sockA"); okDup {
		relDup()
		t.Fatal("same socket + pane unexpectedly acquired concurrently")
	}
}
