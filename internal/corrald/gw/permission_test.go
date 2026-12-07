package gw

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

func TestPermissionHookTargetForHostRequiresFeature(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box1", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}

	manifestBytes, _ := proto.MarshalManifest(proto.DefaultManifest())
	if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID:           h.ID,
		State:            StateRunning,
		Version:          "0.3.2",
		Release:          2000,
		BoundFingerprint: "fp-1",
		BoundUsername:    "alice",
		BoundGateway:     "gw-test",
		ManifestJSON:     string(manifestBytes),
	}); err != nil {
		t.Fatalf("UpsertCorraldHost: %v", err)
	}

	dist := &Dist{Version: "0.3.2", Release: 2000}
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      dist,
		GatewayID: "gw-test",
	})
	defer mgr.Close()

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	cl := NewClient(a, nil)
	defer cl.Close()

	key := isolatedConnKey("fp-1", "alice", h.ID)
	sc := newSharedConn(key)
	sc.client = cl
	sc.libDir = "/home/alice/.local/lib/corral"
	sc.socketPath = "/home/alice/.local/state/corral/corrald/aabbccddeeff/corrald.sock"
	sc.hello = &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Manifest: proto.DefaultManifest(),
		Features: []string{proto.FeatureReplySemanticGate}, // NO FeaturePermissionHook
	}
	sc.hostRefs[h.ID] = &hostRef{HostID: h.ID, OwnerID: u.ID, CorralUser: "alice"}

	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	if tgt, ok := mgr.PermissionHookTargetForHost(u.ID, h.ID); ok {
		t.Fatalf("expected no hook target without FeaturePermissionHook, got %+v", tgt)
	}

	// Now advertise FeaturePermissionHook -> target returned.
	sc.mu.Lock()
	sc.hello.Features = append(sc.hello.Features, proto.FeaturePermissionHook)
	sc.mu.Unlock()

	tgt, ok := mgr.PermissionHookTargetForHost(u.ID, h.ID)
	if !ok {
		t.Fatal("expected hook target when FeaturePermissionHook is advertised")
	}
	if tgt.BinPath != "/home/alice/.local/lib/corral/corrald" {
		t.Fatalf("BinPath = %q", tgt.BinPath)
	}
	if tgt.SocketPath != "/home/alice/.local/state/corral/corrald/aabbccddeeff/corrald.sock" {
		t.Fatalf("SocketPath = %q", tgt.SocketPath)
	}
}

func TestClientPermissionListAndDecideRPC(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2; i++ {
			var req proto.Request
			if err := proto.ReadJSON(b, &req); err != nil {
				return
			}
			switch req.Method {
			case proto.MethodPermissionList:
				res, _ := json.Marshal(proto.PermissionListResult{
					Requests: []proto.PermissionRequestInfo{{ID: "p1", ToolName: "Bash"}},
				})
				_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Result: res})
			case proto.MethodPermissionDecide:
				res, _ := json.Marshal(proto.PermissionDecideResult{OK: true, ID: "p1", ResolvedBy: proto.PermissionReasonCorral})
				_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Result: res})
			}
		}
	}()

	cl := NewClient(a, nil)
	defer cl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	list, err := cl.PermissionList(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "p1" {
		t.Fatalf("PermissionList = (%v, %v)", list, err)
	}
	dec, err := cl.PermissionDecide(ctx, proto.PermissionDecideParams{ID: "p1", Behavior: proto.PermissionBehaviorAllow})
	if err != nil || dec == nil || !dec.OK {
		t.Fatalf("PermissionDecide = (%v, %v)", dec, err)
	}
	<-done
}

func TestClientPermissionListFollowsPagination(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for page := 0; page < 2; page++ {
			var req proto.Request
			if err := proto.ReadJSON(b, &req); err != nil {
				return
			}
			if page == 0 {
				res, _ := json.Marshal(proto.PermissionListResult{
					Requests:   []proto.PermissionRequestInfo{{ID: "p1", ToolName: "Bash"}},
					NextCursor: "100:p1",
				})
				_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Result: res})
			} else {
				var p proto.PermissionListParams
				_ = json.Unmarshal(req.Params, &p)
				if p.Cursor != "100:p1" {
					_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: proto.ErrInvalidParams, Message: "bad cursor"}})
					return
				}
				res, _ := json.Marshal(proto.PermissionListResult{
					Requests: []proto.PermissionRequestInfo{{ID: "p2", ToolName: "Edit"}},
				})
				_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Result: res})
			}
		}
	}()

	cl := NewClient(a, nil)
	defer cl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	list, err := cl.PermissionList(ctx)
	if err != nil {
		t.Fatalf("PermissionList: %v", err)
	}
	if len(list) != 2 || list[0].ID != "p1" || list[1].ID != "p2" {
		t.Fatalf("PermissionList = %+v, want [p1, p2]", list)
	}
	<-done
}

func TestClientPermissionRelease(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		var req proto.Request
		if err := proto.ReadJSON(b, &req); err != nil {
			return
		}
		if req.Method != proto.MethodPermissionRelease {
			_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Error: &proto.RPCError{Code: proto.ErrMethodNotFound, Message: "wrong method"}})
			return
		}
		var p proto.PermissionReleaseParams
		_ = json.Unmarshal(req.Params, &p)
		res, _ := json.Marshal(proto.PermissionReleaseResult{
			OK:         true,
			ID:         p.ID,
			ResolvedBy: proto.PermissionReasonToTerminal,
		})
		_ = proto.WriteJSON(b, proto.Response{ID: req.ID, Result: res})
	}()

	cl := NewClient(a, nil)
	defer cl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := cl.PermissionRelease(ctx, proto.PermissionReleaseParams{ID: "req-sub-1"})
	if err != nil {
		t.Fatalf("PermissionRelease: %v", err)
	}
	if !res.OK || res.ID != "req-sub-1" || res.ResolvedBy != proto.PermissionReasonToTerminal {
		t.Fatalf("PermissionRelease = %+v", res)
	}
	<-done
}
