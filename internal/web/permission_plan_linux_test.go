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

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/agent"
	"github.com/ihainan/corral/internal/corrald/daemon"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// TestConversationPermissionExitPlanModeEndToEnd verifies the full structured
// ExitPlanMode pipeline over HTTP + live in-process corrald:
//   - register main-agent ExitPlanMode with plan, planFilePath, permission_suggestions, plan_truncated
//   - attachConversationPermission exposes all fields + session available_modes
//   - POST /api/sessions/{id}/conversation/permission answers acceptEdits, default, auto, and deny+feedback
//   - corrald returns exact hookSpecificOutput JSON for each choice
//   - audit log records session.permission_answer with tool=ExitPlanMode and choice (never leaking plan or feedback)
//   - POST /api/sessions/{id}/conversation/permission/release releases ExitPlanMode cleanly to terminal
func TestConversationPermissionExitPlanModeEndToEnd(t *testing.T) {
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
		"name": "plan-box", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
		"persistence": "none",
	})
	mustStatus(t, r, 201, "create host")
	hostID := int64(r.json()["id"].(float64))
	aliceID := int64(alice.do("GET", "/api/me", nil).json()["id"].(float64))

	home, err := os.MkdirTemp("", "cp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	uid := uint32(os.Geteuid())
	layout, err := daemon.ResolveLayout(daemon.PathOptions{
		Home:      home,
		UID:       &uid,
		MachineID: "112233445566",
		TmpBase:   home,
	})
	if err != nil {
		t.Fatal(err)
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
		t.Fatal(err)
	}
	svc, err := agent.Register(dSrv, agent.ServiceOptions{
		LocatorOpts:           agent.LocatorOptions{Home: home, UID: &uid},
		PermissionHoldTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = dSrv.Serve(serveCtx)
	}()
	t.Cleanup(func() {
		serveCancel()
		<-serveDone
	})
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(15 * time.Millisecond) {
		if _, err := os.Stat(layout.SocketPath); err == nil {
			break
		}
	}

	resp := alice.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, resp, 201, "open session")
	sessID := resp.json()["id"].(string)
	sess, err := h.srv.terms.Get(aliceID, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence(store.PersistTmux)
	sess.TmuxSession = "plan-work"
	sess.TmuxSocket = "/tmp/tmux.sock"
	sess.SetTmuxSessionID("$9")

	ctx := context.Background()
	fp := "fp-plan"
	if k, kerr := h.srv.store.HostKey(ctx, aliceID, hostID); kerr == nil && k.Fingerprint != "" {
		fp = k.Fingerprint
	}
	mb, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := h.srv.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostID, State: gw.StateRunning, BoundFingerprint: fp,
		BoundUsername: "alice", BoundGateway: "gw-plan", ManifestJSON: string(mb),
		Version: "0.4.0", Release: 2000,
	}); err != nil {
		t.Fatal(err)
	}

	_ = h.srv.store.RecordSSHVerified(ctx, hostID, fp, "alice")

	mgr := gw.NewManager(gw.ManagerConfig{
		Store:          h.srv.store,
		SSH:            &testGatedSSHProvider{client: sess.Client(), fp: fp, user: "alice"},
		Dist:           &gw.Dist{Version: "0.4.0", Release: 2000, Manifest: proto.DefaultManifest(), ManifestHash: "mh"},
		GatewayID:      "gw-plan",
		GatewayVersion: "0.4.0",
		ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
			return &gw.HostProbe{
				OS: "Linux", Arch: runtime.GOARCH, MachineID: "112233445566", Home: home, UID: strconv.Itoa(int(uid)),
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
	h.srv.setCorraldManager(mgr)
	mgr.OnHostConnected(ctx, aliceID, hostID, "alice", fp, "alice", sess.Client())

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

	launchTok, err := h.srv.permHooks.mintLaunchToken(permLaunchTarget{
		OwnerID:       aliceID,
		HostID:        hostID,
		TmuxSocket:    "/tmp/tmux.sock",
		TmuxSessionID: "$9",
		TmuxPane:      "%1",
	})
	if err != nil {
		t.Fatal(err)
	}

	cl := convo.NewClaude()
	cl.Feed([]byte(`{"type":"user","uuid":"u1","permissionMode":"auto","message":{"role":"user","content":"plan"}}` + "\n"))

	runChoice := func(t *testing.T, name string, body map[string]any, wantChoice, wantBehavior, wantMode, wantMsg string) {
		t.Helper()
		hookRes := make(chan proto.PermissionRegisterResult, 1)
		go func() {
			res, _ := svc.Permissions().Register(context.Background(), nil, proto.PermissionRegisterParams{
				LaunchToken:           launchTok,
				SessionID:             "claude-plan-sess",
				PermissionMode:        "plan",
				ToolName:              "ExitPlanMode",
				ToolInput:             json.RawMessage(`{"plan":"# SECRET_PLAN_BODY\n1. Do work","planFilePath":"/home/u/.claude/plans/p.md"}`),
				PermissionSuggestions: json.RawMessage(`[{"type":"setMode","mode":"auto","destination":"session"}]`),
				PlanTruncated:         true,
			})
			hookRes <- res
		}()

		var reqID string
		var gotCard *convoPermissionRequest
		for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(15 * time.Millisecond) {
			var ans convoAnswer
			h.srv.attachConversationPermission(sess, "%1", &convoState{agent: "claude", parser: cl}, &ans)
			if ans.PermissionRequest != nil && ans.PermissionRequest.ToolName == "ExitPlanMode" {
				reqID = ans.PermissionRequest.ID
				gotCard = ans.PermissionRequest
				break
			}
		}
		if reqID == "" {
			t.Fatalf("%s: ExitPlanMode card did not reach conversation", name)
		}
		if !gotCard.PlanTruncated || len(gotCard.AvailableModes) != 1 || gotCard.AvailableModes[0] != "auto" {
			t.Fatalf("%s: unexpected card metadata: %+v", name, gotCard)
		}

		reqBody := map[string]any{"request_id": reqID, "pane": "%1"}
		for k, v := range body {
			reqBody[k] = v
		}
		res := alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission", reqBody)
		mustStatus(t, res, http.StatusOK, name)
		j := res.json()
		if j["choice"] != wantChoice || j["behavior"] != wantBehavior {
			t.Fatalf("%s: HTTP response = %+v, want choice=%q behavior=%q", name, j, wantChoice, wantBehavior)
		}

		regOut := <-hookRes
		if regOut.Action != proto.PermissionActionDecision {
			t.Fatalf("%s: hook result = %+v, want decision", name, regOut)
		}
		var out struct {
			HookSpecificOutput struct {
				HookEventName string `json:"hookEventName"`
				Decision      struct {
					Behavior           string                          `json:"behavior"`
					Message            string                          `json:"message"`
					UpdatedInput       map[string]any                  `json:"updatedInput"`
					UpdatedPermissions []proto.PermissionUpdateSetMode `json:"updatedPermissions"`
				} `json:"decision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(regOut.Output, &out); err != nil {
			t.Fatalf("%s: unmarshal hook output: %v", name, err)
		}
		dec := out.HookSpecificOutput.Decision
		if dec.Behavior != wantBehavior {
			t.Fatalf("%s: hook behavior = %q, want %q", name, dec.Behavior, wantBehavior)
		}
		if wantBehavior == proto.PermissionBehaviorAllow {
			if dec.UpdatedInput["planFilePath"] != "/home/u/.claude/plans/p.md" {
				t.Fatalf("%s: updatedInput = %+v", name, dec.UpdatedInput)
			}
			if len(dec.UpdatedPermissions) != 1 || dec.UpdatedPermissions[0].Mode != wantMode || dec.UpdatedPermissions[0].Destination != "session" {
				t.Fatalf("%s: updatedPermissions = %+v, want setMode/%s/session", name, dec.UpdatedPermissions, wantMode)
			}
		} else {
			if dec.Message != wantMsg {
				t.Fatalf("%s: hook deny message = %q, want %q", name, dec.Message, wantMsg)
			}
		}
	}

	runChoice(t, "acceptEdits", map[string]any{"behavior": "allow", "mode": "acceptEdits"}, "acceptEdits", "allow", "acceptEdits", "")
	runChoice(t, "default", map[string]any{"behavior": "allow", "mode": "default"}, "default", "allow", "default", "")
	runChoice(t, "auto", map[string]any{"behavior": "allow", "mode": "auto"}, "auto", "allow", "auto", "")
	runChoice(t, "keep_planning", map[string]any{"behavior": "deny", "message": "SECRET_FEEDBACK_TEXT"}, "keep_planning", "deny", "", "SECRET_FEEDBACK_TEXT")

	// Verify audit entries for all four choices and ensure no plan/feedback leaked.
	auditResp := admin.do("GET", "/api/admin/audit?action=session.permission_answer", nil)
	mustStatus(t, auditResp, http.StatusOK, "list audit")
	rawAudit := string(auditResp.Body)
	if strings.Contains(rawAudit, "SECRET_PLAN_BODY") || strings.Contains(rawAudit, "SECRET_FEEDBACK_TEXT") {
		t.Fatalf("audit log leaked private content: %s", rawAudit)
	}
	for _, want := range []string{`"choice":"acceptEdits"`, `"choice":"default"`, `"choice":"auto"`, `"choice":"keep_planning"`} {
		if !strings.Contains(rawAudit, want) {
			t.Fatalf("audit log missing %s: %s", want, rawAudit)
		}
	}
	if !strings.Contains(rawAudit, `"tool":"ExitPlanMode"`) {
		t.Fatalf("audit log missing tool ExitPlanMode: %s", rawAudit)
	}

	// Verify explicit release to terminal works for ExitPlanMode.
	relHook := make(chan proto.PermissionRegisterResult, 1)
	go func() {
		res, _ := svc.Permissions().Register(context.Background(), nil, proto.PermissionRegisterParams{
			LaunchToken:    launchTok,
			SessionID:      "claude-plan-sess",
			PermissionMode: "plan",
			ToolName:       "ExitPlanMode",
			ToolInput:      json.RawMessage(`{"plan":"# Plan to release"}`),
		})
		relHook <- res
	}()
	var relID string
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(15 * time.Millisecond) {
		var ans convoAnswer
		h.srv.attachConversationPermission(sess, "%1", &convoState{agent: "claude", parser: cl}, &ans)
		if ans.PermissionRequest != nil && ans.PermissionRequest.ToolName == "ExitPlanMode" {
			relID = ans.PermissionRequest.ID
			break
		}
	}
	if relID == "" {
		t.Fatal("ExitPlanMode release test request did not appear")
	}
	relResp := alice.do("POST", "/api/sessions/"+sessID+"/conversation/permission/release", map[string]any{
		"request_id": relID,
		"pane":       "%1",
	})
	mustStatus(t, relResp, http.StatusOK, "release ExitPlanMode")
	relRes := <-relHook
	if relRes.Action != proto.PermissionActionRelease || relRes.Reason != proto.PermissionReasonToTerminal {
		t.Fatalf("release result = %+v, want release/to_terminal", relRes)
	}
}
