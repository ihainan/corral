//go:build linux

package web

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/corrald/agent"
)

// #13: SSH convoGated and corrald PaneSender must generate identical per-pane
// lock filenames across default and custom tmux sockets, and isolate panes
// sharing "%0" across different tmux servers.
func TestTmuxPaneSendLockMatchesCorraldAcrossSockets(t *testing.T) {
	sockets := []string{
		"",
		"/tmp/tmux-1000/default",
		"sockA",
		"/tmp/tmux-1000/sockA",
		"/tmp/corral-custom.sock",
	}
	seen := map[string]string{}
	for _, sock := range sockets {
		cmd := convoGatedWithTmux("free", "tmux", "work", "%0", "", 100, 1, "", "keys", []string{"Enter"}, 0, tmuxTargetID{
			SessionID:  "$1",
			SocketPath: sock,
		})
		// Extract the exact `_lname="..."` assignment from the generated SSH script.
		var lnameExpr string
		for _, line := range strings.Split(cmd, "\n") {
			if strings.HasPrefix(line, "_lname=") {
				lnameExpr = line
				break
			}
		}
		if lnameExpr == "" {
			t.Fatalf("socket %q: could not find _lname assignment in convoGatedWithTmux", sock)
		}
		// Unescape the outer single-quoted sh -c wrapper ('\'' -> ').
		lnameUnquoted := strings.ReplaceAll(lnameExpr, `'\''`, `'`)
		out, err := exec.Command("sh", "-c", "mode=tmux; p='%0'; "+lnameUnquoted+`; printf '%s' "$_lname"`).Output()
		if err != nil {
			t.Fatalf("socket %q: shell eval failed: %v", sock, err)
		}
		sshLock := string(out)
		corraldLock := agent.PaneLockFilenameWithSocket("tmux", "%0", sock)
		if sshLock != corraldLock {
			t.Fatalf("socket %q: SSH lock %q != corrald lock %q", sock, sshLock, corraldLock)
		}
		if sock != "" && sock != "/tmp/tmux-1000/default" {
			if prev, dup := seen[sshLock]; dup {
				t.Fatalf("custom sockets %q and %q collided on lock %q", prev, sock, sshLock)
			}
			seen[sshLock] = sock
		}
	}
	if agent.PaneLockFilenameWithSocket("tmux", "%0", "") != agent.PaneLockFilenameWithSocket("tmux", "%0", "/tmp/tmux-1000/default") {
		t.Fatal("empty and standard default tmux socket paths must share the same lock filename")
	}
	if agent.PaneLockFilenameWithSocket("tmux", "%0", "") == agent.PaneLockFilenameWithSocket("tmux", "%0", "sockA") {
		t.Fatal("default socket and custom socket sockA must not share the same lock filename")
	}
}
