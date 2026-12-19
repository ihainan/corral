package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tmuxParentWatchShell returns a POSIX /bin/sh script that optionally runs
// prefix and then polls the current go test process PID, exiting as soon as it
// is gone so tmux's exit-empty ends the isolated test server even if go test
// is killed by its timeout (when t.Cleanup does not run).
// When execPrefix is non-empty (e.g. "export FOO=bar"), it runs execPrefix and
// then `exec /bin/sh -c ...` so exported variables appear in /proc/<pane_pid>/environ.
func tmuxParentWatchShell(execPrefix string) string {
	pid := os.Getpid()
	loop := fmt.Sprintf("while kill -0 %d 2>/dev/null; do sleep 1; done", pid)
	if execPrefix == "" {
		return loop
	}
	return fmt.Sprintf("%s; exec /bin/sh -c '%s'", execPrefix, loop)
}

const (
	testTmuxDirMarker      = ".corral-go-test"
	testTmuxDirMarkerTmp   = ".corral-go-test.tmp"
	crossPIDNSTmuxStaleTTL = 2 * time.Hour
	emptyMarkerRaceGrace   = 10 * time.Second
)

func readSelfPIDNS() string {
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(ns)
}

type testTmuxMarkerMeta struct {
	pid         int
	hasPID      bool
	pidNS       string
	createdUnix int64
}

func parseTestTmuxMarker(data []byte) (testTmuxMarkerMeta, error) {
	var m testTmuxMarkerMeta
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "pid":
			p, err := strconv.Atoi(v)
			if err != nil || p <= 1 {
				return m, fmt.Errorf("invalid pid %q", v)
			}
			m.pid = p
			m.hasPID = true
		case "pidns":
			m.pidNS = v
		case "created_unix":
			ts, err := strconv.ParseInt(v, 10, 64)
			if err == nil && ts > 0 {
				m.createdUnix = ts
			}
		}
	}
	return m, nil
}

// mkTestTmuxTmpDir creates an isolated 0700 TMUX_TMPDIR carrying the current
// go test process PID (ctm-p<pid>-*) and an atomically-written marker file
// (.corral-go-test) with PID namespace and creation timestamp so startup
// cleanup only ever touches stale directories safe to reap.
func mkTestTmuxTmpDir(t *testing.T) string {
	t.Helper()
	pid := os.Getpid()
	prefix := fmt.Sprintf("ctm-p%d-*", pid)
	dir, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		dir, err = os.MkdirTemp("", prefix)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	content := fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", pid, readSelfPIDNS(), time.Now().Unix())
	tmpMarker := filepath.Join(dir, testTmuxDirMarkerTmp)
	marker := filepath.Join(dir, testTmuxDirMarker)
	if err := os.WriteFile(tmpMarker, []byte(content), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	if err := os.Rename(tmpMarker, marker); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	return dir
}

// parseTestTmuxDirOwnerPID extracts the owner go test PID from a test
// TMUX_TMPDIR name (ctm-p<pid>-<rand>). Returns (0, false) for any other name.
func parseTestTmuxDirOwnerPID(name string) (int, bool) {
	if !strings.HasPrefix(name, "ctm-p") {
		return 0, false
	}
	rest := strings.TrimPrefix(name, "ctm-p")
	digits := rest
	if idx := strings.IndexByte(rest, '-'); idx >= 0 {
		digits = rest[:idx]
	}
	if digits == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, true
}

func isTestOwnerPIDAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if j := strings.LastIndex(string(b), ") "); j >= 0 {
			f := strings.Fields(string(b)[j+2:])
			if len(f) > 0 && (f[0] == "Z" || f[0] == "X" || f[0] == "x") {
				return false
			}
			return true
		}
	} else if os.IsNotExist(err) {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func killTmuxSocketBestEffort(tmuxBin, sockPath string) {
	if tmuxBin == "" || sockPath == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, tmuxBin, "-S", sockPath, "kill-server").Run()
}

// cleanupStaleTestTmuxSockets removes the ctm-* test TMUX_TMPDIRs (and the test
// tmux servers inside) left behind in /tmp (and os.TempDir()) by previous go test runs
// whose owner PID is no longer alive in the same PID namespace, or abandoned in
// another PID namespace past crossPIDNSTmuxStaleTTL. Never touches sockets owned
// by live PIDs, foreign-namespace live runs, or non-test sockets.
func cleanupStaleTestTmuxSockets() {
	bases := []string{"/tmp"}
	if td := os.TempDir(); td != "" && td != "/tmp" {
		bases = append(bases, td)
	}
	tmuxBin, _ := exec.LookPath("tmux")
	uid := os.Geteuid()
	for _, base := range bases {
		cleanupStaleTestTmuxInBase(base, uid, tmuxBin, isTestOwnerPIDAlive)
	}
}

func testTmuxDirAgeRef(dirPath, tmuxSub string, markerInfo os.FileInfo, createdUnix int64, now time.Time) time.Time {
	latestMod := markerInfo.ModTime()
	if dirInfo, err := os.Stat(dirPath); err == nil && dirInfo.ModTime().After(latestMod) {
		latestMod = dirInfo.ModTime()
	}
	tmuxDirPath := filepath.Join(dirPath, tmuxSub)
	if subInfo, err := os.Stat(tmuxDirPath); err == nil {
		if subInfo.ModTime().After(latestMod) {
			latestMod = subInfo.ModTime()
		}
		if socks, serr := os.ReadDir(tmuxDirPath); serr == nil {
			for _, s := range socks {
				if sfi, ierr := s.Info(); ierr == nil && sfi.ModTime().After(latestMod) {
					latestMod = sfi.ModTime()
				}
			}
		}
	}
	ageRef := latestMod
	if createdUnix > 0 {
		createdAt := time.Unix(createdUnix, 0)
		if createdAt.After(now) {
			createdAt = now
		}
		if createdAt.After(ageRef) {
			ageRef = createdAt
		}
	}
	return ageRef
}

func cleanupStaleTestTmuxInBase(base string, uid int, tmuxBin string, pidAlive func(int) bool) {
	cleanupStaleTestTmuxInBaseAt(base, uid, tmuxBin, readSelfPIDNS(), time.Now(), pidAlive)
}

func cleanupStaleTestTmuxInBaseAt(base string, uid int, tmuxBin string, selfPIDNS string, now time.Time, pidAlive func(int) bool) {
	tmuxSub := fmt.Sprintf("tmux-%d", uid)

	// The shared socket directory <base>/tmux-<uid>/ holds the user's own tmux
	// servers too, and their names are free-form: never touch it. Test servers
	// live in their own ctm-p<pid>-* TMUX_TMPDIR, cleaned below.

	// Clean stale ctm-p<pid>-* test TMUX_TMPDIRs in <base>/ ONLY when our
	// regular marker file (.corral-go-test) is present and PID/namespace checks
	// confirm the directory is safe to reap. Unmarked ctm-* directories and
	// directories with only a partial .corral-go-test.tmp file are never
	// touched or signaled.
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		pid, ok := parseTestTmuxDirOwnerPID(name)
		if !ok {
			continue
		}
		dirPath := filepath.Join(base, name)
		markerPath := filepath.Join(dirPath, testTmuxDirMarker)
		fi, lerr := os.Lstat(markerPath)
		if lerr != nil || !fi.Mode().IsRegular() {
			continue
		}

		data, rerr := os.ReadFile(markerPath)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			ageRef := testTmuxDirAgeRef(dirPath, tmuxSub, fi, 0, now)
			if now.Sub(ageRef) < crossPIDNSTmuxStaleTTL {
				continue
			}
		} else {
			meta, perr := parseTestTmuxMarker(data)
			ageRef := testTmuxDirAgeRef(dirPath, tmuxSub, fi, meta.createdUnix, now)
			switch {
			case perr != nil || (meta.hasPID && meta.pid != pid):
				// Marker is malformed or disagrees with ctm-p<pid>-*; skip safely
				// unless abandoned past crossPIDNSTmuxStaleTTL.
				if now.Sub(ageRef) < crossPIDNSTmuxStaleTTL {
					continue
				}
			case selfPIDNS != "" && meta.pidNS != "" && meta.pidNS != selfPIDNS:
				// Foreign PID namespace: PIDs across distinct namespaces are
				// incomparable, so never call pidAlive(pid). Preserve until
				// abandoned past crossPIDNSTmuxStaleTTL.
				if now.Sub(ageRef) < crossPIDNSTmuxStaleTTL {
					continue
				}
			case selfPIDNS != "" && meta.pidNS == "":
				// Legacy marker (e.g. pid=<N>) or non-atomic creation race.
				if fi.Size() == 0 && now.Sub(fi.ModTime()) < emptyMarkerRaceGrace {
					continue
				}
				if pidAlive(pid) {
					continue
				}
			default:
				// Same PID namespace (or platform without /proc/self/ns/pid).
				if pidAlive(pid) {
					continue
				}
			}
		}

		// Kill any lingering server on sockets inside before removing.
		if socks, serr := os.ReadDir(filepath.Join(dirPath, tmuxSub)); serr == nil {
			for _, s := range socks {
				killTmuxSocketBestEffort(tmuxBin, filepath.Join(dirPath, tmuxSub, s.Name()))
			}
		}
		_ = os.RemoveAll(dirPath)
	}
}

func TestCleanupStaleTestTmuxInBase(t *testing.T) {
	base := t.TempDir()
	uid := os.Geteuid()
	tmuxSub := fmt.Sprintf("tmux-%d", uid)
	livePID := os.Getpid()
	deadPID := 99999991

	mustWrite := func(rel string, data []byte) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	deadSock := mustWrite(filepath.Join(tmuxSub, fmt.Sprintf("p%d-100", deadPID)), nil)
	liveSock := mustWrite(filepath.Join(tmuxSub, fmt.Sprintf("p%d-100", livePID)), nil)
	userSock := mustWrite(filepath.Join(tmuxSub, "default"), nil)

	// Marked test dirs (legacy pid=<N> format): dead owner is reaped, live owner is kept.
	deadDir := filepath.Join(base, fmt.Sprintf("ctm-p%d-aaa", deadPID))
	_ = mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-aaa", deadPID), ".corral-go-test"), []byte(fmt.Sprintf("pid=%d\n", deadPID)))
	deadDirSock := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-aaa", deadPID), tmuxSub, fmt.Sprintf("p%d-200", deadPID)), nil)

	_ = mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-bbb", livePID), ".corral-go-test"), []byte(fmt.Sprintf("pid=%d\n", livePID)))
	liveDirSock := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-bbb", livePID), tmuxSub, fmt.Sprintf("p%d-400", livePID)), nil)

	// Unmarked directories that happen to share our prefix must NEVER be touched or killed.
	unmarkedBackup := mustWrite(filepath.Join(fmt.Sprintf("ctm-p%d-backup", deadPID), "important.txt"), nil)
	unmarkedWorkSock := mustWrite(filepath.Join("ctm-work", tmuxSub, fmt.Sprintf("t%d-build", deadPID)), nil)

	// Record any tmux kill-server invocations via a fake tmux binary so we also
	// prove unmarked sockets are never signaled.
	killLog := filepath.Join(base, "tmux-kills.log")
	fakeTmux := filepath.Join(base, "fake-tmux")
	if err := os.WriteFile(fakeTmux, []byte(fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\n", killLog)), 0o700); err != nil {
		t.Fatal(err)
	}

	cleanupStaleTestTmuxInBase(base, uid, fakeTmux, func(pid int) bool {
		return pid == livePID
	})

	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Fatalf("expected marked stale dir %s to be removed, err=%v", deadDir, err)
	}
	// A test-looking name in the shared socket directory or an unmarked ctm-* dir may belong to the user.
	for _, kept := range []string{deadSock, liveSock, userSock, liveDirSock, unmarkedBackup, unmarkedWorkSock} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected non-test/live path %s to be preserved, err=%v", kept, err)
		}
	}
	killsBytes, err := os.ReadFile(killLog)
	if err != nil {
		t.Fatalf("expected fake tmux kill log to record dead marked socket: %v", err)
	}
	kills := string(killsBytes)
	if !strings.Contains(kills, deadDirSock) {
		t.Fatalf("expected marked dead socket %s to be killed, log=%q", deadDirSock, kills)
	}
	if strings.Contains(kills, unmarkedWorkSock) {
		t.Fatalf("unmarked socket %s must never be killed, log=%q", unmarkedWorkSock, kills)
	}
}

func TestCleanupStaleTestTmuxPIDNamespaceGuard(t *testing.T) {
	base := t.TempDir()
	uid := os.Geteuid()
	tmuxSub := fmt.Sprintf("tmux-%d", uid)
	now := time.Now()

	const (
		selfPIDNS    = "pid:[4026531111]"
		foreignPIDNS = "pid:[4026539999]"
	)

	const (
		sameDeadPID          = 401
		sameLivePID          = 402
		foreignFreshDeadPID  = 412
		foreignFreshLivePID  = 413
		foreignExpiredPID    = 414
		foreignTouchedOldPID = 415
		partialTmpPID        = 416
		emptyFreshRacePID    = 417
		emptyStalePID        = 418
		mismatchFreshPID     = 419
		mismatchExpiredPID   = 420
	)

	makeCaseDir := func(name string, markerName string, markerContent string, modTime time.Time) (dirPath, sockPath string) {
		t.Helper()
		dirPath = filepath.Join(base, name)
		tmuxDir := filepath.Join(dirPath, tmuxSub)
		if err := os.MkdirAll(tmuxDir, 0o700); err != nil {
			t.Fatal(err)
		}
		sockPath = filepath.Join(tmuxDir, "test-sock")
		if err := os.WriteFile(sockPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var markerPath string
		if markerName != "" {
			markerPath = filepath.Join(dirPath, markerName)
			if err := os.WriteFile(markerPath, []byte(markerContent), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Set mtimes bottom-up so child updates do not overwrite parent dir mtime.
		for _, p := range []string{sockPath, tmuxDir, markerPath, dirPath} {
			if p == "" {
				continue
			}
			if err := os.Chtimes(p, modTime, modTime); err != nil {
				t.Fatal(err)
			}
		}
		return dirPath, sockPath
	}

	// 1. Same pidns: dead PID created 1s ago is reaped immediately; live PID created 3h ago is preserved.
	sameDeadDir, sameDeadSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-samedead", sameDeadPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", sameDeadPID, selfPIDNS, now.Add(-1*time.Second).Unix()),
		now.Add(-1*time.Second),
	)
	sameLiveDir, sameLiveSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-samelive", sameLivePID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", sameLivePID, selfPIDNS, now.Add(-3*time.Hour).Unix()),
		now.Add(-3*time.Hour),
	)

	// 2. Foreign pidns created 10m ago: MUST be preserved and pidAlive MUST NOT be called.
	foreignFreshDeadDir, foreignFreshDeadSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-forfreshdead", foreignFreshDeadPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", foreignFreshDeadPID, foreignPIDNS, now.Add(-10*time.Minute).Unix()),
		now.Add(-10*time.Minute),
	)
	foreignFreshLiveDir, foreignFreshLiveSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-forfreshlive", foreignFreshLivePID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", foreignFreshLivePID, foreignPIDNS, now.Add(-10*time.Minute).Unix()),
		now.Add(-10*time.Minute),
	)

	// 3. Foreign pidns expired (3h before now): MUST be reaped and socket killed, even if pidAlive would return true.
	foreignExpiredDir, foreignExpiredSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-forexpired", foreignExpiredPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", foreignExpiredPID, foreignPIDNS, now.Add(-3*time.Hour).Unix()),
		now.Add(-3*time.Hour),
	)

	// 4. Foreign pidns with old created_unix (3h ago) but actively touched socket (5m ago): MUST be preserved.
	foreignTouchedOldDir, foreignTouchedOldSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-fortouched", foreignTouchedOldPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", foreignTouchedOldPID, foreignPIDNS, now.Add(-3*time.Hour).Unix()),
		now.Add(-3*time.Hour),
	)
	recentMod := now.Add(-5 * time.Minute)
	if err := os.Chtimes(foreignTouchedOldSock, recentMod, recentMod); err != nil {
		t.Fatal(err)
	}

	// 5. Partial .corral-go-test.tmp (without .corral-go-test): MUST be preserved and untouched.
	partialTmpDir, partialTmpSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-partialtmp", partialTmpPID),
		testTmuxDirMarkerTmp,
		fmt.Sprintf("pid=%d\npidns=%s\ncreated_unix=%d\n", partialTmpPID, selfPIDNS, now.Add(-1*time.Second).Unix()),
		now.Add(-1*time.Second),
	)

	// 6. Unknown-namespace empty marker race (<10s skipped) vs stale empty marker (>=10s falls back to pidAlive).
	emptyFreshRaceDir, emptyFreshRaceSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-emptyfresh", emptyFreshRacePID),
		testTmuxDirMarker,
		"",
		now.Add(-2*time.Second),
	)
	emptyStaleDir, emptyStaleSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-emptystale", emptyStalePID),
		testTmuxDirMarker,
		"",
		now.Add(-30*time.Second),
	)

	// 7. Marker pid= disagrees with ctm-p<pid>-*: skip if fresh, reap if older than TTL.
	mismatchFreshDir, mismatchFreshSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-mismfresh", mismatchFreshPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=99999\npidns=%s\ncreated_unix=%d\n", selfPIDNS, now.Add(-1*time.Minute).Unix()),
		now.Add(-1*time.Minute),
	)
	mismatchExpiredDir, mismatchExpiredSock := makeCaseDir(
		fmt.Sprintf("ctm-p%d-mismold", mismatchExpiredPID),
		testTmuxDirMarker,
		fmt.Sprintf("pid=99999\npidns=%s\ncreated_unix=%d\n", selfPIDNS, now.Add(-3*time.Hour).Unix()),
		now.Add(-3*time.Hour),
	)

	killLog := filepath.Join(base, "tmux-kills.log")
	fakeTmux := filepath.Join(base, "fake-tmux")
	if err := os.WriteFile(fakeTmux, []byte(fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\n", killLog)), 0o700); err != nil {
		t.Fatal(err)
	}

	pidAliveCalled := make(map[int]int)
	cleanupStaleTestTmuxInBaseAt(base, uid, fakeTmux, selfPIDNS, now, func(pid int) bool {
		pidAliveCalled[pid]++
		return pid == sameLivePID || pid == foreignFreshLivePID || pid == foreignExpiredPID
	})

	// pidAlive must NEVER be consulted for foreign-namespace, partial-.tmp, fresh-empty, or mismatched markers.
	for _, forbiddenPID := range []int{
		foreignFreshDeadPID,
		foreignFreshLivePID,
		foreignExpiredPID,
		foreignTouchedOldPID,
		partialTmpPID,
		emptyFreshRacePID,
		mismatchFreshPID,
		mismatchExpiredPID,
	} {
		if pidAliveCalled[forbiddenPID] != 0 {
			t.Fatalf("pidAlive must not be called for PID %d, called %d times", forbiddenPID, pidAliveCalled[forbiddenPID])
		}
	}

	// Reaped directories.
	for _, removed := range []string{sameDeadDir, foreignExpiredDir, emptyStaleDir, mismatchExpiredDir} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected dir %s to be reaped, err=%v", removed, err)
		}
	}

	// Preserved directories and sockets.
	for _, kept := range []string{
		sameLiveDir, sameLiveSock,
		foreignFreshDeadDir, foreignFreshDeadSock,
		foreignFreshLiveDir, foreignFreshLiveSock,
		foreignTouchedOldDir, foreignTouchedOldSock,
		partialTmpDir, partialTmpSock,
		emptyFreshRaceDir, emptyFreshRaceSock,
		mismatchFreshDir, mismatchFreshSock,
	} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected path %s to be preserved, err=%v", kept, err)
		}
	}

	killsBytes, err := os.ReadFile(killLog)
	if err != nil {
		t.Fatalf("expected fake tmux kill log: %v", err)
	}
	kills := string(killsBytes)
	for _, killedSock := range []string{sameDeadSock, foreignExpiredSock, emptyStaleSock, mismatchExpiredSock} {
		if !strings.Contains(kills, killedSock) {
			t.Fatalf("expected socket %s to be killed via fake-tmux, log=%q", killedSock, kills)
		}
	}
	for _, untouchedSock := range []string{
		sameLiveSock,
		foreignFreshDeadSock,
		foreignFreshLiveSock,
		foreignTouchedOldSock,
		partialTmpSock,
		emptyFreshRaceSock,
		mismatchFreshSock,
	} {
		if strings.Contains(kills, untouchedSock) {
			t.Fatalf("socket %s must NOT be killed via fake-tmux, log=%q", untouchedSock, kills)
		}
	}
}

func TestCleanupStaleTestTmuxMkDirAtomicPIDNSMarker(t *testing.T) {
	before := time.Now().Unix()
	dir := mkTestTmuxTmpDir(t)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	after := time.Now().Unix()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("dir perm = %04o, want 0700", perm)
	}

	ownerPID, ok := parseTestTmuxDirOwnerPID(filepath.Base(dir))
	if !ok || ownerPID != os.Getpid() {
		t.Fatalf("parseTestTmuxDirOwnerPID(%q) = (%d, %v), want (%d, true)", filepath.Base(dir), ownerPID, ok, os.Getpid())
	}

	tmpMarkerPath := filepath.Join(dir, testTmuxDirMarkerTmp)
	if _, err := os.Lstat(tmpMarkerPath); !os.IsNotExist(err) {
		t.Fatalf("expected no leftover %s, err=%v", testTmuxDirMarkerTmp, err)
	}

	markerPath := filepath.Join(dir, testTmuxDirMarker)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		t.Fatalf("lstat marker: %v", err)
	}
	if !markerInfo.Mode().IsRegular() {
		t.Fatalf("marker mode %v is not regular file", markerInfo.Mode())
	}
	if perm := markerInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("marker perm = %04o, want 0600", perm)
	}

	raw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	meta, err := parseTestTmuxMarker(raw)
	if err != nil {
		t.Fatalf("parse marker %q: %v", string(raw), err)
	}
	if !meta.hasPID || meta.pid != os.Getpid() {
		t.Fatalf("marker pid = (%d, has=%v), want %d", meta.pid, meta.hasPID, os.Getpid())
	}
	wantPIDNS := readSelfPIDNS()
	if meta.pidNS != wantPIDNS {
		t.Fatalf("marker pidns = %q, want %q", meta.pidNS, wantPIDNS)
	}
	if meta.createdUnix < before || meta.createdUnix > after {
		t.Fatalf("marker created_unix = %d, want in [%d, %d]", meta.createdUnix, before, after)
	}
}

func TestTmuxParentWatchExitsWhenOwnerDies(t *testing.T) {
	// Spawn a short-lived dummy process, then run a watcher polling its PID and
	// verify the watcher exits promptly once the dummy process is gone.
	dummy := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := dummy.Start(); err != nil {
		t.Fatal(err)
	}
	dummyPID := dummy.Process.Pid

	watch := exec.Command("/bin/sh", "-c", fmt.Sprintf("while kill -0 %d 2>/dev/null; do sleep 0.05; done", dummyPID))
	if err := watch.Start(); err != nil {
		_ = dummy.Process.Kill()
		_ = dummy.Wait()
		t.Fatal(err)
	}

	_ = dummy.Process.Kill()
	_ = dummy.Wait()

	done := make(chan error, 1)
	go func() { done <- watch.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher exited with error: %v", err)
		}
	case <-time.After(2 * time.Second):
		_ = watch.Process.Kill()
		t.Fatal("watcher did not exit promptly after owner PID died")
	}
}
