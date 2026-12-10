package web

import (
	"fmt"
	"net/http"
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

	"github.com/ihainan/corral/internal/testutil"
)

func TestParseWorktreePorcelainZ(t *testing.T) {
	raw := strings.Join([]string{
		"worktree /home/alice/my repo",
		"HEAD 0123456789abcdef0123456789abcdef01234567",
		"branch refs/heads/main",
		"",
		"worktree /home/alice/my repo/.claude/worktrees/login-limit",
		"HEAD fedcba9876543210fedcba9876543210fedcba98",
		"branch refs/heads/feat/login-limit",
		"locked",
		"",
		"worktree /home/alice/wt with\nnewline",
		"HEAD 1111111222222233333334444444555555566666",
		"detached",
		"locked agent exited while holding lock",
		"",
		"worktree /home/alice/gone-wt",
		"HEAD aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee",
		"branch refs/heads/old",
		"prunable gitdir file points to non-existent location",
		"",
		"",
	}, "\x00")

	entries, skipped := parseWorktreePorcelainZ([]byte(raw))
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	if len(entries) != 4 {
		t.Fatalf("len(entries) = %d, want 4: %+v", len(entries), entries)
	}
	if !entries[0].Main || entries[0].Path != "/home/alice/my repo" || entries[0].Head != "0123456" || entries[0].Branch != "main" || entries[0].Detached || entries[0].Locked || entries[0].Prunable {
		t.Fatalf("entry[0] = %+v", entries[0])
	}
	if entries[1].Main || entries[1].Branch != "feat/login-limit" || !entries[1].Locked || entries[1].LockReason != "" {
		t.Fatalf("entry[1] = %+v", entries[1])
	}
	if entries[2].Main || entries[2].Path != "/home/alice/wt with\nnewline" || entries[2].Head != "1111111" || !entries[2].Detached || entries[2].Branch != "" || !entries[2].Locked || entries[2].LockReason != "agent exited while holding lock" {
		t.Fatalf("entry[2] = %+v", entries[2])
	}
	if entries[3].Main || !entries[3].Prunable || entries[3].PrunableReason != "gitdir file points to non-existent location" {
		t.Fatalf("entry[3] = %+v", entries[3])
	}

	// Bare main repository with one linked worktree.
	bareRaw := strings.Join([]string{
		"worktree /srv/acme.git",
		"bare",
		"",
		"worktree /srv/acme-wt",
		"HEAD 0000000000000000000000000000000000000000",
		"branch refs/heads/main",
		"",
		"",
	}, "\x00")
	bareEntries, bareSkipped := parseWorktreePorcelainZ([]byte(bareRaw))
	if bareSkipped != 0 || len(bareEntries) != 2 {
		t.Fatalf("bare: entries=%+v skipped=%d", bareEntries, bareSkipped)
	}
	if !bareEntries[0].Main || !bareEntries[0].Bare || bareEntries[0].Head != "" {
		t.Fatalf("bare[0] = %+v", bareEntries[0])
	}
	if bareEntries[1].Main || bareEntries[1].Head != "" || bareEntries[1].Branch != "main" {
		t.Fatalf("unborn[1] = %+v", bareEntries[1])
	}
}

func TestParseWorktreePorcelainLine(t *testing.T) {
	raw := strings.Join([]string{
		"worktree /home/alice/my repo",
		"HEAD 0123456789abcdef0123456789abcdef01234567",
		"branch refs/heads/main",
		"",
		// Simulated path with a single embedded newline in plain porcelain output.
		"worktree /home/alice/bad",
		"second-line",
		"HEAD 1111111222222233333334444444555555566666",
		"branch refs/heads/broken1",
		"",
		// Simulated path with double newline (splits into incomplete stanza + orphan tail).
		"worktree /home/alice/bad-double",
		"",
		"tail-of-path",
		"HEAD 2222222333333344444445555555666666677777",
		"branch refs/heads/broken2",
		"",
		"worktree /home/alice/wt-locked",
		"HEAD fedcba9876543210fedcba9876543210fedcba98",
		"detached",
		`locked "reason with spaces"`,
		"",
		"worktree /home/alice/wt-prunable",
		"HEAD aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee",
		"branch refs/heads/old",
		"prunable",
		"",
	}, "\n")

	entries, skipped := parseWorktreePorcelainLine(raw)
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2 (entries=%+v)", skipped, entries)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3: %+v", len(entries), entries)
	}
	if !entries[0].Main || entries[0].Path != "/home/alice/my repo" || entries[0].Branch != "main" {
		t.Fatalf("entry[0] = %+v", entries[0])
	}
	if entries[1].Main || !entries[1].Detached || entries[1].Head != "fedcba9" || !entries[1].Locked || entries[1].LockReason != "reason with spaces" {
		t.Fatalf("entry[1] = %+v", entries[1])
	}
	if entries[2].Main || !entries[2].Prunable || entries[2].PrunableReason != "" {
		t.Fatalf("entry[2] = %+v", entries[2])
	}
}

func TestParseGitWorktreesEnvelope(t *testing.T) {
	for _, reason := range []string{"nodir", "nogit", "oldgit", "norepo", "timeout"} {
		res := parseGitWorktrees([]byte("E " + reason + "\n"))
		if res.Repo || res.Reason != reason {
			t.Errorf("E %s: got %+v", reason, res)
		}
	}

	zOut := "FMT z\x00CUR /home/alice/repo/.claude/worktrees/a\x00DATA\x00" +
		"worktree /home/alice/repo\x00HEAD 0123456789abcdef0123456789abcdef01234567\x00branch refs/heads/main\x00\x00" +
		"worktree /home/alice/repo/.claude/worktrees/a\x00HEAD fedcba9876543210fedcba9876543210fedcba98\x00branch refs/heads/a\x00\x00" +
		"RC 0\x00"
	res := parseGitWorktrees([]byte(zOut))
	if !res.Repo || res.MainPath != "/home/alice/repo" || res.CurrentPath != "/home/alice/repo/.claude/worktrees/a" || len(res.Worktrees) != 2 {
		t.Fatalf("z envelope: %+v", res)
	}

	lineOut := "FMT line\nCUR /srv/bare.git\nDATA\n" +
		"worktree /srv/bare.git\nbare\n\n" +
		"worktree /srv/wt1\nHEAD 0123456789abcdef0123456789abcdef01234567\nbranch refs/heads/main\n\n" +
		"\nRC 0\n"
	res = parseGitWorktrees([]byte(lineOut))
	if !res.Repo || res.MainPath != "" || res.CurrentPath != "/srv/bare.git" || len(res.Worktrees) != 2 || !res.Worktrees[0].Bare {
		t.Fatalf("line bare envelope: %+v", res)
	}

	// Timeout RC reported after DATA.
	if res := parseGitWorktrees([]byte("FMT z\x00CUR /a\x00DATA\x00RC 124\x00")); res.Repo || res.Reason != "timeout" {
		t.Fatalf("timeout rc: %+v", res)
	}
	if res := parseGitWorktrees([]byte("FMT line\nCUR /a\nDATA\n\nRC 143\n")); res.Repo || res.Reason != "timeout" {
		t.Fatalf("line timeout rc: %+v", res)
	}
}

func TestGitWorktreesAndGitInfoCommandRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	// Resolve symlinks on TempDir (e.g. /var -> /private/var) so paths match pwd -P.
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	run := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	repo := filepath.Join(root, "acme api")
	run(root, "init", "-q", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", ".")
	run(repo, "commit", "-qm", "init")

	wt1 := filepath.Join(repo, ".claude", "worktrees", "login-limit")
	run(repo, "worktree", "add", "-q", "-b", "worktree-login-limit", wt1)

	wtLocked := filepath.Join(root, "wt locked")
	run(repo, "worktree", "add", "-q", "--detach", wtLocked)
	run(repo, "worktree", "lock", "--reason", "agent left behind", wtLocked)

	wtGone := filepath.Join(root, "wt-gone")
	run(repo, "worktree", "add", "-q", "-b", "gone-branch", wtGone)
	if err := os.RemoveAll(wtGone); err != nil {
		t.Fatal(err)
	}

	// 1. gitInfoCommand on main checkout vs linked worktree.
	outMain, err := exec.Command("sh", "-c", gitInfoCommand(repo)).Output()
	if err != nil {
		t.Fatalf("gitInfoCommand main: %v", err)
	}
	gMain := parseGitInfo(string(outMain))
	if !gMain.Repo || gMain.Worktree || gMain.WorktreeMain != "" || gMain.WorktreeCount != 0 {
		t.Fatalf("main gitInfo = %+v", gMain)
	}

	outWT, err := exec.Command("sh", "-c", gitInfoCommand(wt1)).Output()
	if err != nil {
		t.Fatalf("gitInfoCommand wt1: %v", err)
	}
	gWT := parseGitInfo(string(outWT))
	if !gWT.Repo || !gWT.Worktree || gWT.WorktreeMain != repo || gWT.WorktreeCount != 4 {
		t.Fatalf("wt1 gitInfo = %+v, want Worktree=true WorktreeMain=%q WorktreeCount=4", gWT, repo)
	}

	// 2. gitWorktreesCommand from wt1 lists all 4 entries and identifies CurrentPath & MainPath.
	outList, err := exec.Command("sh", "-c", gitWorktreesCommand(wt1)).Output()
	if err != nil {
		t.Fatalf("gitWorktreesCommand: %v", err)
	}
	wl := parseGitWorktrees(outList)
	if !wl.Repo || wl.MainPath != repo || wl.CurrentPath != wt1 || len(wl.Worktrees) != 4 {
		t.Fatalf("worktree list = %+v", wl)
	}
	byPath := map[string]gitWorktreeEntry{}
	for _, e := range wl.Worktrees {
		byPath[e.Path] = e
	}
	if e := byPath[repo]; !e.Main || e.Branch != "main" {
		t.Errorf("main entry: %+v", e)
	}
	if e := byPath[wt1]; e.Main || e.Branch != "worktree-login-limit" || e.Locked || e.Prunable {
		t.Errorf("wt1 entry: %+v", e)
	}
	if e := byPath[wtLocked]; e.Main || !e.Detached || e.Head == "" || !e.Locked || e.LockReason != "agent left behind" {
		t.Errorf("wtLocked entry: %+v", e)
	}
	if e := byPath[wtGone]; e.Main || !e.Prunable {
		t.Errorf("wtGone entry: %+v", e)
	}

	// Non-repo and missing directory.
	plain := filepath.Join(root, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-c", gitWorktreesCommand(plain)).Output(); err != nil {
		t.Fatal(err)
	} else if r := parseGitWorktrees(out); r.Repo || r.Reason != "norepo" {
		t.Fatalf("plain: %+v", r)
	}
	if out, err := exec.Command("sh", "-c", gitWorktreesCommand(filepath.Join(root, "missing"))).Output(); err != nil {
		t.Fatal(err)
	} else if r := parseGitWorktrees(out); r.Repo || r.Reason != "nodir" {
		t.Fatalf("missing: %+v", r)
	}
}

func TestAPIGitWorktreesPermissionsAndSingleflight(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")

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
	wt := filepath.Join(repo, ".claude", "worktrees", "wt1")
	runGit(repo, "worktree", "add", "-q", "-b", "wt1", wt)

	var execCount atomic.Int32
	baseExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "worktree list --porcelain")
	}, "GIT_CONFIG_GLOBAL=/dev/null")

	srv := h.sshServer(home)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "worktree list --porcelain") {
			execCount.Add(1)
			time.Sleep(80 * time.Millisecond)
		}
		return baseExec(cmd)
	})

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "create host")
	r = alice.do("POST", "/api/sessions", map[string]any{"host_id": r.json()["id"]})
	mustStatus(t, r, 201, "open session")
	sessID := r.json()["id"].(string)

	endpoint := fmt.Sprintf("/api/sessions/%s/git/worktrees?dir=%s", sessID, url.QueryEscape(repo))

	// Unauthenticated user is rejected with 401.
	anon := &client{h: h}
	mustStatus(t, anon.do("GET", endpoint, nil), http.StatusUnauthorized, "anon denied")

	// Another user (bob) cannot access alice's session.
	mustStatus(t, bob.do("GET", endpoint, nil), http.StatusNotFound, "bob denied")

	// Invalid relative dir is rejected with 400.
	mustStatus(t, alice.do("GET", fmt.Sprintf("/api/sessions/%s/git/worktrees?dir=relative/path", sessID), nil), http.StatusBadRequest, "bad dir")

	// Concurrent requests for the same (host, dir) run on the host only once.
	var wg sync.WaitGroup
	errs := make(chan string, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := alice.do("GET", endpoint, nil)
			if resp.Status != http.StatusOK {
				errs <- fmt.Sprintf("status %d: %s", resp.Status, resp.Body)
				return
			}
			j := resp.json()
			if j["repo"] != true || j["main_path"] != repo {
				errs <- fmt.Sprintf("unexpected payload: %s", resp.Body)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	if n := execCount.Load(); n != 1 {
		t.Fatalf("concurrent calls ran %d times on host, want 1", n)
	}

	// Cached immediately afterwards: still 1 host call.
	r = alice.do("GET", endpoint, nil)
	mustStatus(t, r, 200, "cached call")
	if n := execCount.Load(); n != 1 {
		t.Fatalf("cached call ran %d times on host, want 1", n)
	}
}

func TestAgentSessionsSearchMultipleDirs(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "test-proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLog := func(sid, cwd, text string) {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":%q}}`+"\n", cwd, text)
		if err := os.WriteFile(filepath.Join(projDir, sid+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const (
		sidMain  = "11111111-1111-1111-1111-111111111111"
		sidWT    = "22222222-2222-2222-2222-222222222222"
		sidOther = "33333333-3333-3333-3333-333333333333"
	)
	writeLog(sidMain, "/home/alice/acme", "main task")
	writeLog(sidWT, "/home/alice/acme/.claude/worktrees/feat", "wt task")
	writeLog(sidOther, "/home/alice/other", "other task")

	run := func(dirArg string) []agentOldSession {
		t.Helper()
		cmd := exec.Command("sh", "-c", agentSessionsSearchCommand("", "claude", dirArg))
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return parseAgentSessions(out)
	}

	// Single dir returns only main.
	one := run("/home/alice/acme")
	if len(one) != 1 || one[0].ID != sidMain {
		t.Fatalf("single dir = %+v", one)
	}

	// Multiple newline-separated dirs return both main and worktree, excluding other.
	multi := run("/home/alice/acme\n/home/alice/acme/.claude/worktrees/feat")
	if len(multi) != 2 {
		t.Fatalf("multi dir = %+v, want 2", multi)
	}
	ids := map[string]bool{multi[0].ID: true, multi[1].ID: true}
	if !ids[sidMain] || !ids[sidWT] || ids[sidOther] {
		t.Fatalf("multi dir ids = %+v", ids)
	}
}
