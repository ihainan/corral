package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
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
		// Herdr: only missing socket file ("No such file or directory") counts as already stopped.
		{store.PersistHerdr, "server is not running or cannot be reached at /home/alice/.config/herdr/sessions/lab/herdr.sock: No such file or directory (os error 2)\n", true},
		{store.PersistHerdr, "server is not running or cannot be reached at /home/alice/.config/herdr/sessions/lab/herdr.sock: Permission denied (os error 13)\n", false},
		{store.PersistHerdr, "server is not running or cannot be reached at /home/alice/.config/herdr/sessions/lab/herdr.sock: Connection refused (os error 111)\n", false},
		// Narrowing: generic "not running" / "does not exist" or cross-mux outputs must NOT match.
		{store.PersistTmux, "service not running\n", false},
		{store.PersistTmux, "file does not exist\n", false},
		{store.PersistTmux, "server is not running or cannot be reached at /tmp/herdr.sock: No such file or directory\n", false},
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
	vc := tmuxVerifySessionCommand("work-1", "$7")
	if !strings.Contains(vc, `list-sessions -F "#{session_id}${us}#{session_name}"`) || !strings.HasSuffix(vc, ` 'work-1' '$7' ''`) {
		t.Fatalf("unexpected tmuxVerifySessionCommand: %s", vc)
	}
	// Invalid session IDs are stripped so kill-session never targets by name.
	kcBad := tmuxKillSessionCommand("work-1")
	if !strings.HasSuffix(kcBad, ` '' ''`) {
		t.Fatalf("expected non-$id target to be rejected, got: %s", kcBad)
	}
	tc := tmuxKillSessionCommand("$7")
	if !strings.Contains(tc, `sleep 0.5; exec_tmux kill-session -t "$1"`) || !strings.HasSuffix(tc, ` '$7' ''`) {
		t.Fatalf("unexpected tmuxKillSessionCommand: %s", tc)
	}
	hcNamed := herdrStopSessionCommand("dev-2")
	if !strings.Contains(hcNamed, `sleep 0.5;`) || !strings.Contains(hcNamed, `herdr --session "$1" server stop`) || !strings.HasSuffix(hcNamed, ` 'dev-2'`) {
		t.Fatalf("unexpected herdrStopSessionCommand(named): %s", hcNamed)
	}
	hcDef := herdrStopSessionCommand("")
	if !strings.Contains(hcDef, `exec herdr server stop`) || !strings.HasSuffix(hcDef, ` ''`) {
		t.Fatalf("unexpected herdrStopSessionCommand(default): %s", hcDef)
	}
	hcSyncNamed := herdrStopSessionSyncCommand("dev-2")
	if strings.Contains(hcSyncNamed, `sleep 0.5`) || !strings.Contains(hcSyncNamed, `herdr --session "$1" server stop 2>&1`) || !strings.HasSuffix(hcSyncNamed, ` 'dev-2'`) {
		t.Fatalf("unexpected herdrStopSessionSyncCommand(named): %s", hcSyncNamed)
	}
	hcSyncDef := herdrStopSessionSyncCommand("")
	if strings.Contains(hcSyncDef, `sleep 0.5`) || !strings.Contains(hcSyncDef, `herdr server stop 2>&1`) || !strings.HasSuffix(hcSyncDef, ` ''`) {
		t.Fatalf("unexpected herdrStopSessionSyncCommand(default): %s", hcSyncDef)
	}
	for _, sc := range []string{vc, tc, hcNamed, hcDef, hcSyncNamed, hcSyncDef} {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(sc)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sh -n failed for %s: %v\n%s", sc, err, out)
		}
	}
}

type fakeMuxHost struct {
	hostID        float64
	logFile       string
	tmuxMap       string
	herdrState    string
	herdrStopOut  string
	herdrStopExit string
	attached      string
}

// fakeMuxEndHost creates an SSH test host with fake `tmux` and `herdr` binaries
// tracking tmux name->session_id mappings, recording kill-session / server stop
// calls, and terminating the attached fake client when its session is ended.
func fakeMuxEndHost(t *testing.T, h *harness, admin *client) fakeMuxHost {
	t.Helper()
	home := t.TempDir()
	logFile := filepath.Join(home, "end_calls.log")
	tmuxMap := filepath.Join(home, "tmux_sessions.map")
	herdrState := filepath.Join(home, "herdr_sessions.json")
	herdrStopOut := filepath.Join(home, "herdr_stop_out.txt")
	herdrStopExit := filepath.Join(home, "herdr_stop_exit.txt")
	attachedDir := filepath.Join(home, "attached")
	bin := filepath.Join(home, ".local", "bin")
	for _, d := range []string{bin, attachedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(tmuxMap, []byte("work $7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(herdrState, []byte(`{"sessions":[{"name":"default","default":true,"running":true},{"name":"lab","default":false,"running":true}]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmuxScript := `#!/bin/sh
LOG="` + logFile + `"
MAP="` + tmuxMap + `"
ATT="` + attachedDir + `"
if [ "$1" = "-u" ]; then shift; fi
if [ "$1" = "-L" ] || [ "$1" = "-S" ]; then shift 2; fi
cmd="$1"; shift
case "$cmd" in
  list-sessions|ls)
    fmt=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-F" ]; then fmt="$2"; shift 2; continue; fi
      shift
    done
    us=$(printf '\037')
    while read -r nm sid; do
      [ -n "$nm" ] || continue
      case "$fmt" in
        *'#{session_windows}'*) printf '%s%s1%s1%s%s\n' "$sid" "$us" "$us" "$us" "$nm" ;;
        *'#{session_id}'*) printf '%s%s%s\n' "$sid" "$us" "$nm" ;;
        *) printf '%s|1|1\n' "$nm" ;;
      esac
    done < "$MAP"
    exit 0
    ;;
  display-message)
    targ=""
    fmt=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-t" ]; then targ="$2"; shift 2; continue; fi
      if [ "$1" != "-p" ]; then fmt="$1"; fi
      shift
    done
    nm="${targ#=}"
    nm="${nm%:}"
    while read -r n sid; do
      if [ "$n" = "$nm" ] || [ "$sid" = "$nm" ]; then
        case "$fmt" in
          *'#{session_name}'*) printf '%s\n' "$n" ;;
          *'#{pid}'*) printf '1234 /tmp/tmux-1000/default\n' ;;
          *) printf '%s\n' "$sid" ;;
        esac
        exit 0
      fi
    done < "$MAP"
    printf "can't find session: %s\n" "$nm" >&2
    exit 1
    ;;
  has-session)
    targ=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-t" ]; then targ="$2"; shift 2; continue; fi
      shift
    done
    nm="${targ#=}"
    while read -r n sid; do
      if [ "$sid" = "$targ" ] || [ "$n" = "$nm" ]; then
        exit 0
      fi
    done < "$MAP"
    exit 1
    ;;
  kill-session)
    printf 'tmux kill-session %s\n' "$*" >> "$LOG"
    targ=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-t" ]; then targ="$2"; shift 2; continue; fi
      shift
    done
    # Simulate the attached terminal exiting when its tmux session is killed.
    if [ -f "$ATT/tmux-$targ.pid" ]; then
      kill "$(cat "$ATT/tmux-$targ.pid")" 2>/dev/null || true
    fi
    exit 0
    ;;
  new-session|attach-session)
    # Record attached client PID for the session so kill-session terminates it.
    sid="$7"
    printf '%s\n' "$$" > "$ATT/tmux-$sid.pid"
    printf '%s\n' "$$" >> "$ATT/all.pids"
    printf 'attached\n'
    while sleep 1; do :; done
    ;;
  capture-pane)
    printf 'scrollback-line-1\nscrollback-line-2\ncurrent-screen\n\n'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	herdrScript := `#!/bin/sh
LOG="` + logFile + `"
STATE="` + herdrState + `"
STOP_OUT="` + herdrStopOut + `"
STOP_EXIT="` + herdrStopExit + `"
ATT="` + attachedDir + `"
sess=""
if [ "$1" = "--session" ]; then
  sess="$2"
  shift 2
fi
if [ "$1" = "server" ] && [ "$2" = "stop" ]; then
  printf 'herdr session=%s server stop\n' "$sess" >> "$LOG"
  if [ -f "$STOP_OUT" ]; then
    cat "$STOP_OUT"
  fi
  if [ -f "$STOP_EXIT" ]; then
    rc="$(cat "$STOP_EXIT")"
    if [ "$rc" != "0" ]; then
      exit "$rc"
    fi
  fi
  key="${sess:-default}"
  if [ -f "$ATT/herdr-$key.pid" ]; then
    kill "$(cat "$ATT/herdr-$key.pid")" 2>/dev/null || true
  fi
  exit 0
fi
if [ "$1" = "session" ] && [ "$2" = "list" ]; then
  cat "$STATE"
  exit 0
fi
key="${sess:-default}"
printf '%s\n' "$$" > "$ATT/herdr-$key.pid"
printf '%s\n' "$$" >> "$ATT/all.pids"
printf 'herdr attached %s\n' "$sess"
while sleep 1; do :; done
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
	for _, tool := range []string{"sh", "sleep", "cat", "kill"} {
		if p, err := exec.LookPath(tool); err == nil {
			_ = os.Symlink(p, filepath.Join(sys, tool))
		}
	}
	srv := h.sshServer(home)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux") || strings.Contains(cmd, "herdr")
	}, "PATH="+sys))
	// Registered after both t.TempDir() calls so LIFO cleanup stops all spawned
	// fake tmux/herdr processes before temp dirs (and their sleep symlink) go away.
	t.Cleanup(func() {
		srv.Close()
		sweep := func() {
			var files []string
			files = append(files, filepath.Join(attachedDir, "all.pids"))
			if entries, err := os.ReadDir(attachedDir); err == nil {
				for _, e := range entries {
					if strings.HasSuffix(e.Name(), ".pid") {
						files = append(files, filepath.Join(attachedDir, e.Name()))
					}
				}
			}
			killAndWaitPIDs(readPIDFiles(files...), 2*time.Second)
		}
		sweep()
		time.Sleep(30 * time.Millisecond)
		sweep()
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "endbox", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	return fakeMuxHost{
		hostID:        r.json()["id"].(float64),
		logFile:       logFile,
		tmuxMap:       tmuxMap,
		herdrState:    herdrState,
		herdrStopOut:  herdrStopOut,
		herdrStopExit: herdrStopExit,
		attached:      attachedDir,
	}
}

func waitForLogContains(t *testing.T, logFile, needle string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(logFile); err == nil && strings.Contains(string(b), needle) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	b, err := os.ReadFile(logFile)
	t.Fatalf("timed out waiting for %q in %s; got %q err=%v", needle, logFile, string(b), err)
}

func TestEndSessionTmuxHerdrAndAudit(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	fx := fakeMuxEndHost(t, h, admin)

	// 1. Open tmux session "work" (maps to $7).
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	tmuxSID := r.json()["id"].(string)

	// Unauthenticated and non-owner requests are rejected.
	anon := &client{h: h}
	mustStatus(t, anon.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 401, "anon forbidden")
	mustStatus(t, bob.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 404, "other user forbidden")

	// Owner ends tmux session -> returns 200 immediately (not broken by attached exit),
	// delayed kill targets strictly session_id "$7", closes tab, writes requested + ok audits.
	mustStatus(t, admin.do("POST", "/api/sessions/"+tmuxSID+"/end", nil), 200, "end tmux session")
	waitForLogContains(t, fx.logFile, "tmux kill-session -t $7")

	// 2. Open named herdr session "lab" and end it.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "herdr", "name": "lab"},
	})
	mustStatus(t, r, 201, "open herdr lab")
	herdrNamedSID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/sessions/"+herdrNamedSID+"/end", nil), 200, "end herdr lab")
	waitForLogContains(t, fx.logFile, "herdr session=lab server stop")

	// 3. Open default herdr session ("") and end it.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "herdr", "name": ""},
	})
	mustStatus(t, r, 201, "open herdr default")
	herdrDefSID := r.json()["id"].(string)
	mustStatus(t, admin.do("POST", "/api/sessions/"+herdrDefSID+"/end", nil), 200, "end herdr default")
	waitForLogContains(t, fx.logFile, "herdr session= server stop")

	// 4. Open plain SSH shell session and end it (closes directly without remote mux kill).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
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

	// Audit log contains result=requested, result=dispatched (background tmux/herdr
	// stop), and result=ok (direct plain-SSH close) with host, session name, and
	// persistence type.
	r = admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, r, 200, "audit list")
	body := string(r.Body)
	for _, want := range []string{`"session.end"`, `"requested"`, `"dispatched"`, `"ok"`, `"endbox"`, `"work"`, `"tmux"`, `"lab"`, `"herdr"`, `"default"`, `"none"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit response missing %s: %s", want, body)
		}
	}
}

func TestEndSessionTmuxRenamedRefusesWrongSession(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	fx := fakeMuxEndHost(t, h, admin)

	// Open tmux session "work" — attach must automatically bind its immutable session_id "$7".
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	sid := r.json()["id"].(string)

	const adminUID int64 = 1
	sess, err := h.srv.terms.Get(adminUID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got := sess.CurrentTmuxSessionID(); got != "$7" {
		t.Fatalf("expected tmux session_id $7 to be bound automatically on attach, got %q", got)
	}

	// User externally renames $7 -> "old-work" and creates a brand-new tmux session
	// named "work" with session_id "$8".
	if err := os.WriteFile(fx.tmuxMap, []byte("old-work $7\nwork $8\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Ending the Corral tab must refuse with 409 session_mismatch and MUST NOT kill $8 (or $7).
	endResp := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
	mustStatus(t, endResp, 409, "renamed/replaced tmux must return 409")
	if got := endResp.json()["error"]; got != "session_mismatch" {
		t.Fatalf("expected error=session_mismatch, got %v (%s)", got, endResp.Body)
	}
	time.Sleep(700 * time.Millisecond)
	if b, _ := os.ReadFile(fx.logFile); len(b) != 0 {
		t.Fatalf("must not kill any tmux session on mismatch, but log had: %q", string(b))
	}
	if _, err := h.srv.terms.Get(adminUID, sid); err != nil {
		t.Fatalf("tab should remain open after mismatch refusal: %v", err)
	}
	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, 200, "audit list")
	body := string(auditResp.Body)
	for _, want := range []string{`"session.end"`, `"requested"`, `"failed"`, `"session_mismatch"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit missing %s: %s", want, body)
		}
	}
}

// When binding the session_id on attach failed, ending must not bind
// whatever session now has the name (it may be a same-named replacement);
// it refuses with 409 session_unverified and kills nothing.
func TestEndSessionTmuxUnboundRefusesNamedSession(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	fx := fakeMuxEndHost(t, h, admin)

	// No "work" in the map at attach time, so attach-time binding fails.
	if err := os.WriteFile(fx.tmuxMap, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	sid := r.json()["id"].(string)
	const adminUID int64 = 1
	sess, err := h.srv.terms.Get(adminUID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got := sess.CurrentTmuxSessionID(); got != "" {
		t.Fatalf("expected no bound session_id, got %q", got)
	}

	// A same-named session now exists (e.g. created after an external rename).
	if err := os.WriteFile(fx.tmuxMap, []byte("work $8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endResp := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
	mustStatus(t, endResp, 409, "unbound tmux must return 409")
	if got := endResp.json()["error"]; got != "session_unverified" {
		t.Fatalf("expected error=session_unverified, got %v (%s)", got, endResp.Body)
	}
	time.Sleep(700 * time.Millisecond)
	if b, _ := os.ReadFile(fx.logFile); len(b) != 0 {
		t.Fatalf("must not kill any tmux session, but log had: %q", string(b))
	}
	if got := sess.CurrentTmuxSessionID(); got != "" {
		t.Fatalf("end must not bind a session found by name, got %q", got)
	}
	if _, err := h.srv.terms.Get(adminUID, sid); err != nil {
		t.Fatalf("tab should remain open after refusal: %v", err)
	}
}

func TestEndSessionHerdrNotRunningPermissionErrorFails(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	fx := fakeMuxEndHost(t, h, admin)

	// Open named herdr session "lab".
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "herdr", "name": "lab"},
	})
	mustStatus(t, r, 201, "open herdr lab")
	sid := r.json()["id"].(string)

	// Simulate herdr.Discover reporting running:false (e.g. socket permission/connect issue).
	if err := os.WriteFile(fx.herdrState, []byte(`{"sessions":[{"name":"default","default":true,"running":true},{"name":"lab","default":false,"running":false,"connection_error":"Permission denied (os error 13)"}]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Case A: synchronous `herdr server stop` fails with Permission denied ->
	// must NOT treat as gone: return 502, keep tab open, record failed audit.
	if err := os.WriteFile(fx.herdrStopOut, []byte("server is not running or cannot be reached at /tmp/herdr.sock: Permission denied (os error 13)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fx.herdrStopExit, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const adminUID int64 = 1
	endResp := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
	mustStatus(t, endResp, 502, "herdr permission error must return 502")
	if got := endResp.json()["error"]; got != "end_failed" {
		t.Fatalf("expected error=end_failed, got %v (%s)", got, endResp.Body)
	}
	waitForLogContains(t, fx.logFile, "herdr session=lab server stop")
	if _, err := h.srv.terms.Get(adminUID, sid); err != nil {
		t.Fatalf("tab should remain open after permission error: %v", err)
	}
	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, 200, "audit list")
	body := string(auditResp.Body)
	for _, want := range []string{`"session.end"`, `"requested"`, `"failed"`, `"end_failed"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit missing %s: %s", want, body)
		}
	}

	// Case B: synchronous `herdr server stop` reports missing socket ("No such file or directory") ->
	// classified as already gone: returns 200, closes tab, writes gone audit.
	if err := os.WriteFile(fx.herdrStopOut, []byte("server is not running or cannot be reached at /tmp/herdr.sock: No such file or directory (os error 2)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endResp2 := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
	mustStatus(t, endResp2, 200, "missing herdr socket counts as gone")
	if _, err := h.srv.terms.Get(adminUID, sid); err == nil {
		t.Fatalf("tab should be closed after herdr socket is confirmed missing")
	}
	auditResp2 := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp2, 200, "audit list 2")
	if !strings.Contains(string(auditResp2.Body), `"gone"`) {
		t.Fatalf("expected gone audit entry: %s", auditResp2.Body)
	}
}

func TestEndSessionNotConnectedReturns409(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	fx := fakeMuxEndHost(t, h, admin)

	// Open a tmux session and disconnect its underlying SSH transport while
	// keeping the tab registered in s.terms.
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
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

// Item 060: ending a herdr session distinguishes confirmed remote exit
// (status="ended", audit="ok") from unconfirmed delayed stop dispatch
// (status="dispatched", audit="dispatched").
func TestEndSessionConfirmationStatus(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cases := []struct {
		name       string
		open       map[string]any
		wait       time.Duration
		wantStatus string
	}{
		{
			name:       "herdr_confirmed_exit",
			open:       map[string]any{"kind": "herdr", "name": "lab"},
			wait:       3 * time.Second,
			wantStatus: "ended",
		},
		{
			name:       "herdr_unconfirmed_dispatched",
			open:       map[string]any{"kind": "herdr", "name": "lab"},
			wait:       50 * time.Millisecond, // shorter than delayed stop's sleep 0.5
			wantStatus: "dispatched",
		},
		{
			name:       "plain_shell_immediate_ended",
			open:       map[string]any{"kind": "shell"},
			wait:       50 * time.Millisecond,
			wantStatus: "ended",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.stopConfirmWait = tc.wait
			admin := h.admin()
			fx := fakeMuxEndHost(t, h, admin)

			r := admin.do("POST", "/api/sessions", map[string]any{
				"host_id": fx.hostID,
				"open":    tc.open,
			})
			mustStatus(t, r, 201, "open session")
			sid := r.json()["id"].(string)

			endResp := admin.do("POST", "/api/sessions/"+sid+"/end", nil)
			mustStatus(t, endResp, 200, "end session")
			got := endResp.json()["status"]
			if got != tc.wantStatus {
				t.Fatalf("status = %v, want %q (body: %s)", got, tc.wantStatus, endResp.Body)
			}
		})
	}
}

func TestEndSessionUserTmuxAndHerdrWSReason(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	fx := fakeMuxEndHost(t, h, bob)

	// Bob opens tmux "work" and herdr "lab".
	r := bob.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "bob open tmux")
	tmuxSID := r.json()["id"].(string)

	// Ensure the fake tmux attached PID is discoverable under tmux-$7.pid so
	// `tmux kill-session -t $7` kills the attached process during waitForRemoteExit
	// (exercising remote exit while pendingCloseReason is set).
	eventually(t, "fake tmux pid recorded", func() bool {
		matches, _ := filepath.Glob(filepath.Join(fx.attached, "tmux-*.pid"))
		if len(matches) == 0 {
			return false
		}
		pidBytes, err := os.ReadFile(matches[0])
		if err != nil || len(strings.TrimSpace(string(pidBytes))) == 0 {
			return false
		}
		target := filepath.Join(fx.attached, "tmux-$7.pid")
		if matches[0] != target {
			_ = os.WriteFile(target, pidBytes, 0o600)
		}
		return true
	})

	r = bob.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "herdr", "name": "lab"},
	})
	mustStatus(t, r, 201, "bob open herdr")
	herdrSID := r.json()["id"].(string)

	tmuxConn := bob.dialWS(t, "/api/sessions/"+tmuxSID+"/ws")
	herdrConn := bob.dialWS(t, "/api/sessions/"+herdrSID+"/ws")

	tmuxResp := bob.do("POST", "/api/sessions/"+tmuxSID+"/end", nil)
	mustStatus(t, tmuxResp, 200, "user end tmux")
	if got := tmuxResp.json()["status"]; got != "ended" {
		t.Fatalf("tmux end status = %v, want %q (body: %s)", got, "ended", tmuxResp.Body)
	}
	waitForLogContains(t, fx.logFile, "tmux kill-session -t $7")
	st1 := readUntilState(t, tmuxConn, 5*time.Second)
	if st1["state"] != term.StateClosed || st1["reason"] != term.ReasonUserClosed || st1["code"] != float64(0) {
		t.Fatalf("tmux ws state = %v, want state=%q reason=%q code=0", st1, term.StateClosed, term.ReasonUserClosed)
	}

	herdrResp := bob.do("POST", "/api/sessions/"+herdrSID+"/end", nil)
	mustStatus(t, herdrResp, 200, "user end herdr")
	if got := herdrResp.json()["status"]; got != "ended" {
		t.Fatalf("herdr end status = %v, want %q (body: %s)", got, "ended", herdrResp.Body)
	}
	waitForLogContains(t, fx.logFile, "herdr session=lab server stop")
	st2 := readUntilState(t, herdrConn, 5*time.Second)
	if st2["state"] != term.StateClosed || st2["reason"] != term.ReasonUserClosed || st2["code"] != float64(0) {
		t.Fatalf("herdr ws state = %v, want state=%q reason=%q code=0", st2, term.StateClosed, term.ReasonUserClosed)
	}
}

// Item 001: GET /api/sessions/{id}/scrollback captures full tmux scrollback
// history for the session owner and rejects non-owners and non-tmux sessions.
func TestSessionScrollbackEndpoint(t *testing.T) {
	cmd := tmuxScrollbackCommand("work")
	if !strings.Contains(cmd, `capture-pane -p -J -S -3000 -t "$tid:"`) {
		t.Fatalf("unexpected tmuxScrollbackCommand: %s", cmd)
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")
	fx := fakeMuxEndHost(t, h, admin)

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux work")
	tmuxSID := r.json()["id"].(string)

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": fx.hostID,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, 201, "open plain shell")
	shellSID := r.json()["id"].(string)

	cases := []struct {
		name     string
		who      *client
		sid      string
		wantCode int
		wantText string
	}{
		{"unauthenticated", &client{h: h}, tmuxSID, 401, ""},
		{"non_owner", bob, tmuxSID, 404, ""},
		{"plain_shell_rejected", admin, shellSID, 400, ""},
		{"owner_tmux_ok", admin, tmuxSID, 200, "scrollback-line-1\nscrollback-line-2\ncurrent-screen"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.who.do("GET", "/api/sessions/"+tc.sid+"/scrollback", nil)
			mustStatus(t, resp, tc.wantCode, tc.name)
			if tc.wantCode == 200 {
				if got := resp.json()["text"]; got != tc.wantText {
					t.Fatalf("text = %q, want %q", got, tc.wantText)
				}
			}
		})
	}
}
