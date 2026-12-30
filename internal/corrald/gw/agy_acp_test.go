package gw

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

func TestAgyACPRequiresConsentedManifestAndFeature(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "alice", "Alice", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	hConsented, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-consented", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	hOldScope, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-old-scope", Address: "127.0.0.2", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	go func() {
		for {
			var req proto.Request
			if err := proto.ReadJSON(c2, &req); err != nil {
				return
			}
			switch req.Method {
			case proto.MethodAgyACPList:
				raw, _ := json.Marshal(proto.AgyACPListResult{
					Sessions: []proto.AgyACPSessionSnap{{SID: "sid-1", WorkerInstanceID: "inst-1", Phase: proto.AgyACPPhaseIdle}},
				})
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: raw})
			case proto.MethodPermissionList:
				raw, _ := json.Marshal(proto.PermissionListResult{
					Requests: []proto.PermissionRequestInfo{
						{ID: "acpperm-1", AgentKind: proto.PermissionAgentAgyACP, SessionID: "sid-1", ToolName: "Bash"},
						{ID: "claude-1", AgentKind: proto.PermissionAgentClaude, SessionID: "cs-1", ToolName: "Bash"},
					},
				})
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: raw})
			}
		}
	}()

	cl := NewClient(c1, nil)
	defer cl.Close()

	fullManifest := proto.DefaultManifest()
	fullJSON, _ := proto.MarshalManifest(fullManifest)

	withoutRead := proto.DefaultManifest()
	withoutRead.Reads = filterOutStr(withoutRead.Reads, proto.ReadAgyACP)
	withoutReadJSON, _ := proto.MarshalManifest(withoutRead)

	withoutEgress := proto.DefaultManifest()
	withoutEgress.Egress = filterOutStr(withoutEgress.Egress, proto.EgressAgyACP)
	withoutEgressJSON, _ := proto.MarshalManifest(withoutEgress)

	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.9.0", Release: 3000, Manifest: fullManifest, ManifestHash: "mh"},
		GatewayID: "gw-acp-test",
	})
	defer mgr.Close()

	key := connKey{Fingerprint: "fp-acp", Username: "alice"}
	sc := newSharedConn(key)
	sc.client = cl
	sc.homeDir = "/home/alice"
	sc.libDir = "/home/alice/.local/lib/corral"
	sc.stateDir = "/home/alice/.local/state/corral/corrald/aabbccddeeff"
	sc.socketPath = "/home/alice/.local/state/corral/corrald/aabbccddeeff/corrald.sock"
	sc.hello = &proto.HelloResult{
		Version:  "0.9.0",
		Release:  3000,
		Manifest: fullManifest,
		Features: []string{proto.FeaturePermissionHook, proto.FeatureAgyACP},
	}
	sc.hostRefs[hConsented.ID] = &hostRef{HostID: hConsented.ID, OwnerID: u.ID, CorralUser: "alice"}
	sc.hostRefs[hOldScope.ID] = &hostRef{HostID: hOldScope.ID, OwnerID: u.ID, CorralUser: "alice"}

	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[hConsented.ID] = key
	mgr.hostConn[hOldScope.ID] = key
	mgr.mu.Unlock()

	setManifest := func(hid int64, mj string) {
		t.Helper()
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           hid,
			State:            StateRunning,
			BoundFingerprint: "fp-acp",
			BoundUsername:    "alice",
			BoundGateway:     "gw-acp-test",
			Version:          "0.9.0",
			Release:          3000,
			ManifestJSON:     mj,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Test missing / partial manifests -> corrald_needs_consent.
	for _, tc := range []struct {
		name string
		mj   string
	}{
		{"missing", ""},
		{"invalid", "{bad"},
		{"no_read", string(withoutReadJSON)},
		{"no_egress", string(withoutEgressJSON)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setManifest(hOldScope.ID, tc.mj)
			if mgr.SupportsAgyACP(u.ID, hOldScope.ID) {
				t.Fatalf("expected SupportsAgyACP=false for %s", tc.name)
			}
			avail, reason := mgr.AgyACPReadiness(u.ID, hOldScope.ID)
			if avail || reason != "corrald_needs_consent" {
				t.Fatalf("AgyACPReadiness = (%v, %q), want (false, corrald_needs_consent)", avail, reason)
			}
			if _, err := mgr.AgyACPList(ctx, u.ID, hOldScope.ID); !errors.Is(err, ErrNotConnected) {
				t.Fatalf("AgyACPList err = %v, want ErrNotConnected", err)
			}
		})
	}

	// Consented host -> supported, readiness ok, target resolved, RPC works!
	setManifest(hConsented.ID, string(fullJSON))
	setManifest(hOldScope.ID, string(withoutReadJSON))

	if !mgr.SupportsAgyACP(u.ID, hConsented.ID) {
		t.Fatal("expected SupportsAgyACP=true for consented host")
	}
	if avail, reason := mgr.AgyACPReadiness(u.ID, hConsented.ID); !avail || reason != "" {
		t.Fatalf("AgyACPReadiness = (%v, %q), want (true, \"\")", avail, reason)
	}
	target, ok := mgr.AgyACPWorkerTargetForHost(u.ID, hConsented.ID)
	if !ok || target.BinPath != "/home/alice/.local/lib/corral/corrald" || target.StateDir != sc.stateDir || target.SocketDir != sc.stateDir {
		t.Fatalf("unexpected worker target: %+v ok=%v", target, ok)
	}
	list, err := mgr.AgyACPList(ctx, u.ID, hConsented.ID)
	if err != nil || len(list) != 1 || list[0].SID != "sid-1" {
		t.Fatalf("AgyACPList = %+v, err=%v", list, err)
	}

	// Event filtering: only hConsented receives EventAgyACPUpdated and agy_acp PermissionRequestInfo!
	var cbMu sync.Mutex
	var gotACPUpdatedHosts []int64
	var gotACPPermHosts []int64
	mgr.SetAgyACPCallback(func(refs []HostUserRef, ev proto.AgyACPUpdatedEvent) {
		cbMu.Lock()
		for _, r := range refs {
			gotACPUpdatedHosts = append(gotACPUpdatedHosts, r.HostID)
		}
		cbMu.Unlock()
	})
	mgr.SetPermissionCallbacks(
		func(refs []HostUserRef, req proto.PermissionRequestInfo) {
			if req.AgentKind == proto.PermissionAgentAgyACP {
				cbMu.Lock()
				for _, r := range refs {
					gotACPPermHosts = append(gotACPPermHosts, r.HostID)
				}
				cbMu.Unlock()
			}
		},
		nil, nil, nil,
	)

	updRaw, _ := json.Marshal(proto.AgyACPUpdatedEvent{SID: "sid-1", WorkerInstanceID: "inst-1"})
	mgr.handleAgyACPUpdatedEvent(sc, proto.Event{Event: proto.EventAgyACPUpdated, Data: updRaw})

	permRaw, _ := json.Marshal(proto.PermissionRequestInfo{ID: "acpperm-1", AgentKind: proto.PermissionAgentAgyACP, SessionID: "sid-1", ToolName: "Bash"})
	mgr.handlePermissionRequestEvent(sc, proto.Event{Event: proto.EventPermissionRequest, Data: permRaw})

	cbMu.Lock()
	defer cbMu.Unlock()
	if len(gotACPUpdatedHosts) != 1 || gotACPUpdatedHosts[0] != hConsented.ID {
		t.Fatalf("EventAgyACPUpdated delivered to %v, want only [%d]", gotACPUpdatedHosts, hConsented.ID)
	}
	if len(gotACPPermHosts) != 1 || gotACPPermHosts[0] != hConsented.ID {
		t.Fatalf("agy_acp permission delivered to %v, want only [%d]", gotACPPermHosts, hConsented.ID)
	}

	// Outdated daemon without FeatureAgyACP -> corrald_outdated.
	sc.mu.Lock()
	sc.hello.Features = []string{proto.FeaturePermissionHook}
	sc.mu.Unlock()
	if avail, reason := mgr.AgyACPReadiness(u.ID, hConsented.ID); avail || reason != "corrald_outdated" {
		t.Fatalf("expected (false, corrald_outdated), got (%v, %q)", avail, reason)
	}
}
