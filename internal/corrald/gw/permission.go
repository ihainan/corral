package gw

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// PermissionHookTarget describes the host-side corrald binary and Unix socket
// paths passed inline to Claude Code's PermissionRequest hook.
type PermissionHookTarget struct {
	BinPath    string
	SocketPath string
}

// PermissionList queries corrald for all currently pending PermissionRequests.
func (c *Client) PermissionList(ctx context.Context) ([]proto.PermissionRequestInfo, error) {
	var res proto.PermissionListResult
	if err := c.Call(ctx, proto.MethodPermissionList, nil, &res); err != nil {
		return nil, err
	}
	return res.Requests, nil
}

// PermissionDecide sends a structured allow/deny decision for a pending
// PermissionRequest on corrald.
func (c *Client) PermissionDecide(ctx context.Context, params proto.PermissionDecideParams) (*proto.PermissionDecideResult, error) {
	var res proto.PermissionDecideResult
	if err := c.Call(ctx, proto.MethodPermissionDecide, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SetPermissionCallbacks registers callbacks invoked when corrald pushes
// permission.request / permission.resolved events or syncs pending requests
// after (re)connect.
func (m *Manager) SetPermissionCallbacks(
	onRequest func(refs []HostUserRef, req proto.PermissionRequestInfo),
	onResolved func(refs []HostUserRef, ev proto.PermissionResolvedEventData),
	onSync func(refs []HostUserRef, reqs []proto.PermissionRequestInfo),
) {
	if m == nil {
		return
	}
	m.watchCbMu.Lock()
	m.onPermissionRequest = onRequest
	m.onPermissionResolved = onResolved
	m.onPermissionSync = onSync
	m.watchCbMu.Unlock()
}

// PermissionHookTargetForHost returns the absolute corrald binary path and Unix
// socket path on hostID when corrald is connected, running, within consented
// scope for ActionAnswerCard, and advertises FeaturePermissionHook.
func (m *Manager) PermissionHookTargetForHost(userID, hostID int64) (PermissionHookTarget, bool) {
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || sc == nil {
		return PermissionHookTarget{}, false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.hello == nil || !sc.hello.HasFeature(proto.FeaturePermissionHook) {
		return PermissionHookTarget{}, false
	}
	libDir := strings.TrimRight(strings.TrimSpace(sc.libDir), "/")
	if libDir == "" && strings.TrimSpace(sc.homeDir) != "" {
		libDir = strings.TrimRight(strings.TrimSpace(sc.homeDir), "/") + "/.local/lib/corral"
	}
	binPath := ""
	if libDir != "" {
		binPath = libDir + "/corrald"
	}
	sockPath := strings.TrimSpace(sc.socketPath)
	if sockPath == "" && sc.health != nil {
		sockPath = strings.TrimSpace(sc.health.Socket)
	}
	if !isCleanHostPath(binPath) || !isCleanHostPath(sockPath) {
		return PermissionHookTarget{}, false
	}
	return PermissionHookTarget{
		BinPath:    binPath,
		SocketPath: sockPath,
	}, true
}

// PermissionDecide forwards a structured permission decision to the host's
// corrald daemon for (userID, hostID).
func (m *Manager) PermissionDecide(ctx context.Context, userID, hostID int64, params proto.PermissionDecideParams) (*proto.PermissionDecideResult, error) {
	client, _, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || client == nil {
		return nil, ErrNotConnected
	}
	return client.PermissionDecide(ctx, params)
}

func isCleanHostPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.ContainsAny(p, "\x00\r\n")
}

func (m *Manager) handlePermissionRequestEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var req proto.PermissionRequestInfo
	if err := json.Unmarshal(ev.Data, &req); err != nil || req.ID == "" || req.ToolName == "" {
		return
	}
	refs := m.connHostRefs(sc)
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionRequest
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, req)
	}
}

func (m *Manager) handlePermissionResolvedEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var data proto.PermissionResolvedEventData
	if err := json.Unmarshal(ev.Data, &data); err != nil || data.ID == "" {
		return
	}
	refs := m.connHostRefs(sc)
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionResolved
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}

func (m *Manager) syncPermissionsAsync(sc *sharedConn, client *Client, hello *proto.HelloResult) {
	if m == nil || sc == nil || client == nil || hello == nil || !hello.HasFeature(proto.FeaturePermissionHook) {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionSync
	m.watchCbMu.RUnlock()
	if fn == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.bgCtx, 5*time.Second)
		defer cancel()
		reqs, err := client.PermissionList(ctx)
		if err != nil {
			return
		}
		sc.mu.Lock()
		stillActive := sc.client == client && !client.Closed()
		refs := sc.hostRefsSnapshotLocked(false)
		sc.mu.Unlock()
		if !stillActive || len(refs) == 0 {
			return
		}
		fn(refs, reqs)
	}()
}
