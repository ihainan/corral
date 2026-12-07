package gw

import (
	"context"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// CodexWatchThreads replaces this gateway connection's set of Corral-known
// Codex threads monitored via the host's local Codex app-server daemon.
func (c *Client) CodexWatchThreads(ctx context.Context, threads []proto.CodexWatchThread) (*proto.CodexWatchThreadsResult, error) {
	var res proto.CodexWatchThreadsResult
	if err := c.Call(ctx, proto.MethodCodexWatchThreads, proto.CodexWatchThreadsParams{Threads: threads}, &res); err != nil {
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
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
}

// CodexWatchThreads forwards the gateway's active Corral-known Codex thread
// list for (userID, hostID) to corrald when FeatureCodexAppServer is advertised
// and within consented scope.
func (m *Manager) CodexWatchThreads(ctx context.Context, userID, hostID int64, threads []proto.CodexWatchThread) (*proto.CodexWatchThreadsResult, error) {
	if m == nil {
		return nil, ErrNotConnected
	}
	client, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || client == nil || sc == nil {
		return nil, ErrNotConnected
	}
	sc.mu.Lock()
	hasFeat := sc.hello != nil && sc.hello.HasFeature(proto.FeatureCodexAppServer)
	sc.mu.Unlock()
	if !hasFeat {
		return nil, ErrNotConnected
	}
	return client.CodexWatchThreads(ctx, threads)
}
