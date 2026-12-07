package gw

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
)

// TestCodexWatchThreadsRequiresConsentedCodexAppServerManifest reproduces A1:
// when stored ManifestJSON is missing, unparseable, or omits
// reads:codex-app-server / egress:codex-app-server, Codex app-server must be
// treated as unconsented and codex.watch_threads must not be forwarded.
func TestCodexWatchThreadsRequiresConsentedCodexAppServerManifest(t *testing.T) {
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
	h, err := st.CreateHost(ctx, &store.Host{
		OwnerID:  u.ID,
		Name:     "box",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "alice",
		Auth:     "password",
	})
	if err != nil {
		t.Fatal(err)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	var watchCalls atomic.Int32
	go func() {
		for {
			var req proto.Request
			if err := proto.ReadJSON(c2, &req); err != nil {
				return
			}
			if req.Method == proto.MethodCodexWatchThreads {
				watchCalls.Add(1)
				resRaw, _ := json.Marshal(proto.CodexWatchThreadsResult{WatchedThreads: 1})
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: resRaw})
			}
		}
	}()

	cl := NewClient(c1, nil)
	defer cl.Close()

	runningManifest := proto.DefaultManifest()
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: runningManifest, ManifestHash: "mh"},
		GatewayID: "gw-1",
	})
	defer mgr.Close()

	key := connKey{Fingerprint: "fp-a1", Username: "alice"}
	sc := newSharedConn(key)
	sc.client = cl
	sc.hello = &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Manifest: runningManifest,
		Features: []string{proto.FeaturePermissionHook, proto.FeatureCodexAppServer},
	}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h.ID] = key
	mgr.mu.Unlock()

	setManifest := func(mj string) {
		t.Helper()
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           h.ID,
			State:            StateRunning,
			BoundFingerprint: "fp-a1",
			BoundUsername:    "alice",
			BoundGateway:     "gw-1",
			Version:          "0.3.2",
			Release:          2000,
			ManifestJSON:     mj,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Build manifests missing one or both Codex app-server scope items.
	withoutRead := proto.DefaultManifest()
	withoutRead.Reads = filterOutStr(withoutRead.Reads, proto.ReadCodexAppServer)
	withoutReadJSON, _ := json.Marshal(withoutRead)

	withoutEgress := proto.DefaultManifest()
	withoutEgress.Egress = filterOutStr(withoutEgress.Egress, proto.EgressCodexAppServer)
	withoutEgressJSON, _ := json.Marshal(withoutEgress)

	fullJSON, _ := json.Marshal(proto.DefaultManifest())

	threads := []proto.CodexWatchThread{
		{ThreadID: "01984de2-8f74-7c91-a3b2-5c5e937cf318", LaunchToken: "tok-a1-0123456789abcdef"},
	}

	cases := []struct {
		name         string
		manifestJSON string
		wantAllowed  bool
	}{
		{name: "missing manifest", manifestJSON: "", wantAllowed: false},
		{name: "unparseable manifest", manifestJSON: "{not-json", wantAllowed: false},
		{name: "missing reads:codex-app-server", manifestJSON: string(withoutReadJSON), wantAllowed: false},
		{name: "missing egress:codex-app-server", manifestJSON: string(withoutEgressJSON), wantAllowed: false},
		{name: "full consented manifest", manifestJSON: string(fullJSON), wantAllowed: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setManifest(tc.manifestJSON)
			before := watchCalls.Load()
			gotSup := mgr.SupportsCodexAppServer(u.ID, h.ID)
			if gotSup != tc.wantAllowed {
				t.Fatalf("SupportsCodexAppServer = %v, want %v", gotSup, tc.wantAllowed)
			}
			res, err := mgr.CodexWatchThreads(ctx, u.ID, h.ID, threads)
			if tc.wantAllowed {
				if err != nil || res == nil || res.WatchedThreads != 1 {
					t.Fatalf("CodexWatchThreads = (%+v, %v), want (1, nil)", res, err)
				}
				if watchCalls.Load() != before+1 {
					t.Fatalf("expected codex.watch_threads to be forwarded")
				}
			} else {
				if !errors.Is(err, ErrNotConnected) {
					t.Fatalf("CodexWatchThreads err = %v, want ErrNotConnected", err)
				}
				if watchCalls.Load() != before {
					t.Fatalf("codex.watch_threads was forwarded despite unconsented manifest")
				}
			}
		})
	}
}

func filterOutStr(in []string, drop string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

// TestCodexWatchThreadsSharedConnMergesAcrossHosts reproduces B5:
// when two host records share one corrald connection, CodexWatchThreads must
// merge their thread lists per shared connection rather than overwriting or
// clearing the other host record's watched threads.
func TestCodexWatchThreadsSharedConnMergesAcrossHosts(t *testing.T) {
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
	h1, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-1", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	h2, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-2", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, _ := json.Marshal(proto.DefaultManifest())
	for _, hid := range []int64{h1.ID, h2.ID} {
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           hid,
			State:            StateRunning,
			BoundFingerprint: "fp-b5",
			BoundUsername:    "alice",
			BoundGateway:     "gw-1",
			Version:          "0.3.2",
			Release:          2000,
			ManifestJSON:     string(fullJSON),
		}); err != nil {
			t.Fatal(err)
		}
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	var (
		mu       sync.Mutex
		received []proto.CodexWatchThreadsParams
	)
	go func() {
		for {
			var req proto.Request
			if err := proto.ReadJSON(c2, &req); err != nil {
				return
			}
			if req.Method == proto.MethodCodexWatchThreads {
				var p proto.CodexWatchThreadsParams
				_ = json.Unmarshal(req.Params, &p)
				mu.Lock()
				received = append(received, p)
				mu.Unlock()
				resRaw, _ := json.Marshal(proto.CodexWatchThreadsResult{WatchedThreads: len(p.Threads)})
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: resRaw})
			}
		}
	}()

	cl := NewClient(c1, nil)
	defer cl.Close()

	runningManifest := proto.DefaultManifest()
	mgr := NewManager(ManagerConfig{
		Store:     st,
		Dist:      &Dist{Version: "0.3.2", Release: 2000, Manifest: runningManifest, ManifestHash: "mh"},
		GatewayID: "gw-1",
	})
	defer mgr.Close()

	key := connKey{Fingerprint: "fp-b5", Username: "alice"}
	sc := newSharedConn(key)
	sc.client = cl
	sc.hello = &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Manifest: runningManifest,
		Features: []string{proto.FeaturePermissionHook, proto.FeatureCodexAppServer},
	}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h1.ID] = key
	mgr.hostConn[h2.ID] = key
	mgr.mu.Unlock()

	tA := proto.CodexWatchThread{ThreadID: "b5000001-1111-4222-8333-444444444444", LaunchToken: "tok-b5-a-0123456789abcdef"}
	tB := proto.CodexWatchThread{ThreadID: "b5000002-1111-4222-8333-444444444444", LaunchToken: "tok-b5-b-0123456789abcdef"}

	// 1. Host 1 watches tA.
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, h1.ID, []proto.CodexWatchThread{tA}); err != nil {
		t.Fatalf("host1 watch tA: %v", err)
	}
	// 2. Host 2 watches tB -> shared conn must receive merged [tA, tB]!
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, h2.ID, []proto.CodexWatchThread{tB}); err != nil {
		t.Fatalf("host2 watch tB: %v", err)
	}
	// 3. Host 1 clears its list -> shared conn must STILL watch [tB]!
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, h1.ID, nil); err != nil {
		t.Fatalf("host1 clear: %v", err)
	}
	// 4. Repeat host 1 clear (no effective change) -> must NOT send a duplicate RPC!
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, h1.ID, nil); err != nil {
		t.Fatalf("host1 repeat clear: %v", err)
	}
	// 5. Host 2 clears its list -> shared conn receives [].
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, h2.ID, nil); err != nil {
		t.Fatalf("host2 clear: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 4 {
		t.Fatalf("expected 4 RPC sends (deduped repeat clear), got %d: %+v", len(received), received)
	}
	if len(received[1].Threads) != 2 {
		t.Fatalf("step 2 expected merged 2 threads [tA, tB], got %+v", received[1].Threads)
	}
	if len(received[2].Threads) != 1 || received[2].Threads[0].ThreadID != tB.ThreadID {
		t.Fatalf("step 3 expected [tB] preserved after host1 cleared, got %+v", received[2].Threads)
	}
	if len(received[3].Threads) != 0 {
		t.Fatalf("step 5 expected empty list after both cleared, got %+v", received[3].Threads)
	}
	// Monotonic sequence numbers across the shared connection.
	for i := 1; i < len(received); i++ {
		if received[i].Seq <= received[i-1].Seq {
			t.Fatalf("expected strictly increasing Seq on shared conn, got %d then %d", received[i-1].Seq, received[i].Seq)
		}
	}
}
