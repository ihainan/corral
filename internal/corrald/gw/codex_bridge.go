package gw

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// CodexWatchThreads replaces this gateway connection's set of Corral-known
// Codex threads monitored via the host's local Codex app-server daemon.
func (c *Client) CodexWatchThreads(ctx context.Context, threads []proto.CodexWatchThread) (*proto.CodexWatchThreadsResult, error) {
	return c.CodexWatchThreadsWithSeq(ctx, 0, threads)
}

// CodexWatchThreadsWithSeq replaces this gateway connection's set of
// Corral-known Codex threads with a monotonically increasing sequence number so
// corrald drops out-of-order updates.
func (c *Client) CodexWatchThreadsWithSeq(ctx context.Context, seq uint64, threads []proto.CodexWatchThread) (*proto.CodexWatchThreadsResult, error) {
	var res proto.CodexWatchThreadsResult
	if err := c.Call(ctx, proto.MethodCodexWatchThreads, proto.CodexWatchThreadsParams{
		Seq:     seq,
		Threads: threads,
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SupportsCodexAppServer reports whether (userID, hostID) has an active,
// scope-consented corrald connection advertising FeatureCodexAppServer.
func (m *Manager) SupportsCodexAppServer(userID, hostID int64) bool {
	if m == nil {
		return false
	}
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.MethodCodexWatchThreads)
	if !ok || sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
}

// CodexWatchThreads forwards the gateway's active Corral-known Codex thread
// list for (userID, hostID) to corrald when FeatureCodexAppServer is advertised
// and within consented scope. When multiple host records share one corrald
// connection, their watched thread lists are merged per shared connection and
// sent serially with monotonic sequence numbers, skipping no-op resends.
func (m *Manager) CodexWatchThreads(ctx context.Context, userID, hostID int64, threads []proto.CodexWatchThread) (*proto.CodexWatchThreadsResult, error) {
	if m == nil {
		return nil, ErrNotConnected
	}
	client, sc, ok := m.clientAndConnForCap(userID, hostID, proto.MethodCodexWatchThreads)
	if !ok || client == nil || sc == nil {
		return nil, ErrNotConnected
	}
	sc.mu.Lock()
	hasFeat := sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
	sc.mu.Unlock()
	if !hasFeat {
		return nil, ErrNotConnected
	}

	sc.codexMu.Lock()
	if sc.codexByHost == nil {
		sc.codexByHost = make(map[int64][]proto.CodexWatchThread)
	}
	if len(threads) == 0 {
		delete(sc.codexByHost, hostID)
	} else {
		cp := make([]proto.CodexWatchThread, len(threads))
		copy(cp, threads)
		sc.codexByHost[hostID] = cp
	}
	merged := mergeCodexWatchByHostLocked(sc.codexByHost)
	if sc.codexLastClient == client && sc.codexLastAckSeq == sc.codexSeq && codexWatchThreadsEqual(merged, sc.codexLastSent) {
		sc.codexMu.Unlock()
		return &proto.CodexWatchThreadsResult{WatchedThreads: len(merged)}, nil
	}
	sc.codexSeq++
	seq := sc.codexSeq
	sc.codexMu.Unlock()

	res, err := client.CodexWatchThreadsWithSeq(ctx, seq, merged)
	if err == nil {
		sc.codexMu.Lock()
		if seq > sc.codexLastAckSeq {
			sc.codexLastAckSeq = seq
			sc.codexLastClient = client
			sc.codexLastSent = merged
		}
		sc.codexMu.Unlock()
	}
	return res, err
}

// forgetCodexHostOnConn synchronously deletes hostID's Codex subscription
// snapshot from sc so detaching/deleting one host on a shared connection never
// leaves stale entries behind. When reconcile is true and the shared connection
// still has an active Codex-capable client, the shrunk merged list is pushed
// asynchronously without holding codexMu.
func (m *Manager) forgetCodexHostOnConn(sc *sharedConn, hostID int64, client *Client, hasFeat, reconcile bool) {
	if sc == nil || hostID <= 0 {
		return
	}
	sc.codexMu.Lock()
	_, existed := sc.codexByHost[hostID]
	if existed {
		delete(sc.codexByHost, hostID)
	}
	if !existed || !reconcile || client == nil || client.Closed() || !hasFeat {
		sc.codexMu.Unlock()
		return
	}
	merged := mergeCodexWatchByHostLocked(sc.codexByHost)
	if sc.codexLastClient == client && sc.codexLastAckSeq == sc.codexSeq && codexWatchThreadsEqual(merged, sc.codexLastSent) {
		sc.codexMu.Unlock()
		return
	}
	sc.codexSeq++
	seq := sc.codexSeq
	sc.codexMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stopDone := make(chan struct{})
		defer close(stopDone)
		go func() {
			select {
			case <-sc.stopCh:
				cancel()
			case <-stopDone:
			}
		}()
		if _, err := client.CodexWatchThreadsWithSeq(ctx, seq, merged); err == nil {
			sc.codexMu.Lock()
			if seq > sc.codexLastAckSeq {
				sc.codexLastAckSeq = seq
				sc.codexLastClient = client
				sc.codexLastSent = merged
			}
			sc.codexMu.Unlock()
		}
	}()
}

func (m *Manager) clearCodexConnState(sc *sharedConn) {
	if sc == nil {
		return
	}
	sc.codexMu.Lock()
	clear(sc.codexByHost)
	sc.codexLastClient = nil
	sc.codexLastSent = nil
	sc.codexMu.Unlock()
}

func mergeCodexWatchByHostLocked(byHost map[int64][]proto.CodexWatchThread) []proto.CodexWatchThread {
	if len(byHost) == 0 {
		return nil
	}
	hostIDs := make([]int64, 0, len(byHost))
	for hid := range byHost {
		hostIDs = append(hostIDs, hid)
	}
	sort.Slice(hostIDs, func(i, j int) bool { return hostIDs[i] < hostIDs[j] })

	seen := make(map[string]proto.CodexWatchThread)
	for _, hid := range hostIDs {
		for _, t := range byHost[hid] {
			tid := strings.ToLower(strings.TrimSpace(t.ThreadID))
			home := strings.TrimSpace(t.CodexHome)
			k := home + "\x00" + tid
			seen[k] = proto.CodexWatchThread{
				ThreadID:    tid,
				LaunchToken: strings.TrimSpace(t.LaunchToken),
				CodexHome:   home,
			}
		}
	}
	out := make([]proto.CodexWatchThread, 0, len(seen))
	for _, t := range seen {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CodexHome != out[j].CodexHome {
			return out[i].CodexHome < out[j].CodexHome
		}
		if out[i].ThreadID != out[j].ThreadID {
			return out[i].ThreadID < out[j].ThreadID
		}
		return out[i].LaunchToken < out[j].LaunchToken
	})
	return out
}

func codexWatchThreadsEqual(a, b []proto.CodexWatchThread) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
