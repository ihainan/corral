package web

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestTmuxSocketAndSessionNameValidation(t *testing.T) {
	validSockets := []string{
		"",
		"work",
		"team.dev_1-a",
		"/tmp/my-tmux.sock",
		"/run/user/1000/tmux socket/s.sock",
		"/" + strings.Repeat("a", 99),
	}
	for _, s := range validSockets {
		if !isValidTmuxSocket(s) {
			t.Errorf("isValidTmuxSocket(%q) = false, want true", s)
		}
	}

	invalidSockets := []string{
		"-f",
		"-Lfoo",
		"--help",
		".",
		"..",
		"../etc/passwd",
		"work;id",
		"$(whoami)",
		"a`id`",
		"work\nnext",
		"work\rnext",
		"with space",
		"rel/path",
		"/tmp/bad\npath",
		"/tmp/bad\x00path",
		"/tmp/bad\x1bpath",
		"/tmp/bad\x7fpath",
		"/tmp/bad\u0085path",
		`/tmp/back\slash.sock`,
		`/tmp/\141.sock`,
		"/tmp/team,dev.sock",
		strings.Repeat("a", 65),
		"/" + strings.Repeat("a", 100),
	}
	for _, s := range invalidSockets {
		if isValidTmuxSocket(s) {
			t.Errorf("isValidTmuxSocket(%q) = true, want false", s)
		}
	}

	validNames := []string{
		"main",
		"hello world",
		"app.v1:dev",
		"中文 会话",
		"-dash",
		"--version",
		"$99",
		"foo|bar",
		"a;echo $(id)",
		strings.Repeat("a", 256),
	}
	for _, nm := range validNames {
		if !validTmuxSessionName(nm) {
			t.Errorf("validTmuxSessionName(%q) = false, want true", nm)
		}
	}

	invalidNames := []string{
		"",
		"line1\nline2",
		"bad\rname",
		"bad\tname",
		"bad\x00name",
		"bad\x1b]0;pwn\x07",
		"bad\x7fname",
		"bad\u0085name",
		strings.Repeat("a", 257),
		strings.Repeat("中", 86), // 258 bytes
	}
	for _, nm := range invalidNames {
		if validTmuxSessionName(nm) {
			t.Errorf("validTmuxSessionName(%q) = true, want false", nm)
		}
	}
}

func TestHostAPIWithTmuxSocketAndMigrationCompat(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// Create host with -L socket name.
	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "box-l",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"password":    "test-pass",
		"tmux_socket": "team_sock.1",
	})
	mustStatus(t, r, 201, "create with -L socket")
	hostID := int64(r.json()["id"].(float64))
	if r.json()["tmux_socket"] != "team_sock.1" {
		t.Fatalf("tmux_socket = %v, want team_sock.1", r.json()["tmux_socket"])
	}

	// Updating host without tmux_socket preserves existing value.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":     "box-l-renamed",
		"address":  "127.0.0.1",
		"port":     22,
		"username": "alice",
		"auth":     "password",
	})
	mustStatus(t, r, 200, "update omitting tmux_socket")
	if r.json()["tmux_socket"] != "team_sock.1" {
		t.Fatalf("expected tmux_socket preserved, got %v", r.json()["tmux_socket"])
	}

	// Update to -S absolute path.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "box-s",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "/tmp/corral-custom.sock",
	})
	mustStatus(t, r, 200, "update to -S path")
	if r.json()["tmux_socket"] != "/tmp/corral-custom.sock" {
		t.Fatalf("tmux_socket = %v, want /tmp/corral-custom.sock", r.json()["tmux_socket"])
	}

	// Verify hostConfig stays base-SSH-only (so herdr is unaffected by tmux socket)
	// while hostConfigFor appends |tmux:<sock> only for tmux sessions.
	defaultH := &store.Host{ConnVersion: 1, Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "ask"}
	customH := &store.Host{ConnVersion: 1, Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "ask", TmuxSocket: "/tmp/corral-custom.sock"}
	if hostConfig(defaultH) != "1|127.0.0.1|22|alice|ask|0" {
		t.Fatalf("default hostConfig changed: %q", hostConfig(defaultH))
	}
	if hostConfig(defaultH) != hostConfig(customH) {
		t.Fatalf("base hostConfig must not depend on tmux_socket: %q vs %q", hostConfig(defaultH), hostConfig(customH))
	}
	if hostConfigFor(defaultH, store.PersistHerdr, defaultH.TmuxSocket) != hostConfigFor(customH, store.PersistHerdr, customH.TmuxSocket) {
		t.Fatalf("herdr hostConfigFor must not depend on tmux_socket")
	}
	if hostConfigFor(defaultH, store.PersistTmux, defaultH.TmuxSocket) == hostConfigFor(customH, store.PersistTmux, customH.TmuxSocket) {
		t.Fatalf("tmux hostConfigFor must distinguish default vs custom socket")
	}

	// Clearing tmux_socket to "" resets to default.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "box-def",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "",
	})
	mustStatus(t, r, 200, "clear tmux_socket")
	if v, ok := r.json()["tmux_socket"]; ok && v != "" {
		t.Fatalf("expected cleared tmux_socket, got %v", v)
	}

	// Injection, backslash, comma, and >100-byte path payloads must be rejected with 422 field=tmux_socket.
	for _, bad := range []string{"-f", "..", "a;id", "$(whoami)", "foo\nbar", "/tmp/bad\npath", "/tmp/bad\x1bpath", "has space", `/tmp/\141.sock`, "/tmp/team,dev.sock", "/" + strings.Repeat("a", 100)} {
		r := admin.do("POST", "/api/hosts", map[string]any{
			"name":        "bad-host",
			"address":     "127.0.0.1",
			"port":        22,
			"username":    "alice",
			"auth":        "password",
			"password":    "test-pass",
			"tmux_socket": bad,
		})
		mustStatus(t, r, 422, "reject bad socket "+bad)
		extra, _ := r.json()["extra"].(map[string]any)
		if extra["field"] != "tmux_socket" {
			t.Fatalf("bad socket %q: extra = %v, want field=tmux_socket (body: %s)", bad, extra, r.Body)
		}
	}
}

func TestPickerNotTruncatedOver100AndArbitraryNames(t *testing.T) {
	var b strings.Builder
	b.WriteString("tmux\n")
	for i := 0; i < 145; i++ {
		fmt.Fprintf(&b, "$%d\x1f1\x1f0\x1fsess-%03d\n", i, i)
	}
	// Include tmux 3.5a escaped \037 delimiter, spaces, dots/colons, pipe, Unicode, dash-prefixed, and backslash.
	b.WriteString(`$200\0372\0371\037my work:1.2 | 中文` + "\n")
	b.WriteString(`$201\0371\0370\037-dash-name` + "\n")
	b.WriteString(`$202\0371\0370\037a\\b` + "\n")
	// Control-character session name must be skipped.
	b.WriteString("$203\x1f1\x1f0\x1fbad\x1bname\n")

	st, list := parseTmuxListOutput(b.String())
	if st != tmuxProbeInstalled {
		t.Fatalf("state = %v, want installed", st)
	}
	if len(list) != 148 {
		t.Fatalf("len(list) = %d, want 148 (must not truncate at 100)", len(list))
	}
	if list[145].ID != "$200" || list[145].Name != "my work:1.2 | 中文" || list[145].Windows != 2 || !list[145].Attached {
		t.Fatalf("unexpected special session: %+v", list[145])
	}
	if list[146].ID != "$201" || list[146].Name != "-dash-name" {
		t.Fatalf("unexpected dash session: %+v", list[146])
	}
	if list[147].ID != "$202" || list[147].Name != `a\b` {
		t.Fatalf("unexpected backslash session: %+v", list[147])
	}
}

func TestSessionTmuxPrefixRefreshEndpoint(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	home := t.TempDir()
	srv := h.sshServer(home)
	prefixFile := filepath.Join(home, "prefix.txt")
	if err := os.WriteFile(prefixFile, []byte("C-b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	failFile := filepath.Join(home, "fail.flag")

	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
if [ -f %q ]; then exit 1; fi
for a in "$@"; do
  case "$a" in
    list-sessions|ls) printf '$5\0371\0371\037work\n'; exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$5\n'; exit 0 ;;
        *'#{pid}'*) printf '1234 /tmp/tmux-1000/default\n'; exit 0 ;;
        *'#{session_name}'*) printf 'work\n'; exit 0 ;;
      esac ;;
    show-options) cat %q; exit 0 ;;
    attach-session|new-session)
      printf 'tmux attached\n'
      while sleep 1; do :; done
      ;;
  esac
done
exit 0
`, pidsFile, failFile, prefixFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
		time.Sleep(30 * time.Millisecond)
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "prefix-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"]

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$5"},
	})
	mustStatus(t, r, 201, "open tmux session")
	sessID := r.json()["id"].(string)
	if r.json()["tmux_prefix"] != "C-b" {
		t.Fatalf("initial tmux_prefix = %v, want C-b", r.json()["tmux_prefix"])
	}

	// Non-owner cannot query prefix.
	mustStatus(t, bob.do("GET", "/api/sessions/"+sessID+"/tmux-prefix", nil), 404, "non-owner 404")

	// User changes prefix to C-a mid-session -> refresh picks it up immediately.
	if err := os.WriteFile(prefixFile, []byte("C-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = admin.do("GET", "/api/sessions/"+sessID+"/tmux-prefix", nil)
	mustStatus(t, r, 200, "refresh prefix C-a")
	if r.json()["tmux_prefix"] != "C-a" || r.json()["refreshed"] != true {
		t.Fatalf("unexpected refresh response: %s", r.Body)
	}

	// When tmux read fails, previous value C-a is preserved (never cleared).
	if err := os.WriteFile(failFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = admin.do("GET", "/api/sessions/"+sessID+"/tmux-prefix", nil)
	mustStatus(t, r, 200, "refresh failure keeps previous")
	if r.json()["tmux_prefix"] != "C-a" || r.json()["refreshed"] != false {
		t.Fatalf("expected previous prefix preserved on failure, got: %s", r.Body)
	}

	// Invalid/unparseable prefix output also preserves previous value C-a.
	_ = os.Remove(failFile)
	if err := os.WriteFile(prefixFile, []byte("C-a; pwn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = admin.do("GET", "/api/sessions/"+sessID+"/tmux-prefix", nil)
	mustStatus(t, r, 200, "invalid prefix keeps previous")
	if r.json()["tmux_prefix"] != "C-a" || r.json()["refreshed"] != false {
		t.Fatalf("expected previous prefix preserved on invalid output, got: %s", r.Body)
	}

	// Plain shell session returns 400 not_tmux.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, 201, "open shell")
	shellID := r.json()["id"].(string)
	mustStatus(t, admin.do("GET", "/api/sessions/"+shellID+"/tmux-prefix", nil), 400, "non-tmux 400")
}

func TestTmuxRealBinaryCustomSocketArbitraryNamesAndWatch(t *testing.T) {
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux binary not available")
	}
	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	tmpDir, err := os.MkdirTemp("", "tx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	pathSock := filepath.Join(tmpDir, "s.sock")
	namedDir := filepath.Join(tmpDir, "t")
	if err := os.MkdirAll(namedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sockName := "corral-test-l"

	runShell := func(envExtra []string, cmd string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, shBin, "-c", cmd)
		c.Env = append(os.Environ(), envExtra...)
		out, err := c.CombinedOutput()
		return string(out), err
	}

	runTmuxDirect := func(envExtra []string, args ...string) string {
		t.Helper()
		c := exec.Command(tmuxBin, args...)
		c.Env = append(os.Environ(), envExtra...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	t.Cleanup(func() {
		_ = exec.Command(tmuxBin, "-u", "-S", pathSock, "kill-server").Run()
		c := exec.Command(tmuxBin, "-u", "-L", sockName, "kill-server")
		c.Env = append(os.Environ(), "TMUX_TMPDIR="+namedDir)
		_ = c.Run()
	})

	// --- Part A: -S absolute socket path with arbitrary names ---
	pwnFile := filepath.Join(tmpDir, "pwned")
	names := []string{
		"my project",
		"proj.v1:dev",
		"中文 会话",
		"-dash-sess",
		"foo|bar",
		"a;touch " + pwnFile + ";$(id)",
	}
	for _, nm := range names {
		runTmuxDirect(nil, "-u", "-S", pathSock, "new-session", "-d", "-s", nm)
	}
	if _, err := os.Stat(pwnFile); err == nil {
		t.Fatalf("command injection occurred when creating session")
	}

	// 1. Listing on -S socket returns all 6 sessions with $N IDs.
	listOut, err := runShell(nil, tmuxListCommandForSocket(pathSock))
	if err != nil {
		t.Fatalf("tmuxListCommandForSocket(-S) failed: %v\n%s", err, listOut)
	}
	st, listed := parseTmuxListOutput(listOut)
	if st != tmuxProbeInstalled || len(listed) != len(names) {
		t.Fatalf("listed = (%v, %+v), want %d sessions", st, listed, len(names))
	}
	byName := map[string]tmuxSession{}
	for _, s := range listed {
		if !tmuxSessionIDRE.MatchString(s.ID) {
			t.Fatalf("missing session_id for %+v", s)
		}
		byName[s.Name] = s
	}
	for _, want := range []string{"my project", "proj_v1_dev", "中文 会话", "-dash-sess", "foo|bar"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("listed missing %q; got %+v", want, listed)
		}
	}

	// 2. Resolve by name (including space, dot/colon normalized fallback, dash-prefixed).
	resOut, err := runShell(nil, tmuxResolveSessionIDCommandWithSocket("proj.v1:dev", pathSock))
	if err != nil {
		t.Fatalf("resolve proj.v1:dev failed: %v\n%s", err, resOut)
	}
	rid, rpid, rsock, rname := parseTmuxSessionIdentityWithName(resOut)
	if rid != byName["proj_v1_dev"].ID || rpid == "" || rsock != pathSock || rname != "proj_v1_dev" {
		t.Fatalf("resolve identity = (%q, %q, %q, %q)", rid, rpid, rsock, rname)
	}

	dashSess := byName["-dash-sess"]
	resDash, err := runShell(nil, tmuxResolveSessionByIDCommandWithSocket(dashSess.ID, pathSock))
	if err != nil {
		t.Fatalf("resolve by id failed: %v\n%s", err, resDash)
	}
	did, _, dsock, dname := parseTmuxSessionIdentityWithName(resDash)
	if did != dashSess.ID || dsock != pathSock || dname != "-dash-sess" {
		t.Fatalf("resolve by id = (%q, %q, %q)", did, dsock, dname)
	}

	// 3. Prefix reading & mid-session prefix change on -S socket by $N.
	spaceSess := byName["my project"]
	p1Out, err := runShell(nil, tmuxPrefixCommandWithTarget(spaceSess.ID, pathSock))
	if err != nil {
		t.Fatalf("prefix read 1 failed: %v\n%s", err, p1Out)
	}
	p1, ok := parseTmuxPrefix(p1Out)
	if !ok || p1 == "" {
		t.Fatalf("expected valid initial prefix, got %q", p1Out)
	}
	runTmuxDirect(nil, "-u", "-S", pathSock, "set-option", "-t", spaceSess.ID, "prefix", "C-a")
	p2Out, err := runShell(nil, tmuxPrefixCommandWithTarget(spaceSess.ID, pathSock))
	if err != nil {
		t.Fatalf("prefix read 2 failed: %v\n%s", err, p2Out)
	}
	p2, ok := parseTmuxPrefix(p2Out)
	if !ok || p2 != "C-a" {
		t.Fatalf("expected updated prefix C-a, got %q (raw %q)", p2, p2Out)
	}

	// 4. Watcher scan (convoLocateTmuxAllWithSocket) sees all panes on custom -S socket.
	watchOut, err := runShell(nil, convoLocateTmuxAllWithSocket(pathSock))
	if err != nil {
		t.Fatalf("convoLocateTmuxAllWithSocket(-S) failed: %v\n%s", err, watchOut)
	}
	located := parseConvoLocate(watchOut)
	if !located.hasTmuxPanes || located.tmuxPanesErr != "" {
		t.Fatalf("watcher scan missing tmuxpanes: has=%v err=%q", located.hasTmuxPanes, located.tmuxPanesErr)
	}
	panes := parseTmuxListPanes(located.tmuxPanesRaw)
	foundSpacePane := false
	for _, p := range panes {
		if p.SessionID == spaceSess.ID && p.SessionName == "my project" && p.SocketPath == pathSock {
			foundSpacePane = true
		}
	}
	if !foundSpacePane {
		t.Fatalf("watcher did not find 'my project' pane on %q; panes=%+v", pathSock, panes)
	}

	// 5. Rename by $N on -S socket (including renaming to a name with spaces and dash prefix).
	renOut, err := runShell(nil, tmuxRenameCommandWithSocket("my project", "-renamed space", spaceSess.ID, pathSock))
	if err != nil {
		t.Fatalf("rename failed: %v\n%s", err, renOut)
	}
	if !strings.HasPrefix(strings.TrimSpace(renOut), spaceSess.ID) {
		t.Fatalf("rename output = %q, want prefix %q", renOut, spaceSess.ID)
	}
	verOut, err := runShell(nil, tmuxVerifySessionCommandWithSocket("-renamed space", spaceSess.ID, pathSock))
	if err != nil || strings.TrimSpace(verOut) != "ok" {
		t.Fatalf("verify after rename failed: err=%v out=%q", err, verOut)
	}

	// 6. Scrollback capture by $N on -S socket.
	if _, err := runShell(nil, tmuxScrollbackCommandWithTarget("-renamed space", spaceSess.ID, pathSock)); err != nil {
		t.Fatalf("scrollback on -S socket failed: %v", err)
	}

	// 7. Attach command with -S socket & $N does not inject or fail validation.
	attachCmd := term.TmuxAttachCommandWithSocket("-renamed space", spaceSess.ID, pathSock)
	if !strings.Contains(attachCmd, pathSock) || !strings.Contains(attachCmd, spaceSess.ID) {
		t.Fatalf("unexpected attachCmd: %s", attachCmd)
	}

	// --- Part B: -L socket name with isolated TMUX_TMPDIR ---
	envL := []string{"TMUX_TMPDIR=" + namedDir}
	runTmuxDirect(envL, "-u", "-L", sockName, "new-session", "-d", "-s", "lab space")
	listL, err := runShell(envL, tmuxListCommandForSocket(sockName))
	if err != nil {
		t.Fatalf("tmuxListCommandForSocket(-L) failed: %v\n%s", err, listL)
	}
	stL, listedL := parseTmuxListOutput(listL)
	if stL != tmuxProbeInstalled || len(listedL) != 1 || listedL[0].Name != "lab space" {
		t.Fatalf("-L list = (%v, %+v), want 1 session 'lab space'", stL, listedL)
	}
	watchL, err := runShell(envL, convoLocateTmuxAllWithSocket(sockName))
	if err != nil {
		t.Fatalf("convoLocateTmuxAllWithSocket(-L) failed: %v\n%s", err, watchL)
	}
	panesL := parseTmuxListPanes(parseConvoLocate(watchL).tmuxPanesRaw)
	if len(panesL) != 1 || panesL[0].SessionName != "lab space" {
		t.Fatalf("-L watch panes = %+v, want 'lab space'", panesL)
	}
	if _, err := os.Stat(pwnFile); err == nil {
		t.Fatalf("command injection artifact created during tmux operations")
	}
}

// #3 & #4: Creating or renaming a tmux session rejects '#' (tmux format expansion)
// and trailing ';' (command separator) with 422 + extra.field="name", while
// existing host sessions containing '#' or trailing ';' remain listable and openable.
func TestTmuxCreateRenameRejectsHashAndTrailingSemicolon(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$0\0371\0370\037work\n'
      printf '$1\0371\0370\037#{host}\n'
      printf '$2\0371\0370\037legacy;\n'
      exit 0
      ;;
    display-message)
      tid=""
      prev=""
      for x in "$@"; do
        if [ "$prev" = "-t" ]; then tid="$x"; fi
        prev="$x"
      done
      case "$*" in
        *'#{session_id}'*) printf '%%s\n' "$tid"; exit 0 ;;
        *'#{pid}'*) printf '1234 /tmp/tmux-1000/default\n'; exit 0 ;;
        *'#{session_name}'*)
          case "$tid" in
            '$0') printf 'work\n' ;;
            '$1') printf '#{host}\n' ;;
            '$2') printf 'legacy;\n' ;;
          esac
          exit 0 ;;
      esac ;;
    attach-session|new-session)
      printf 'attached\n'
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "hash-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"]

	// Host form rejects '#' and trailing ';' in tmux_session with 422 field=tmux_session.
	for _, bad := range []string{"#{host}", "#(id)", "work;", ";"} {
		r = admin.do("POST", "/api/hosts", map[string]any{
			"name":         "bad-sess-host",
			"address":      "127.0.0.1",
			"port":         srv.Addr.Port,
			"username":     "alice",
			"auth":         "password",
			"password":     "test-pass",
			"tmux_session": bad,
		})
		mustStatus(t, r, 422, "host tmux_session reject "+bad)
		extra, _ := r.json()["extra"].(map[string]any)
		if extra["field"] != "tmux_session" {
			t.Fatalf("bad host tmux_session %q: extra=%v", bad, extra)
		}
	}

	// Open picker: existing sessions "#{host}" and "legacy;" are listed read-only.
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, r, 200, "probe")
	choose, _ := r.json()["choose"].(map[string]any)
	list, _ := choose["tmux_sessions"].([]any)
	if len(list) != 3 {
		t.Fatalf("expected 3 listed sessions including # and trailing ;, got %d: %s", len(list), r.Body)
	}

	// Opening an existing session with '#' succeeds (read-only by ID, never expanded).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "#{host}", "session_id": "$1"},
	})
	mustStatus(t, r, 201, "open existing # session")

	// Creating a new tmux session with '#' or trailing ';' is rejected with 422 + extra.field="name".
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"#{host}", "tmux_hash"},
		{"#(touch /tmp/pwn)", "tmux_hash"},
		{"a#b", "tmux_hash"},
		{"work;", "tmux_trailing_semicolon"},
		{";", "tmux_trailing_semicolon"},
	} {
		r = admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "tmux_new", "name": tc.name},
		})
		mustStatus(t, r, 422, "create reject "+tc.name)
		extra, _ := r.json()["extra"].(map[string]any)
		if r.code() != "invalid_session_name" || extra["field"] != "name" || extra["reason"] != tc.reason {
			t.Fatalf("create %q: got code=%q extra=%v body=%s", tc.name, r.code(), extra, r.Body)
		}
	}

	// Open "work" and verify renaming to '#' or trailing ';' is also rejected with 422 + extra.field="name".
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0"},
	})
	mustStatus(t, r, 201, "open work")
	sessID := r.json()["id"].(string)

	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"#{host}", "tmux_hash"},
		{"#(id)", "tmux_hash"},
		{"work;", "tmux_trailing_semicolon"},
	} {
		r = admin.do("PUT", "/api/sessions/"+sessID+"/name", map[string]any{"name": tc.name})
		mustStatus(t, r, 422, "rename reject "+tc.name)
		extra, _ := r.json()["extra"].(map[string]any)
		if r.code() != "invalid_session_name" || extra["field"] != "name" || extra["reason"] != tc.reason {
			t.Fatalf("rename %q: got code=%q extra=%v body=%s", tc.name, r.code(), extra, r.Body)
		}
	}

	// Verify agentName never produces '#', trailing ';', '.', or ':' for adversarial labels.
	for _, lbl := range []string{"#{host};", "app.v1:dev;", "#(id)", ";;;", "foo#bar"} {
		got := agentName(lbl, "claude")
		if strings.ContainsAny(got, "#.;:") {
			t.Fatalf("agentName(%q) produced unsafe chars: %q", lbl, got)
		}
	}
}

// #5: Creating and renaming tmux sessions normalizes '.' and ':' to '_' BEFORE
// duplicate checks and before passing the argument to tmux (compatible with tmux 3.0a).
func TestTmuxCreateRenameNormalizesDotAndColon(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	argLog := filepath.Join(home, "tmux_args.log")
	pidsFile := filepath.Join(home, "all.pids")
	// Fake tmux mimicking tmux 3.0a: rejects '.' or ':' in new-session -s or rename-session.
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
printf 'ARGS: %%s\n' "$*" >> %q
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      case "$*" in
        *session_windows*)
          printf '$0\0371\0370\037work\n'
          printf '$1\0371\0370\037taken_v1\n' ;;
        *)
          printf '$0\037work\n'
          printf '$1\037taken_v1\n' ;;
      esac
      exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$0\n'; exit 0 ;;
        *'#{pid}'*) printf '1234 /tmp/tmux-1000/default\n'; exit 0 ;;
        *'#{session_name}'*) printf 'work\n'; exit 0 ;;
      esac ;;
    new-session)
      prev=""
      for x in "$@"; do
        if [ "$prev" = "-s" ]; then
          case "$x" in *[.:]*) echo "bad session name: $x" >&2; exit 1 ;; esac
        fi
        prev="$x"
      done
      printf 'created\n'
      while sleep 1; do :; done ;;
    rename-session)
      last=""
      for x in "$@"; do last="$x"; done
      case "$last" in *[.:]*) echo "bad session name: $last" >&2; exit 1 ;; esac
      exit 0 ;;
    attach-session)
      printf 'attached\n'
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, argLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "norm-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"]

	// Duplicate detection uses normalized name ("taken.v1" collides with "taken_v1").
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux_new", "name": "taken.v1"},
	})
	if r.Status != 409 || r.code() != "session_name_taken" {
		t.Fatalf("expected 409 for normalized duplicate taken.v1, got %d %s", r.Status, r.Body)
	}

	// Creating "app.v1:dev" normalizes to "app_v1_dev" BEFORE calling tmux new-session.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux_new", "name": "app.v1:dev"},
	})
	mustStatus(t, r, 201, "create normalized app.v1:dev")
	if r.json()["mux_session"] != "app_v1_dev" {
		t.Fatalf("mux_session = %v, want app_v1_dev", r.json()["mux_session"])
	}

	// Open "work" and rename to "svc.2:prod": normalized BEFORE calling tmux rename-session.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0"},
	})
	mustStatus(t, r, 201, "open work")
	sessID := r.json()["id"].(string)

	// Duplicate rename via normalization ("taken:v1" -> "taken_v1") rejected with 409.
	r = admin.do("PUT", "/api/sessions/"+sessID+"/name", map[string]any{"name": "taken:v1"})
	if r.Status != 409 || r.code() != "session_name_taken" {
		t.Fatalf("expected 409 for normalized duplicate rename taken:v1, got %d %s", r.Status, r.Body)
	}

	r = admin.do("PUT", "/api/sessions/"+sessID+"/name", map[string]any{"name": "svc.2:prod"})
	mustStatus(t, r, 200, "rename normalized svc.2:prod")
	if got := r.json()["mux_session"]; got != "svc_2_prod" && got != "work" {
		// fakeTmux returns "work" on display-message after rename, or "svc_2_prod"
		t.Fatalf("unexpected mux_session: %v", got)
	}
	rawArgs, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawArgs), "new-session -s app_v1_dev") {
		t.Fatalf("new-session did not receive normalized name: %s", rawArgs)
	}
	if !strings.Contains(string(rawArgs), "rename-session -t $0 -- svc_2_prod") {
		t.Fatalf("rename-session did not receive normalized name: %s", rawArgs)
	}
}

// #7: Watcher preserves full 129+ character session names as identity in memory
// and open_tabs while truncating only the display summary.
func TestTmuxWatcherPreservesLongSessionNameIdentity(t *testing.T) {
	longName := strings.Repeat("a", 150)
	raw := tmuxPaneLine(
		"/tmp/tmux-1000/default", "1234", "$7", longName, 1,
		"@0", 0, "main", 1,
		"%1", 0, 5000, "/dev/pts/1", "bash", "/home/alice",
		1, 0, 0, "shell",
	)
	panes := parseTmuxListPanes(raw)
	if len(panes) != 1 {
		t.Fatalf("got %d panes, want 1", len(panes))
	}
	if panes[0].SessionName != longName {
		t.Fatalf("parseTmuxListPanes truncated SessionName: len=%d, want %d", len(panes[0].SessionName), len(longName))
	}

	tr := newTmuxSessionTracker()
	res := tr.applyScan(longName, "$7", "1234", "/tmp/tmux-1000/default", panes, map[string]*convoProc{}, nil, 0, time.Now(), nil)
	if res.resolvedName != longName {
		t.Fatalf("tracker resolvedName truncated: len=%d, want %d", len(res.resolvedName), len(longName))
	}
	if len([]rune(res.summary.Session)) > 128 {
		t.Fatalf("summary display Session was not truncated to 128 runes: len=%d", len([]rune(res.summary.Session)))
	}
}

// #9, #10, #19: Socket path validation rejects '\', ',', and >100 bytes;
// parseTmuxSessionIdentityWithName does not unescape '\141' into a different path.
func TestTmuxSocketPathBackslashCommaAndLengthLimits(t *testing.T) {
	if msg := tmuxSocketError("/" + strings.Repeat("a", 100)); !strings.Contains(msg, "100") {
		t.Fatalf("expected 100-byte error message, got %q", msg)
	}
	if msg := tmuxSocketError(`/tmp/\141.sock`); !strings.Contains(msg, `\`) {
		t.Fatalf("expected backslash error message, got %q", msg)
	}
	if msg := tmuxSocketError("/tmp/team,dev.sock"); !strings.Contains(msg, ",") {
		t.Fatalf("expected comma error message, got %q", msg)
	}
	if msg := tmuxSocketError("/" + strings.Repeat("a", 99)); msg != "" {
		t.Fatalf("100-byte path should be valid, got error %q", msg)
	}

	// parseTmuxSessionIdentityWithName must NOT unescape `/tmp/\141` into `/tmp/a`.
	sid, pid, sock, nm := parseTmuxSessionIdentityWithName("$1 4242 /tmp/\\141\nwork\n")
	if sid != "$1" || pid != "4242" || nm != "work" {
		t.Fatalf("unexpected identity fields: sid=%q pid=%q nm=%q", sid, pid, nm)
	}
	if sock != "" {
		t.Fatalf("backslash socket path must be rejected (not unescaped to /tmp/a), got %q", sock)
	}
}

// #11: When a custom-socket tmux session has not yet bound its runtime socket path
// and older corrald falls back to SSH, locate commands still use the configured socket.
func TestTmuxLocateSSHFallbackPreservesConfiguredSocket(t *testing.T) {
	sess := &term.Session{
		ID:          "sess-fallback",
		Persistence: store.PersistTmux,
		TmuxSession: "work",
		TmuxSocket:  "custom-sock",
	}
	// Runtime server identity is still empty.
	if srv, sock := sess.CurrentTmuxServerIdentity(); srv != "" || sock != "" {
		t.Fatalf("expected empty initial server identity, got (%q, %q)", srv, sock)
	}
	// tmuxTargetOf and tmuxSocketOf both fall back to configured socket.
	if got := tmuxSocketOf(sess); got != "custom-sock" {
		t.Fatalf("tmuxSocketOf = %q, want custom-sock", got)
	}
	if got := tmuxTargetOf(sess).SocketPath; got != "custom-sock" {
		t.Fatalf("tmuxTargetOf.SocketPath = %q, want custom-sock", got)
	}
	// Verify SSH locate scripts embed the configured socket.
	cmdAll := convoLocateTmuxAllWithSocket(tmuxSocketOf(sess))
	if !strings.Contains(cmdAll, "custom-sock") {
		t.Fatalf("convoLocateTmuxAllWithSocket missing configured socket: %s", cmdAll)
	}
	cmdOne := convoLocateTmuxWithIdentity("work", "", "", tmuxSocketOf(sess), "%0")
	if !strings.Contains(cmdOne, "custom-sock") {
		t.Fatalf("convoLocateTmuxWithIdentity missing configured socket: %s", cmdOne)
	}
}

// #2: Stale picker entry whose session_id now belongs to a different session name
// (or is missing) is rejected with 409 session_list_changed + refreshed choices.
func TestTmuxPickerStaleSessionIDRejected(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	nameFile := filepath.Join(home, "sess_name.txt")
	if err := os.WriteFile(nameFile, []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	attachLog := filepath.Join(home, "attach.log")
	pidsFile := filepath.Join(home, "all.pids")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
cur_name=$(cat %q)
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$5\0371\0370\037%%s\n' "$cur_name"
      exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$5\n'; exit 0 ;;
        *'#{pid}'*) printf '1234 /tmp/tmux-1000/default\n'; exit 0 ;;
        *'#{session_name}'*) printf '%%s\n' "$cur_name"; exit 0 ;;
      esac ;;
    attach-session)
      echo "ATTACHED" >> %q
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, nameFile, attachLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "stale-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"]

	// 1. User opens picker and sees $5 = "work".
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, r, 200, "probe")
	pending, _ := r.json()["pending"].(string)

	// 2. Meanwhile tmux server restarts / reassigns $5 to "other-project".
	if err := os.WriteFile(nameFile, []byte("other-project\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Clicking the stale picker entry ($5, "work") must fail with 409 session_list_changed
	//    and return the refreshed list containing "other-project", without attaching.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"pending": pending,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$5"},
	})
	if r.Status != 409 || r.code() != "session_list_changed" {
		t.Fatalf("expected 409 session_list_changed, got %d %s", r.Status, r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	choose, _ := extra["choose"].(map[string]any)
	refreshed, _ := choose["tmux_sessions"].([]any)
	if len(refreshed) != 1 || refreshed[0].(map[string]any)["name"] != "other-project" {
		t.Fatalf("expected refreshed tmux_sessions with other-project, got %v", extra)
	}
	if _, err := os.Stat(attachLog); err == nil {
		t.Fatal("stale picker entry unexpectedly attached to wrong session")
	}
}

// #12: After switching host socket from sockA to sockB:
//   - Picker returns choose.tmux_socket="sockB" and running[].tmux_socket="sockA".
//   - Launching a new agent from the old sockA terminal creates on sockA and returns
//     tmux_socket="sockA" + tmux_session_id="$9".
//   - Opening that new agent with explicit tmux_socket="sockA" + session_id="$9"
//     attaches on sockA rather than the host's new sockB.
func TestTmuxSwitchSocketPickerAndNewAgentIsolation(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sockLog := filepath.Join(home, "sock.log")
	agentNameFile := filepath.Join(home, "agent_name.txt")
	pidsFile := filepath.Join(home, "all.pids")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
sock="default"
prev=""
for x in "$@"; do
  if [ "$prev" = "-L" ] || [ "$prev" = "-S" ]; then sock="$x"; fi
  prev="$x"
done
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$0\0371\0370\037work\n'
      if [ "$sock" = "sockA" ] && [ -f %q ]; then
        an=$(cat %q)
        printf '$9\0371\0370\037%%s\n' "$an"
      fi
      exit 0 ;;
    display-message)
      tid=""
      p2=""
      for x in "$@"; do
        if [ "$p2" = "-t" ]; then tid="$x"; fi
        p2="$x"
      done
      case "$*" in
        *'#{session_id}'*) printf '%%s\n' "${tid:-$0}"; exit 0 ;;
        *'#{pid}'*) printf '1234 /tmp/tmux-1000/%%s\n' "$sock"; exit 0 ;;
        *'#{session_name}'*)
          if [ "$tid" = '$9' ] && [ "$sock" = "sockA" ] && [ -f %q ]; then
            cat %q
          else
            printf 'work\n'
          fi
          exit 0 ;;
      esac ;;
    new-session)
      sn=""
      p2=""
      for x in "$@"; do
        if [ "$p2" = "-s" ]; then sn="$x"; fi
        p2="$x"
      done
      printf 'NEW %%s %%s\n' "$sock" "$sn" >> %q
      printf '%%s\n' "$sn" > %q
      printf '%%s\n' '$9 %%1 999'
      exit 0 ;;
    list-panes)
      case "$*" in
        *'#{pane_dead}'*) printf '0\n'; exit 0 ;;
        *'#{pane_current_command}'*) printf 'claude\n'; exit 0 ;;
      esac
      exit 0 ;;
    set-option|has-session) exit 0 ;;
    attach-session)
      printf 'ATTACH %%s %%s\n' "$sock" "$*" >> %q
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, agentNameFile, agentNameFile, agentNameFile, agentNameFile, sockLog, agentNameFile, sockLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux") || strings.Contains(cmd, "test -d") || strings.Contains(cmd, "cd ")
	}, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "switch-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"password":    "alice-pass",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 201, "create host sockA")
	hostID := int64(r.json()["id"].(float64))

	// Open terminal on sockA.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0"},
	})
	mustStatus(t, r, 201, "open work on sockA")
	oldSessID := r.json()["id"].(string)

	// Edit host to switch socket to sockB while sockA terminal keeps running.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "switch-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "switch host to sockB")

	// Picker reports choose.tmux_socket="sockB" and running[0].tmux_socket="sockA".
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, r, 200, "probe sockB")
	choose, _ := r.json()["choose"].(map[string]any)
	if choose["tmux_socket"] != "sockB" {
		t.Fatalf("choose.tmux_socket = %v, want sockB", choose["tmux_socket"])
	}
	running, _ := r.json()["running"].([]any)
	if len(running) != 1 || running[0].(map[string]any)["tmux_socket"] != "sockA" {
		t.Fatalf("running = %v, want 1 entry with tmux_socket=sockA", running)
	}

	// Launching a new agent from the old sockA terminal creates on sockA and returns
	// tmux_socket="sockA" and tmux_session_id="$9".
	r = admin.do("POST", "/api/sessions/"+oldSessID+"/agents", map[string]any{
		"dir":   workDir,
		"kind":  "claude",
		"label": "helper",
		"key":   "switch-agent-1",
	})
	mustStatus(t, r, 200, "new agent on old sockA terminal")
	agentTmux, _ := r.json()["tmux"].(string)
	agentSID, _ := r.json()["tmux_session_id"].(string)
	agentSock, _ := r.json()["tmux_socket"].(string)
	if agentTmux == "" || agentSID != "$9" || agentSock != "sockA" {
		t.Fatalf("new agent response = %s, want tmux!=empty, tmux_session_id=$9, tmux_socket=sockA", r.Body)
	}

	// Opening the new agent terminal passes tmux_socket="sockA" & session_id="$9",
	// attaching on sockA (NOT the host's current sockB).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": agentTmux, "session_id": agentSID, "tmux_socket": agentSock},
	})
	mustStatus(t, r, 201, "open new agent on sockA")
	newTermID := r.json()["id"].(string)
	u, _ := h.store.UserByName(context.Background(), "root")
	newTerm, err := h.srv.terms.Get(u.ID, newTermID)
	if err != nil {
		t.Fatal(err)
	}
	if newTerm.CurrentTmuxSocket() != "sockA" {
		t.Fatalf("opened agent terminal socket = %q, want sockA", newTerm.CurrentTmuxSocket())
	}
	rawLog, _ := os.ReadFile(sockLog)
	if !strings.Contains(string(rawLog), "NEW sockA "+agentTmux) {
		t.Fatalf("agent was not created on sockA: %s", rawLog)
	}
	if !strings.Contains(string(rawLog), "ATTACH sockA ") {
		t.Fatalf("agent terminal did not attach on sockA: %s", rawLog)
	}
}

// #14: Modifying only a host's tmux_socket must NOT invalidate existing herdr
// tabs or herdr display names across gateway restart.
func TestHerdrTabRestoresAfterTmuxSocketChange(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	_, hostID := pickerHost(t, h, admin, true, "password", `{"sessions":[{"name":"default","default":true,"running":true}]}`)

	// Open a herdr session and assign a display alias.
	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"cols":    120,
		"rows":    40,
		"open":    map[string]any{"kind": "herdr", "name": "default"},
	})
	mustStatus(t, r, 201, "open herdr")
	sid := r.json()["id"].(string)
	r = admin.do("PUT", "/api/sessions/"+sid+"/name", map[string]any{"name": "My Herdr Alias"})
	mustStatus(t, r, 200, "rename herdr display name")

	// Edit ONLY tmux_socket on the host.
	hostRec := admin.do("GET", fmt.Sprintf("/api/hosts/%d", int64(hostID)), nil)
	mustStatus(t, hostRec, 200, "get host")
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", int64(hostID)), map[string]any{
		"name":        hostRec.json()["name"],
		"address":     hostRec.json()["address"],
		"port":        hostRec.json()["port"],
		"username":    hostRec.json()["username"],
		"auth":        "password",
		"tmux_socket": "custom-only-sock",
	})
	mustStatus(t, r, 200, "update tmux_socket only")

	// Simulate gateway restart and restore open tabs.
	h.restart()
	kept := h.kept()
	if len(kept) != 1 || kept[0].Kind != store.PersistHerdr {
		t.Fatalf("expected 1 kept herdr tab, got %+v", kept)
	}
	h.restoreNow(kept)

	// Verify the herdr tab restored with its display name intact.
	r = admin.do("GET", "/api/sessions", nil)
	mustStatus(t, r, 200, "list sessions after restore")
	var list []map[string]any
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["persistence"] != "herdr" || list[0]["display_name"] != "My Herdr Alias" {
		t.Fatalf("herdr tab did not restore after tmux_socket edit: %s", r.Body)
	}
}

// #15: Testing a host form with a different unsaved tmux_socket must NOT
// overwrite the saved host's cached capabilities.
func TestHostCheckDifferentTmuxSocketDoesNotOverwriteCache(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeTmux := `#!/bin/sh
sock="default"
prev=""
for x in "$@"; do
  if [ "$prev" = "-L" ] || [ "$prev" = "-S" ]; then sock="$x"; fi
  prev="$x"
done
for a in "$@"; do
  case "$a" in
    -V) echo "tmux 3.5a"; exit 0 ;;
    ls|list-sessions)
      if [ "$sock" = "sockB" ]; then
        echo "only-on-b"
        exit 0
      fi
      echo "no server running" >&2
      exit 1 ;;
  esac
done
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool { return true }, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(srv.Close)

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "cap-sock-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"password":    "alice-pass",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 201, "create host sockA")
	hostID := int64(r.json()["id"].(float64))

	// Test matching saved socket sockA -> caches tmux_sessions="no".
	r = admin.do("POST", "/api/hosts/test", map[string]any{
		"id":          hostID,
		"name":        "cap-sock-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 200, "test sockA")

	u, _ := h.store.UserByName(context.Background(), "root")
	savedA, err := h.store.Host(context.Background(), u.ID, hostID)
	if err != nil || savedA.Capabilities == nil || savedA.Capabilities.TmuxSessions != store.TriNo {
		t.Fatalf("expected sockA cache tmux_sessions=no, got %+v %v", savedA, err)
	}

	// Test unsaved edit with sockB (where tmux_sessions="yes") -> response reports "yes",
	// but saved host sockA's cache MUST remain "no".
	r = admin.do("POST", "/api/hosts/test", map[string]any{
		"id":          hostID,
		"name":        "cap-sock-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "test sockB")
	respCaps, _ := r.json()["capabilities"].(map[string]any)
	if respCaps["tmux_sessions"] != "yes" {
		t.Fatalf("expected sockB probe response tmux_sessions=yes, got %v", respCaps)
	}
	afterB, err := h.store.Host(context.Background(), u.ID, hostID)
	if err != nil || afterB.Capabilities == nil || afterB.Capabilities.TmuxSessions != store.TriNo {
		t.Fatalf("unsaved sockB test overwrote sockA cached capabilities: %+v", afterB.Capabilities)
	}
}

// #17: When session ID is not yet bound, prefix refresh resolves a literal
// session name like "$0" via list-sessions instead of mistaking it for ID "$0".
func TestTmuxPrefixRefreshUnboundDollarNameResolvesByName(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	// Session ID "$0" is named "other" with prefix C-x;
	// Session ID "$1" has literal name "$0" with prefix C-a.
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$0\037other\n'
      printf '$1\037$0\n'
      exit 0 ;;
    show-options)
      tid=""
      prev=""
      for x in "$@"; do
        if [ "$prev" = "-t" ]; then tid="$x"; fi
        prev="$x"
      done
      case "$tid" in
        '$0') echo "C-x"; exit 0 ;;
        '$1') echo "C-a"; exit 0 ;;
      esac
      echo "C-b"; exit 0 ;;
    attach-session|new-session)
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "dollar-prefix-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := r.json()["id"]

	// Open session named "$0" WITHOUT session_id so initial ID binding is empty/cleared.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "$0"},
	})
	mustStatus(t, r, 201, "open $0 named session")
	sessID := r.json()["id"].(string)

	u, _ := h.store.UserByName(context.Background(), "root")
	sess, err := h.srv.terms.Get(u.ID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	// Clear bound ID to simulate attach probe not having finished yet.
	sess.ClearTmuxIdentity()
	if sess.CurrentTmuxSessionID() != "" {
		t.Fatalf("expected empty bound ID, got %q", sess.CurrentTmuxSessionID())
	}

	r = admin.do("GET", "/api/sessions/"+sessID+"/tmux-prefix", nil)
	mustStatus(t, r, 200, "refresh prefix with unbound $0 name")
	if r.json()["tmux_prefix"] != "C-a" || r.json()["refreshed"] != true {
		t.Fatalf("got %s, want tmux_prefix=C-a (resolved name $0 -> ID $1, NOT ID $0 -> C-x)", r.Body)
	}
}

// R3 #1: Stale picker across socket switch must return 409 session_list_changed
// (with refreshed list) even when both servers have identical "$0 / work" and
// even when a terminal on the target server is already running (checked before reuse).
func TestTmuxStalePickerAcrossSocketSwitchReturns409(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	attachLog := filepath.Join(home, "attach.log")
	// Both sockA and sockB (and default) have "$0 / work"; sockB also has "$1 / only-b".
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
sock="default"
prev=""
for x in "$@"; do
  if [ "$prev" = "-L" ] || [ "$prev" = "-S" ]; then sock="$x"; fi
  prev="$x"
done
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$0\0371\0370\037work\n'
      if [ "$sock" = "sockB" ]; then
        printf '$1\0371\0370\037only-b\n'
      fi
      exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$0\n'; exit 0 ;;
        *'#{pid}'*)
          if [ "$sock" = "sockB" ]; then printf '2002 /tmp/tmux-1000/sockB\n'; else printf '1001 /tmp/tmux-1000/%%s\n' "$sock"; fi
          exit 0 ;;
        *'#{session_name}'*) printf 'work\n'; exit 0 ;;
      esac ;;
    has-session|set-option) exit 0 ;;
    attach-session)
      printf 'ATTACH %%s\n' "$sock" >> %q
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, attachLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "stale-switch-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"password":    "alice-pass",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 201, "create host sockA")
	hostID := int64(r.json()["id"].(float64))

	// Step 1: Open picker on sockA -> choose.tmux_socket == "sockA".
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, r, 200, "picker sockA")
	chooseA, _ := r.json()["choose"].(map[string]any)
	if chooseA["tmux_socket"] != "sockA" {
		t.Fatalf("chooseA.tmux_socket = %v, want sockA", chooseA["tmux_socket"])
	}
	pendingA, _ := r.json()["pending"].(string)

	// Step 2: Switch host to sockB (and open a running terminal on sockB for "$0 / work"
	// to prove the stale check fires BEFORE any reuse branch).
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "stale-switch-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "switch host to sockB")

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "listed_socket": "sockB"},
	})
	mustStatus(t, r, 201, "open fresh sockB session")

	// Step 3: Click stale sockA picker entry for "$0 / work" -> MUST return 409 session_list_changed
	// with refreshed sockB list (NOT reuse sockB terminal, NOT attach).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"pending": pendingA,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "listed_socket": "sockA"},
	})
	mustStatus(t, r, 409, "stale sockA picker entry rejected")
	if r.code() != "session_list_changed" {
		t.Fatalf("error code = %q, want session_list_changed (%s)", r.code(), r.Body)
	}
	refreshedExtra, _ := r.json()["extra"].(map[string]any)
	refreshedChoose, _ := refreshedExtra["choose"].(map[string]any)
	if refreshedChoose == nil || refreshedChoose["tmux_socket"] != "sockB" {
		t.Fatalf("refreshed choose = %v, want tmux_socket=sockB (%s)", refreshedChoose, r.Body)
	}
	refreshedList, _ := refreshedChoose["tmux_sessions"].([]any)
	if len(refreshedList) != 2 {
		t.Fatalf("refreshed tmux_sessions = %v, want 2 sessions from sockB", refreshedList)
	}

	// Step 4: Same check for default socket "" -> "sockB" stale picker.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "listed_socket": ""},
	})
	mustStatus(t, r, 409, "stale default picker entry rejected")
	if r.code() != "session_list_changed" {
		t.Fatalf("default stale error code = %q, want session_list_changed (%s)", r.code(), r.Body)
	}
}

// R3 #2 (review #3): A terminal opened on the default socket must explicitly
// record "" everywhere so switching the host to sockB keeps the old terminal's
// watcher (even when unbound), conversation reads, and "Open another tab"
// pointing to the default server instead of falling back to sockB.
func TestTmuxDefaultSocketTerminalStaysIsolatedAfterSwitchToB(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	sockLog := filepath.Join(home, "sock.log")
	failResolveFlag := filepath.Join(home, "fail_resolve")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
sock="default"
prev=""
for x in "$@"; do
  if [ "$prev" = "-L" ] || [ "$prev" = "-S" ]; then sock="$x"; fi
  prev="$x"
done
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      printf '$0\0371\0370\037work\n'
      exit 0 ;;
    display-message)
      if [ -f %q ]; then
        exit 1
      fi
      case "$*" in
        *'#{session_id}'*) printf '$0\n'; exit 0 ;;
        *'#{pid}'*)
          if [ "$sock" = "sockB" ]; then
            printf '2002 /tmp/tmux-1000/sockB\n'
          else
            printf '1001 /tmp/tmux-1000/default\n'
          fi
          exit 0 ;;
        *'#{session_name}'*) printf 'work\n'; exit 0 ;;
      esac ;;
    has-session|set-option) exit 0 ;;
    attach-session)
      printf 'ATTACH %%s\n' "$sock" >> %q
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, failResolveFlag, sockLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	// Host starts on default socket ("").
	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "default-to-b-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create default host")
	hostID := int64(r.json()["id"].(float64))

	// Open terminal T1 on default socket.
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0"},
	})
	mustStatus(t, r, 201, "open work on default socket")
	t1ID := r.json()["id"].(string)
	// Explicit default socket "" MUST be present in term.Info JSON (not omitted).
	rawSock, hasSock := r.json()["tmux_socket"]
	if !hasSock || rawSock != "" {
		t.Fatalf("term.Info tmux_socket = (%v, present=%v), want (\"\", true)", rawSock, hasSock)
	}

	// Switch host to sockB.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "default-to-b-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "switch host to sockB")

	// Picker on sockB must explicitly report running[0].tmux_socket == "" (not omitted!).
	r = admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, r, 200, "probe sockB picker")
	running, _ := r.json()["running"].([]any)
	if len(running) != 1 {
		t.Fatalf("running = %v, want 1", running)
	}
	r0 := running[0].(map[string]any)
	r0Sock, r0HasSock := r0["tmux_socket"]
	if !r0HasSock || r0Sock != "" {
		t.Fatalf("running[0].tmux_socket = (%v, present=%v), want (\"\", true)", r0Sock, r0HasSock)
	}

	// "Open another tab" from T1 carries explicit tmux_socket="" and stays on default server
	// (reusing T1 rather than opening a new terminal on sockB).
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "tmux_socket": ""},
	})
	mustStatus(t, r, 200, "open another tab reuses default terminal")
	if r.json()["id"] != t1ID || r.json()["reused"] != true {
		t.Fatalf("open another tab returned %s, want reused id=%s", r.Body, t1ID)
	}

	// Now verify watcher & conversation locate for an UNBOUND default-socket session
	// even when ws.host.TmuxSocket is "sockB".
	u, _ := h.store.UserByName(context.Background(), "root")
	t1, err := h.srv.terms.Get(u.ID, t1ID)
	if err != nil {
		t.Fatal(err)
	}
	t1.ClearTmuxIdentity()
	hostNow, err := h.store.Host(context.Background(), u.ID, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if hostNow.TmuxSocket != "sockB" {
		t.Fatalf("hostNow.TmuxSocket = %q, want sockB", hostNow.TmuxSocket)
	}
	w := &tmuxHostWatcher{
		key: tmuxHostKey{ownerID: u.ID, hostID: hostID, hostConfig: t1.HostConfig},
		sessions: map[string]*tmuxWatchedSession{
			t1.ID: {sess: t1, host: hostNow, tracker: newTmuxSessionTracker()},
		},
	}
	_, _, pickedSock := w.pickClientAndSocket()
	if pickedSock != "" {
		t.Fatalf("watcher pickClientAndSocket() = %q, want \"\" (default), must NEVER fall back to host sockB", pickedSock)
	}
	// Conversation target & locate command must also target default socket "".
	if got := tmuxTargetOf(t1).SocketPath; got != "" {
		t.Fatalf("tmuxTargetOf(t1).SocketPath = %q, want \"\" (default)", got)
	}
	if cmd := convoLocateTmuxAllWithSocket(tmuxSocketOf(t1)); strings.Contains(cmd, "sockB") {
		t.Fatalf("convo locate command leaked host sockB: %s", cmd)
	}

	// Close T1, then re-open with explicit tmux_socket="" (as reconnect / open-another-tab after end).
	r = admin.do("DELETE", "/api/sessions/"+t1ID, nil)
	mustStatus(t, r, 200, "close T1")
	if err := os.WriteFile(sockLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "tmux_socket": ""},
	})
	mustStatus(t, r, 201, "reopen default terminal with explicit empty socket")
	rawLog, _ := os.ReadFile(sockLog)
	if !strings.Contains(string(rawLog), "ATTACH default") || strings.Contains(string(rawLog), "ATTACH sockB") {
		t.Fatalf("reopen attached wrong socket: %q", string(rawLog))
	}
}

// R3 #3 (review #6): Tabs opened on an old socket (sockA or default) must restore
// onto their recorded socket after the host's tmux_socket is changed to sockB.
func TestTmuxOldSocketTabRestoresAfterHostSocketChange(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	attachLog := filepath.Join(home, "attach.log")
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
sock="default"
prev=""
for x in "$@"; do
  if [ "$prev" = "-L" ] || [ "$prev" = "-S" ]; then sock="$x"; fi
  prev="$x"
done
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      if [ "$sock" = "sockA" ]; then
        printf '$0\0371\0370\037work\n'
      elif [ "$sock" = "sockB" ]; then
        printf '$0\0371\0370\037work\n'
      fi
      exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$0\n'; exit 0 ;;
        *'#{pid}'*) printf '3003 /tmp/tmux-1000/%%s\n' "$sock"; exit 0 ;;
        *'#{session_name}'*) printf 'work\n'; exit 0 ;;
      esac ;;
    has-session|set-option) exit 0 ;;
    attach-session)
      printf 'ATTACH %%s\n' "$sock" >> %q
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, attachLog)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	// Create host on sockA and open a tab.
	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "restore-sock-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"password":    "alice-pass",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 201, "create host sockA")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0"},
	})
	mustStatus(t, r, 201, "open work on sockA")

	// Change host socket to sockB.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "restore-sock-host",
		"address":     "127.0.0.1",
		"port":        srv.Addr.Port,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "switch host to sockB")

	// Clear attach log, simulate gateway restart, and restore kept tabs.
	if err := os.WriteFile(attachLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.restart()
	kept := h.kept()
	if len(kept) != 1 || kept[0].Kind != store.PersistTmux {
		t.Fatalf("expected 1 kept tmux tab, got %+v", kept)
	}
	h.restoreNow(kept)

	// Restored session must still be attached to sockA (NOT dropped and NOT attached to sockB).
	r = admin.do("GET", "/api/sessions", nil)
	mustStatus(t, r, 200, "list sessions after restore")
	var list []map[string]any
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["persistence"] != "tmux" || list[0]["tmux_socket"] != "sockA" || list[0]["mux_session"] != "work" {
		t.Fatalf("restored sessions = %s, want 1 tmux session on sockA named work", r.Body)
	}
	rawLog, _ := os.ReadFile(attachLog)
	if !strings.Contains(string(rawLog), "ATTACH sockA") || strings.Contains(string(rawLog), "ATTACH sockB") {
		t.Fatalf("restore attached wrong socket: %q", string(rawLog))
	}
}

// R3 #4 (review #2 second half): The 100-byte absolute path limit applies only to
// user-configured -S paths; tmux's own reported #{socket_path} (e.g. a -L socket
// expanded under a long TMUX_TMPDIR) must NOT be dropped by watcher or identity parsing.
func TestTmuxWatcherKeepsLongSocketPathFromDashL(t *testing.T) {
	longPath := "/tmp/" + strings.Repeat("longdir/", 13) + "tmux-1000/work"
	if len(longPath) <= maxTmuxSocketPathBytes {
		t.Fatalf("test path len = %d, want > %d", len(longPath), maxTmuxSocketPathBytes)
	}
	// User-configured -S path > 100 bytes is still rejected.
	if isValidTmuxSocket(longPath) {
		t.Fatalf("isValidTmuxSocket(%q) = true, want false (>100 bytes)", longPath)
	}
	// Runtime #{socket_path} reported by tmux is preserved by identity parser and watcher.
	sid, pid, sockPath, name := parseTmuxSessionIdentityWithName("$0 4242 " + longPath + "\nwork\n")
	if sid != "$0" || pid != "4242" || sockPath != longPath || name != "work" {
		t.Fatalf("parseTmuxSessionIdentityWithName = (%q, %q, %q, %q), want ($0, 4242, %q, work)", sid, pid, sockPath, name, longPath)
	}

	line := strings.Join([]string{
		longPath, "4242", "$0", "work", "1", "@0", "0", "main", "1", "0", "0",
		"%0", "0", "9001", "/dev/pts/3", "claude", "/srv/app", "1", "0", "0", "devbox", "claude",
	}, "\x1f")
	panes := parseTmuxListPanes(line + "\n")
	if len(panes) != 1 || panes[0].SocketPath != longPath || panes[0].PaneID != "%0" {
		t.Fatalf("parseTmuxListPanes dropped or corrupted long -L socket path: %+v", panes)
	}

	// Command socket selection falls back to the configured -L name ("work") when
	// runtime #{socket_path} exceeds 100 bytes instead of clearing to default "".
	sess := &term.Session{
		Persistence:    store.PersistTmux,
		TmuxSession:    "work",
		TmuxSessionID:  "$0",
		TmuxServerPID:  "4242",
		TmuxSocketPath: longPath,
		TmuxSocket:     "work",
	}
	if got := tmuxTargetOf(sess).SocketPath; got != "work" {
		t.Fatalf("tmuxTargetOf(sess).SocketPath = %q, want -L name \"work\"", got)
	}
}

// R3 #5 (review #4 first half): Gateway convoReplyKey / s.replies lock and
// already_answered tracking must be scoped by tmuxPaneLockSocketTag so "%0" on
// two different sockets runs in parallel and never shares already_answered.
func TestGatewayConvoReplyLockAndAlreadyAnsweredScopedBySocket(t *testing.T) {
	srv := &Server{}
	sessDefUnbound := &term.Session{OwnerID: 1, HostID: 10, Persistence: store.PersistTmux, TmuxSocket: ""}
	sessDefBound := &term.Session{OwnerID: 1, HostID: 10, Persistence: store.PersistTmux, TmuxSocket: "", TmuxSocketPath: "/tmp/tmux-1000/default"}
	sessA := &term.Session{OwnerID: 1, HostID: 10, Persistence: store.PersistTmux, TmuxSocket: "sockA"}
	sessB := &term.Session{OwnerID: 1, HostID: 10, Persistence: store.PersistTmux, TmuxSocket: "sockB"}

	keyDefUnbound := srv.convoReplyKey(sessDefUnbound, "%0")
	keyDefBound := srv.convoReplyKey(sessDefBound, "%0")
	if keyDefUnbound != keyDefBound {
		t.Fatalf("default socket unbound vs bound keys differ: %q vs %q", keyDefUnbound, keyDefBound)
	}
	keyA := srv.convoReplyKey(sessA, "%0")
	keyB := srv.convoReplyKey(sessB, "%0")
	if keyA == keyB || keyA == keyDefUnbound || keyB == keyDefUnbound {
		t.Fatalf("socket keys collided: default=%q A=%q B=%q", keyDefUnbound, keyA, keyB)
	}
	wantTagA := tmuxPaneLockSocketTag("tmux", "sockA")
	wantTagB := tmuxPaneLockSocketTag("tmux", "sockB")
	if !strings.HasSuffix(keyA, "%0"+wantTagA) || !strings.HasSuffix(keyB, "%0"+wantTagB) {
		t.Fatalf("keys did not reuse tmuxPaneLockSocketTag: A=%q (want suffix %q), B=%q (want suffix %q)", keyA, "%0"+wantTagA, keyB, "%0"+wantTagB)
	}

	// Lock %0 on sockA; %0 on sockB must acquire IMMEDIATELY in parallel.
	lockA, err := srv.replies.lock(context.Background(), keyA)
	if err != nil {
		t.Fatalf("lockA: %v", err)
	}
	ctxB, cancelB := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelB()
	lockB, err := srv.replies.lock(ctxB, keyB)
	if err != nil {
		srv.replies.unlock(lockA)
		t.Fatalf("lockB blocked by sockA lock on %%0: %v", err)
	}

	// Mark digest answered on sockA; sockB must NOT see already_answered for that digest.
	lockA.digest = "0123456789abcdef"
	lockA.at = time.Now()
	srv.replies.unlock(lockA)
	if lockB.digest == "0123456789abcdef" {
		srv.replies.unlock(lockB)
		t.Fatal("already_answered digest leaked from sockA to sockB")
	}
	srv.replies.unlock(lockB)

	// Re-acquiring sockA sees the recorded digest, while re-acquiring sockB does not.
	lockA2, err := srv.replies.lock(context.Background(), keyA)
	if err != nil {
		t.Fatal(err)
	}
	if lockA2.digest != "0123456789abcdef" {
		srv.replies.unlock(lockA2)
		t.Fatalf("sockA digest lost: %q", lockA2.digest)
	}
	srv.replies.unlock(lockA2)

	lockB2, err := srv.replies.lock(context.Background(), keyB)
	if err != nil {
		t.Fatal(err)
	}
	if lockB2.digest != "" {
		srv.replies.unlock(lockB2)
		t.Fatalf("sockB unexpectedly saw digest %q", lockB2.digest)
	}
	srv.replies.unlock(lockB2)
}

// R3 #6 (review #7): Saving a host with a changed tmux_socket must clear cached
// server-specific tmux_sessions capability state while preserving host-level fields.
func TestHostUpdateTmuxSocketClearsCachedTmuxSessions(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	ctx := context.Background()

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":        "cap-clear-host",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"password":    "test-pass",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))
	u, err := h.store.UserByName(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveHostCapabilities(ctx, u.ID, hostID, &store.HostCapabilities{
		Tmux:         store.CapInstalled,
		TmuxVersion:  "3.5a",
		TmuxSessions: store.TriYes,
		Herdr:        store.CapMissing,
		OS:           "linux",
		ProcStat:     store.ProcReadable,
		ProcEnviron:  store.ProcReadable,
		Python3:      store.CapInstalled,
		InContainer:  store.TriNo,
		IsWSL:        store.TriNo,
		CheckedAt:    time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	// Editing only the display name keeps cached tmux_sessions intact.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "cap-clear-host-renamed",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockA",
	})
	mustStatus(t, r, 200, "rename only")
	caps1, _ := r.json()["capabilities"].(map[string]any)
	if caps1["tmux_sessions"] != store.TriYes {
		t.Fatalf("rename-only unexpectedly cleared tmux_sessions: %v", caps1)
	}

	// Saving a different tmux_socket clears tmux_sessions and marks diagnostics needs_probe.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "cap-clear-host-renamed",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "password",
		"tmux_socket": "sockB",
	})
	mustStatus(t, r, 200, "update tmux_socket to sockB")
	caps2, _ := r.json()["capabilities"].(map[string]any)
	if ts, exists := caps2["tmux_sessions"]; exists && ts != "" {
		t.Fatalf("tmux_sessions not cleared after socket switch: %v", caps2)
	}
	if caps2["os"] != "linux" || caps2["tmux"] != store.CapInstalled {
		t.Fatalf("host-level capabilities unexpectedly dropped: %v", caps2)
	}
	diag, _ := r.json()["diagnostics"].(map[string]any)
	if diag["needs_probe"] != true {
		t.Fatalf("diagnostics.needs_probe = %v, want true after socket change", diag)
	}
}

// R3 #8 (concurrency window): When pre-check passes for "$0 / work" but "$0" is
// renamed before the PTY's own verification runs, POST /api/sessions must return
// 409 session_list_changed (NOT 201) and leave no session or open_tab behind.
func TestTmuxOpenPTYNameMismatchReturns409(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	home := t.TempDir()
	srv := h.sshServer(home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidsFile := filepath.Join(home, "all.pids")
	stateFile := filepath.Join(home, "name.txt")
	if err := os.WriteFile(stateFile, []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// First display-message '#{session_name}' (pre-check) returns "work" and flips
	// stateFile to "renamed-elsewhere" so the PTY's own name check fails.
	fakeTmux := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$$" >> %q
for a in "$@"; do
  case "$a" in
    list-sessions|ls)
      nm=$(cat %q)
      printf '$0\0371\0370\037%%s\n' "$nm"
      exit 0 ;;
    display-message)
      case "$*" in
        *'#{session_id}'*) printf '$0\n'; exit 0 ;;
        *'#{pid}'*) printf '5005 /tmp/tmux-1000/default\n'; exit 0 ;;
        *'#{session_name}'*)
          nm=$(cat %q)
          printf '%%s\n' "$nm"
          if [ "$nm" = "work" ]; then
            printf 'renamed-elsewhere\n' > %q
          fi
          exit 0 ;;
      esac ;;
    has-session|set-option) exit 0 ;;
    attach-session)
      while sleep 1; do :; done ;;
  esac
done
exit 0
`, pidsFile, stateFile, stateFile, stateFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "tmux")
	}, "PATH="+bin+":/usr/bin:/bin", "SHELL=/bin/false"))
	t.Cleanup(func() {
		srv.Close()
		killAndWaitPIDs(readPIDFiles(pidsFile), 2*time.Second)
	})

	r := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "pty-race-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$0", "listed_socket": ""},
	})
	mustStatus(t, r, 409, "PTY mismatch returns 409 instead of 201")
	if r.code() != "session_list_changed" {
		t.Fatalf("error code = %q, want session_list_changed (%s)", r.code(), r.Body)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	choose, _ := extra["choose"].(map[string]any)
	list, _ := choose["tmux_sessions"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["name"] != "renamed-elsewhere" {
		t.Fatalf("expected refreshed list with renamed-elsewhere, got %s", r.Body)
	}
	// Verify no running session or open_tab was left behind.
	r = admin.do("GET", "/api/sessions", nil)
	mustStatus(t, r, 200, "list sessions")
	var sessions []any
	if err := json.Unmarshal(r.Body, &sessions); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("expected 0 running sessions after PTY mismatch, got %d: %s", len(sessions), r.Body)
	}
	if tabs := h.kept(); len(tabs) != 0 {
		t.Fatalf("expected 0 open_tabs after PTY mismatch, got %+v", tabs)
	}
}
