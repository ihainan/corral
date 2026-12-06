//go:build linux

package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// TestConversationPermissionTmuxTwoWebSessionsEitherCanAnswer verifies end-to-end
// over HTTP + live corrald that two web sessions attached to the same tmux
// session both see the card, either can submit the winning answer (200 OK ->
// hook unblocks with decision), the second gets 409 already_resolved, and audit
// records the answering web session ID and tmux_session_id.
func TestConversationPermissionTmuxTwoWebSessionsEitherCanAnswer(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	sshSrv := h.sshServer(t.TempDir())
	sshSrv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "direct-streamlocal@openssh.com" {
			return false
		}
		var payload struct {
			SocketPath string
			Reserved0  string
			Reserved1  uint32
		}
		if err := ssh.Unmarshal(nc.ExtraData(), &payload); err != nil {
			_ = nc.Reject(ssh.ConnectionFailed, "bad payload")
			return true
		}
		uconn, err := net.Dial("unix", payload.SocketPath)
		if err != nil {
			_ = nc.Reject(ssh.ConnectionFailed, err.Error())
			return true
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			_ = uconn.Close()
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := ch.Read(buf)
				if n > 0 {
					if _, werr := uconn.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		go func() {
			defer ch.Close()
			defer uconn.Close()
			buf := make([]byte, 32<<10)
			for {
				n, rerr := uconn.Read(buf)
				if n > 0 {
					if _, werr := ch.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		return true
	})

	r := alice.do("POST", "/api/hosts", map[string]any{
		"name": "tmux-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	// Start a real in-process corrald daemon with agent.Service (PermissionRegistry).
	// Use a short directory path so the Unix domain socket stays well under sun_path (108 bytes).
	home, err := os.MkdirTemp("", "cp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	uid := uint32(os.Geteuid())
	layout, err := daemon.ResolveLayout(daemon.PathOptions{
		Home:      home,
		UID:       &uid,
		MachineID: "aabbccddeeff",
		TmpBase:   home,
	})
	if err != nil {
		t.Fatalf("daemon.ResolveLayout: %v", err)
	}
	if err := os.MkdirAll(layout.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.SocketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dSrv, err := daemon.NewServer(daemon.ServerConfig{
		Layout:      layout,
		ExpectedUID: &uid,
		Build:       proto.BuildInfo{Version: "0.4.0", Release: 2000, Commit: "test"},
	})
	if err != nil {
		t.Fatalf("daemon.NewServer: %v", err)
	}
	svc, err := agent.Register(dSrv, agent.ServiceOptions{
		LocatorOpts:           agent.LocatorOptions{Home: home, UID: &uid},
		PermissionHoldTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("agent.Register: %v", err)
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	var serveErr error
	go func() {
		defer close(serveDone)
		serveErr = dSrv.Serve(serveCtx)
	}()
	t.Cleanup(func() {
		serveCancel()
		<-serveDone
	})
	// Wait for socket to listen.
	sockDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(sockDeadline) {
		select {
		case <-serveDone:
			t.Fatalf("daemon.Serve exited early: %v", serveErr)
		default:
		}
		if _, err := os.Stat(layout.SocketPath); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(layout.SocketPath); err != nil {
		t.Fatalf("daemon socket not ready at %s: %v", layout.SocketPath, err)
	}

	// Open two web sessions for Alice on the same host, both attached to tmux $7.
	openTmuxSess := func(name, tmuxID, sock string) string {
		t.Helper()
		resp := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
		mustStatus(t, resp, 201, "open session")
		sid := resp.json()["id"].(string)
		sess, err := h.srv.terms.Get(aliceID, sid)
		if err != nil {
			t.Fatal(err)
		}
		sess.Persistence = store.PersistTmux
		sess.TmuxSession = name
		sess.TmuxSocket = sock
		sess.SetTmuxSessionID(tmuxID)
		return sid
	}
	sess1 := openTmuxSess("claude-work", "$7", "/tmp/tmux.sock")
	sess2 := openTmuxSess("claude-work", "$7", "/tmp/tmux.sock")
	sessDiffID := openTmuxSess("claude-work", "$8", "/tmp/tmux.sock")

	s1, _ := h.srv.terms.Get(aliceID, sess1)
	sshClient := s1.Client()
	if sshClient == nil {
		t.Fatal("expected live SSH client on test session")
	}

	// Connect gw.Manager to our in-process corrald over the test SSH server.
	ctx := context.Background()
	fp := "fp-perm"
	if k, kerr := h.srv.store.HostKey(ctx, aliceID, hostID); kerr == nil && k.Fingerprint != "" {
		fp = k.Fingerprint
	}
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := h.srv.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostID, State: gw.StateRunning, BoundFingerprint: fp,
		BoundUsername: "alice", BoundGateway: "gw-perm", ManifestJSON: string(mb),
		Version: "0.4.0", Release: 2000,
	}); err != nil {
		t.Fatal(err)
	}
	_ = h.srv.store.RecordSSHVerified(ctx, hostID, fp, "alice")

	mgr := gw.NewManager(gw.ManagerConfig{
		Store:          h.srv.store,
		SSH:            &testGatedSSHProvider{client: sshClient, fp: fp, user: "alice"},
		Dist:           &gw.Dist{Version: "0.4.0", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
		GatewayID:      "gw-perm",
		GatewayVersion: "0.4.0",
		ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
			return &gw.HostProbe{
				OS: "Linux", Arch: runtime.GOARCH, MachineID: "aabbccddeeff", Home: home, UID: strconv.Itoa(int(uid)),
				HomeWritable: true, LibDir: layout.LibDir, StateDir: layout.StateDir, SocketPath: layout.SocketPath,
				HasSymlink: true, HasInstall: true,
			}, nil
		},
	})
	t.Cleanup(func() { mgr.Close() })
	mgr.SetPermissionCallbacks(
		h.srv.onCorraldPermissionRequest,
		h.srv.onCorraldPermissionResolved,
		h.srv.permHooks.currentSeq,
		h.srv.onCorraldPermissionSync,
	)
	h.srv.corrald = mgr
	mgr.OnHostConnected(ctx, aliceID, hostID, "alice", fp, "alice", sshClient)

	// Wait until gw.Manager finishes connecting to corrald.
	connDL := time.Now().Add(5 * time.Second)
	for time.Now().Before(connDL) {
		if _, ok := mgr.PermissionHookTargetForHost(aliceID, hostID); ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, ok := mgr.PermissionHookTargetForHost(aliceID, hostID); !ok {
		t.Fatal("gw.Manager did not connect to in-process corrald")
	}

	// Register a tmux launch target ($7, /tmp/tmux.sock, %4) and fire a real hook request.
	launchTok, err := newPermLaunchToken()
	if err != nil {
		t.Fatal(err)
	}
	h.srv.permHooks.registerLaunch(launchTok, permLaunchTarget{
		OwnerID:     aliceID,
		HostID:      hostID,
		TmuxSession: "claude-work",
		TmuxSocket:  "/tmp/tmux.sock",
	})
	h.srv.permHooks.updateTmuxLaunch(launchTok, "$7", "%4")

	hookResCh := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := svc.Permissions().Register(serveCtx, nil, proto.PermissionRegisterParams{
			LaunchToken: launchTok,
			SessionID:   "55555555-5555-5555-5555-555555555555",
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"echo ok"}`),
		})
		hookResCh <- res
	}()

	// Wait for the permission.request event to reach h.srv.permHooks on BOTH web sessions.
	var reqID string
	s2, _ := h.srv.terms.Get(aliceID, sess2)
	sDiff, _ := h.srv.terms.Get(aliceID, sessDiffID)
	evDL := time.Now().Add(3 * time.Second)
	for time.Now().Before(evDL) {
		var a1, a2 convoAnswer
		h.srv.attachConversationPermission(s1, "", &convoState{agent: "claude"}, &a1)
		h.srv.attachConversationPermission(s2, "", &convoState{agent: "claude"}, &a2)
		if a1.PermissionRequest != nil && a2.PermissionRequest != nil && a1.PermissionRequest.ID == a2.PermissionRequest.ID {
			reqID = a1.PermissionRequest.ID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if reqID == "" {
		t.Fatal("both web sessions attached to tmux $7 did not see the pending permission card")
	}

	// Same-name different-id session ($8) must NOT see the card and gets 404.
	var aDiff convoAnswer
	h.srv.attachConversationPermission(sDiff, "", &convoState{agent: "claude"}, &aDiff)
	if aDiff.PermissionRequest != nil {
		t.Fatalf("different tmux session id ($8) saw card: %+v", aDiff.PermissionRequest)
	}
	respDiff := alice.do("POST", "/api/sessions/"+sessDiffID+"/conversation/permission", map[string]any{
		"request_id": reqID,
		"behavior":   "allow",
	})
	mustStatus(t, respDiff, http.StatusNotFound, "different tmux session id refused")

	// Tab 2 (NOT tab 1) submits the winning answer -> 200 OK!
	respWin := alice.do("POST", "/api/sessions/"+sess2+"/conversation/permission", map[string]any{
		"request_id": reqID,
		"behavior":   "allow",
	})
	mustStatus(t, respWin, http.StatusOK, "tab 2 answer wins")

	// Hook unblocks with allow decision.
	select {
	case hr := <-hookResCh:
		if hr.Action != proto.PermissionActionDecision || hr.Reason != proto.PermissionReasonCorral {
			t.Fatalf("hook result = (%q, %q), want (decision, corral)", hr.Action, hr.Reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hook did not unblock after tab 2 answered")
	}

	// Tab 1 answering second gets 409 already_resolved (first answer wins).
	respSecond := alice.do("POST", "/api/sessions/"+sess1+"/conversation/permission", map[string]any{
		"request_id": reqID,
		"behavior":   "deny",
	})
	mustStatus(t, respSecond, http.StatusConflict, "tab 1 second answer loses")

	// Audit records the winning web session (sess2) and tmux_session_id ($7).
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, 200, "list audit")
	rawAudit := string(auditResp.Body)
	if !strings.Contains(rawAudit, sess2) || !strings.Contains(rawAudit, `"outcome":"answered"`) || !strings.Contains(rawAudit, `"tmux_session_id":"$7"`) {
		t.Fatalf("audit missing answering web session (%s) or tmux_session_id $7: %s", sess2, rawAudit)
	}
}
