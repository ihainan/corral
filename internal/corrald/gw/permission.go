package gw

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// PermissionHookTarget describes the host-side corrald binary and Unix socket
// paths passed inline to Claude Code's PermissionRequest hook, plus whether
// the connected corrald supports subagent hold and release-to-terminal.
type PermissionHookTarget struct {
	BinPath          string
	SocketPath       string
	SupportsSubagent bool
	SupportsDevin    bool
}

const maxPermissionListPages = 64

// PermissionList queries corrald for all currently pending PermissionRequests,
// transparently following pagination cursors so no single wire frame exceeds
// proto.MaxFrameSize even when all 32 slots carry maximal payloads.
func (c *Client) PermissionList(ctx context.Context) ([]proto.PermissionRequestInfo, error) {
	var (
		all    []proto.PermissionRequestInfo
		seen   map[string]struct{}
		cursor string
	)
	for page := 0; page < maxPermissionListPages; page++ {
		var params any
		if cursor != "" {
			params = proto.PermissionListParams{Cursor: cursor}
		}
		var res proto.PermissionListResult
		if err := c.Call(ctx, proto.MethodPermissionList, params, &res); err != nil {
			return nil, err
		}
		for _, req := range res.Requests {
			if req.ID == "" {
				continue
			}
			if seen == nil {
				seen = make(map[string]struct{}, len(res.Requests))
			}
			if _, dup := seen[req.ID]; dup {
				continue
			}
			seen[req.ID] = struct{}{}
			all = append(all, req)
		}
		next := strings.TrimSpace(res.NextCursor)
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return all, nil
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

// PermissionRelease releases a pending PermissionRequest hook immediately so
// Claude Code falls back to its terminal dialog.
func (c *Client) PermissionRelease(ctx context.Context, params proto.PermissionReleaseParams) (*proto.PermissionReleaseResult, error) {
	var res proto.PermissionReleaseResult
	if err := c.Call(ctx, proto.MethodPermissionRelease, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SetPermissionCallbacks registers callbacks invoked when corrald pushes
// permission.request / permission.resolved events or syncs pending requests
// after (re)connect. onSyncBegin, if non-nil, is called right before issuing
// permission.list and its returned sequence token is passed to onSync so
// requests arriving while the list snapshot is in flight are never closed by
// the stale snapshot.
func (m *Manager) SetPermissionCallbacks(
	onRequest func(refs []HostUserRef, req proto.PermissionRequestInfo),
	onResolved func(refs []HostUserRef, ev proto.PermissionResolvedEventData),
	onSyncBegin func() uint64,
	onSync func(refs []HostUserRef, reqs []proto.PermissionRequestInfo, syncSeq uint64),
) {
	if m == nil {
		return
	}
	m.watchCbMu.Lock()
	m.onPermissionRequest = onRequest
	m.onPermissionResolved = onResolved
	m.onPermissionSyncBegin = onSyncBegin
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
		BinPath:          binPath,
		SocketPath:       sockPath,
		SupportsSubagent: sc.hello.HasFeature(proto.FeaturePermissionHookSubagent),
		SupportsDevin:    sc.hello.HasFeature(proto.FeaturePermissionDevin),
	}, true
}

// SupportsOpenCodePermission reports whether (userID, hostID) has an active,
// scope-consented corrald connection advertising FeaturePermissionOpenCode.
func (m *Manager) SupportsOpenCodePermission(userID, hostID int64) bool {
	if m == nil {
		return false
	}
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ReadOpenCodeService)
	if !ok || sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hello != nil && sc.hello.HasFeature(proto.FeaturePermissionOpenCode)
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

// PermissionRelease forwards a release-to-terminal request to the host's
// corrald daemon for (userID, hostID).
func (m *Manager) PermissionRelease(ctx context.Context, userID, hostID int64, params proto.PermissionReleaseParams) (*proto.PermissionReleaseResult, error) {
	client, _, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || client == nil {
		return nil, ErrNotConnected
	}
	return client.PermissionRelease(ctx, params)
}

// DevinBind registers an authoritative Devin launch-token binding on corrald.
func (c *Client) DevinBind(ctx context.Context, params proto.DevinBindParams) (*proto.DevinBindResult, error) {
	var res proto.DevinBindResult
	if err := c.Call(ctx, proto.MethodDevinBind, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// DevinPolicy pushes host-level Devin approval policy & online-client presence to corrald.
func (c *Client) DevinPolicy(ctx context.Context, params proto.DevinPolicyParams) (*proto.DevinPolicyResult, error) {
	var res proto.DevinPolicyResult
	if err := c.Call(ctx, proto.MethodDevinPolicy, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SupportsDevinPermission reports whether (userID, hostID) has an active
// corrald connection advertising FeaturePermissionDevin with ActionAnswerCard consent.
func (m *Manager) SupportsDevinPermission(userID, hostID int64) bool {
	if m == nil {
		return false
	}
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hello != nil && sc.hello.HasFeature(proto.FeaturePermissionDevin)
}

// SharedHostRefsForHost returns all (UserID, HostID) host records currently
// attached to the same underlying corrald connection as (userID, hostID) (Round 3 §5).
func (m *Manager) SharedHostRefsForHost(userID, hostID int64) []HostUserRef {
	if m == nil || userID <= 0 || hostID <= 0 {
		return nil
	}
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || sc == nil {
		return nil
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hostRefsSnapshotLocked(false)
}

// DevinBind forwards a Devin launch binding to corrald for (userID, hostID).
func (m *Manager) DevinBind(ctx context.Context, userID, hostID int64, params proto.DevinBindParams) (*proto.DevinBindResult, error) {
	client, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || client == nil || sc == nil {
		return nil, ErrNotConnected
	}
	sc.mu.Lock()
	hasFeature := sc.hello != nil && sc.hello.HasFeature(proto.FeaturePermissionDevin)
	sc.mu.Unlock()
	if !hasFeature {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "corrald lacks permission_devin"}
	}
	return client.DevinBind(ctx, params)
}

// DevinPolicy forwards a Devin runtime policy update to corrald for (userID, hostID).
func (m *Manager) DevinPolicy(ctx context.Context, userID, hostID int64, params proto.DevinPolicyParams) (*proto.DevinPolicyResult, error) {
	client, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ActionAnswerCard)
	if !ok || client == nil || sc == nil {
		return nil, ErrNotConnected
	}
	sc.mu.Lock()
	hasFeature := sc.hello != nil && sc.hello.HasFeature(proto.FeaturePermissionDevin)
	sc.mu.Unlock()
	if !hasFeature {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "corrald lacks permission_devin"}
	}
	return client.DevinPolicy(ctx, params)
}

// SetDevinPermissionCallbacks registers gateway callbacks for Devin delivery
// confirmations, PostToolUse outcomes, and circuit-breaker trips.
func (m *Manager) SetDevinPermissionCallbacks(
	onDelivered func(refs []HostUserRef, ev proto.PermissionDeliveredEventData),
	onPostToolUse func(refs []HostUserRef, ev proto.PermissionPostToolUseEventData),
	onCircuitBreak func(refs []HostUserRef, ev proto.DevinCircuitBreakEventData),
) {
	if m == nil {
		return
	}
	m.watchCbMu.Lock()
	m.onPermissionDelivered = onDelivered
	m.onPermissionPostToolUse = onPostToolUse
	m.onDevinCircuitBreak = onCircuitBreak
	m.watchCbMu.Unlock()
}

func (m *Manager) handlePermissionDeliveredEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var data proto.PermissionDeliveredEventData
	if err := json.Unmarshal(ev.Data, &data); err != nil || data.ID == "" {
		return
	}
	refs := m.connHostRefs(sc)
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionDelivered
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}

func (m *Manager) handlePermissionPostToolUseEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var data proto.PermissionPostToolUseEventData
	if err := json.Unmarshal(ev.Data, &data); err != nil || data.ToolUseID == "" {
		return
	}
	refs := m.connHostRefs(sc)
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionPostToolUse
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}

func (m *Manager) handleDevinCircuitBreakEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var data proto.DevinCircuitBreakEventData
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		return
	}
	refs := m.connHostRefs(sc)
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onDevinCircuitBreak
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}

func isCleanHostPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.ContainsAny(p, "\x00\r\n")
}

func (m *Manager) filterOpenCodeScopeRefs(refs []HostUserRef) []HostUserRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]HostUserRef, 0, len(refs))
	for _, ref := range refs {
		if ref.UserID > 0 && ref.HostID > 0 && m.SupportsOpenCodePermission(ref.UserID, ref.HostID) {
			out = append(out, ref)
		}
	}
	return out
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
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentOpenCode {
		refs = m.filterOpenCodeScopeRefs(refs)
		if len(refs) == 0 {
			return
		}
	}
	if proto.NormalizePermissionAgentKind(req.AgentKind) == proto.PermissionAgentAgyACP {
		refs = m.filterAgyACPScopeRefs(refs)
		if len(refs) == 0 {
			return
		}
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
	if proto.NormalizePermissionAgentKind(data.AgentKind) == proto.PermissionAgentOpenCode {
		refs = m.filterOpenCodeScopeRefs(refs)
		if len(refs) == 0 {
			return
		}
	}
	if proto.NormalizePermissionAgentKind(data.AgentKind) == proto.PermissionAgentAgyACP {
		refs = m.filterAgyACPScopeRefs(refs)
		if len(refs) == 0 {
			return
		}
	}
	m.watchCbMu.RLock()
	fn := m.onPermissionResolved
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}

func (m *Manager) syncPermissionsAsync(sc *sharedConn, client *Client, hello *proto.HelloResult) {
	if m == nil || sc == nil || client == nil || hello == nil ||
		(!hello.HasFeature(proto.FeaturePermissionHook) && !hello.HasFeature(proto.FeatureCodexAppServer) && !hello.HasFeature(proto.FeaturePermissionOpenCode) && !hello.HasFeature(proto.FeaturePermissionDevin) && !hello.HasFeature(proto.FeatureAgyACP)) {
		return
	}
	m.watchCbMu.RLock()
	beginFn := m.onPermissionSyncBegin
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
	sc.mu.Lock()
	if sc.permSyncRunning {
		// Coalesce overlapping overflow/reconnect sync triggers on the same
		// connection into a single follow-up sync once the current one ends.
		sc.permSyncPending = true
		sc.permSyncClient = client
		sc.permSyncHello = hello
		sc.mu.Unlock()
		m.mu.Unlock()
		return
	}
	sc.permSyncRunning = true
	sc.permSyncPending = false
	sc.permSyncClient = client
	sc.permSyncHello = hello
	sc.mu.Unlock()
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		curClient, curHello := client, hello
		for {
			m.runOnePermissionSync(sc, curClient, curHello, beginFn, fn)
			m.mu.Lock()
			closed := m.closed
			sc.mu.Lock()
			if closed || !sc.permSyncPending {
				sc.permSyncRunning = false
				sc.permSyncPending = false
				sc.mu.Unlock()
				m.mu.Unlock()
				return
			}
			nextClient := sc.permSyncClient
			nextHello := sc.permSyncHello
			if sc.client != nil && !sc.client.Closed() && nextClient != sc.client {
				nextClient = sc.client
				nextHello = sc.hello
			}
			sc.permSyncPending = false
			if nextClient == nil || nextClient.Closed() || nextHello == nil {
				sc.permSyncRunning = false
				sc.mu.Unlock()
				m.mu.Unlock()
				return
			}
			sc.mu.Unlock()
			m.mu.Unlock()
			curClient, curHello = nextClient, nextHello
		}
	}()
}

func (m *Manager) runOnePermissionSync(
	sc *sharedConn,
	client *Client,
	hello *proto.HelloResult,
	beginFn func() uint64,
	fn func(refs []HostUserRef, reqs []proto.PermissionRequestInfo, syncSeq uint64),
) {
	if hello == nil ||
		(!hello.HasFeature(proto.FeaturePermissionHook) && !hello.HasFeature(proto.FeatureCodexAppServer) && !hello.HasFeature(proto.FeaturePermissionOpenCode) && !hello.HasFeature(proto.FeaturePermissionDevin) && !hello.HasFeature(proto.FeatureAgyACP)) {
		return
	}
	var syncSeq uint64
	if beginFn != nil {
		syncSeq = beginFn()
	}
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
	// Partition host refs by (ocAllowed, acpAllowed) consent bitmask so each
	// host only receives pending requests within its consented manifest scope.
	buckets := [4][]HostUserRef{}
	for _, ref := range refs {
		mask := 0
		if ref.UserID > 0 && ref.HostID > 0 {
			if m.SupportsOpenCodePermission(ref.UserID, ref.HostID) {
				mask |= 1
			}
			if m.SupportsAgyACP(ref.UserID, ref.HostID) {
				mask |= 2
			}
		}
		buckets[mask] = append(buckets[mask], ref)
	}
	for mask, group := range buckets {
		if len(group) == 0 {
			continue
		}
		allowOC := (mask & 1) != 0
		allowACP := (mask & 2) != 0
		if allowOC && allowACP {
			fn(group, reqs, syncSeq)
			continue
		}
		filtered := make([]proto.PermissionRequestInfo, 0, len(reqs))
		for _, req := range reqs {
			kind := proto.NormalizePermissionAgentKind(req.AgentKind)
			if !allowOC && kind == proto.PermissionAgentOpenCode {
				continue
			}
			if !allowACP && kind == proto.PermissionAgentAgyACP {
				continue
			}
			filtered = append(filtered, req)
		}
		fn(group, filtered, syncSeq)
	}
}
