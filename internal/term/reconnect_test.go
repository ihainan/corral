package term

import (
	"bytes"
	"context"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/testutil"
)

func dialTestSSH(t *testing.T, srv *testutil.SSHServer) *ssh.Client {
	t.Helper()
	guard := netguard.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, nil)
	res, err := sshx.Dial(context.Background(), guard, sshx.Target{
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		User:     "u",
		Password: "p",
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	return res.Client
}

func TestSessionReconnectingAndReattach(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	lostCh := make(chan *Session, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(2*time.Second).UnixMilli()) {
			return false
		}
		select {
		case lostCh <- s:
		default:
		}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols:        80,
		Rows:        24,
		Persistence: "tmux",
		TmuxSession: "work",
		AttachOnly:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	sub, _, _, _, ev, err := sess.Attach(0, false)
	if err != nil || ev != nil {
		t.Fatalf("Attach: err=%v ev=%+v", err, ev)
	}
	defer sess.Detach(sub)

	// Drop the active SSH transport.
	srv.DropConnections()

	select {
	case got := <-lostCh:
		if got.ID != sess.ID {
			t.Fatalf("OnLost session = %q, want %q", got.ID, sess.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnLost")
	}

	// Viewer stays attached and receives a non-final reconnecting event.
	select {
	case e := <-sub.Events:
		if e.State != StateReconnecting || e.Attempt != 1 || e.NextRetryAt == 0 {
			t.Fatalf("reconnecting event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing reconnecting event")
	}
	select {
	case <-sub.Done():
		t.Fatal("sub closed while reconnecting")
	default:
	}

	// Writing while reconnecting returns ErrReconnecting cleanly.
	if err := sess.Write(context.Background(), []byte("x")); err != ErrReconnecting {
		t.Fatalf("Write while reconnecting = %v, want ErrReconnecting", err)
	}

	// UpdateReconnect notifies viewer of attempt 2.
	nextAt := time.Now().Add(5 * time.Second).UnixMilli()
	if !sess.UpdateReconnect(2, nextAt) {
		t.Fatal("UpdateReconnect returned false")
	}
	select {
	case e := <-sub.Events:
		if e.State != StateReconnecting || e.Attempt != 2 || e.NextRetryAt != nextAt {
			t.Fatalf("update event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing update event")
	}

	// Reattach in-place with a new SSH client.
	if err := m.Reattach(context.Background(), sess, dialTestSSH(t, srv)); err != nil {
		t.Fatalf("Reattach: %v", err)
	}
	if sess.State() != StateRunning {
		t.Fatalf("state after Reattach = %q, want running", sess.State())
	}
	select {
	case e := <-sub.Events:
		if e.State != StateRunning {
			t.Fatalf("running event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing running event")
	}

	// New input/output flows over the same session and viewer subscription.
	if err := sess.Write(context.Background(), []byte("after-reattach\n")); err != nil {
		t.Fatalf("Write after reattach: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var seen []byte
	for !bytes.Contains(seen, []byte("after-reattach")) {
		select {
		case ch := <-sub.C:
			seen = append(seen, ch.Data...)
		case <-time.After(time.Until(deadline)):
			t.Fatalf("did not receive echoed output after reattach; got %q", string(seen))
		}
	}
}

func TestSessionReconnectFailClosesSub(t *testing.T) {
	srv := testutil.StartSSHServer(t, "u", "p", t.TempDir())
	m := NewManager(time.Hour, 5)
	defer m.Shutdown()

	entered := make(chan struct{}, 1)
	m.OnLost = func(s *Session, _ *ssh.Client) bool {
		if !s.EnterReconnecting(time.Now(), 1, time.Now().Add(time.Second).UnixMilli()) {
			return false
		}
		entered <- struct{}{}
		return true
	}

	res, err := m.Reserve(1)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := m.Start(context.Background(), res, 1, 10, "box", dialTestSSH(t, srv), StartOptions{
		Cols:        80,
		Rows:        24,
		Persistence: "tmux",
		TmuxSession: "work",
		AttachOnly:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	sub, _, _, _, _, err := sess.Attach(0, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Detach(sub)

	srv.DropConnections()
	<-entered
	<-sub.Events // reconnecting

	sess.FailReconnect("authentication failed", "auth_failed")
	select {
	case e := <-sub.Events:
		if e.State != StateLost || e.Reason != "authentication failed" || e.ReasonCode != "auth_failed" {
			t.Fatalf("final event = %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing final lost event")
	}
	select {
	case <-sub.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("sub not closed on FailReconnect")
	}
}
