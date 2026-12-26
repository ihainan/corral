package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

// pickerHost: a host whose tmux (a stand-in under ~/.local/bin, nothing else
// on PATH) has the sessions "work" (2 windows, attached) and "other". With
// herdrList, a herdr stand-in prints it for any command.
func pickerHost(t *testing.T, h *harness, admin *client, withTmux bool, auth string, herdrList ...string) (*testutil.SSHServer, float64) {
	t.Helper()
	home := t.TempDir()
	srv := h.sshServer(home)
	if withTmux {
		bin := filepath.Join(home, ".local", "bin")
		os.MkdirAll(bin, 0o755)
		os.WriteFile(filepath.Join(bin, "tmux"), []byte(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*)
          printf '$0\0372\0371\0371001\037/tmp/tmux-picker/default\037work\n$1\0371\0370\0371001\037/tmp/tmux-picker/default\037other\n' ;;
        *)
          printf '$0\037work\n$1\037other\n' ;;
      esac
      exit 0
      ;;
    display-message)
      tgt=""
      prev=""
      for b in "$@"; do
        if [ "$prev" = "-t" ]; then tgt="$b"; fi
        prev="$b"
      done
      id='$0'
      nm='work'
      case "$tgt" in '$1'*) id='$1'; nm='other' ;; esac
      for b in "$@"; do
        case "$b" in
          *'#{session_id}'*'#{pid}'*'#{socket_path}'*) printf '%s\0371001\037/tmp/tmux-picker/default\n' "$id"; exit 0 ;;
          *'#{session_id}'*) printf '%s\n' "$id"; exit 0 ;;
          *'#{pid}'*) printf '1001 /tmp/tmux-picker/default\n'; exit 0 ;;
          *'#{session_name}'*) printf '%s\n' "$nm"; exit 0 ;;
        esac
      done
      exit 0
      ;;
    attach-session|new-session)
      while IFS= read -r _line; do :; done
      exit 0
      ;;
  esac
done
printf '$0\0372\0371\0371001\037/tmp/tmux-picker/default\037work\n$1\0371\0370\0371001\037/tmp/tmux-picker/default\037other\n'
`), 0o755)
	}
	if len(herdrList) > 0 {
		bin := filepath.Join(home, ".local", "bin")
		os.MkdirAll(bin, 0o755)
		os.WriteFile(filepath.Join(bin, "herdr"), []byte("#!/bin/sh\n[ \"$1\" = session ] && { echo '"+herdrList[0]+"'; exit; }\nread x\n"), 0o755)
	}
	// Only sh on PATH: whatever tmux or herdr this machine has is not seen.
	sys := filepath.Join(t.TempDir(), "sys")
	os.MkdirAll(sys, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message") || strings.Contains(cmd, "herdr")
	}, "PATH="+sys, "SHELL=/nonexistent/shell"))
	if auth == store.AuthAsk {
		rec, err := h.store.CreateHost(context.Background(), &store.Host{
			OwnerID:     h.userID(admin),
			Name:        "box",
			Address:     "127.0.0.1",
			Port:        srv.Addr.Port,
			Username:    "alice",
			Auth:        store.AuthAsk,
			Persistence: store.PersistNone,
		})
		if err != nil {
			t.Fatalf("seed legacy ask host: %v", err)
		}
		return srv, float64(rec.ID)
	}
	body := map[string]any{"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice", "auth": auth}
	if auth == "password" {
		body["password"] = "alice-pass"
	}
	r := admin.do("POST", "/api/hosts", body)
	mustStatus(t, r, 201, "host")
	return srv, r.json()["id"].(float64)
}

func TestPickerListsAndOpensOverTheSameConnection(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, id := pickerHost(t, h, admin, true, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 200, "asked")
	choose, _ := r.json()["choose"].(map[string]any)
	list, _ := choose["tmux_sessions"].([]any)
	if choose["tmux"] != true || choose["herdr"] != false || len(list) != 2 {
		t.Fatalf("choices: %s", r.Body)
	}
	if first := list[0].(map[string]any); first["name"] != "work" || first["windows"] != float64(2) || first["attached"] != true {
		t.Fatalf("first tmux session: %v", first)
	}
	pending, _ := r.json()["pending"].(string)
	attempts := srv.Attempts()

	// The pick uses the connection kept for it: no new sign-in on the host.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open work")
	if srv.Attempts() != attempts {
		t.Fatal("connected again for the pick")
	}
	if r.json()["persistence"] != "tmux" || r.json()["mux_session"] != "work" {
		t.Fatalf("opened: %s", r.Body)
	}
	first := r.json()["id"]

	// The same tmux session again: the terminal showing it.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 200, "work again")
	if r.json()["id"] != first || r.json()["reused"] != true {
		t.Fatalf("not reused: %s", r.Body)
	}
	// The running terminal is listed with the choices.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	running, _ := r.json()["running"].([]any)
	if len(running) != 1 || running[0].(map[string]any)["name"] != "work" {
		t.Fatalf("running: %s", r.Body)
	}

	// A new tmux session gets a name not taken.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux_new"}})
	mustStatus(t, r, 201, "new tmux session")
	if n, _ := r.json()["mux_session"].(string); !strings.HasPrefix(n, "corral-") {
		t.Fatalf("new session name: %s", r.Body)
	}
	// A plain shell.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "shell")
	if r.json()["persistence"] != "none" {
		t.Fatalf("shell: %s", r.Body)
	}
	// What cannot be opened (control chars, missing name/id, unknown kind, shell with name).
	for _, o := range []map[string]any{{"kind": "tmux", "name": "bad\nname"}, {"kind": "tmux", "name": "bad\x1bname"}, {"kind": "tmux"}, {"kind": "sh"}, {"kind": "shell", "name": "x"}} {
		mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": o}), 400, "bad choice")
	}
}

// Stopped herdr sessions are offered too (after the running ones), and a
// new one is named after all of them.
func TestPickerHerdrStoppedAndNew(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, false, "password",
		`{"sessions":[{"name":"corral-root","default":false,"running":false},{"name":"default","default":true,"running":true},{"name":"bad.name","running":false}]}`)
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 200, "asked")
	choose, _ := r.json()["choose"].(map[string]any)
	list, _ := choose["herdr_sessions"].([]any)
	if choose["herdr"] != true || len(list) != 2 {
		t.Fatalf("choices: %s", r.Body)
	}
	if a, b := list[0].(map[string]any), list[1].(map[string]any); a["name"] != "default" || a["running"] != true || b["name"] != "corral-root" || b["running"] != false {
		t.Fatalf("herdr sessions: %v", list)
	}
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new"}})
	mustStatus(t, r, 201, "new herdr session")
	if r.json()["persistence"] != "herdr" || r.json()["mux_session"] != "corral-root-2" {
		t.Fatalf("new herdr session: %s", r.Body)
	}
	// Another at once: herdr's list does not have the first yet (the stand-in
	// never adds it), the gateway's terminals do.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new"}})
	mustStatus(t, r, 201, "second new herdr session")
	if r.json()["mux_session"] != "corral-root-3" {
		t.Fatalf("second new herdr session: %s", r.Body)
	}
	// Named new herdr session succeeds when unused, rejects duplicates and invalid names.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new", "name": "api-dev"}})
	mustStatus(t, r, 201, "named new herdr")
	if r.json()["persistence"] != "herdr" || r.json()["mux_session"] != "api-dev" {
		t.Fatalf("named new herdr: %s", r.Body)
	}
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new", "name": "api-dev"}})
	if r.Status != 409 || r.code() != "session_name_taken" {
		t.Fatalf("duplicate herdr_new: %d %s", r.Status, r.Body)
	}
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new", "name": "default"}})
	if r.Status != 409 || r.code() != "session_name_taken" {
		t.Fatalf("duplicate default herdr_new: %d %s", r.Status, r.Body)
	}
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "herdr_new", "name": "bad.name"}})
	if r.Status != 400 || r.code() != "invalid_session_name" {
		t.Fatalf("invalid herdr_new name: %d %s", r.Status, r.Body)
	}
}

func TestPickerNamedNewTmuxSession(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")

	// Probe first so we also test pending token preservation on duplicate error.
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 200, "probe")
	pending, _ := r.json()["pending"].(string)

	// Duplicate with existing remote tmux session "work": 409 and returns fresh pending token.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "tmux_new", "name": "work"}})
	if r.Status != 409 || r.code() != "session_name_taken" {
		t.Fatalf("duplicate tmux_new: %d %s", r.Status, r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	nextPending, _ := extra["pending"].(string)
	if nextPending == "" {
		t.Fatalf("expected pending token for retry: %s", r.Body)
	}

	// Invalid names (control characters or >256 bytes) rejected with 400 invalid_session_name.
	for _, bad := range []string{"bad\nname", "bad\x1bname", "bad\x00name", strings.Repeat("a", 257)} {
		r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux_new", "name": bad}})
		if r.Status != 400 || r.code() != "invalid_session_name" {
			t.Fatalf("bad tmux_new %q: %d %s", bad, r.Status, r.Body)
		}
	}

	// Valid unique name succeeds using the preserved pending token.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": nextPending, "open": map[string]any{"kind": "tmux_new", "name": "my-feature_1"}})
	mustStatus(t, r, 201, "named new tmux")
	if r.json()["persistence"] != "tmux" || r.json()["mux_session"] != "my-feature_1" {
		t.Fatalf("named new tmux: %s", r.Body)
	}
}

func TestPickerSkippedWithoutTmuxOrHerdr(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, id := pickerHost(t, h, admin, false, "password")
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 201, "plain shell at once")
	if r.json()["persistence"] != "none" {
		t.Fatalf("opened: %s", r.Body)
	}
}

// A host that asks for its password: asked once, for listing; the pick needs
// none. A token of someone else's, or an expired one, does not help.
func TestPickerAsksThePasswordOnce(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, id := pickerHost(t, h, admin, true, "ask")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil}), 409, "password needed to list")
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil, "password": "alice-pass"})
	mustStatus(t, r, 200, "asked")
	pending, _ := r.json()["pending"].(string)

	bob := h.member(admin, "bob")
	r = bob.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 404, "someone else's host and token")

	attempts := srv.Attempts()
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "shell"}}), 201, "pick")
	if srv.Attempts() != attempts {
		t.Fatal("connected again for the pick")
	}
	// The token is used up: the password is asked again.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "shell"}})
	if r.Status != 409 || r.code() != "password_required" {
		t.Fatalf("used token: %d %s", r.Status, r.Body)
	}
}

// At the limit of terminals, the host can still be asked (to go back to a
// running terminal); a new one is refused only when started. Signing out
// closes the connection kept for a pick.
func TestPickerAtTheLimitAndSigningOut(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.MaxSessionsPerUser = 1 })
	admin := h.admin()
	_, id := pickerHost(t, h, admin, true, "password")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}}), 201, "first terminal")

	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 200, "asked at the limit")
	pending, _ := r.json()["pending"].(string)
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "pending": pending, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 200, "back to the running terminal")
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "shell"}}), 429, "a second terminal")

	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil}), 200, "asked again")
	mustStatus(t, admin.do("POST", "/api/logout", nil), 200, "sign out")
	h.srv.picks.mu.Lock()
	kept := len(h.srv.picks.m)
	h.srv.picks.mu.Unlock()
	if kept != 0 {
		t.Fatalf("%d connections kept after signing out", kept)
	}
}

func TestSameMux(t *testing.T) {
	for _, c := range []struct {
		kind, a, b string
		want       bool
	}{
		{"herdr", "", "default", true}, {"herdr", "default", "", true}, {"herdr", "", "", true},
		{"herdr", "other", "", false}, {"tmux", "", "default", false}, {"tmux", "work", "work", true},
	} {
		if got := sameMux(c.kind, c.a, c.b); got != c.want {
			t.Errorf("sameMux(%q, %q, %q) = %v", c.kind, c.a, c.b, got)
		}
	}
}

// When tmux is missing on the host: opening without choice opens a plain shell
// marked no_mux=true; explicitly requesting tmux or tmux_new runs the PTY
// wrapper which falls back to a plain shell, records persistence="none" (not
// "tmux"), registers no open_tab, strips the internal marker, and includes the
// bilingual Chinese+English fallback notice.
func TestMissingTmuxRecordedAsPlainShell(t *testing.T) {
	for _, cmd := range []string{term.TmuxCommand("work"), term.TmuxNewCommand("work")} {
		if !strings.Contains(cmd, "这台主机未安装 tmux") || !strings.Contains(cmd, "tmux is not installed") {
			t.Errorf("tmux fallback command missing bilingual notice: %s", cmd)
		}
	}
	if cmd := term.HerdrCommand(""); !strings.Contains(cmd, "这台主机未安装 herdr") || !strings.Contains(cmd, "herdr is not installed") {
		t.Errorf("herdr fallback command missing bilingual notice: %s", cmd)
	}

	h := newHarness(t)
	admin := h.admin()
	srv, id := pickerHost(t, h, admin, false, "password")
	home := t.TempDir()
	sys := filepath.Join(t.TempDir(), "sys")
	os.MkdirAll(sys, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	// A fake login shell that stays open reading stdin so the PTY session stays alive.
	fakeShell := filepath.Join(sys, "fake-shell")
	os.WriteFile(fakeShell, []byte("#!/bin/sh\nread _x\n"), 0o755)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.HasPrefix(cmd, "sh -c ")
	}, "PATH="+sys, "SHELL="+fakeShell))

	// 1. Default open (no tmux, no herdr): plain shell with no_mux=true.
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": nil})
	mustStatus(t, r, 201, "auto plain shell")
	if j := r.json(); j["persistence"] != "none" || j["mux_session"] != "" || j["no_mux"] != true {
		t.Fatalf("auto plain shell: %s", r.Body)
	}
	if len(h.tabs()) != 0 {
		t.Fatalf("auto plain shell registered open_tab: %+v", h.tabs())
	}

	// 2. Requesting tmux_new on a host without tmux: recorded as plain shell + bilingual fallback notice.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux_new"}})
	mustStatus(t, r, 201, "tmux_new fallback")
	j := r.json()
	if j["persistence"] != "none" || j["mux_session"] != "" || j["no_mux"] != true {
		t.Fatalf("tmux_new fallback recorded wrongly: %s", r.Body)
	}
	if len(h.tabs()) != 0 {
		t.Fatalf("tmux_new fallback registered open_tab: %+v", h.tabs())
	}
	sid := j["id"].(string)
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.terms.Get(uid, sid)
	if err != nil {
		t.Fatalf("get fallback session: %v", err)
	}
	sub, replay, _, _, _, err := sess.Attach(0, false)
	if err != nil {
		t.Fatalf("attach fallback session: %v", err)
	}
	sess.Detach(sub)
	if !strings.Contains(string(replay), "这台主机未安装 tmux") || !strings.Contains(string(replay), "tmux is not installed") {
		t.Errorf("fallback replay missing bilingual notice: %q", string(replay))
	}
	if strings.Contains(string(replay), "corral-fallback") {
		t.Errorf("internal fallback marker leaked into terminal output: %q", string(replay))
	}

	// 3. Requesting tmux attach on a host without tmux: also recorded as plain shell.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "tmux attach fallback")
	if j := r.json(); j["persistence"] != "none" || j["mux_session"] != "" || j["no_mux"] != true {
		t.Fatalf("tmux attach fallback recorded wrongly: %s", r.Body)
	}
	if len(h.tabs()) != 0 {
		t.Fatalf("tmux attach fallback registered open_tab: %+v", h.tabs())
	}
}

// When the non-PTY aux probe (list-sessions / display-message) cannot see tmux
// on PATH (e.g. PATH only configured under SSH_TTY) and returns no_tmux, but
// the PTY session itself enters tmux without printing a fallback notice, the
// session must remain persistence="tmux" and keep its open_tabs recovery record.
func TestAuxNoTmuxDoesNotDowngradeRealTmuxSession(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)

	// Two PATH dirs: sysOnly (no tmux, for non-PTY aux probes) and sysWithTmux (for PTY terminal).
	sysOnly := filepath.Join(t.TempDir(), "sys-only")
	sysWithTmux := filepath.Join(t.TempDir(), "sys-tmux")
	os.MkdirAll(sysOnly, 0o755)
	os.MkdirAll(sysWithTmux, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sysOnly, "sh"))
		os.Symlink(sh, filepath.Join(sysWithTmux, "sh"))
	}
	os.WriteFile(filepath.Join(sysWithTmux, "tmux"), []byte("#!/bin/sh\nprintf 'in-tmux\\r\\n'\nread _x\n"), 0o755)

	// (The terminal's own start/attach scripts look the session up too, with
	// list-sessions/display-message: they run as the terminal, with tmux.)
	auxExec := testutil.ShellExec(home, func(cmd string) bool {
		return !isTmuxSessionStart(cmd) && !strings.Contains(cmd, "attach-session") &&
			(strings.Contains(cmd, "list-sessions") || strings.Contains(cmd, "display-message"))
	}, "PATH="+sysOnly)
	ptyExec := testutil.ShellExec(home, func(cmd string) bool {
		return isTmuxSessionStart(cmd) || strings.Contains(cmd, "attach-session")
	}, "PATH="+sysWithTmux)
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if fn := auxExec(cmd); fn != nil {
			return fn
		}
		return ptyExec(cmd)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "ssh-tty-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"].(float64)

	// 1. Existing tmux session attach: aux probe returns no_tmux (exit 13), PTY runs tmux.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open tmux work")
	if j := r.json(); j["persistence"] != "tmux" || j["mux_session"] != "work" || j["no_mux"] == true {
		t.Fatalf("tmux session wrongly downgraded by aux no_tmux: %s", r.Body)
	}
	if all := h.tabs(); len(all) != 1 || all[0].Kind != "tmux" || all[0].Name != "work" {
		t.Fatalf("tmux recovery tab was lost: %+v", all)
	}

	// 2. tmux_new: aux list-sessions sees no tmux, PTY runs tmux -> stays tmux and registers open_tab.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux_new"}})
	mustStatus(t, r, 201, "open tmux_new")
	if j := r.json(); j["persistence"] != "tmux" || j["mux_session"] == "" || j["no_mux"] == true {
		t.Fatalf("tmux_new wrongly downgraded by aux probe: %s", r.Body)
	}
	if all := h.tabs(); len(all) != 2 {
		t.Fatalf("expected 2 tmux recovery tabs, got %+v", all)
	}
}

// Reconnecting to a herdr session (or opening herdr_new) after herdr has been
// removed from the host must detect the PTY fallback, record persistence="none"
// with no_mux=true (for the plain-terminal banner), keep the bilingual fallback
// notice, and NOT register a recoverable herdr open_tab.
func TestHerdrReconnectFallbackRecordedAsPlainShell(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, id := pickerHost(t, h, admin, false, "password")
	home := t.TempDir()
	sys := filepath.Join(t.TempDir(), "sys")
	os.MkdirAll(sys, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	fakeShell := filepath.Join(sys, "fake-shell")
	os.WriteFile(fakeShell, []byte("#!/bin/sh\nread _x\n"), 0o755)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.HasPrefix(cmd, "sh -c ")
	}, "PATH="+sys, "SHELL="+fakeShell))

	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	for _, tc := range []struct {
		label string
		open  map[string]any
	}{
		{label: "herdr default reconnect", open: map[string]any{"kind": "herdr", "name": ""}},
		{label: "herdr named reconnect", open: map[string]any{"kind": "herdr", "name": "work"}},
		{label: "herdr_new", open: map[string]any{"kind": "herdr_new"}},
	} {
		r := admin.do("POST", "/api/sessions", map[string]any{"host_id": id, "open": tc.open})
		mustStatus(t, r, 201, tc.label)
		j := r.json()
		if j["persistence"] != "none" || j["mux_session"] != "" || j["no_mux"] != true {
			t.Fatalf("%s recorded wrongly: %s", tc.label, r.Body)
		}
		if len(h.tabs()) != 0 {
			t.Fatalf("%s registered recoverable herdr tab: %+v", tc.label, h.tabs())
		}
		sess, err := h.terms.Get(uid, j["id"].(string))
		if err != nil {
			t.Fatalf("%s get session: %v", tc.label, err)
		}
		sub, replay, _, _, _, err := sess.Attach(0, false)
		if err != nil {
			t.Fatalf("%s attach: %v", tc.label, err)
		}
		sess.Detach(sub)
		if !strings.Contains(string(replay), "这台主机未安装 herdr") || !strings.Contains(string(replay), "herdr is not installed") {
			t.Errorf("%s replay missing bilingual herdr notice: %q", tc.label, string(replay))
		}
		if strings.Contains(string(replay), "corral-fallback") {
			t.Errorf("%s leaked internal fallback marker: %q", tc.label, string(replay))
		}
	}
}

// A host whose login startup delays 1 second (past Manager.Start's 400ms
// initial wait) before running the tmux/herdr fallback wrapper must still be
// downgraded to a plain shell (persistence="none", no_mux=true), removed from
// open_tabs, never leak the internal OSC marker to the user, and notify a
// live WebSocket viewer so the frontend shows the plain-terminal hint banner.
func TestLateFallbackSlowShellRecordsPlainRemovesTabAndNotifiesFrontend(t *testing.T) {
	for _, tc := range []struct {
		label      string
		open       map[string]any
		wantNotice string
	}{
		{label: "tmux_slow_shell", open: map[string]any{"kind": "tmux", "name": "work"}, wantNotice: "这台主机未安装 tmux"},
		{label: "herdr_slow_shell", open: map[string]any{"kind": "herdr", "name": "work"}, wantNotice: "这台主机未安装 herdr"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			srv, hostID := pickerHost(t, h, admin, false, "password")
			home := t.TempDir()
			sys := filepath.Join(t.TempDir(), "sys")
			os.MkdirAll(sys, 0o755)
			if sh, err := exec.LookPath("sh"); err == nil {
				os.Symlink(sh, filepath.Join(sys, "sh"))
			}
			if slp, err := exec.LookPath("sleep"); err == nil {
				os.Symlink(slp, filepath.Join(sys, "sleep"))
			}
			fakeShell := filepath.Join(sys, "fake-shell")
			os.WriteFile(fakeShell, []byte("#!/bin/sh\nread _x\n"), 0o755)
			realExec := testutil.ShellExec(home, func(cmd string) bool {
				return strings.HasPrefix(cmd, "sh -c ")
			}, "PATH="+sys, "SHELL="+fakeShell)
			// Simulate a slow login profile: output MOTD immediately, sleep 1s
			// (past the 400ms initial fallbackWait), then execute the wrapper.
			srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
				if !strings.Contains(cmd, "corral-fallback") {
					return realExec(cmd)
				}
				return func(ch ssh.Channel) {
					_, _ = ch.Write([]byte("slow profile starting...\r\n"))
					time.Sleep(1 * time.Second)
					if fn := realExec(cmd); fn != nil {
						fn(ch)
						return
					}
					ch.Close()
				}
			})

			r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": tc.open})
			mustStatus(t, r, 201, tc.label)
			sessID := r.json()["id"].(string)

			// Connect a live terminal WebSocket viewer before the 1s delayed marker arrives.
			ws, err := h.dialWS(admin, sessID, "")
			if err != nil {
				t.Fatalf("dialWS: %v", err)
			}
			defer ws.CloseNow()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			gotMeta := false
			var termOut strings.Builder
			for !gotMeta {
				typ, data, err := ws.Read(ctx)
				if err != nil {
					t.Fatalf("ws read waiting for late fallback meta: %v (output=%q)", err, termOut.String())
				}
				if typ == websocket.MessageBinary && len(data) > 8 {
					termOut.Write(data[8:])
					continue
				}
				if typ == websocket.MessageText {
					var msg struct {
						T           string `json:"t"`
						Persistence string `json:"persistence"`
						MuxSession  string `json:"mux_session"`
						NoMux       bool   `json:"no_mux"`
					}
					if json.Unmarshal(data, &msg) == nil && msg.T == "meta" {
						if msg.Persistence != "none" || msg.MuxSession != "" || !msg.NoMux {
							t.Fatalf("unexpected fallback meta message: %s", string(data))
						}
						gotMeta = true
					}
				}
			}

			// Wait briefly for the open_tabs deletion and session info update to settle.
			deadline := time.Now().Add(3 * time.Second)
			for len(h.tabs()) != 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if tabs := h.tabs(); len(tabs) != 0 {
				t.Fatalf("stale open_tab remained after late fallback: %+v", tabs)
			}

			// GET /api/sessions must report plain shell with no_mux=true.
			list := admin.do("GET", "/api/sessions", nil)
			mustStatus(t, list, 200, "list sessions")
			var items []map[string]any
			if err := json.Unmarshal(list.Body, &items); err != nil {
				t.Fatalf("decode sessions: %v", err)
			}
			var found map[string]any
			for _, it := range items {
				if it["id"] == sessID {
					found = it
					break
				}
			}
			if found == nil {
				t.Fatalf("session %s not in /api/sessions", sessID)
			}
			if found["persistence"] != "none" || found["mux_session"] != "" && found["mux_session"] != nil || found["no_mux"] != true {
				t.Fatalf("session not recorded as plain shell after late fallback: %v", found)
			}

			// Verify internal marker never leaked to viewer or replay buffer, and bilingual notice arrived.
			uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			sess, err := h.terms.Get(uid, sessID)
			if err != nil {
				t.Fatalf("get session: %v", err)
			}
			sub, replay, _, _, _, err := sess.Attach(0, false)
			if err != nil {
				t.Fatalf("attach replay: %v", err)
			}
			sess.Detach(sub)
			combined := termOut.String() + "\n" + string(replay)
			if strings.Contains(combined, "corral-fallback") || strings.Contains(combined, "corral-mux-ok") {
				t.Fatalf("internal fallback marker leaked to terminal output: %q", combined)
			}
			if !strings.Contains(string(replay), tc.wantNotice) {
				t.Fatalf("replay missing bilingual notice %q: %q", tc.wantNotice, string(replay))
			}
		})
	}
}

// After a slow tmux session downgrades to a plain shell via late fallback,
// renaming it must behave identically to a session that started as a plain
// shell: Chinese and ASCII display names both succeed locally without calling
// remote tmux rename commands.
func TestLateFallbackRenameMatchesPlainShell(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	srv, hostID := pickerHost(t, h, admin, false, "password")
	home := t.TempDir()
	sys := filepath.Join(t.TempDir(), "sys")
	os.MkdirAll(sys, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	fakeShell := filepath.Join(sys, "fake-shell")
	os.WriteFile(fakeShell, []byte("#!/bin/sh\nread _x\n"), 0o755)
	realExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.HasPrefix(cmd, "sh -c ")
	}, "PATH="+sys, "SHELL="+fakeShell)

	releaseFallback := make(chan struct{})
	remoteTmuxRenameCalled := false
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if strings.Contains(cmd, "rename-session") {
			remoteTmuxRenameCalled = true
		}
		if strings.Contains(cmd, "corral-fallback") {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("slow profile...\r\n"))
				<-releaseFallback
				if fn := realExec(cmd); fn != nil {
					fn(ch)
					return
				}
				ch.Close()
			}
		}
		return realExec(cmd)
	})

	// 1. Open as tmux -> Wait past 400ms -> release late fallback.
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "tmux", "name": "work"}})
	mustStatus(t, r, 201, "open slow tmux")
	fbID := r.json()["id"].(string)
	close(releaseFallback)

	uid := h.userID(admin)
	sess, err := h.terms.Get(uid, fbID)
	if err != nil {
		t.Fatalf("get fallback session: %v", err)
	}
	eventually(t, "session never downgraded to plain shell", func() bool {
		return sess.CurrentPersistence() == store.PersistNone && sess.CurrentNoMux()
	})

	// 2. Open a native plain shell on the same host for comparison.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "shell"}})
	mustStatus(t, r, 201, "open native plain shell")
	plainID := r.json()["id"].(string)

	// 3. Rename both with a Chinese name ("开发") and an ASCII name ("plain-dev").
	for _, wantName := range []string{"开发", "plain-dev"} {
		rFb := admin.do("PUT", "/api/sessions/"+fbID+"/name", map[string]any{"name": wantName})
		mustStatus(t, rFb, 200, "rename downgraded session to "+wantName)
		rPlain := admin.do("PUT", "/api/sessions/"+plainID+"/name", map[string]any{"name": wantName})
		mustStatus(t, rPlain, 200, "rename native plain session to "+wantName)

		jFb, jPlain := rFb.json(), rPlain.json()
		for _, k := range []string{"persistence", "display_name"} {
			if jFb[k] != jPlain[k] {
				t.Fatalf("rename %q field %s mismatch: fallback=%v native=%v", wantName, k, jFb[k], jPlain[k])
			}
		}
		if jFb["persistence"] != "none" || jFb["display_name"] != wantName || jFb["no_mux"] != true {
			t.Fatalf("unexpected renamed fallback session: %s", rFb.Body)
		}
		if mux, ok := jFb["mux_session"]; ok && mux != "" {
			t.Fatalf("downgraded session kept mux_session=%v after rename", mux)
		}
	}
	if remoteTmuxRenameCalled {
		t.Fatal("renaming a downgraded plain shell invoked remote tmux rename-session")
	}
}

// When a side-channel herdr probe has already established watchHerdr before the
// PTY wrapper emits a late fallback marker, downgrading must cancel watchHerdr,
// clear socket/prober/alert mappings, and suppress any further agent alerts.
func TestLateFallbackStopsActiveHerdrWatchAndAlerts(t *testing.T) {
	notes, notesMu := withNotifyTestTiming(t, nil)
	h := newHarness(t)
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)
	sys := filepath.Join(t.TempDir(), "sys")
	os.MkdirAll(sys, 0o755)
	if sh, err := exec.LookPath("sh"); err == nil {
		os.Symlink(sh, filepath.Join(sys, "sh"))
	}
	fakeShell := filepath.Join(sys, "fake-shell")
	os.WriteFile(fakeShell, []byte("#!/bin/sh\nread _x\n"), 0o755)
	realExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.HasPrefix(cmd, "sh -c ")
	}, "PATH="+sys, "SHELL="+fakeShell)

	releaseFallback := make(chan struct{})
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig
		}
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(`{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"/run/herdr-late.sock"}]}`))
				ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		if strings.Contains(cmd, "corral-fallback") {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte("slow profile...\r\n"))
				<-releaseFallback
				if fn := realExec(cmd); fn != nil {
					fn(ch)
					return
				}
				ch.Close()
			}
		}
		return realExec(cmd)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name": "herdr-slow-box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, r, 201, "create herdr host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "herdr", "name": ""}})
	mustStatus(t, r, 201, "open slow herdr session")
	sessID := r.json()["id"].(string)

	// Confirm watchHerdr established its socket and background probers first.
	eventually(t, "watchHerdr did not establish before late fallback", func() bool {
		return h.srv.herdrSocks.watching(sessID) &&
			h.srv.herdrSocks.get(sessID) == "/run/herdr-late.sock" &&
			h.srv.herdrSocks.bgOf(sessID) != nil &&
			h.srv.herdrSocks.cmdsOf(sessID) != nil
	})

	// Seed a waiting-agent alert for this session to verify fallback clears it.
	uid := h.userID(admin)
	waitTag := waitTagPrefix(sessID) + "w1:p1"
	waitSeq := h.srv.waitAlerts.begin(waitTag)
	if !h.srv.waitAlerts.send(&waitAlert{
		tag: waitTag, wait: waitSeq, user: uid, session: sessID, pane: "w1:p1",
		taskEn: "Claude", taskZh: "Claude",
	}, func() bool { return true }) {
		t.Fatal("could not seed waiting alert")
	}

	// Trigger the delayed PTY fallback marker.
	close(releaseFallback)

	sess, err := h.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	eventually(t, "watchHerdr did not stop and clean up after late fallback", func() bool {
		return sess.CurrentPersistence() == store.PersistNone &&
			sess.CurrentNoMux() &&
			!h.srv.herdrSocks.watching(sessID) &&
			h.srv.herdrSocks.get(sessID) == "" &&
			h.srv.herdrSocks.bgOf(sessID) == nil &&
			h.srv.herdrSocks.cmdsOf(sessID) == nil &&
			!h.srv.waitAlerts.current(waitTag, waitSeq) &&
			len(h.tabs()) == 0
	})

	// Waiting-agent alerts for the session must have been cleared by stopHerdrWatch.
	if rem := h.srv.waitAlerts.endSession(sessID); len(rem) != 0 {
		t.Fatalf("stale waiting alerts remained after fallback: %+v", rem)
	}

	// Any further agent transition must not emit notifications.
	notesMu.Lock()
	before := len(*notes)
	notesMu.Unlock()
	host, err := h.store.Host(t.Context(), uid, hostID)
	if err != nil {
		t.Fatalf("get host: %v", err)
	}
	h.srv.onAgentTransition(sess, host, herdr.Transition{
		Pane:      herdr.Pane{ID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusBlocked},
		Workspace: "main",
		From:      herdr.StatusWorking,
		To:        herdr.StatusBlocked,
	})
	time.Sleep(100 * time.Millisecond)
	notesMu.Lock()
	after := len(*notes)
	notesMu.Unlock()
	if after != before {
		t.Fatalf("agent transition after late fallback emitted %d new alerts, want 0", after-before)
	}
}
