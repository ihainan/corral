package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/testutil"
)

const streamLocal = "direct-streamlocal@openssh.com"

func dialTest(t *testing.T, srv *testutil.SSHServer) *ssh.Client {
	t.Helper()
	c, err := ssh.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Addr.Port)), &ssh.ClientConfig{User: "alice",
		Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// within fails the test if f does not return in time (the old code hung forever).
func within(t *testing.T, d time.Duration, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		t.Fatal("herdr call did not give up")
		return nil
	}
}

// A herdr that accepts the connection but never answers.
func silentHerdr(t *testing.T) *ssh.Client {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err == nil {
			go ssh.DiscardRequests(reqs)
			go io.Copy(io.Discard, ch)
		}
		return true
	})
	return dialTest(t, srv)
}

// Discovery end to end against the test SSH server: the session list, the
// "not installed" answer, and a host that sends EOF before the exit status.
func TestDiscoverOverSSH(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	missing := false
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if cmd != DiscoverCommand {
			return nil
		}
		return func(ch ssh.Channel) {
			if missing {
				ch.Write([]byte(`{"missing":true}` + "\n"))
			} else {
				ch.Write([]byte(`{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"/run/herdr/default.sock"}]}` + "\n"))
			}
			ch.CloseWrite()
			time.Sleep(100 * time.Millisecond) // the exit status comes after EOF
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})
	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list, err := Discover(ctx, c)
	if err != nil || len(list) != 1 || !list[0].Default || !list[0].Running || list[0].SocketPath != "/run/herdr/default.sock" {
		t.Fatalf("discover: %+v %v", list, err)
	}
	missing = true
	if _, err := Discover(ctx, c); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("discover without herdr: %v", err)
	}
}

func TestCallTimesOutOnSilentHerdr(t *testing.T) {
	old := callTimeout
	callTimeout = 200 * time.Millisecond
	defer func() { callTimeout = old }()
	c := silentHerdr(t)
	cl, err := Dial(context.Background(), c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if err := within(t, 3*time.Second, func() error { _, err := cl.Snapshot(context.Background()); return err }); err == nil {
		t.Fatal("snapshot from a silent herdr succeeded")
	}
}

func TestCallHonoursCancel(t *testing.T) {
	c := silentHerdr(t)
	cl, err := Dial(context.Background(), c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := within(t, 3*time.Second, func() error { return cl.FocusPane(ctx, "p1") }); err == nil {
		t.Fatal("cancelled call succeeded")
	}
}

// A host that never answers the channel open: Dial gives up at the deadline
// (its own 10 s one when the caller has none, as for the watcher). The
// terminal's connection stays up; the unanswered opens keep their places, so
// once sshx.MaxAuxPerConn are stuck further herdr traffic is refused.
func TestDialGivesUpOnSilentHost(t *testing.T) {
	oldDial, oldMax := dialTimeout, sshx.MaxAuxPerConn
	dialTimeout, sshx.MaxAuxPerConn = 200*time.Millisecond, 2
	defer func() { dialTimeout, sshx.MaxAuxPerConn = oldDial, oldMax }()
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	hold := make(chan struct{})
	defer close(hold)
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		go func() { <-hold; nc.Reject(ssh.ConnectionFailed, "gone") }() // never answers the open in time
		return true
	})
	c := dialTest(t, srv)
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	for _, ctx := range []context.Context{short, context.Background()} { // caller's deadline, then Dial's own
		if err := within(t, 3*time.Second, func() error { _, err := Dial(ctx, c, "/run/herdr.sock"); return err }); err == nil {
			t.Fatal("dial succeeded")
		}
	}
	if _, err := Dial(context.Background(), c, "/run/herdr.sock"); !errors.Is(err, sshx.ErrBusy) {
		t.Fatalf("dial with two stuck: %v", err)
	}
	closed := make(chan struct{})
	go func() { c.Wait(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("stuck herdr traffic closed the terminal's connection")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSnapshotTokensAndReportMetadata(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var gotEnv map[string]string
	var gotSplitTarget, gotSplitDir, gotSplitCwd string
	var gotSplitEnv map[string]string
	var gotTokens map[string]string
	var gotSource string
	var gotTTL int64

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				resp := `{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.8.0","workspaces":[{"workspace_id":"w1"}],"panes":[{"pane_id":"w1:p2","workspace_id":"w1","tab_id":"t1","agent":"claude","name":"worker-1","terminal_id":"term-2","agent_session":{"source":"hook","agent":"claude","kind":"id","value":"sess-2"},"tokens":{"corral_parent_pane":"w1:p1"}}],"agents":[{"pane_id":"w1:p2","workspace_id":"w1","tab_id":"t1","agent":"claude","name":"worker-1","terminal_id":"term-2","agent_session":{"source":"hook","agent":"claude","kind":"id","value":"sess-2"},"tokens":{"corral_parent_pane":"w1:p1"}}]}}}` + "\n"
				_, _ = ch.Write([]byte(resp))
			case "workspace.create":
				var p struct {
					Env map[string]string `json:"env"`
				}
				_ = json.Unmarshal(req.Params, &p)
				gotEnv = p.Env
				resp := `{"id":"` + req.ID + `","result":{"workspace":{"workspace_id":"w2"},"root_pane":{"pane_id":"w2:p1","terminal_id":"term-9"}}}` + "\n"
				_, _ = ch.Write([]byte(resp))
			case "pane.split":
				var p struct {
					TargetPaneID string            `json:"target_pane_id"`
					Direction    string            `json:"direction"`
					Cwd          string            `json:"cwd"`
					Env          map[string]string `json:"env"`
				}
				_ = json.Unmarshal(req.Params, &p)
				gotSplitTarget, gotSplitDir, gotSplitCwd, gotSplitEnv = p.TargetPaneID, p.Direction, p.Cwd, p.Env
				resp := `{"id":"` + req.ID + `","result":{"type":"pane_info","pane":{"pane_id":"w1:p3","workspace_id":"w1","terminal_id":"term-10"}}}` + "\n"
				_, _ = ch.Write([]byte(resp))
			case "pane.report_metadata":
				var p struct {
					Source string            `json:"source"`
					Tokens map[string]string `json:"tokens"`
					TTLMs  int64             `json:"ttl_ms"`
				}
				_ = json.Unmarshal(req.Params, &p)
				gotSource, gotTokens, gotTTL = p.Source, p.Tokens, p.TTLMs
				resp := `{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"
				_, _ = ch.Write([]byte(resp))
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx := context.Background()

	cl, err := Dial(ctx, c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := cl.Snapshot(ctx)
	cl.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Name != "worker-1" || snap.Agents[0].Tokens["corral_parent_pane"] != "w1:p1" || snap.Agents[0].AgentSession == nil || snap.Agents[0].AgentSession.Kind != "id" || snap.Agents[0].AgentSession.Value != "sess-2" {
		t.Fatalf("unexpected snapshot agent: %+v", snap.Agents)
	}

	cl2, err := Dial(ctx, c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	ws, pane, termID, err := cl2.CreateWorkspaceWithEnv(ctx, "/tmp", "child", map[string]string{"CORRAL_PARENT_PANE": "w1:p1"})
	cl2.Close()
	if err != nil || ws != "w2" || pane != "w2:p1" || termID != "term-9" || gotEnv["CORRAL_PARENT_PANE"] != "w1:p1" {
		t.Fatalf("CreateWorkspaceWithEnv: ws=%s pane=%s term=%s env=%v err=%v", ws, pane, termID, gotEnv, err)
	}

	clSplit, err := Dial(ctx, c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	sws, spane, sterm, err := clSplit.SplitPaneWithEnv(ctx, "w1:p1", "right", "/tmp/work", map[string]string{"CORRAL_PARENT_PANE": "w1:p1"})
	clSplit.Close()
	if err != nil || sws != "w1" || spane != "w1:p3" || sterm != "term-10" || gotSplitTarget != "w1:p1" || gotSplitDir != "right" || gotSplitCwd != "/tmp/work" || gotSplitEnv["CORRAL_PARENT_PANE"] != "w1:p1" {
		t.Fatalf("SplitPaneWithEnv: ws=%s pane=%s term=%s target=%s dir=%s cwd=%s env=%v err=%v", sws, spane, sterm, gotSplitTarget, gotSplitDir, gotSplitCwd, gotSplitEnv, err)
	}

	cl3, err := Dial(ctx, c, "/run/herdr.sock")
	if err != nil {
		t.Fatal(err)
	}
	err = cl3.ReportMetadata(ctx, "w2:p1", "corral-lineage", map[string]string{"corral_parent_pane": "w1:p1"}, 86400000)
	cl3.Close()
	if err != nil || gotSource != "corral-lineage" || gotTokens["corral_parent_pane"] != "w1:p1" || gotTTL != 86400000 {
		t.Fatalf("ReportMetadata: source=%s tokens=%v ttl=%d err=%v", gotSource, gotTokens, gotTTL, err)
	}
}

func TestWatcherLegacySubscribeFallbackAndOnEvent(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var subCalls atomic.Int32
	eventSent := make(chan struct{})

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"snapshot":{"version":"0.7.0","workspaces":[{"workspace_id":"w1"}],"panes":[{"pane_id":"w1:p1","workspace_id":"w1","tab_id":"t1"}]}}}` + "\n"))
			case "events.subscribe":
				n := subCalls.Add(1)
				if n == 1 && strings.Contains(string(req.Params), "pane.moved") {
					// Simulate older herdr rejecting unknown event type and closing connection.
					_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","error":{"code":"invalid_params","message":"unknown subscription type pane.moved"}}` + "\n"))
					return
				}
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				_, _ = ch.Write([]byte(`{"event":"pane_moved","data":{"type":"pane_moved","previous_pane_id":"w1:p1","pane":{"pane_id":"w2:p1","terminal_id":"term-1"}}}` + "\n"))
				close(eventSent)
				_, _ = io.Copy(io.Discard, ch)
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gotEvent := make(chan string, 1)
	w := NewWatcher(c, "/run/herdr.sock", nil, nil)
	w.OnEvent = func(ev string, _ json.RawMessage) {
		select {
		case gotEvent <- ev:
		default:
		}
	}
	go w.Run(ctx)

	select {
	case ev := <-gotEvent:
		if ev != "pane_moved" {
			t.Fatalf("expected pane_moved, got %q", ev)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for fallback subscribe and event")
	}
	if subCalls.Load() < 2 {
		t.Fatalf("expected re-Dial fallback subscribe call, got %d", subCalls.Load())
	}
}

func TestPaneWorkCwd(t *testing.T) {
	raw := `{
		"version": "0.9.5",
		"panes": [
			{
				"pane_id": "w137:p1",
				"workspace_id": "w137",
				"tab_id": "t1",
				"cwd": "/home/alice/wtprobe",
				"foreground_cwd": "/home/alice/wtprobe/.claude/worktrees/probe"
			},
			{
				"pane_id": "w137:p2",
				"workspace_id": "w137",
				"tab_id": "t1",
				"cwd": "/home/alice/legacy"
			},
			{
				"pane_id": "w137:p3",
				"workspace_id": "w137",
				"tab_id": "t1",
				"cwd": "/home/alice/empty-fg",
				"foreground_cwd": ""
			}
		]
	}`
	var snap Snapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if len(snap.Panes) != 3 {
		t.Fatalf("got %d panes, want 3", len(snap.Panes))
	}
	if got := snap.Panes[0].ForegroundCwd; got != "/home/alice/wtprobe/.claude/worktrees/probe" {
		t.Fatalf("panes[0].ForegroundCwd = %q, want worktree path", got)
	}
	if got := snap.Panes[0].WorkCwd(); got != "/home/alice/wtprobe/.claude/worktrees/probe" {
		t.Fatalf("panes[0].WorkCwd() = %q, want foreground_cwd", got)
	}
	if got := snap.Panes[1].ForegroundCwd; got != "" {
		t.Fatalf("panes[1].ForegroundCwd = %q, want empty", got)
	}
	if got := snap.Panes[1].WorkCwd(); got != "/home/alice/legacy" {
		t.Fatalf("panes[1].WorkCwd() = %q, want fallback cwd", got)
	}
	if got := snap.Panes[2].WorkCwd(); got != "/home/alice/empty-fg" {
		t.Fatalf("panes[2].WorkCwd() = %q, want fallback cwd", got)
	}
}

// Review R1 #16: A partial JSON snapshot missing the "panes" field (e.g. only
// {"version":"0.8.0","server_id":"svc-1"}) must return an error instead of
// decoding as empty Panes and causing all live agents to be inferred exited;
// an explicit empty "panes":[] must still succeed.
func TestR2_16_HerdrSnapshotMissingPanesRejected(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	var respPayload string
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			if req.Method == "session.snapshot" {
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":` + respPayload + `}` + "\n"))
			}
		}()
		return true
	})
	c := dialTest(t, srv)

	// Case 1: missing "panes" field -> MUST error!
	respPayload = `{"snapshot":{"version":"0.8.0","server_id":"svc-1","workspaces":[]}}`
	cli, err := Dial(context.Background(), c, "/run/herdr-test.sock")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if snap, err := cli.Snapshot(context.Background()); err == nil {
		cli.Close()
		t.Fatalf("Review #16: expected error for snapshot missing 'panes' field, got snap=%+v", snap)
	}
	cli.Close()

	// Case 2: explicit "panes": null -> MUST error!
	respPayload = `{"snapshot":{"version":"0.8.0","server_id":"svc-1","workspaces":[],"panes":null}}`
	cliNull, err := Dial(context.Background(), c, "/run/herdr-test.sock")
	if err != nil {
		t.Fatalf("Dial null: %v", err)
	}
	if snap, err := cliNull.Snapshot(context.Background()); err == nil {
		cliNull.Close()
		t.Fatalf("Review #16: expected error for snapshot with panes:null, got snap=%+v", snap)
	}
	cliNull.Close()

	// Case 3 (P1-11): missing "workspaces" field -> MUST error!
	respPayload = `{"snapshot":{"version":"0.8.0","server_id":"svc-1","panes":[]}}`
	cliNoWS, err := Dial(context.Background(), c, "/run/herdr-test.sock")
	if err != nil {
		t.Fatalf("Dial no workspaces: %v", err)
	}
	if snap, err := cliNoWS.Snapshot(context.Background()); err == nil {
		cliNoWS.Close()
		t.Fatalf("P1-11: expected error for snapshot missing 'workspaces' field, got snap=%+v", snap)
	}
	cliNoWS.Close()

	// Case 4 (P1-11): explicit "workspaces": null -> MUST error!
	respPayload = `{"snapshot":{"version":"0.8.0","server_id":"svc-1","workspaces":null,"panes":[]}}`
	cliNullWS, err := Dial(context.Background(), c, "/run/herdr-test.sock")
	if err != nil {
		t.Fatalf("Dial null workspaces: %v", err)
	}
	if snap, err := cliNullWS.Snapshot(context.Background()); err == nil {
		cliNullWS.Close()
		t.Fatalf("P1-11: expected error for snapshot with workspaces:null, got snap=%+v", snap)
	}
	cliNullWS.Close()

	// Case 5: explicit "workspaces": [] and "panes": [] -> MUST succeed!
	respPayload = `{"snapshot":{"version":"0.8.0","server_id":"svc-1","workspaces":[],"panes":[]}}`
	cli2, err := Dial(context.Background(), c, "/run/herdr-test.sock")
	if err != nil {
		t.Fatalf("Dial 2: %v", err)
	}
	defer cli2.Close()
	snap2, err := cli2.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Review #16 / P1-11: explicit empty workspaces:[] + panes:[] must succeed, got err=%v", err)
	}
	if snap2 == nil || snap2.Panes == nil || len(snap2.Panes) != 0 || snap2.Workspaces == nil || len(snap2.Workspaces) != 0 {
		t.Fatalf("expected non-nil empty Panes and Workspaces slices, got %+v", snap2)
	}
}

func TestSnapshotDoesNotBackfillColsFromLayouts(t *testing.T) {
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	respPayload := `{"snapshot":{"version":"0.9.5","workspaces":[],"panes":[{"pane_id":"p1","tab_id":"t1","workspace_id":"w1"},{"pane_id":"p2","tab_id":"t1","workspace_id":"w1","cols":77}],"agents":[{"pane_id":"p1","tab_id":"t1","workspace_id":"w1","agent":"agy"},{"pane_id":"p2","tab_id":"t1","workspace_id":"w1","agent":"agy","cols":77}],"layouts":[{"workspace_id":"w1","tab_id":"t1","panes":[{"pane_id":"p1","focused":true,"rect":{"x":0,"y":0,"width":112,"height":40}},{"pane_id":"p2","focused":false,"rect":{"x":112,"y":0,"width":88,"height":40}}]}]}}`
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			line, _ := bufio.NewReader(ch).ReadBytes('\n')
			var req struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(line, &req)
			_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":` + respPayload + "}\n"))
		}()
		return true
	})
	c := dialTest(t, srv)
	cli, err := Dial(context.Background(), c, "/run/herdr-layout.sock")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cli.Close()
	snap, err := cli.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.Panes[0].Cols != 0 {
		t.Fatalf("Panes[0].Cols = %d, want 0 (must not copy layout rect.width)", snap.Panes[0].Cols)
	}
	if snap.Panes[1].Cols != 77 {
		t.Fatalf("Panes[1].Cols = %d, want explicit 77 preserved", snap.Panes[1].Cols)
	}
	if snap.Agents[0].Cols != 0 {
		t.Fatalf("Agents[0].Cols = %d, want 0 (must not copy layout rect.width)", snap.Agents[0].Cols)
	}
	if snap.Agents[1].Cols != 77 {
		t.Fatalf("Agents[1].Cols = %d, want explicit 77 preserved", snap.Agents[1].Cols)
	}
}

func TestCreateAndSplitUseExtendedTimeout(t *testing.T) {
	if createCallTimeout != 30*time.Second {
		t.Fatalf("default createCallTimeout = %v, want 30s", createCallTimeout)
	}
	oldCall, oldCreate := callTimeout, createCallTimeout
	callTimeout = 60 * time.Millisecond
	createCallTimeout = 500 * time.Millisecond
	t.Cleanup(func() {
		callTimeout = oldCall
		createCallTimeout = oldCreate
	})

	const slowReply = 150 * time.Millisecond
	srv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != streamLocal {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			line, err := bufio.NewReader(ch).ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			time.Sleep(slowReply)
			switch req.Method {
			case "workspace.create":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"workspace":{"workspace_id":"w7"},"root_pane":{"pane_id":"w7:p1","terminal_id":"term-7"}}}` + "\n"))
			case "pane.split":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"type":"pane_info","pane":{"pane_id":"w7:p2","workspace_id":"w7","terminal_id":"term-8"}}}` + "\n"))
			}
		}()
		return true
	})

	c := dialTest(t, srv)
	ctx := context.Background()

	// CreateWorkspaceWithEnv succeeds past callTimeout (60ms) within createCallTimeout (500ms).
	cl1, err := Dial(ctx, c, "/run/herdr-slow.sock")
	if err != nil {
		t.Fatalf("Dial 1: %v", err)
	}
	ws, pane, termID, err := cl1.CreateWorkspaceWithEnv(ctx, "/tmp", "slow", nil)
	cl1.Close()
	if err != nil || ws != "w7" || pane != "w7:p1" || termID != "term-7" {
		t.Fatalf("CreateWorkspaceWithEnv slow: ws=%q pane=%q term=%q err=%v", ws, pane, termID, err)
	}

	// CreateWorkspace (delegates to CreateWorkspaceWithEnv) also succeeds past callTimeout.
	cl2, err := Dial(ctx, c, "/run/herdr-slow.sock")
	if err != nil {
		t.Fatalf("Dial 2: %v", err)
	}
	ws2, pane2, err := cl2.CreateWorkspace(ctx, "/tmp", "slow2")
	cl2.Close()
	if err != nil || ws2 != "w7" || pane2 != "w7:p1" {
		t.Fatalf("CreateWorkspace slow: ws=%q pane=%q err=%v", ws2, pane2, err)
	}

	// SplitPaneWithEnv succeeds past callTimeout within createCallTimeout.
	cl3, err := Dial(ctx, c, "/run/herdr-slow.sock")
	if err != nil {
		t.Fatalf("Dial 3: %v", err)
	}
	sws, spane, sterm, err := cl3.SplitPaneWithEnv(ctx, "w7:p1", "right", "/tmp", nil)
	cl3.Close()
	if err != nil || sws != "w7" || spane != "w7:p2" || sterm != "term-8" {
		t.Fatalf("SplitPaneWithEnv slow: ws=%q pane=%q term=%q err=%v", sws, spane, sterm, err)
	}

	// Shorter caller ctx deadline must still bound both CreateWorkspaceWithEnv and SplitPaneWithEnv.
	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	cl4, err := Dial(ctx, c, "/run/herdr-slow.sock")
	if err != nil {
		t.Fatalf("Dial 4: %v", err)
	}
	if _, _, _, err := cl4.CreateWorkspaceWithEnv(shortCtx, "/tmp", "short", nil); !errors.Is(err, context.DeadlineExceeded) {
		cl4.Close()
		t.Fatalf("CreateWorkspaceWithEnv with shorter ctx: err=%v, want DeadlineExceeded", err)
	}
	cl4.Close()

	shortCtx2, cancel2 := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel2()
	cl5, err := Dial(ctx, c, "/run/herdr-slow.sock")
	if err != nil {
		t.Fatalf("Dial 5: %v", err)
	}
	if _, _, _, err := cl5.SplitPaneWithEnv(shortCtx2, "w7:p1", "right", "/tmp", nil); !errors.Is(err, context.DeadlineExceeded) {
		cl5.Close()
		t.Fatalf("SplitPaneWithEnv with shorter ctx: err=%v, want DeadlineExceeded", err)
	}
	cl5.Close()
}
