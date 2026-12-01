package web

import (
	"os"
	"sync"
)

// Package-wide scratch directories (binaries built once per test run and
// shared by many tests) cannot use t.TempDir, which is removed when the first
// test that asked for it ends. They are created here and removed by TestMain
// after the run, so a run does not leave tens of MB behind in $TMPDIR (four
// days of runs once filled the 8 GB /tmp tmpfs with them).
var sharedTestDirs struct {
	mu   sync.Mutex
	dirs []string
}

func sharedTestDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err == nil {
		sharedTestDirs.mu.Lock()
		sharedTestDirs.dirs = append(sharedTestDirs.dirs, dir)
		sharedTestDirs.mu.Unlock()
	}
	return dir, err
}

func removeSharedTestDirs() {
	sharedTestDirs.mu.Lock()
	defer sharedTestDirs.mu.Unlock()
	for _, d := range sharedTestDirs.dirs {
		_ = os.RemoveAll(d)
	}
	sharedTestDirs.dirs = nil
}
