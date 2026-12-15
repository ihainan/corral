package term

import (
	"testing"

	"github.com/ihainan/corral/internal/testutil"
	"golang.org/x/crypto/ssh"
)

// Review #8: OnBeforeClose must execute BEFORE s.Finished() closes so watcher
// cleanup goroutines waiting on <-s.Finished() cannot race ahead and delete the
// session before exit-status capture runs.
func TestOnBeforeCloseRunsBeforeFinished(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	client := dialTestSSH(t, srv)

	s := &Session{
		ID:       "sess-before-close-order",
		state:    StateRunning,
		client:   client,
		subs:     map[*Sub]struct{}{},
		finished: make(chan struct{}),
		buf:      newRing(4096),
	}
	called := false
	finishedDuringCallback := false
	s.onBeforeClose = func(sess *Session, state string, c *ssh.Client) {
		called = true
		select {
		case <-sess.Finished():
			finishedDuringCallback = true
		default:
		}
	}

	if !s.endWithOptions(0, false, StateExited, 0, "", "") {
		t.Fatal("endWithOptions returned false")
	}
	if !called {
		t.Fatal("expected onBeforeClose to be called on StateExited")
	}
	if finishedDuringCallback {
		t.Fatal("s.Finished() was already closed while onBeforeClose was running (race #8)")
	}
	select {
	case <-s.Finished():
	default:
		t.Fatal("expected s.Finished() to be closed after endWithOptions returns")
	}
}
