package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/testutil"
)

func TestParseTmuxPrefix(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"C-b", "C-b"},
		{"C-a", "C-a"},
		{"C-A", "C-a"},
		{" C-a \n", "C-a"},
		{"C-Space", "C-Space"},
		{"C-space", "C-Space"},
		{"C-]", "C-]"},
		{"C-[", "C-["},
		{"C-@", "C-@"},
		{"C-^", "C-^"},
		{"C-_", "C-_"},
		{"C--", "C--"},
		{"C-?", "C-?"},
		{"C-2", "C-2"},
		{"C-8", "C-8"},
		{"M-a", "M-a"},
		{"M-A", "M-A"},
		{"M-1", "M-1"},
		{"M-Space", "M-Space"},
		{"M-`", "M-`"},
		{"M-/", "M-/"},
		{"C-M-a", "C-M-a"},
		{"M-C-a", "C-M-a"},
		{"C-M-Space", "C-M-Space"},
		{"M-C-]", "C-M-]"},
	}
	for _, tc := range valid {
		got, ok := parseTmuxPrefix(tc.in)
		if !ok || got != tc.want {
			t.Errorf("parseTmuxPrefix(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"\n",
		"None",
		"none",
		"b",
		"a",
		"`",
		"F1",
		"Enter",
		"Space",
		"S-a",
		"C-",
		"M-",
		"C-M-",
		"C-C-a",
		"M-M-a",
		"C-ab",
		"C-1",
		"C-0",
		"C-9",
		`C-\`,
		`M-"`,
		`M-'`,
		`M-\`,
		`M-,`,
		"C-a c",
		"C-a\nC-b",
		"C-a;id",
		"C-\x01",
		"M-\x1b",
		"C-aaaaaaaaaaaaaaaaaa",
	}
	for _, in := range invalid {
		if got, ok := parseTmuxPrefix(in); ok || got != "" {
			t.Errorf("parseTmuxPrefix(%q) = (%q, %v), want (\"\", false)", in, got, ok)
		}
	}
}

func TestTmuxPrefixReadOnOpenAndFallbacks(t *testing.T) {
	cases := []struct {
		name           string
		showOptionsSh  string
		timeout        time.Duration
		wantTmuxPrefix string
	}{
		{
			name:           "session override C-a",
			showOptionsSh:  `if [ "$1" = "-v" ]; then echo "C-a"; else echo "C-b"; fi`,
			wantTmuxPrefix: "C-a",
		},
		{
			name:           "global prefix M-a when session override empty",
			showOptionsSh:  `if [ "$1" = "-gv" ]; then echo "M-a"; fi`,
			wantTmuxPrefix: "M-a",
		},
		{
			name:           "invalid prefix output falls back to empty (C-b)",
			showOptionsSh:  `echo "C-b; rm -rf /"`,
			wantTmuxPrefix: "",
		},
		{
			name:           "command failure falls back to empty (C-b)",
			showOptionsSh:  `exit 1`,
			wantTmuxPrefix: "",
		},
		{
			name:           "timeout falls back to empty (C-b)",
			showOptionsSh:  `sleep 2; echo "C-a"`,
			timeout:        200 * time.Millisecond,
			wantTmuxPrefix: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.timeout > 0 {
				old := tmuxPrefixTimeout
				tmuxPrefixTimeout = tc.timeout
				t.Cleanup(func() { tmuxPrefixTimeout = old })
			}

			h := newHarness(t)
			admin := h.admin()
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}

			pidsFile := filepath.Join(home, "all.pids")
			tmuxScript := `#!/bin/sh
PIDS="` + pidsFile + `"
printf '%s\n' "$$" >> "$PIDS"
if [ "$1" = "-u" ]; then shift; fi
if [ "$1" = "-L" ] || [ "$1" = "-S" ]; then shift 2; fi
case "$1" in
  list-sessions|ls)
    shift
    fmt=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-F" ]; then fmt="$2"; shift 2; continue; fi
      shift
    done
    case "$fmt" in
      *'#{session_id}'*) printf '$1\037work\n' ;;
      *) printf 'work\t1\t0\t1700000000\t1700000000\tbash\n' ;;
    esac
    exit 0
    ;;
  display-message)
    printf '$1\n'
    exit 0
    ;;
  show-options)
    shift
    ` + tc.showOptionsSh + `
    exit 0
    ;;
  attach-session|new-session)
    printf 'tmux attached\n'
    while sleep 1; do :; done
    ;;
esac
exit 0
`
			if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(tmuxScript), 0o755); err != nil {
				t.Fatal(err)
			}
			sys := filepath.Join(t.TempDir(), "sys")
			if err := os.MkdirAll(sys, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"sh", "sleep", "cat"} {
				if p, err := exec.LookPath(tool); err == nil {
					_ = os.Symlink(p, filepath.Join(sys, tool))
				}
			}
			srv := h.sshServer(home)
			srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
				return strings.Contains(cmd, "tmux")
			}, "PATH="+sys))
			t.Cleanup(func() {
				srv.Close()
				killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
				time.Sleep(30 * time.Millisecond)
				killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
			})

			r := admin.do("POST", "/api/hosts", map[string]any{
				"name": "tbox", "address": "127.0.0.1", "port": srv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass",
				"persistence": "tmux", "tmux_session": "work",
			})
			mustStatus(t, r, 201, "create host")
			hostID := r.json()["id"].(float64)

			r = admin.do("POST", "/api/sessions", map[string]any{
				"host_id": hostID,
				"open":    map[string]any{"kind": "tmux", "name": "work"},
			})
			mustStatus(t, r, 201, "open tmux session")
			got, _ := r.json()["tmux_prefix"].(string)
			if got != tc.wantTmuxPrefix {
				t.Fatalf("tmux_prefix = %q, want %q (body: %s)", got, tc.wantTmuxPrefix, r.Body)
			}
		})
	}
}
