package term

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTmuxSocketSanitization(t *testing.T) {
	valid := []string{
		"",
		"work",
		"dev_1.sock-2",
		"/tmp/tmux.sock",
		"/run/user/1000/tmux/custom.sock",
		"/tmp/dir with space/tmux.sock",
		"/" + strings.Repeat("a", 99),
	}
	for _, s := range valid {
		if got := sanitizeTmuxSocket(s); got != s {
			t.Errorf("sanitizeTmuxSocket(%q) = %q, want %q", s, got, s)
		}
	}

	invalid := []string{
		"-f",
		"-Lfoo",
		"--version",
		".",
		"..",
		"../etc/passwd",
		"foo;id",
		"$(whoami)",
		"a`id`",
		"a b",
		"foo\nbar",
		"foo\rbar",
		"/tmp/bad\npath",
		"/tmp/bad\x00path",
		"/tmp/bad\x1bpath",
		"/tmp/bad\x7fpath",
		`/tmp/back\slash.sock`,
		`/tmp/\141.sock`,
		"/tmp/team,dev.sock",
		strings.Repeat("a", 65),
		"/" + strings.Repeat("a", 100),
		"relative/path",
	}
	for _, s := range invalid {
		if got := sanitizeTmuxSocket(s); got != "" {
			t.Errorf("sanitizeTmuxSocket(%q) = %q, want empty", s, got)
		}
	}
}

func TestTmuxStartCommandsCustomSocketAndSessionID(t *testing.T) {
	t.Run("attach by session id with -L socket", func(t *testing.T) {
		cmd := TmuxAttachCommandWithSocket("my work:1", "$12", "custom-sock")
		if !strings.Contains(cmd, `exec_tmux attach-session -t "$tid"`) {
			t.Fatalf("expected $tid attach target: %s", cmd)
		}
		if strings.Contains(cmd, `attach-session -t "=$1"`) {
			t.Fatalf("must not build name-based attach target: %s", cmd)
		}
		if !strings.HasSuffix(cmd, ` 'my work:1' 'custom-sock' '$12'`) {
			t.Fatalf("expected shell-quoted args at end: %s", cmd)
		}
	})

	t.Run("attach with -S absolute path", func(t *testing.T) {
		cmd := TmuxAttachCommandWithSocket("-dash", "$3", "/tmp/my.sock")
		if !strings.HasSuffix(cmd, ` '-dash' '/tmp/my.sock' '$3'`) {
			t.Fatalf("unexpected command: %s", cmd)
		}
	})

	t.Run("new session with custom socket and injection-looking name", func(t *testing.T) {
		cmd := TmuxNewCommandWithSocket("a;echo pwn $(id)", "/tmp/s.sock")
		if !strings.Contains(cmd, `exec_tmux new-session -s "$1" \; set-option -q mouse on`) {
			t.Fatalf("unexpected new-session script: %s", cmd)
		}
		if strings.Contains(cmd, `-t "=$1:"`) {
			t.Fatalf("must not construct name-based -t target: %s", cmd)
		}
		if !strings.HasSuffix(cmd, ` 'a;echo pwn $(id)' '' '/tmp/s.sock'`) {
			t.Fatalf("expected safe single-quoted positional args: %s", cmd)
		}
	})

	t.Run("invalid socket and session id are stripped", func(t *testing.T) {
		cmd := TmuxCommandWithSocket("main", "not-an-id;rm -rf /", "-f;id")
		if !strings.HasSuffix(cmd, ` 'main' '' '' ''`) {
			t.Fatalf("expected invalid socket and session id stripped, got: %s", cmd)
		}
	})
}

func TestTmuxStartCommandsUnsetInheritedTmuxEnvAndVerifyName(t *testing.T) {
	cmds := map[string]string{
		"start":  TmuxCommandWithSocket("work", "$5", ""),
		"attach": TmuxAttachCommandWithSocket("work", "$5", ""),
		"new":    TmuxNewCommandWithSocket("work", ""),
	}
	for label, cmd := range cmds {
		if !strings.Contains(cmd, "unset TMUX TMUX_PANE;") {
			t.Fatalf("%s command must unset TMUX and TMUX_PANE: %s", label, cmd)
		}
	}

	// Execute attach and new scripts against a stub tmux with inherited TMUX/TMUX_PANE set.
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
if [ -n "${TMUX:-}" ] || [ -n "${TMUX_PANE:-}" ]; then
  echo "LEAKED TMUX=$TMUX TMUX_PANE=$TMUX_PANE" >&2
  exit 99
fi
for a in "$@"; do
  case "$a" in
    display-message)
      printf '%s\n' "${STUB_NAME:-work}"
      exit 0
      ;;
    has-session|set-option) exit 0 ;;
    attach-session|new-session)
      echo "OK:$*"
      exit 0
      ;;
  esac
done
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(cmd string, extraEnv ...string) ([]byte, error) {
		c := exec.Command("sh", "-c", cmd)
		c.Env = append([]string{
			"HOME=" + home,
			"PATH=/usr/bin:/bin",
			"TMUX=/tmp/inherited-other.sock,9999,0",
			"TMUX_PANE=%77",
		}, extraEnv...)
		return c.CombinedOutput()
	}

	for label, cmd := range cmds {
		out, err := run(cmd, "STUB_NAME=work")
		if err != nil {
			t.Fatalf("%s failed with inherited TMUX env: %v\n%s", label, err, out)
		}
		if !strings.Contains(string(out), "OK:") {
			t.Fatalf("%s unexpected output: %q", label, out)
		}
	}

	// Defense-in-depth (#2): attach refuses when $5 currently has a different name.
	for _, label := range []string{"start", "attach"} {
		out, err := run(cmds[label], "STUB_NAME=different-session")
		if err == nil {
			t.Fatalf("%s unexpectedly attached when $5 name mismatched: %q", label, out)
		}
	}
}

func TestMuxProbeDetectsTmuxMismatch(t *testing.T) {
	now := time.Now()
	p := newMuxProbe("deadbeef01234567", now)
	input := "pre\x1b]777;corral-mux-mismatch;deadbeef01234567\x07post"
	var got []byte
	var sawFB bool
	for i := 0; i < len(input); i++ {
		out, fb := p.filter([]byte{input[i]}, now.Add(time.Millisecond))
		got = append(got, out...)
		if fb {
			sawFB = true
		}
	}
	if string(got) != "prepost" {
		t.Fatalf("filtered = %q, want prepost", string(got))
	}
	if sawFB {
		t.Fatal("mismatch must not trigger plain-shell fallback")
	}
	if !p.mismatch || !p.done {
		t.Fatalf("mismatch=%v done=%v, want true/true", p.mismatch, p.done)
	}
	select {
	case fb := <-p.ch:
		if fb {
			t.Fatal("mismatch channel signal should be false (not fallback)")
		}
	default:
		t.Fatal("mismatch marker was not signaled on p.ch")
	}
}
