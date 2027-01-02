package web

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/perf"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func TestReplyRefusalStoreBoundsAndExpiry(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC().Truncate(time.Second)
	srv := &Server{
		store: db,
		replyRefusals: replyRefusalStore{
			nowFn: func() time.Time { return now },
		},
	}

	// Push 1030 entries (30 over the 1000-entry cap) and prune.
	for i := 1; i <= 1030; i++ {
		if !srv.recordReplyRefusal(ReplyRefusalRecord{
			At:           now.Add(time.Duration(i) * time.Millisecond),
			HostID:       1,
			HostName:     "box",
			Pane:         "%1",
			Agent:        "claude",
			GateType:     "sem",
			Stage:        "pre_submit",
			Reason:       "screen_changed",
			PromptRegion: "Do you want to proceed?\n❯ 1. Yes\n  2. No",
		}) {
			t.Fatalf("recordReplyRefusal %d failed", i)
		}
	}
	srv.pruneReplyRefusalsOnce(ctx)
	recs, err := srv.listAllReplyRefusals(ctx)
	if err != nil {
		t.Fatalf("listAllReplyRefusals: %v", err)
	}
	if len(recs) != replyRefusalMaxEntries {
		t.Fatalf("len(recs) = %d, want %d", len(recs), replyRefusalMaxEntries)
	}
	if recs[0].ID != 1030 || recs[len(recs)-1].ID != 31 {
		t.Fatalf("newest/oldest IDs = (%d, %d), want (1030, 31)", recs[0].ID, recs[len(recs)-1].ID)
	}

	// Add one fresh record at +13d, then prune at +15d from original -> only the fresh one survives.
	freshAt := now.Add(13 * 24 * time.Hour)
	now = freshAt
	if !srv.recordReplyRefusal(ReplyRefusalRecord{
		At:       freshAt,
		HostID:   2,
		HostName: "box2",
		Pane:     "%2",
		Agent:    "codex",
		GateType: "creply",
		Stage:    "before_enter",
		Reason:   "menu_changed",
		KeysSent: 1,
	}) {
		t.Fatalf("recordReplyRefusal fresh failed")
	}
	now = now.Add(2 * 24 * time.Hour)
	srv.pruneReplyRefusalsOnce(ctx)
	recs, err = srv.listAllReplyRefusals(ctx)
	if err != nil {
		t.Fatalf("listAllReplyRefusals after prune: %v", err)
	}
	if len(recs) != 1 || recs[0].Reason != "menu_changed" || recs[0].Agent != "codex" {
		t.Fatalf("after 15d expected only 1 fresh record, got %+v", recs)
	}

	// Verify promptRegionOnlyFromScreen strips status bar / full-screen chrome.
	fullScreen := strings.Join([]string{
		"● SECRET CONVERSATION LINE ABOVE",
		"────────────────────────────────────────────────────────",
		" Bash command",
		"   echo ok",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No",
		" Esc to cancel",
		"────────────────────────────────────────────────────────",
		"  Opus 5.5·H │ Ctx 148.0K │ $3.55 (33m)",
	}, "\n")
	region, pstruct := promptRegionOnlyFromScreen([]byte(fullScreen))
	if pstruct == nil || region == "" {
		t.Fatalf("expected prompt region and struct to be extracted")
	}
	if strings.Contains(region, "SECRET CONVERSATION") || strings.Contains(region, "Opus 5.5") {
		t.Fatalf("prompt region leaked non-prompt screen lines:\n%s", region)
	}
}

func TestAdminReplyRefusalsAuthAndPerfBreakdown(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "bob")
	anon := &client{h: h}

	// Non-admin access refused: 401 anon, 403 member.
	mustStatus(t, anon.do("GET", "/api/admin/reply-refusals", nil), http.StatusUnauthorized, "anon GET /api/admin/reply-refusals")
	mustStatus(t, member.do("GET", "/api/admin/reply-refusals", nil), http.StatusForbidden, "member GET /api/admin/reply-refusals")

	// Record refusals for multiple reasons and agents.
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:       10,
		HostName:     "prod-a",
		Pane:         "%1",
		Agent:        "claude",
		GateType:     "sem",
		Stage:        "before_enter",
		KeyIndex:     2,
		Reason:       "partial_sent",
		KeysSent:     1,
		PromptRegion: "Do you want to proceed?\n❯ 1. Yes\n  2. No",
	})
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:   10,
		HostName: "prod-a",
		Pane:     "%2",
		Agent:    "codex",
		GateType: "creply",
		Stage:    "pre_submit",
		Reason:   "not_waiting",
	})
	h.srv.recordReplyRefusal(ReplyRefusalRecord{
		HostID:   11,
		HostName: "prod-b",
		Pane:     "%3",
		Agent:    "devin",
		GateType: "dreply",
		Stage:    "before_enter",
		Reason:   "menu_changed",
	})

	// Admin reads refusal list + counts by reason.
	r := admin.do("GET", "/api/admin/reply-refusals", nil)
	mustStatus(t, r, http.StatusOK, "admin GET /api/admin/reply-refusals")
	var body struct {
		Records        []ReplyRefusalRecord `json:"records"`
		ByReason       map[string]int       `json:"by_reason"`
		RetentionHours int                  `json:"retention_hours"`
		MaxRecords     int                  `json:"max_records"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("unmarshal reply-refusals: %v", err)
	}
	if len(body.Records) != 3 || body.RetentionHours != 14*24 || body.MaxRecords != 1000 {
		t.Fatalf("unexpected reply-refusals response: %+v", body)
	}
	if body.Records[0].Reason != "menu_changed" || body.Records[2].Reason != "partial_sent" || body.Records[2].KeysSent != 1 {
		t.Fatalf("unexpected records order/fields: %+v", body.Records)
	}
	if body.ByReason["partial_sent"] != 1 || body.ByReason["not_waiting"] != 1 || body.ByReason["menu_changed"] != 1 {
		t.Fatalf("unexpected by_reason: %+v", body.ByReason)
	}

	// Verify /api/admin/perf exposes reply.refused broken down by reason.
	pr := admin.do("GET", "/api/admin/perf", nil)
	mustStatus(t, pr, http.StatusOK, "admin GET /api/admin/perf")
	var snap perf.Snapshot
	if err := json.Unmarshal(pr.Body, &snap); err != nil {
		t.Fatalf("unmarshal perf: %v", err)
	}
	refOp, ok := snap.Ops["reply.refused"]
	if !ok || refOp.Count != 3 {
		t.Fatalf("expected reply.refused count=3 in perf snapshot, got %+v", refOp)
	}
	if refOp.Outcomes["partial_sent"] != 1 || refOp.Outcomes["not_waiting"] != 1 || refOp.Outcomes["menu_changed"] != 1 {
		t.Fatalf("unexpected reply.refused outcomes in perf: %+v", refOp.Outcomes)
	}

	// Also verify gatedOutcome maps exit 20/21/22/23 cleanly.
	for code, want := range map[int]string{
		20:                "menu_changed",
		21:                "menu_unreadable",
		exitTmuxPaneMoved: "pane_moved",
		exitPartialSent:   "partial_sent",
	} {
		if got := gatedOutcome(&sshx.ExitError{Status: code}, "reply"); got != want {
			t.Errorf("gatedOutcome(exit %d) = %q, want %q", code, got, want)
		}
	}
}

func TestCorraldSemanticGateCapabilityNegotiation(t *testing.T) {
	newEnv := func(t *testing.T, features []string, onRPC func(conn net.Conn, req proto.Request)) (*Server, *term.Session, *atomic.Int32) {
		t.Helper()
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		ctx := context.Background()
		u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
		if err != nil {
			t.Fatal(err)
		}
		h, err := st.CreateHost(ctx, &store.Host{
			OwnerID: u.ID, Name: "box", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
		})
		if err != nil {
			t.Fatal(err)
		}
		manifestBytes, _ := proto.MarshalManifest(proto.DefaultManifest())
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           h.ID,
			State:            gw.StateRunning,
			BoundFingerprint: "fp-sem",
			BoundUsername:    "alice",
			BoundGateway:     "gw-sem",
			ManifestJSON:     string(manifestBytes),
			Version:          "0.4.0",
			Release:          2000,
		}); err != nil {
			t.Fatal(err)
		}
		_ = st.RecordSSHVerified(ctx, h.ID, "fp-sem", "alice")

		sockDir, err := os.MkdirTemp("", "csem-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "d.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer conn.Close()
					for {
						var req proto.Request
						if err := proto.ReadJSON(conn, &req); err != nil {
							return
						}
						switch req.Method {
						case proto.MethodDaemonHello:
							resBytes, _ := json.Marshal(proto.HelloResult{
								Version:  "0.4.0",
								Release:  2000,
								Protocol: proto.Protocol,
								Epoch:    "ep-sem",
								PID:      os.Getpid(),
								Manifest: proto.DefaultManifest(),
								Features: features,
								State:    proto.StateRunning,
							})
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						case proto.MethodDaemonHealth:
							resBytes, _ := json.Marshal(proto.HealthResult{
								Caps: map[string]string{"locate": "ok", "tails": "ok", "pane.send": "ok", "pane.answer": "ok"},
							})
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						case proto.MethodDaemonResume:
							resBytes, _ := json.Marshal(proto.ResumeResult{Epoch: "ep-sem"})
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
						case proto.MethodAgentWatch:
							_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: json.RawMessage(`{}`)})
						default:
							onRPC(conn, req)
						}
					}
				}(c)
			}
		}()

		var sshCount atomic.Int32
		sshSrv := testutil.StartSSHServer(t, "alice", "pass", t.TempDir())
		sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				sshCount.Add(1)
				_, _ = ch.Write([]byte("ssh-fallback\n"))
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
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
		sshClient, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
			User:            "alice",
			Auth:            []ssh.AuthMethod{ssh.Password("pass")},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if err != nil {
			t.Fatalf("dial ssh: %v", err)
		}
		t.Cleanup(func() { _ = sshClient.Close() })
		dist := &gw.Dist{
			Version:      "0.4.0",
			Release:      2000,
			Manifest:     proto.DefaultManifest(),
			ManifestHash: "mh",
		}
		mgr := gw.NewManager(gw.ManagerConfig{
			Store:               st,
			SSH:                 &testGatedSSHProvider{client: sshClient, fp: "fp-sem", user: "alice"},
			Dist:                dist,
			GatewayID:           "gw-sem",
			GatewayVersion:      "0.4.0",
			CapFailureThreshold: 3,
			ProbeOverride: func(ctx context.Context, c *ssh.Client) (*gw.HostProbe, error) {
				return &gw.HostProbe{
					OS:           "Linux",
					Arch:         runtime.GOARCH,
					MachineID:    "aabbccddeeff",
					Home:         sockDir,
					UID:          strconv.Itoa(os.Geteuid()),
					HomeWritable: true,
					LibDir:       sockDir,
					StateDir:     sockDir,
					SocketPath:   sockPath,
					HasSymlink:   true,
					HasInstall:   true,
				}, nil
			},
		})
		t.Cleanup(mgr.Close)
		mgr.OnHostConnected(ctx, u.ID, h.ID, "alice", "fp-sem", "alice", sshClient)
		if _, ok := mgr.ClientForCap(u.ID, h.ID, "pane.answer"); !ok {
			t.Fatal("expected corrald client to be connected for pane.answer")
		}
		tm := term.NewManager(time.Hour, 10)
		t.Cleanup(func() { tm.Shutdown() })
		res, err := tm.Reserve(u.ID)
		if err != nil {
			t.Fatal(err)
		}
		sess, err := tm.Start(ctx, res, u.ID, h.ID, "box", sshClient, term.StartOptions{Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		sess.SetPersistence(store.PersistTmux)
		sess.TmuxSession = "work"
		sess.SetTmuxIdentity("$0", "504", "/tmp/tmux-1000/default")
		srv := &Server{store: st}
		srv.setCorraldManager(mgr)
		return srv, sess, &sshCount
	}

	t.Run("old_corrald_without_semantic_feature_disables_sem_gate", func(t *testing.T) {
		oldFeatures := []string{
			proto.FeatureConditionalShutdown,
			proto.FeatureTmuxPaneOwnership,
			proto.FeatureReplyCountdownGate,
		}
		var rpcCount atomic.Int32
		srv, sess, sshCount := newEnv(t, oldFeatures, func(conn net.Conn, req proto.Request) {
			rpcCount.Add(1)
		})
		if srv.corraldSupportsSemanticGate(sess) {
			t.Fatal("expected corraldSupportsSemanticGate=false for old corrald without FeatureReplySemanticGate")
		}
		// Even if sem: were passed directly to runGated, it must fail closed (exit 11) and NEVER fall back to SSH awk.
		semGate := "sem:" + strings.Repeat("a", 64) + ":" + strings.Repeat("b", 64) + ":" + hex.EncodeToString([]byte("toolu_1"))
		_, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate: semGate, Mode: "tmux", Session: "work", Pane: "%1",
			PID: 100, Start: 200, SID: "11111111-1111-4111-8111-111111111111",
			Keys: []string{"Enter"}, What: "reply",
		})
		var exitErr *sshx.ExitError
		if !errors.As(err, &exitErr) || exitErr.Status != 11 {
			t.Fatalf("expected exit 11 (cannot_verify) for sem: on old corrald, got %v", err)
		}
		if sshCount.Load() != 0 || rpcCount.Load() != 0 {
			t.Fatalf("must not hit SSH or RPC for unsupported sem: gate: ssh=%d rpc=%d", sshCount.Load(), rpcCount.Load())
		}
	})

	t.Run("new_corrald_with_semantic_feature_forwards_params_and_refusal_meta", func(t *testing.T) {
		var gotParams proto.PaneSendParams
		semFeatures := append(append([]string(nil), proto.DefaultFeatures()...), proto.FeatureReplySemanticGate, proto.FeatureReplySemanticGateClipped)
		srv, sess, sshCount := newEnv(t, semFeatures, func(conn net.Conn, req proto.Request) {
			if req.Method == proto.MethodPaneSend {
				_ = json.Unmarshal(req.Params, &gotParams)
				resBytes, _ := json.Marshal(proto.PaneSendResult{
					Exit:          exitPartialSent,
					Stage:         "after_key",
					KeyIndex:      1,
					Reason:        "prompt_changed",
					KeysSent:      1,
					PromptRegion:  "Bash command\n  rm -rf x\nDo you want to proceed?\n❯ 1. Yes\n  2. No",
					ParserVersion: convo.PromptSemanticVersion,
				})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		if !srv.corraldSupportsSemanticGate(sess) {
			t.Fatal("expected corraldSupportsSemanticGate=true for corrald advertising FeatureReplySemanticGate")
		}
		semGate := "sem:" + strings.Repeat("a", 64) + ":" + strings.Repeat("b", 64) + ":" + hex.EncodeToString([]byte("toolu_1"))
		var meta *gatedRefusalMeta
		_, err := srv.runGated(context.Background(), sess, gatedReq{
			Gate:       semGate,
			Mode:       "tmux",
			Session:    "work",
			Pane:       "%1",
			PID:        100,
			Start:      200,
			SID:        "11111111-1111-4111-8111-111111111111",
			Keys:       []string{"Down", "Enter"},
			What:       "reply",
			LogPath:    "/home/alice/.claude/projects/p/11111111-1111-4111-8111-111111111111.jsonl",
			PromptKind: string(convo.PromptKindClaudePermission),
			PromptTool: "Bash command",
			RefusalOut: &meta,
		})
		var exitErr *sshx.ExitError
		if !errors.As(err, &exitErr) || exitErr.Status != exitPartialSent {
			t.Fatalf("expected exitPartialSent, got %v", err)
		}
		if sshCount.Load() != 0 {
			t.Fatalf("expected 0 SSH calls, got %d", sshCount.Load())
		}
		if gotParams.Gate != semGate || gotParams.LogPath == "" || gotParams.PromptKind != string(convo.PromptKindClaudePermission) {
			t.Fatalf("unexpected forwarded PaneSendParams: %+v", gotParams)
		}
		if meta == nil || meta.Stage != "after_key" || meta.KeysSent != 1 || meta.Reason != "prompt_changed" || !strings.Contains(meta.PromptRegion, "rm -rf x") {
			t.Fatalf("unexpected refusal metadata: %+v", meta)
		}
	})
}

func TestPaneReplyRepeatsOnlySameInstanceAndState(t *testing.T) {
	last := &paneReply{digest: "d1", instanceID: "toolu_1", stateHash: "s-cursor-on-2"}
	cases := []struct {
		name                string
		digest, inst, state string
		want                bool
	}{
		{"same screen again", "d1", "toolu_1", "s-cursor-on-2", true},
		{"same prompt and state, a timer ticked", "d2", "toolu_1", "s-cursor-on-2", true},
		{"same prompt, next step (Enter after the move)", "d3", "toolu_1", "s-cursor-moved", false},
		{"same prompt, state unknown", "d4", "toolu_1", "", false},
		{"another prompt", "d5", "toolu_2", "s-cursor-on-2", false},
		{"another prompt with a byte-identical screen", "d1", "toolu_2", "s-cursor-on-2", false},
	}
	for _, c := range cases {
		if got := last.repeats(c.digest, "", c.inst, c.state); got != c.want {
			t.Errorf("%s: repeats=%v, want %v", c.name, got, c.want)
		}
	}
}

func TestReplyRefusalBoundsPromptStruct(t *testing.T) {
	long := strings.Repeat("x", 5000)
	opts := make([]convo.PromptOption, 40)
	for i := range opts {
		opts[i] = convo.PromptOption{Number: i + 1, Label: long, Description: long}
	}
	rec := normalizeAndRedactRefusal(ReplyRefusalRecord{
		Reason:       "state_changed",
		PromptStruct: &convo.PromptSemantic{Question: long, Options: opts},
	}, time.Now())
	if rec.PromptStruct == nil {
		t.Fatalf("PromptStruct dropped")
	}
	p := rec.PromptStruct
	if len(p.Question) != replyRefusalMaxField || len(p.Options) != 16 || len(p.Options[0].Description) != replyRefusalMaxField {
		t.Fatalf("not bounded: q=%d opts=%d desc=%d", len(p.Question), len(p.Options), len(p.Options[0].Description))
	}
}
