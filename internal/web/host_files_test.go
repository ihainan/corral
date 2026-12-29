package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func pinTestSSHServerKey(t *testing.T, h *harness, ownerID, hostID int64, srv *testutil.SSHServer) {
	t.Helper()
	if err := h.store.PinHostKey(context.Background(), ownerID, hostID, &store.HostKey{
		KeyType:     srv.HostKey.Type(),
		KeyData:     srv.HostKey.Marshal(),
		Fingerprint: ssh.FingerprintSHA256(srv.HostKey),
	}); err != nil {
		t.Fatalf("PinHostKey: %v", err)
	}
}

func currentUserID(t *testing.T, c *client) int64 {
	t.Helper()
	me := c.do("GET", "/api/me", nil)
	mustStatus(t, me, http.StatusOK, "get me")
	return int64(me.json()["id"].(float64))
}

func TestHostFilesColdListAndMkdir(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := currentUserID(t, admin)

	root := t.TempDir()
	other := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(admin, srv.Addr.Port)
	pinTestSSHServerKey(t, h, uid, hostID, srv)

	// Confirm 0 open terminal sessions exist on this host.
	if running := h.terms.Running(uid, hostID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions, got %d", len(running))
	}

	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("k=v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, "link-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "does-not-exist"), filepath.Join(root, "broken")); err != nil {
		t.Fatal(err)
	}

	base := fmt.Sprintf("/api/hosts/%d/files", hostID)

	// 1. Default home listing without ?path=.
	r := admin.do("GET", base, nil)
	mustStatus(t, r, http.StatusOK, "cold list home")
	if got := r.json()["path"]; got != filepath.Clean(root) {
		t.Fatalf("home path = %v, want %s", got, filepath.Clean(root))
	}
	names := entryNames(r)
	for name, want := range map[string][2]any{
		"readme.md": {"file", false},
		".env":      {"file", false},
		"src":       {"dir", false},
		"link-dir":  {"dir", true},
		"broken":    {"other", true},
	} {
		m := names[name]
		if m == nil || m["type"] != want[0] || m["link"] != want[1] {
			t.Errorf("entry %s = %v, want type=%v link=%v", name, m, want[0], want[1])
		}
	}

	// Ensure no fake session entry was added to session-scoped s.files pool.
	h.srv.files.mu.Lock()
	sftpPoolLen := len(h.srv.files.m)
	h.srv.files.mu.Unlock()
	if sftpPoolLen != 0 {
		t.Fatalf("session sftpPool polluted with %d entries", sftpPoolLen)
	}

	// 2. Subdirectory listing & path validation.
	r = admin.do("GET", base+"?path="+url.QueryEscape(root+"/src/../src"), nil)
	mustStatus(t, r, http.StatusOK, "cold list subdir")
	if got := r.json()["path"]; got != filepath.Join(root, "src") {
		t.Fatalf("subdir path = %v, want %s", got, filepath.Join(root, "src"))
	}
	mustStatus(t, admin.do("GET", base+"?path=relative/dir", nil), http.StatusBadRequest, "relative path")
	if r := admin.do("GET", base+"?path="+url.QueryEscape(filepath.Join(root, "readme.md")), nil); r.Status != http.StatusBadRequest || r.code() != "not_a_folder" {
		t.Fatalf("list file: %d %s", r.Status, r.Body)
	}
	if r := admin.do("GET", base+"?path="+url.QueryEscape(filepath.Join(root, "missing")), nil); r.Status != http.StatusNotFound {
		t.Fatalf("list missing: %d %s", r.Status, r.Body)
	}

	// 3. Single-level mkdir on cold host: success, duplicate 409, invalid names 400.
	r = admin.do("POST", base+"/mkdir", map[string]any{"dir": root, "name": "workspace 新建"})
	mustStatus(t, r, http.StatusCreated, "cold mkdir")
	wantCreated := filepath.Join(root, "workspace 新建")
	if got := r.json()["path"]; got != wantCreated {
		t.Fatalf("mkdir path = %v, want %s", got, wantCreated)
	}
	if fi, err := os.Stat(wantCreated); err != nil || !fi.IsDir() {
		t.Fatalf("created dir missing: %v", err)
	}

	// Duplicate returns 409 Conflict with file_exists.
	if r := admin.do("POST", base+"/mkdir", map[string]any{"dir": root, "name": "workspace 新建"}); r.Status != http.StatusConflict || r.code() != "file_exists" {
		t.Fatalf("duplicate mkdir: status %d body %s, want 409 file_exists", r.Status, r.Body)
	}

	// Invalid names & multi-segment names rejected with 400.
	for _, bad := range []string{"", ".", "..", "a/b", "a/b/c", "x\x00y", strings.Repeat("a", 256)} {
		if r := admin.do("POST", base+"/mkdir", map[string]any{"dir": root, "name": bad}); r.Status != http.StatusBadRequest {
			t.Errorf("mkdir bad name %q: status %d, want 400", bad, r.Status)
		}
	}
	if r := admin.do("POST", base+"/mkdir", map[string]any{"dir": "relative", "name": "ok"}); r.Status != http.StatusBadRequest {
		t.Errorf("mkdir relative dir: status %d, want 400", r.Status)
	}

	// Missing parent directory returns 404 (no implicit mkdir -p).
	if r := admin.do("POST", base+"/mkdir", map[string]any{"dir": filepath.Join(root, "no-such-parent"), "name": "child"}); r.Status != http.StatusNotFound {
		t.Fatalf("mkdir under missing parent: status %d body %s, want 404", r.Status, r.Body)
	}

	// Audit entry recorded for host-scoped mkdir.
	foundAudit := false
	for _, a := range auditActions(t, h) {
		if a == "file.mkdir" {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatal("expected file.mkdir audit entry")
	}

	// Still 0 running terminal sessions after cold operations.
	if running := h.terms.Running(uid, hostID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions after cold ops, got %d", len(running))
	}
}

func TestHostFilesErrorsUntrustedInteractiveAuthAndNetguard(t *testing.T) {
	// 1. Untrusted host key & legacy interactive-auth ("ask") host return structured 409 errors.
	h := newHarness(t)
	admin := h.admin()
	uid := currentUserID(t, admin)
	root := t.TempDir()
	srv := h.sshServer(root)

	// Host with saved password but no pinned host key yet.
	untrustedID := h.hostFor(admin, srv.Addr.Port)
	r := admin.do("GET", fmt.Sprintf("/api/hosts/%d/files", untrustedID), nil)
	if r.Status != http.StatusConflict || r.code() != "host_key_untrusted" {
		t.Fatalf("untrusted host files: status %d body %s, want 409 host_key_untrusted", r.Status, r.Body)
	}
	r = admin.do("GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", untrustedID, url.QueryEscape(root)), nil)
	if r.Status != http.StatusConflict || r.code() != "host_key_untrusted" {
		t.Fatalf("untrusted host worktrees: status %d body %s, want 409 host_key_untrusted", r.Status, r.Body)
	}

	// Legacy host configured with auth=ask and 0 open sessions.
	askHost, err := h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  uid,
		Name:     "legacy-ask",
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		Username: "alice",
		Auth:     store.AuthAsk,
	})
	if err != nil {
		t.Fatalf("CreateHost ask: %v", err)
	}
	pinTestSSHServerKey(t, h, uid, askHost.ID, srv)

	r = admin.do("GET", fmt.Sprintf("/api/hosts/%d/files", askHost.ID), nil)
	if r.Status != http.StatusConflict || r.code() != "interactive_auth_required" {
		t.Fatalf("ask host files: status %d body %s, want 409 interactive_auth_required", r.Status, r.Body)
	}
	r = admin.do("POST", fmt.Sprintf("/api/hosts/%d/files/mkdir", askHost.ID), map[string]any{"dir": root, "name": "sub"})
	if r.Status != http.StatusConflict || r.code() != "interactive_auth_required" {
		t.Fatalf("ask host mkdir: status %d body %s, want 409 interactive_auth_required", r.Status, r.Body)
	}
	r = admin.do("GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", askHost.ID, url.QueryEscape(root)), nil)
	if r.Status != http.StatusConflict || r.code() != "interactive_auth_required" {
		t.Fatalf("ask host worktrees: status %d body %s, want 409 interactive_auth_required", r.Status, r.Body)
	}

	// Host with a mismatched pinned host key returns 409 host_key_changed.
	otherSrv := h.sshServer(root)
	changedID := h.hostFor(admin, srv.Addr.Port)
	pinTestSSHServerKey(t, h, uid, changedID, otherSrv)
	r = admin.do("GET", fmt.Sprintf("/api/hosts/%d/files", changedID), nil)
	if r.Status != http.StatusConflict || r.code() != "host_key_changed" {
		t.Fatalf("changed host key files: status %d body %s, want 409 host_key_changed", r.Status, r.Body)
	}

	// 2. Netguard enforcement: host outside AllowedNetworks returns 403 target_forbidden.
	hGuard := newHarness(t, func(c *config.Config) {
		c.AllowedNetworks = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	})
	gAdmin := hGuard.admin()
	gUID := currentUserID(t, gAdmin)
	gSrv := hGuard.sshServer(root)
	gHostID := hGuard.hostFor(gAdmin, gSrv.Addr.Port)
	pinTestSSHServerKey(t, hGuard, gUID, gHostID, gSrv)

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", fmt.Sprintf("/api/hosts/%d/files", gHostID), nil},
		{"POST", fmt.Sprintf("/api/hosts/%d/files/mkdir", gHostID), map[string]any{"dir": root, "name": "sub"}},
		{"GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", gHostID, url.QueryEscape(root)), nil},
	} {
		resp := gAdmin.do(tc.method, tc.path, tc.body)
		if resp.Status != http.StatusForbidden || resp.code() != "target_forbidden" {
			t.Errorf("netguard %s %s: status %d body %s, want 403 target_forbidden", tc.method, tc.path, resp.Status, resp.Body)
		}
	}
}

func TestHostFilesColdGitWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	aliceID := currentUserID(t, alice)

	home := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	repo := filepath.Join(home, "proj")
	runGit := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	runGit(home, "init", "-q", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", ".")
	runGit(repo, "commit", "-qm", "init")
	wt := filepath.Join(repo, ".claude", "worktrees", "feat-1")
	runGit(repo, "worktree", "add", "-q", "-b", "feat-1", wt)

	var execCount atomic.Int32
	baseExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "worktree list --porcelain")
	}, "GIT_CONFIG_GLOBAL=/dev/null")

	srv := h.sshServer(home)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "worktree list --porcelain") {
			execCount.Add(1)
			time.Sleep(60 * time.Millisecond)
		}
		return baseExec(cmd)
	})

	hostID := h.hostFor(alice, srv.Addr.Port)
	pinTestSSHServerKey(t, h, aliceID, hostID, srv)

	// Confirm 0 open terminal sessions on this host.
	if running := h.terms.Running(aliceID, hostID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions, got %d", len(running))
	}

	endpoint := fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", hostID, url.QueryEscape(repo))

	// Unauthenticated -> 401; Bob -> 404; invalid relative dir -> 400.
	anon := &client{h: h}
	mustStatus(t, anon.do("GET", endpoint, nil), http.StatusUnauthorized, "anon worktrees")
	mustStatus(t, bob.do("GET", endpoint, nil), http.StatusNotFound, "bob worktrees")
	mustStatus(t, alice.do("GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=relative/path", hostID), nil), http.StatusBadRequest, "bad dir")

	// Concurrent cold requests coalesce both the SSH dial and the git worktree command.
	var wg sync.WaitGroup
	errs := make(chan string, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := alice.do("GET", endpoint, nil)
			if r.Status != http.StatusOK {
				errs <- fmt.Sprintf("status %d: %s", r.Status, r.Body)
				return
			}
			j := r.json()
			if j["repo"] != true || j["main_path"] != repo {
				errs <- fmt.Sprintf("unexpected payload: %s", r.Body)
				return
			}
			wts, _ := j["worktrees"].([]any)
			if len(wts) != 2 {
				errs <- fmt.Sprintf("expected 2 worktrees, got %d: %s", len(wts), r.Body)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	if n := execCount.Load(); n != 1 {
		t.Fatalf("concurrent cold worktree calls ran %d times on host, want 1", n)
	}
}

func TestHostFilesCSRFDisabledUserAndCleanupUnderRace(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	aliceID := currentUserID(t, alice)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(alice, srv.Addr.Port)
	pinTestSSHServerKey(t, h, aliceID, hostID, srv)

	// 1. CSRF checks: POST without Origin or with cross-site Origin is refused; GET with cross-site Origin is refused.
	doRaw := func(c *client, method, path, origin string, body any) int {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, h.ts.URL+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: c.cookie})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		return res.StatusCode
	}
	filesPath := fmt.Sprintf("/api/hosts/%d/files", hostID)
	mkdirPath := fmt.Sprintf("/api/hosts/%d/files/mkdir", hostID)
	wtPath := fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", hostID, url.QueryEscape(root))

	if st := doRaw(alice, "POST", mkdirPath, "", map[string]any{"dir": root, "name": "csrf1"}); st != http.StatusForbidden {
		t.Fatalf("POST mkdir without Origin: %d, want 403", st)
	}
	if st := doRaw(alice, "POST", mkdirPath, "https://evil.example", map[string]any{"dir": root, "name": "csrf2"}); st != http.StatusForbidden {
		t.Fatalf("POST mkdir cross-origin: %d, want 403", st)
	}
	if st := doRaw(alice, "GET", filesPath, "https://evil.example", nil); st != http.StatusForbidden {
		t.Fatalf("GET files cross-origin: %d, want 403", st)
	}
	if st := doRaw(alice, "GET", wtPath, "https://evil.example", nil); st != http.StatusForbidden {
		t.Fatalf("GET worktrees cross-origin: %d, want 403", st)
	}

	// 2. Cross-user isolation (Bob -> 404 on all three endpoints).
	mustStatus(t, bob.do("GET", filesPath, nil), http.StatusNotFound, "bob files")
	mustStatus(t, bob.do("POST", mkdirPath, map[string]any{"dir": root, "name": "nope"}), http.StatusNotFound, "bob mkdir")
	mustStatus(t, bob.do("GET", wtPath, nil), http.StatusNotFound, "bob worktrees")

	// 3. Concurrent cold SFTP requests warm the pooled host connection cleanly.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := alice.do("GET", filesPath, nil)
			if r.Status != http.StatusOK {
				t.Errorf("concurrent host files list: %d %s", r.Status, r.Body)
			}
		}()
	}
	wg.Wait()

	// Pooled connection exists in forwarder for (aliceID, hostID).
	key := [2]int64{aliceID, hostID}
	h.srv.fwd.mu.Lock()
	pooledBefore := h.srv.fwd.conns[key]
	h.srv.fwd.mu.Unlock()
	if pooledBefore == nil {
		t.Fatal("expected pooled host SSH connection after cold listing")
	}

	// 4. Editing host connection settings tears down the old pooled connection.
	r := alice.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, http.StatusOK, "update host password")

	h.srv.fwd.mu.Lock()
	pooledAfterEdit := h.srv.fwd.conns[key]
	h.srv.fwd.mu.Unlock()
	if pooledAfterEdit != nil {
		t.Fatal("pooled host SSH connection survived connection-changing host edit")
	}

	// Re-warm pooled connection after edit.
	mustStatus(t, alice.do("GET", filesPath, nil), http.StatusOK, "list after edit")
	h.srv.fwd.mu.Lock()
	pooledRewarm := h.srv.fwd.conns[key]
	h.srv.fwd.mu.Unlock()
	if pooledRewarm == nil || pooledRewarm == pooledBefore {
		t.Fatal("expected fresh pooled connection after edit")
	}

	// 5. Deleting the host closes the pooled connection and subsequent requests get 404.
	mustStatus(t, alice.do("DELETE", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{}), http.StatusOK, "delete host")
	h.srv.fwd.mu.Lock()
	pooledAfterDelete := h.srv.fwd.conns[key]
	h.srv.fwd.mu.Unlock()
	if pooledAfterDelete != nil {
		t.Fatal("pooled host SSH connection survived host deletion")
	}
	mustStatus(t, alice.do("GET", filesPath, nil), http.StatusNotFound, "list deleted host")
	mustStatus(t, alice.do("POST", mkdirPath, map[string]any{"dir": root, "name": "after-del"}), http.StatusNotFound, "mkdir deleted host")
	mustStatus(t, alice.do("GET", wtPath, nil), http.StatusNotFound, "worktrees deleted host")

	// 6. Disabling a user closes their pooled connection and rejects further calls with 401.
	host2ID := h.hostFor(alice, srv.Addr.Port)
	pinTestSSHServerKey(t, h, aliceID, host2ID, srv)
	mustStatus(t, alice.do("GET", fmt.Sprintf("/api/hosts/%d/files", host2ID), nil), http.StatusOK, "list host2")

	mustStatus(t, admin.do("PUT", fmt.Sprintf("/api/admin/users/%d", aliceID), map[string]any{"disabled": true}), http.StatusOK, "disable alice")

	h.srv.fwd.mu.Lock()
	pooledAfterDisable := h.srv.fwd.conns[[2]int64{aliceID, host2ID}]
	h.srv.fwd.mu.Unlock()
	if pooledAfterDisable != nil {
		t.Fatal("pooled host SSH connection survived user disable")
	}
	mustStatus(t, alice.do("GET", fmt.Sprintf("/api/hosts/%d/files", host2ID), nil), http.StatusUnauthorized, "disabled user files")
	mustStatus(t, alice.do("POST", fmt.Sprintf("/api/hosts/%d/files/mkdir", host2ID), map[string]any{"dir": root, "name": "x"}), http.StatusUnauthorized, "disabled user mkdir")
	mustStatus(t, alice.do("GET", fmt.Sprintf("/api/hosts/%d/git/worktrees?dir=%s", host2ID, url.QueryEscape(root)), nil), http.StatusUnauthorized, "disabled user worktrees")

	// Per-host SFTP limiter should have 0 leaked entries.
	h.srv.hostSFTPs.mu.Lock()
	leakedSlots := len(h.srv.hostSFTPs.active)
	h.srv.hostSFTPs.mu.Unlock()
	if leakedSlots != 0 {
		t.Fatalf("hostSFTPLimiter leaked %d entries", leakedSlots)
	}
}

func TestHostFilesBorrowsRunningSessionAndPermissionDenied(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := currentUserID(t, admin)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(admin, srv.Addr.Port)

	// Open a running terminal session (which also pins the host key).
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, http.StatusCreated, "open session")

	// Host-scoped files list & mkdir borrow the running terminal session's SSH
	// connection instead of opening a separate pooled connection in fwd.conns.
	filesPath := fmt.Sprintf("/api/hosts/%d/files", hostID)
	mustStatus(t, admin.do("GET", filesPath, nil), http.StatusOK, "list via borrowed session")
	mustStatus(t, admin.do("POST", filesPath+"/mkdir", map[string]any{"dir": root, "name": "borrowed-dir"}), http.StatusCreated, "mkdir via borrowed session")

	h.srv.fwd.mu.Lock()
	pooled := h.srv.fwd.conns[[2]int64{uid, hostID}]
	h.srv.fwd.mu.Unlock()
	if pooled != nil {
		t.Fatal("expected host-scoped SFTP to borrow running session instead of dialing a pooled connection")
	}

	// Permission denied on mkdir returns 403 permission_denied (when not root).
	if os.Geteuid() != 0 {
		roDir := filepath.Join(root, "readonly")
		if err := os.Mkdir(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		if r := admin.do("POST", filesPath+"/mkdir", map[string]any{"dir": roDir, "name": "blocked"}); r.Status != http.StatusForbidden || r.code() != "permission_denied" {
			t.Fatalf("mkdir in readonly dir: status %d body %s, want 403 permission_denied", r.Status, r.Body)
		}
	}

	// Verify per-host SFTP concurrency cap (maxHostSFTPOps = 4) enforces limit cleanly.
	key := [2]int64{uid, hostID}
	releases := make([]func(), 0, maxHostSFTPOps)
	for i := range maxHostSFTPOps {
		rel, ok := h.srv.hostSFTPs.acquire(key)
		if !ok {
			t.Fatalf("acquire slot %d failed unexpectedly", i)
		}
		releases = append(releases, rel)
	}
	if _, ok := h.srv.hostSFTPs.acquire(key); ok {
		t.Fatal("acquire succeeded past maxHostSFTPOps")
	}
	if r := admin.do("GET", filesPath, nil); r.Status != http.StatusTooManyRequests || r.code() != "busy" {
		t.Fatalf("over concurrency cap: status %d body %s, want 429 busy", r.Status, r.Body)
	}
	for _, rel := range releases {
		rel()
		rel() // idempotent
	}
	h.srv.hostSFTPs.mu.Lock()
	remaining := len(h.srv.hostSFTPs.active)
	h.srv.hostSFTPs.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("hostSFTPLimiter left %d entries after release", remaining)
	}
}
