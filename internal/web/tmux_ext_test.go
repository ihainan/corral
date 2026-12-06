package web

import (
	"context"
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
		"/" + strings.Repeat("a", 255),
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
		strings.Repeat("a", 65),
		"/" + strings.Repeat("a", 256),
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
		"auth":        "ask",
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
		"auth":     "ask",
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
		"auth":        "ask",
		"tmux_socket": "/tmp/corral-custom.sock",
	})
	mustStatus(t, r, 200, "update to -S path")
	if r.json()["tmux_socket"] != "/tmp/corral-custom.sock" {
		t.Fatalf("tmux_socket = %v, want /tmp/corral-custom.sock", r.json()["tmux_socket"])
	}

	// Verify hostConfig distinguishes default vs custom socket while keeping
	// default format unchanged for existing open_tabs forward compatibility.
	defaultH := &store.Host{ConnVersion: 1, Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "ask"}
	customH := &store.Host{ConnVersion: 1, Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "ask", TmuxSocket: "/tmp/corral-custom.sock"}
	if hostConfig(defaultH) != "1|127.0.0.1|22|alice|ask|0" {
		t.Fatalf("default hostConfig changed: %q", hostConfig(defaultH))
	}
	if hostConfig(defaultH) == hostConfig(customH) {
		t.Fatalf("custom socket must produce distinct hostConfig")
	}

	// Clearing tmux_socket to "" resets to default.
	r = admin.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name":        "box-def",
		"address":     "127.0.0.1",
		"port":        22,
		"username":    "alice",
		"auth":        "ask",
		"tmux_socket": "",
	})
	mustStatus(t, r, 200, "clear tmux_socket")
	if v, ok := r.json()["tmux_socket"]; ok && v != "" {
		t.Fatalf("expected cleared tmux_socket, got %v", v)
	}

	// Injection payloads must be rejected with 422 field=tmux_socket.
	for _, bad := range []string{"-f", "..", "a;id", "$(whoami)", "foo\nbar", "/tmp/bad\npath", "/tmp/bad\x1bpath", "has space"} {
		r := admin.do("POST", "/api/hosts", map[string]any{
			"name":        "bad-host",
			"address":     "127.0.0.1",
			"port":        22,
			"username":    "alice",
			"auth":        "ask",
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
