//go:build linux

package daemon

import (
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// SetProcessName must name the process as /proc/<pid>/comm shows it (the main
// thread) even when called from another OS thread: PR_SET_NAME alone renamed
// only that thread, and a hot-updated corrald was now and then left named "6".
func TestSetProcessNameFromOtherThread(t *testing.T) {
	readComm := func() string {
		b, err := os.ReadFile("/proc/self/comm")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	orig := readComm()
	t.Cleanup(func() { SetProcessName(orig) })

	// Each try holds its thread (locked, parked on release) so the next one is
	// scheduled on another; the first not on the main thread does the call.
	release := make(chan struct{})
	defer close(release)
	tid := 0
	for try := 0; try < 8 && tid == 0; try++ {
		got := make(chan int)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			if syscall.Gettid() == os.Getpid() {
				got <- 0
				<-release
				return
			}
			SetProcessName("corrald-tt")
			got <- syscall.Gettid()
			<-release
		}()
		tid = <-got
	}
	if tid == 0 {
		t.Fatal("no goroutine ran off the main thread")
	}
	if got := readComm(); got != "corrald-tt" {
		t.Fatalf("/proc/self/comm = %q after SetProcessName from thread %d, want corrald-tt", got, tid)
	}
}
