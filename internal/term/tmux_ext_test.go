package term

import (
	"strings"
	"testing"
)

func TestTmuxSocketSanitization(t *testing.T) {
	valid := []string{
		"",
		"work",
		"dev_1.sock-2",
		"/tmp/tmux.sock",
		"/run/user/1000/tmux/custom.sock",
		"/tmp/dir with space/tmux.sock",
		"/" + strings.Repeat("a", 255),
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
		strings.Repeat("a", 65),
		"/" + strings.Repeat("a", 256),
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
