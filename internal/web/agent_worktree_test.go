package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/sshx"
	"golang.org/x/crypto/ssh"
)

func TestParseAgentWorktreeBatch(t *testing.T) {
	// Linked worktree (standard /.git), bare-repo linked worktree, main checkout,
	// non-repo, missing dir, and per-dir timeout in a single batch.
	raw := "WTBATCH1\x00" +
		"D\x000\x00wt\x00/home/alice/wt-feat\x00/home/alice/acme/.git\x00feat/auth\x00E\x00" +
		"D\x001\x00wt\x00/srv/bare-wt\x00/srv/acme.git\x00\x00E\x00" +
		"D\x002\x00main\x00/home/alice/acme\x00\x00\x00E\x00" +
		"D\x003\x00norepo\x00\x00\x00\x00E\x00" +
		"D\x004\x00nodir\x00\x00\x00\x00E\x00" +
		"D\x005\x00timeout\x00\x00\x00\x00E\x00" +
		"DONE\x00"

	got, gerr, ok := parseAgentWorktreeBatch([]byte(raw), 6)
	if !ok || gerr != "" {
		t.Fatalf("parse failed: ok=%v gerr=%q", ok, gerr)
	}
	if len(got) != 6 {
		t.Fatalf("len(got) = %d, want 6: %+v", len(got), got)
	}
	if r := got[0]; !r.Repo || !r.Worktree || r.Path != "/home/alice/wt-feat" || r.Main != "/home/alice/acme" || r.Branch != "feat/auth" || r.Reason != "" {
		t.Errorf("idx 0 (linked wt) = %+v", r)
	}
	if r := got[1]; !r.Repo || !r.Worktree || r.Path != "/srv/bare-wt" || r.Main != "" || r.Branch != "" {
		t.Errorf("idx 1 (bare-backed wt) = %+v", r)
	}
	if r := got[2]; !r.Repo || r.Worktree || r.Path != "/home/alice/acme" || r.Main != "" {
		t.Errorf("idx 2 (main checkout) = %+v", r)
	}
	if r := got[3]; r.Repo || r.Worktree || r.Reason != "norepo" {
		t.Errorf("idx 3 (norepo) = %+v", r)
	}
	if r := got[4]; r.Repo || r.Worktree || r.Reason != "nodir" {
		t.Errorf("idx 4 (nodir) = %+v", r)
	}
	if r := got[5]; r.Repo || r.Worktree || r.Reason != "timeout" {
		t.Errorf("idx 5 (timeout) = %+v", r)
	}

	// Global errors: nogit, oldgit, timeout.
	for _, reason := range []string{"nogit", "oldgit", "timeout"} {
		res, ge, ok := parseAgentWorktreeBatch([]byte("WTBATCH1\x00G\x00"+reason+"\x00"), 3)
		if !ok || ge != reason || len(res) != 0 {
			t.Errorf("global %s: ok=%v ge=%q res=%+v", reason, ok, ge, res)
		}
	}

	// Banner noise before WTBATCH1 header is ignored cleanly.
	withBanner := "welcome to host\nWTBATCH1\x00D\x000\x00wt\x00/a/wt\x00/a/main/.git\x00main\x00E\x00DONE\x00"
	got, gerr, ok = parseAgentWorktreeBatch([]byte(withBanner), 1)
	if !ok || gerr != "" || !got[0].Worktree || got[0].Main != "/a/main" {
		t.Errorf("with banner: ok=%v gerr=%q got=%+v", ok, gerr, got)
	}

	// Truncation mid-record preserves earlier complete records and drops the truncated one.
	truncated := "WTBATCH1\x00" +
		"D\x000\x00wt\x00/home/alice/wt-1\x00/home/alice/repo/.git\x00b1\x00E\x00" +
		"D\x001\x00wt\x00/home/alice/wt-2\x00/home/alice/repo/.git\x00b2" // cut before \0E\0
	got, gerr, ok = parseAgentWorktreeBatch([]byte(truncated), 2)
	if !ok || gerr != "" {
		t.Fatalf("truncated partial: ok=%v gerr=%q", ok, gerr)
	}
	if !got[0].Worktree || got[0].Path != "/home/alice/wt-1" {
		t.Errorf("truncated partial idx 0 = %+v", got[0])
	}
	if _, has1 := got[1]; has1 {
		t.Errorf("truncated idx 1 should be omitted, got %+v", got[1])
	}

	// Truncation before header or right after header fails cleanly.
	for _, bad := range []string{"", "WTBAT", "WTBATCH1\x00", "WTBATCH1\x00D\x000\x00wt\x00/a"} {
		res, ge, ok := parseAgentWorktreeBatch([]byte(bad), 1)
		if ok || ge != "" || len(res) != 0 {
			t.Errorf("bad/truncated %q: ok=%v ge=%q res=%+v", bad, ok, ge, res)
		}
	}
}

func TestAgentWorktreeBatchCommandRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_CONFIG_GLOBAL=/dev/null",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	// Standard repo with main checkout, linked worktree (root + subdir), detached worktree,
	// non-repo dir, missing dir, and ~-prefixed path.
	mainRepo := filepath.Join(root, `my "acme" repo`)
	runGit(root, "init", "-q", "-b", "main", mainRepo)
	if err := os.WriteFile(filepath.Join(mainRepo, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainSub := filepath.Join(mainRepo, "internal", "sub")
	if err := os.MkdirAll(mainSub, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", ".")
	runGit(mainRepo, "commit", "-qm", "init")

	wtDir := filepath.Join(root, "herdr-wt-1")
	runGit(mainRepo, "worktree", "add", "-q", "-b", "feat/side", wtDir)
	wtSub := filepath.Join(wtDir, "pkg", "nested")
	if err := os.MkdirAll(wtSub, 0o755); err != nil {
		t.Fatal(err)
	}

	wtDetached := filepath.Join(root, "wt-detached")
	runGit(mainRepo, "worktree", "add", "-q", "--detach", wtDetached)

	// Bare repo + linked worktree.
	bareRepo := filepath.Join(root, "bare.git")
	runGit(root, "clone", "-q", "--bare", mainRepo, bareRepo)
	bareWt := filepath.Join(root, "bare-wt")
	runGit(bareRepo, "worktree", "add", "-q", "-b", "bare-branch", bareWt)

	// Plain non-repo directory & non-existent directory.
	plainDir := filepath.Join(root, "plain")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(root, "does-not-exist")

	// Home-relative worktree path using a synthetic HOME=root.
	tildeWt := "~/herdr-wt-1/pkg/nested"

	dirs := []string{mainRepo, mainSub, wtDir, wtSub, wtDetached, bareWt, plainDir, missingDir, tildeWt}
	cmdStr := agentWorktreeBatchCommand(dirs)
	// Directories must be passed as positional arguments, never interpolated into the script body.
	if strings.Contains(agentWorktreeBatchScript, "herdr-wt-1") {
		t.Fatal("script template must remain static")
	}

	// Run under both sh and bash (when available) to verify POSIX compatibility.
	shells := []string{"sh"}
	if bash, err := exec.LookPath("bash"); err == nil {
		shells = append(shells, bash)
	}
	if dash, err := exec.LookPath("dash"); err == nil {
		shells = append(shells, dash)
	}
	for _, shell := range shells {
		c := exec.Command(shell, "-c", cmdStr)
		c.Env = append(os.Environ(), "HOME="+root, "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s exec failed: %v", shell, err)
		}
		got, gerr, ok := parseAgentWorktreeBatch(out, len(dirs))
		if !ok || gerr != "" {
			t.Fatalf("%s parse failed: ok=%v gerr=%q out=%q", shell, ok, gerr, string(out))
		}
		if r := got[0]; !r.Repo || r.Worktree || r.Path != mainRepo {
			t.Errorf("%s [0] mainRepo = %+v", shell, r)
		}
		if r := got[1]; !r.Repo || r.Worktree || r.Path != mainRepo {
			t.Errorf("%s [1] mainSub = %+v", shell, r)
		}
		if r := got[2]; !r.Repo || !r.Worktree || r.Path != wtDir || r.Main != mainRepo || r.Branch != "feat/side" {
			t.Errorf("%s [2] wtDir = %+v", shell, r)
		}
		if r := got[3]; !r.Repo || !r.Worktree || r.Path != wtDir || r.Main != mainRepo || r.Branch != "feat/side" {
			t.Errorf("%s [3] wtSub = %+v", shell, r)
		}
		if r := got[4]; !r.Repo || !r.Worktree || r.Path != wtDetached || r.Main != mainRepo || r.Branch != "" {
			t.Errorf("%s [4] wtDetached = %+v", shell, r)
		}
		if r := got[5]; !r.Repo || !r.Worktree || r.Path != bareWt || r.Main != "" || r.Branch != "bare-branch" {
			t.Errorf("%s [5] bareWt = %+v", shell, r)
		}
		if r := got[6]; r.Repo || r.Worktree || r.Reason != "norepo" {
			t.Errorf("%s [6] plainDir = %+v", shell, r)
		}
		if r := got[7]; r.Repo || r.Worktree || r.Reason != "nodir" {
			t.Errorf("%s [7] missingDir = %+v", shell, r)
		}
		if r := got[8]; !r.Repo || !r.Worktree || r.Path != wtDir || r.Main != mainRepo || r.Branch != "feat/side" {
			t.Errorf("%s [8] tildeWt = %+v", shell, r)
		}
	}
}

func formatBatchOutput(records ...string) []byte {
	return []byte("WTBATCH1\x00" + strings.Join(records, "") + "DONE\x00")
}

func wtRec(idx int, top, common, branch string) string {
	return fmt.Sprintf("D\x00%d\x00wt\x00%s\x00%s\x00%s\x00E\x00", idx, top, common, branch)
}

func mainRec(idx int, top string) string {
	return fmt.Sprintf("D\x00%d\x00main\x00%s\x00\x00\x00E\x00", idx, top)
}

func errRec(idx int, reason string) string {
	return fmt.Sprintf("D\x00%d\x00%s\x00\x00\x00\x00E\x00", idx, reason)
}

func TestAgentWorktreeCacheBatchingAndCaching(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	var batches [][]string
	poked := make(chan struct{}, 8)

	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 64,
		batchMax:   32,
		nowFn:      func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			mu.Lock()
			batches = append(batches, append([]string(nil), dirs...))
			mu.Unlock()
			var recs []string
			for i, d := range dirs {
				if strings.HasPrefix(d, "/wt/") {
					recs = append(recs, wtRec(i, d, "/main/repo/.git", "branch-"+filepath.Base(d)))
				} else {
					recs = append(recs, mainRec(i, d))
				}
			}
			return formatBatchOutput(recs...), nil
		},
	}
	defer cache.shutdown()

	// Multiple new directories on one host are batched into a single SSH exec.
	cache.observeDirs(1, 10, nil, []string{"/wt/a/", "/wt/a", "/main/repo", "/wt/b/sub"}, "s1", func() {
		poked <- struct{}{}
	})
	select {
	case <-poked:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worktree poke")
	}

	mu.Lock()
	if len(batches) != 1 {
		t.Fatalf("expected 1 batched exec, got %d: %v", len(batches), batches)
	}
	if len(batches[0]) != 3 {
		t.Fatalf("expected 3 deduplicated dirs in batch, got %v", batches[0])
	}
	mu.Unlock()

	if wt := cache.lookup(1, 10, "/wt/a"); wt == nil || wt.Path != "/wt/a" || wt.Main != "/main/repo" || wt.Branch != "branch-a" {
		t.Fatalf("lookup /wt/a = %+v", wt)
	}
	if wt := cache.lookup(1, 10, "/main/repo"); wt != nil {
		t.Fatalf("main checkout should return nil, got %+v", wt)
	}
	// Different owner on same hostID has isolated cache namespace.
	if wt := cache.lookup(2, 10, "/wt/a"); wt != nil {
		t.Fatalf("other owner must not see owner 1 cache: %+v", wt)
	}

	// Re-observing cached directories (both worktree and non-worktree) triggers zero new execs.
	cache.observeDirs(1, 10, nil, []string{"/wt/a", "/main/repo", "/wt/b/sub"}, "s1", func() {
		poked <- struct{}{}
	})
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	if len(batches) != 1 {
		t.Fatalf("cached dirs must not trigger new exec, got %d", len(batches))
	}
	mu.Unlock()

	// After 30-minute TTL expires, observing again re-queries on demand.
	mu.Lock()
	now = now.Add(31 * time.Minute)
	mu.Unlock()
	if wt := cache.lookup(1, 10, "/wt/a"); wt != nil {
		t.Fatalf("expired entry should not be returned, got %+v", wt)
	}
	cache.observeDirs(1, 10, nil, []string{"/wt/a"}, "s1", func() {
		poked <- struct{}{}
	})
	select {
	case <-poked:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for re-probe after expiry")
	}
	mu.Lock()
	if len(batches) != 2 {
		t.Fatalf("expected 2nd exec after expiry, got %d", len(batches))
	}
	mu.Unlock()
}

func TestAgentWorktreeCacheBatchLimit32(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	done := make(chan struct{}, 4)

	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 128,
		batchMax:   32,
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			mu.Lock()
			sizes = append(sizes, len(dirs))
			mu.Unlock()
			var recs []string
			for i, d := range dirs {
				recs = append(recs, wtRec(i, d, "/repo/.git", "b"))
			}
			return formatBatchOutput(recs...), nil
		},
	}
	defer cache.shutdown()

	dirs := make([]string, 40)
	for i := range dirs {
		dirs[i] = fmt.Sprintf("/wt/d-%02d", i)
	}
	cache.observeDirs(1, 20, nil, dirs, "s1", func() { done <- struct{}{} })

	// Expect two pokes (batch of 32, then batch of 8).
	for k := 0; k < 2; k++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for batch %d", k+1)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) != 2 || sizes[0] != 32 || sizes[1] != 8 {
		t.Fatalf("batch sizes = %v, want [32 8]", sizes)
	}
	for _, d := range dirs {
		if wt := cache.lookup(1, 20, d); wt == nil || wt.Path != d {
			t.Fatalf("missing cached dir %s: %+v", d, wt)
		}
	}
}

func TestAgentWorktreeCacheErrorBackoffAndRetry(t *testing.T) {
	var mu sync.Mutex
	now := time.Now()
	var calls atomic.Int32
	failMode := "busy"
	poked := make(chan struct{}, 4)

	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 64,
		batchMax:   32,
		nowFn:      func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			calls.Add(1)
			mu.Lock()
			mode := failMode
			mu.Unlock()
			switch mode {
			case "busy":
				return nil, sshx.ErrBusy
			case "timeout":
				return formatBatchOutput(errRec(0, "timeout")), nil
			case "ok":
				return formatBatchOutput(wtRec(0, dirs[0], "/main/.git", "feat")), nil
			default:
				return nil, errors.New("disconnected")
			}
		},
	}
	defer cache.shutdown()

	// First attempt hits sshx.ErrBusy -> error backoff (1 min), no long cache.
	cache.observeDirs(1, 30, nil, []string{"/wt/retry"}, "s1", func() { poked <- struct{}{} })
	waitCond(t, func() bool { return calls.Load() == 1 })
	time.Sleep(25 * time.Millisecond)

	// Within 1 minute: suppressed (no second SSH call).
	mu.Lock()
	now = now.Add(30 * time.Second)
	mu.Unlock()
	cache.observeDirs(1, 30, nil, []string{"/wt/retry"}, "s1", func() { poked <- struct{}{} })
	time.Sleep(25 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("retried during 1-minute backoff: calls=%d", calls.Load())
	}

	// After 1 minute: retry allowed; simulate per-dir timeout -> still not long-cached.
	mu.Lock()
	now = now.Add(31 * time.Second)
	failMode = "timeout"
	mu.Unlock()
	cache.observeDirs(1, 30, nil, []string{"/wt/retry"}, "s1", func() { poked <- struct{}{} })
	waitCond(t, func() bool { return calls.Load() == 2 })
	time.Sleep(25 * time.Millisecond)
	if wt := cache.lookup(1, 30, "/wt/retry"); wt != nil {
		t.Fatalf("timeout must not write worktree: %+v", wt)
	}

	// After another 1 minute: retry succeeds and pokes watcher!
	mu.Lock()
	now = now.Add(61 * time.Second)
	failMode = "ok"
	mu.Unlock()
	cache.observeDirs(1, 30, nil, []string{"/wt/retry"}, "s1", func() { poked <- struct{}{} })
	select {
	case <-poked:
	case <-time.After(2 * time.Second):
		t.Fatal("expected poke after retry succeeded")
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 total calls, got %d", calls.Load())
	}
	if wt := cache.lookup(1, 30, "/wt/retry"); wt == nil || wt.Main != "/main" {
		t.Fatalf("lookup after retry = %+v", wt)
	}
}

func TestAgentWorktreeCacheConcurrentDedup(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	poke1 := make(chan struct{}, 2)
	poke2 := make(chan struct{}, 2)

	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 64,
		batchMax:   32,
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			return formatBatchOutput(wtRec(0, dirs[0], "/repo/.git", "main")), nil
		},
	}
	defer cache.shutdown()

	// Session 1 triggers lookup for /wt/shared.
	cache.observeDirs(1, 40, nil, []string{"/wt/shared"}, "sess-1", func() { poke1 <- struct{}{} })
	<-started

	// Session 2 concurrently observes the same (owner, host, dir): must deduplicate
	// (zero extra SSH calls) and still receive a poke when the in-flight probe completes.
	cache.observeDirs(1, 40, nil, []string{"/wt/shared/"}, "sess-2", func() { poke2 <- struct{}{} })
	close(release)

	for name, ch := range map[string]chan struct{}{"sess-1": poke1, "sess-2": poke2} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not receive poke", name)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 deduplicated exec, got %d", calls.Load())
	}
}

func TestAgentWorktreeCacheLRUEviction(t *testing.T) {
	var calls atomic.Int32
	done := make(chan struct{}, 10)

	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 3,
		batchMax:   32,
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			calls.Add(1)
			var recs []string
			for i, d := range dirs {
				recs = append(recs, wtRec(i, d, "/repo/.git", "b"))
			}
			return formatBatchOutput(recs...), nil
		},
	}
	defer cache.shutdown()

	// Insert d1, d2, d3 one by one so LRU order (MRU -> LRU) is d3, d2, d1.
	for _, d := range []string{"/wt/d1", "/wt/d2", "/wt/d3"} {
		cache.observeDirs(1, 50, nil, []string{d}, "s1", func() { done <- struct{}{} })
		<-done
	}
	// Touch d1 so d2 becomes the least-recently-used entry.
	if wt := cache.lookup(1, 50, "/wt/d1"); wt == nil {
		t.Fatal("d1 should be cached")
	}
	// Insert d4 -> evicts d2 (LRU), keeping d4, d1, d3.
	cache.observeDirs(1, 50, nil, []string{"/wt/d4"}, "s1", func() { done <- struct{}{} })
	<-done

	if cache.lookup(1, 50, "/wt/d2") != nil {
		t.Fatal("d2 should have been evicted as LRU")
	}
	for _, d := range []string{"/wt/d1", "/wt/d3", "/wt/d4"} {
		if cache.lookup(1, 50, d) == nil {
			t.Fatalf("%s should remain cached", d)
		}
	}
}

func TestHerdrAgentWorktreeDecorateAndJSON(t *testing.T) {
	poked := make(chan struct{}, 2)
	cache := &agentWorktreeCache{
		ttl:        30 * time.Minute,
		errTTL:     time.Minute,
		maxEntries: 32,
		batchMax:   32,
		execFn: func(_ context.Context, _ int64, _ int64, _ *ssh.Client, dirs []string) ([]byte, error) {
			var recs []string
			for i, d := range dirs {
				if strings.Contains(d, "wt-codex") {
					recs = append(recs, wtRec(i, "/home/alice/wt-codex", "/home/alice/corral/.git", "fix/sidebar"))
				} else {
					recs = append(recs, mainRec(i, d))
				}
			}
			return formatBatchOutput(recs...), nil
		},
	}
	defer cache.shutdown()

	sum := herdrSummary{
		T: "herdr",
		Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{
				{PaneID: "w1:p1", Agent: "codex", Cwd: "/home/alice/wt-codex/internal/web"},
				{PaneID: "w1:p2", Agent: "claude", Cwd: "/home/alice/corral"},
			},
		}},
	}

	// Before probe finishes: Worktree is omitted in JSON.
	cache.decorateWorkspaces(1, 77, sum.Workspaces)
	beforeBytes, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(beforeBytes), `"worktree"`) {
		t.Fatalf("unknown worktree should be omitted from JSON: %s", beforeBytes)
	}

	// Observe asynchronously and wait for poke.
	cache.observeWorkspaces(1, 77, nil, sum.Workspaces, "sess-herdr", func() { poked <- struct{}{} })
	select {
	case <-poked:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for herdr worktree poke")
	}

	// Re-decorate after poke: linked worktree agent gets Worktree, main checkout omits it.
	cache.decorateWorkspaces(1, 77, sum.Workspaces)
	a0 := sum.Workspaces[0].Agents[0]
	a1 := sum.Workspaces[0].Agents[1]
	if a0.Worktree == nil || a0.Worktree.Path != "/home/alice/wt-codex" || a0.Worktree.Main != "/home/alice/corral" || a0.Worktree.Branch != "fix/sidebar" {
		t.Fatalf("a0.Worktree = %+v", a0.Worktree)
	}
	if a1.Worktree != nil {
		t.Fatalf("main checkout a1.Worktree should be nil, got %+v", a1.Worktree)
	}
	b0, _ := json.Marshal(a0)
	b1, _ := json.Marshal(a1)
	if !strings.Contains(string(b0), `"worktree":{"path":"/home/alice/wt-codex","main":"/home/alice/corral","branch":"fix/sidebar"}`) {
		t.Fatalf("unexpected a0 JSON: %s", b0)
	}
	if strings.Contains(string(b1), `"worktree"`) {
		t.Fatalf("main checkout a1 JSON must omit worktree: %s", b1)
	}
}

func TestTmuxSessionTrackerWorktreeRefresh(t *testing.T) {
	tr := newTmuxSessionTracker()
	panes := []tmuxPaneRecord{{
		SocketPath:  "/tmp/tmux-1000/default",
		ServerPID:   "501",
		SessionID:   "$0",
		SessionName: "dev",
		WindowID:    "@0",
		WindowIndex: 0,
		WindowName:  "code",
		PaneID:      "%0",
		PaneIndex:   0,
		PanePID:     100,
		PaneTTY:     "/dev/pts/1",
		CurrentCmd:  "codex",
		CurrentPath: "/home/alice/wt-tmux/sub",
		PaneTitle:   "work",
	}}
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("501", "%0"): {agent: "codex", pid: 200, start: 1000, cwd: "/home/alice/wt-tmux/sub"},
	}

	res := tr.applyScanWithSeenAndWorktree("dev", "$0", "501", "/tmp/tmux-1000/default", panes, matched, nil, 0, time.Now(), nil, nil, nil)
	if len(res.summary.Workspaces) != 1 || len(res.summary.Workspaces[0].Agents) != 1 {
		t.Fatalf("unexpected tmux summary: %+v", res.summary)
	}
	if res.summary.Workspaces[0].Agents[0].Worktree != nil {
		t.Fatalf("expected nil worktree initially, got %+v", res.summary.Workspaces[0].Agents[0].Worktree)
	}

	// Simulate background worktree cache population and refresh.
	wt := &agentWorktree{Path: "/home/alice/wt-tmux", Main: "/home/alice/corral", Branch: "tmux-wt"}
	pubBytes, changed := tr.refreshWorktreesLocked(func(cwd string) *agentWorktree {
		if cwd == "/home/alice/wt-tmux/sub" {
			return cloneAgentWorktree(wt)
		}
		return nil
	})
	if !changed || len(pubBytes) == 0 {
		t.Fatalf("expected changed tmux summary after worktree refresh")
	}
	var decoded tmuxSummary
	if err := json.Unmarshal(pubBytes, &decoded); err != nil {
		t.Fatal(err)
	}
	gotWT := decoded.Workspaces[0].Agents[0].Worktree
	if gotWT == nil || *gotWT != *wt {
		t.Fatalf("decoded tmux worktree = %+v, want %+v", gotWT, wt)
	}
	// Repeating refresh with identical worktree emits no duplicate publish.
	if _, changed2 := tr.refreshWorktreesLocked(func(cwd string) *agentWorktree { return cloneAgentWorktree(wt) }); changed2 {
		t.Fatal("identical worktree refresh should not mark summary changed")
	}
}

func waitCond(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
