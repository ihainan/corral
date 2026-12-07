package gw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// TestCodexWatchThreadsDetachHostClearsSnapshotWithoutLeak reproduces Review-C #5 (part 2):
// two host records share one corrald connection; repeatedly adding, watching, and detaching
// one of them must remove its codexByHost snapshot immediately (without relying on a later
// empty CodexWatchThreads call that fails with ErrNotConnected) and keep snapshot entries bounded.
func TestCodexWatchThreadsDetachHostClearsSnapshotWithoutLeak(t *testing.T) {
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
	hKeep, err := st.CreateHost(ctx, &store.Host{
		OwnerID: u.ID, Name: "box-keep", Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, _ := json.Marshal(proto.DefaultManifest())
	upsertHost := func(hid int64) {
		t.Helper()
		if err := st.UpsertCorraldHost(ctx, &store.CorraldHost{
			HostID:           hid,
			State:            StateRunning,
			BoundFingerprint: "fp-c5",
			BoundUsername:    "alice",
			BoundGateway:     "gw-1",
			Version:          "0.3.2",
			Release:          2000,
			ManifestJSON:     string(fullJSON),
		}); err != nil {
			t.Fatal(err)
		}
	}
	upsertHost(hKeep.ID)

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	var (
		mu       sync.Mutex
		lastSent proto.CodexWatchThreadsParams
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
				lastSent = p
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

	key := connKey{Fingerprint: "fp-c5", Username: "alice"}
	sc := newSharedConn(key)
	sc.client = cl
	sc.hello = &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Manifest: runningManifest,
		Features: []string{proto.FeaturePermissionHook, proto.FeatureCodexAppServer},
	}
	sc.hostRefs[hKeep.ID] = &hostRef{HostID: hKeep.ID, OwnerID: u.ID}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[hKeep.ID] = key
	mgr.mu.Unlock()

	tKeep := proto.CodexWatchThread{ThreadID: "c5000000-1111-4222-8333-444444444444", LaunchToken: "tok-c5-keep-0123456789ab"}
	if _, err := mgr.CodexWatchThreads(ctx, u.ID, hKeep.ID, []proto.CodexWatchThread{tKeep}); err != nil {
		t.Fatalf("keep host watch: %v", err)
	}

	for i := 1; i <= 8; i++ {
		hTmp, err := st.CreateHost(ctx, &store.Host{
			OwnerID: u.ID, Name: fmt.Sprintf("box-tmp-%d", i), Address: "127.0.0.1", Port: 22, Username: "alice", Auth: "password",
		})
		if err != nil {
			t.Fatal(err)
		}
		upsertHost(hTmp.ID)
		sc.mu.Lock()
		sc.hostRefs[hTmp.ID] = &hostRef{HostID: hTmp.ID, OwnerID: u.ID}
		sc.mu.Unlock()
		mgr.mu.Lock()
		mgr.hostConn[hTmp.ID] = key
		mgr.mu.Unlock()

		tTmp := proto.CodexWatchThread{
			ThreadID:    fmt.Sprintf("c50000%02d-1111-4222-8333-444444444444", i),
			LaunchToken: fmt.Sprintf("tok-c5-tmp%02d-0123456789", i),
		}
		if _, err := mgr.CodexWatchThreads(ctx, u.ID, hTmp.ID, []proto.CodexWatchThread{tTmp}); err != nil {
			t.Fatalf("iter %d tmp host watch: %v", i, err)
		}

		// Detach the temporary host record (simulating host deletion while hKeep keeps the shared conn alive).
		mgr.DetachHost(hTmp.ID)

		// Snapshot entry for hTmp MUST already be cleared synchronously.
		sc.codexMu.Lock()
		nHosts := len(sc.codexByHost)
		_, stillHasTmp := sc.codexByHost[hTmp.ID]
		sc.codexMu.Unlock()
		if stillHasTmp || nHosts != 1 {
			t.Fatalf("iter %d: codexByHost leaked detached host %d (len=%d, want 1)", i, hTmp.ID, nHosts)
		}

		// Reconcile must also push the shrunk list [tKeep] to corrald.
		dl := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			got := append([]proto.CodexWatchThread(nil), lastSent.Threads...)
			mu.Unlock()
			if len(got) == 1 && got[0].ThreadID == tKeep.ThreadID {
				break
			}
			if time.Now().After(dl) {
				t.Fatalf("iter %d: timed out waiting for corrald to drop detached host's thread, lastSent=%+v", i, got)
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Delete host record from store too.
		_ = st.DeleteHost(ctx, u.ID, hTmp.ID)
	}
}

// TestCodexWatchThreadsSlowRPCDoesNotBlockOtherHostUpdate reproduces Review-C #5 (part 1):
// a slow codex.watch_threads RPC on one host record sharing a corrald connection must NOT
// hold codexMu across network I/O and block another host record's update; when the stale
// slow RPC eventually returns, its older sequence result must be discarded.
func TestCodexWatchThreadsSlowRPCDoesNotBlockOtherHostUpdate(t *testing.T) {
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
			BoundFingerprint: "fp-c5-slow",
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

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var writeMu sync.Mutex
	var firstSeen atomic.Bool

	go func() {
		for {
			var req proto.Request
			if err := proto.ReadJSON(c2, &req); err != nil {
				return
			}
			if req.Method != proto.MethodCodexWatchThreads {
				continue
			}
			var p proto.CodexWatchThreadsParams
			_ = json.Unmarshal(req.Params, &p)
			if firstSeen.CompareAndSwap(false, true) {
				close(firstStarted)
				go func(id uint64, n int) {
					<-releaseFirst
					resRaw, _ := json.Marshal(proto.CodexWatchThreadsResult{WatchedThreads: n})
					writeMu.Lock()
					_ = proto.WriteJSON(c2, proto.Response{ID: id, Result: resRaw})
					writeMu.Unlock()
				}(req.ID, len(p.Threads))
			} else {
				resRaw, _ := json.Marshal(proto.CodexWatchThreadsResult{WatchedThreads: len(p.Threads)})
				writeMu.Lock()
				_ = proto.WriteJSON(c2, proto.Response{ID: req.ID, Result: resRaw})
				writeMu.Unlock()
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

	key := connKey{Fingerprint: "fp-c5-slow", Username: "alice"}
	sc := newSharedConn(key)
	sc.client = cl
	sc.hello = &proto.HelloResult{
		Version:  "0.3.2",
		Release:  2000,
		Manifest: runningManifest,
		Features: []string{proto.FeaturePermissionHook, proto.FeatureCodexAppServer},
	}
	sc.hostRefs[h1.ID] = &hostRef{HostID: h1.ID, OwnerID: u.ID}
	sc.hostRefs[h2.ID] = &hostRef{HostID: h2.ID, OwnerID: u.ID}
	mgr.mu.Lock()
	mgr.conns[key] = sc
	mgr.hostConn[h1.ID] = key
	mgr.hostConn[h2.ID] = key
	mgr.mu.Unlock()

	t1 := proto.CodexWatchThread{ThreadID: "c5100001-1111-4222-8333-444444444444", LaunchToken: "tok-c5-s1-0123456789abcd"}
	t2 := proto.CodexWatchThread{ThreadID: "c5100002-1111-4222-8333-444444444444", LaunchToken: "tok-c5-s2-0123456789abcd"}

	// Start slow RPC for host 1.
	h1Done := make(chan error, 1)
	go func() {
		_, err := mgr.CodexWatchThreads(ctx, u.ID, h1.ID, []proto.CodexWatchThread{t1})
		h1Done <- err
	}()
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first slow RPC to reach server")
	}

	// While host 1's RPC is blocked, host 2's update MUST complete without waiting for host 1!
	fastCtx, fastCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer fastCancel()
	res2, err := mgr.CodexWatchThreads(fastCtx, u.ID, h2.ID, []proto.CodexWatchThread{t2})
	if err != nil {
		close(releaseFirst)
		t.Fatalf("host 2 update was blocked by host 1 slow RPC: %v", err)
	}
	if res2 == nil || res2.WatchedThreads != 2 {
		close(releaseFirst)
		t.Fatalf("expected merged 2 threads for host 2 update, got %+v", res2)
	}

	// Now unblock the stale host 1 RPC (seq=1) and ensure it does NOT overwrite codexLastSent!
	close(releaseFirst)
	if err := <-h1Done; err != nil {
		t.Fatalf("host 1 slow RPC error: %v", err)
	}
	sc.codexMu.Lock()
	lastSent := append([]proto.CodexWatchThread(nil), sc.codexLastSent...)
	ackSeq := sc.codexLastAckSeq
	sc.codexMu.Unlock()
	if ackSeq != 2 || len(lastSent) != 2 {
		t.Fatalf("stale slow RPC overwrote newer ack state: ackSeq=%d lastSent=%+v", ackSeq, lastSent)
	}
}
