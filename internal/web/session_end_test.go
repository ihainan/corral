package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func TestRemoteSessionAlreadyGone(t *testing.T) {
	cases := []struct {
		persistence string
		out         string
		want        bool
	}{
		{store.PersistTmux, "can't find session: work\n", true},
		{store.PersistTmux, "no server running on /tmp/tmux-1000/default\n", true},
		{store.PersistHerdr, "server is not running or cannot be reached at /home/alice/.config/herdr/sessions/lab/herdr.sock: No such file or directory (os error 2)\n", true},
		// Narrowing: generic "not running" / "does not exist" or cross-mux outputs must NOT match.
		{store.PersistTmux, "service not running\n", false},
		{store.PersistTmux, "file does not exist\n", false},
		{store.PersistTmux, "server is not running or cannot be reached at /tmp/herdr.sock\n", false},
		{store.PersistHerdr, "not running\n", false},
		{store.PersistHerdr, "does not exist\n", false},
		{store.PersistHerdr, "can't find session: lab\n", false},
		{store.PersistNone, "can't find session: work\n", false},
	}
	for _, tc := range cases {
		if got := remoteSessionAlreadyGone(tc.persistence, []byte(tc.out)); got != tc.want {
			t.Errorf("remoteSessionAlreadyGone(%q, %q) = %v, want %v", tc.persistence, tc.out, got, tc.want)
		}
	}
}

func TestEndSessionCommands(t *testing.T) {
	tc := tmuxKillSessionCommand("work-1")
	if !strings.Contains(tc, `tmux kill-session -t "=$1"`) || !strings.HasSuffix(tc, ` 'work-1'`) {
		t.Fatalf("unexpected tmuxKillSessionCommand: %s", tc)
	}
	hcNamed := herdrStopSessionCommand("dev-2")
	if !strings.Contains(hcNamed, `herdr --session "$1" server stop`) || !strings.HasSuffix(hcNamed, ` 'dev-2'`) {
		t.Fatalf("unexpected herdrStopSessionCommand(named): %s", hcNamed)
	}
	hcDef := herdrStopSessionCommand("")
	if !strings.Contains(hcDef, `exec herdr server stop`) || !strings.HasSuffix(hcDef, ` ''`) {
		t.Fatalf("unexpected herdrStopSessionCommand(default): %s", hcDef)
	}
}

// fakeMuxEndHost creates an SSH test host with fake `tmux` and `herdr` binaries
// recording every kill-session / server stop invocation into logFile.
func fakeMuxEndHost(t *testing.T, h *harness, admin *client) (float64, string) {
	t.Helper()
	home := t.TempDir()
	logFile := filepath.Join(home, "end_calls.log")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	tmuxScript := `#!/bin/sh
LOG="` + logFile + `"
if [ "$1" = "-u" ]; then shift; fi
cmd="$1"; shift
case "$cmd" in
  list-sessions)
    printf 'work|1|1\n'
    exit 0
    ;;
  kill-session)
    printf 'tmux kill-session %s\n' "$*" >> "$LOG"
    exit 0
    ;;
  new-session|attach-session)
    printf 'attached\n'
    read x
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	herdrScript := `#!/bin/sh
LOG="` + logFile + `"
sess=""
if [ "$1" = "--session" ]; then
  sess="$2"
  shift 2
fi
if [ "$1" = "server" ] && [ "$2" = "stop" ]; then
  printf 'herdr session=%s server stop\n' "$sess" >> "$LOG"
  exit 0
fi
if [ "$1" = "session" ] && [ "$2" = "list" ]; then
  printf '[{"name":"default","default":true,"running":true},{"name":"lab","default":false,"running":true}]\n'
  exit 0
fi
printf 'herdr attached %s\n' "$sess"
read x
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(tmuxScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "herdr"), []byte(herdrScript), 0o755); err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(t.TempDir(), "sys")
	if err := os.MkdirAll(sys, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"sh"} {
		if p, err := exec.LookPath(tool); err == nil {
			_ = os.Symlink(p, filepath.Join(sys, tool))
		}
	}
	srv := h.sshServer(home)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux") || strings.Contains(cmd, "herdr")
	}, "PATH="+sys))

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "endbox", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	return r.json()["id"].(float64), logFile
}

func TestEndSessionTmuxHerdrAndAudit(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	hostID, logFile := fakeMuxEndHost(t, h, admin)

	// 1. Open tmux session "work".
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	tmuxSID := r.json()["id"].(string)

	// Unauthenticated and non-owner requests are rejected.
	anon := &client{h: h}
	mustStatus(t, anon.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 401, "anon forbidden")
	mustStatus(t, bob.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 404, "other user forbidden")

	// Owner ends tmux session -> kills remote tmux session, closes tab, writes audit log.
	mustStatus(t, admin.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 200, "end tmux session")
	if b, err := os.ReadFile(logFile); err != nil || !strings.Contains(string(b), "tmux kill-session -t =work") {
		t.Fatalf("expected tmux kill-session -t =work, got %q err=%v", string(b), err)
	}

	// 2. Open named herdr session "lab" and end it.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr", "name": "lab"},
	})
	mustStatus(t, r, 201, "open herdr lab")
	herdrNamedSID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/sessions/"+herdrNamedSID+"/end", nil), 200, "end herdr lab")
	if b, err := os.ReadFile(logFile); err != nil || !strings.Contains(string(b), "herdr session=lab server stop") {
		t.Fatalf("expected herdr --session lab server stop, got %q err=%v", string(b), err)
	}

	// 3. Open default herdr session ("") and end it.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "herdr", "name": ""},
	})
	mustStatus(t, r, 201, "open herdr default")
	herdrDefSID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/sessions/"+herdrDefSID+"/end", nil), 200, "end herdr default")
	if b, err := os.ReadFile(logFile); err != nil || !strings.Contains(string(b), "herdr session= server stop") {
		t.Fatalf("expected herdr default server stop, got %q err=%v", string(b), err)
	}

	// 4. Open plain SSH shell session and end it (closes directly without remote mux kill).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, 201, "open shell")
	shellSID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/sessions/"+shellSID+"/end", nil), 200, "end shell")

	// All ended sessions are closed on the gateway.
	r = admin.do("GET", "/api/sessions", nil)
	mustStatus(t, r, 200, "list sessions")
	var listed []map[string]any
	if err := json.Unmarshal(r.Body, &listed); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(listed) != 0 {
		t.Fatalf("expected 0 remaining sessions, got %d: %s", len(listed), r.Body)
	}

	// Audit log contains session.end entries with host, session name, and persistence type.
	r = admin.do("GET", "/api/admin/audit?action=session.end", nil)
	mustStatus(t, r, 200, "audit list")
	body := string(r.Body)
	for _, want := range []string{`"session.end"`, `"endbox"`, `"work"`, `"tmux"`, `"lab"`, `"herdr"`, `"default"`, `"none"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit response missing %s: %s", want, body)
		}
	}
}

func TestEndSessionNotConnectedReturns409(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	hostID, _ := fakeMuxEndHost(t, h, admin)

	// Open a tmux session and disconnect its underlying SSH transport while
	// keeping the tab registered in s.terms.
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	sid := r.json()["id"].(string)

	const adminUID int64 = 1 // first account created by h.admin()
	sess, err := h.srv.terms.Get(adminUID, sid)
	if err != nil {
		t.Fatal(err)
	}
	sess.Close("network dropped")

	// Ending a disconnected tmux session must fail with 409 not_connected
	// and MUST NOT silently remove the tab or write a session.end audit entry.
	endResp := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
	mustStatus(t, endResp, 409, "disconnected end returns 409")
	if code := endResp.json()["error"]; code != "not_connected" {
		t.Fatalf("expected error code not_connected, got %v (%s)", code, endResp.Body)
	}
	if _, err := h.srv.terms.Get(adminUID, sid); err != nil {
		t.Fatalf("disconnected session tab should remain until user closes it: %v", err)
	}
	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, 200, "audit list")
	if strings.Contains(string(auditResp.Body), `"session.end"`) {
		t.Fatalf("unexpected session.end audit entry for disconnected session: %s", auditResp.Body)
	}
}
