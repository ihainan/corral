package gw

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// AgyACPWorkerTarget describes the host-side paths needed to spawn a detached
// `corrald agy-acp-worker` process over SSH for a host.
type AgyACPWorkerTarget struct {
	BinPath   string
	HomeDir   string
	StateDir  string
	SocketDir string
}

func isAgyACPCapName(capName string) bool {
	switch capName {
	case proto.ReadAgyACP, // equals proto.EgressAgyACP ("agy-acp")
		proto.MethodAgyACPList, proto.MethodAgyACPGet, proto.MethodAgyACPPrompt,
		proto.MethodAgyACPCancel, proto.MethodAgyACPSetModel, proto.MethodAgyACPSetMode,
		proto.MethodAgyACPSetEffort, proto.MethodAgyACPRetryAuth, proto.MethodAgyACPClose:
		return true
	default:
		return false
	}
}

// AgyACPList queries corrald for all live Antigravity ACP worker snapshots.
func (c *Client) AgyACPList(ctx context.Context) ([]proto.AgyACPSessionSnap, error) {
	var res proto.AgyACPListResult
	if err := c.Call(ctx, proto.MethodAgyACPList, nil, &res); err != nil {
		return nil, err
	}
	if res.Sessions == nil {
		return []proto.AgyACPSessionSnap{}, nil
	}
	return res.Sessions, nil
}

// AgyACPGet fetches the current snapshot of a single ACP session by sid.
func (c *Client) AgyACPGet(ctx context.Context, sid string) (*proto.AgyACPSessionSnap, error) {
	var res proto.AgyACPSessionSnap
	if err := c.Call(ctx, proto.MethodAgyACPGet, proto.AgyACPGetParams{SID: sid}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPPrompt submits or steers an asynchronous ACP prompt turn.
func (c *Client) AgyACPPrompt(ctx context.Context, params proto.AgyACPPromptParams) (*proto.AgyACPPromptResult, error) {
	var res proto.AgyACPPromptResult
	if err := c.Call(ctx, proto.MethodAgyACPPrompt, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPCancel requests cancellation of an in-flight ACP turn.
func (c *Client) AgyACPCancel(ctx context.Context, params proto.AgyACPCancelParams) (*proto.AgyACPCancelResult, error) {
	var res proto.AgyACPCancelResult
	if err := c.Call(ctx, proto.MethodAgyACPCancel, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPSetModel updates the active model for an ACP session.
func (c *Client) AgyACPSetModel(ctx context.Context, params proto.AgyACPSetModelParams) (*proto.AgyACPSetModelResult, error) {
	var res proto.AgyACPSetModelResult
	if err := c.Call(ctx, proto.MethodAgyACPSetModel, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPSetMode updates the active mode for an ACP session.
func (c *Client) AgyACPSetMode(ctx context.Context, params proto.AgyACPSetModeParams) (*proto.AgyACPSetModeResult, error) {
	var res proto.AgyACPSetModeResult
	if err := c.Call(ctx, proto.MethodAgyACPSetMode, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPSetEffort updates the `thought_level` config option for an ACP session.
func (c *Client) AgyACPSetEffort(ctx context.Context, params proto.AgyACPSetEffortParams) (*proto.AgyACPSetEffortResult, error) {
	var res proto.AgyACPSetEffortResult
	if err := c.Call(ctx, proto.MethodAgyACPSetEffort, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPRetryAuth re-probes authentication on an ACP session after `-32000`.
func (c *Client) AgyACPRetryAuth(ctx context.Context, params proto.AgyACPRetryAuthParams) (*proto.AgyACPRetryAuthResult, error) {
	var res proto.AgyACPRetryAuthResult
	if err := c.Call(ctx, proto.MethodAgyACPRetryAuth, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// AgyACPClose closes an ACP session, stops its detached worker & child process
// group, releases session locks, and removes its session metadata record.
func (c *Client) AgyACPClose(ctx context.Context, params proto.AgyACPCloseParams) (*proto.AgyACPCloseResult, error) {
	var res proto.AgyACPCloseResult
	if err := c.Call(ctx, proto.MethodAgyACPClose, params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// SetAgyACPCallback registers a callback invoked whenever corrald pushes an
// `agy_acp.updated` event for a scope-consented host.
func (m *Manager) SetAgyACPCallback(onUpdated func(refs []HostUserRef, ev proto.AgyACPUpdatedEvent)) {
	if m == nil {
		return
	}
	m.watchCbMu.Lock()
	m.onAgyACPUpdated = onUpdated
	m.watchCbMu.Unlock()
}

// SupportsAgyACP reports whether (userID, hostID) has an active,
// scope-consented corrald connection advertising FeatureAgyACP.
func (m *Manager) SupportsAgyACP(userID, hostID int64) bool {
	if m == nil {
		return false
	}
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ReadAgyACP)
	if !ok || sc == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hello != nil && sc.hello.HasFeature(proto.FeatureAgyACP)
}

// AgyACPReadiness reports whether Antigravity ACP is ready on (userID, hostID)
// from corrald's perspective, distinguishing "corrald_not_running",
// "corrald_outdated", and "corrald_needs_consent".
func (m *Manager) AgyACPReadiness(userID, hostID int64) (bool, string) {
	if m == nil || m.AdminDisabled() || !m.Available() {
		return false, "corrald_not_running"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := m.store.CorraldHostByID(ctx, hostID)
	if err != nil || EffectiveUserState(toSnapshot(ch), userID) != StateRunning {
		return false, "corrald_not_running"
	}
	m.mu.Lock()
	key, ok := m.hostConn[hostID]
	var sc *sharedConn
	if ok {
		sc = m.conns[key]
	}
	m.mu.Unlock()
	if sc == nil {
		return false, "corrald_not_running"
	}
	sc.mu.Lock()
	client := sc.client
	hello := sc.hello
	sc.mu.Unlock()
	if client == nil || client.Closed() || hello == nil {
		return false, "corrald_not_running"
	}
	if !hello.HasFeature(proto.FeatureAgyACP) {
		return false, "corrald_outdated"
	}
	consented, hasConsented := parseManifestJSON(ch.ManifestJSON)
	if !hasConsented || !manifestHasAgyACP(consented) || !CapAllowedByScope(consented, hello.Manifest, proto.ReadAgyACP) {
		return false, "corrald_needs_consent"
	}
	return true, ""
}

// AgyACPWorkerTargetForHost returns the host-side corrald binary, home, state,
// and socket directories needed to spawn `corrald agy-acp-worker --detach` on
// (userID, hostID) when Agy ACP is supported and within consented scope.
func (m *Manager) AgyACPWorkerTargetForHost(userID, hostID int64) (AgyACPWorkerTarget, bool) {
	_, sc, ok := m.clientAndConnForCap(userID, hostID, proto.ReadAgyACP)
	if !ok || sc == nil {
		return AgyACPWorkerTarget{}, false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.hello == nil || !sc.hello.HasFeature(proto.FeatureAgyACP) {
		return AgyACPWorkerTarget{}, false
	}
	homeDir := strings.TrimRight(strings.TrimSpace(sc.homeDir), "/")
	libDir := strings.TrimRight(strings.TrimSpace(sc.libDir), "/")
	if libDir == "" && homeDir != "" {
		libDir = homeDir + "/.local/lib/corral"
	}
	binPath := ""
	if libDir != "" {
		binPath = libDir + "/corrald"
	}
	stateDir := strings.TrimRight(strings.TrimSpace(sc.stateDir), "/")
	sockPath := strings.TrimSpace(sc.socketPath)
	if sockPath == "" && sc.health != nil {
		sockPath = strings.TrimSpace(sc.health.Socket)
	}
	sockDir := ""
	if sockPath != "" {
		sockDir = path.Dir(sockPath)
	}
	if !isCleanHostPath(binPath) || !isCleanHostPath(stateDir) || !isCleanHostPath(sockDir) {
		return AgyACPWorkerTarget{}, false
	}
	return AgyACPWorkerTarget{
		BinPath:   binPath,
		HomeDir:   homeDir,
		StateDir:  stateDir,
		SocketDir: sockDir,
	}, true
}

func (m *Manager) agyACPClient(userID, hostID int64, capName string) (*Client, error) {
	if m == nil {
		return nil, ErrNotConnected
	}
	client, sc, ok := m.clientAndConnForCap(userID, hostID, capName)
	if !ok || client == nil || sc == nil {
		return nil, ErrNotConnected
	}
	sc.mu.Lock()
	hasFeat := sc.hello != nil && sc.hello.HasFeature(proto.FeatureAgyACP)
	sc.mu.Unlock()
	if !hasFeat {
		return nil, &proto.RPCError{Code: proto.ErrNotSupported, Message: "corrald lacks agy_acp"}
	}
	return client, nil
}

// AgyACPList lists all live Antigravity ACP sessions on (userID, hostID).
func (m *Manager) AgyACPList(ctx context.Context, userID, hostID int64) ([]proto.AgyACPSessionSnap, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPList)
	if err != nil {
		return nil, err
	}
	return client.AgyACPList(ctx)
}

// AgyACPGet returns the current snapshot for sid on (userID, hostID).
func (m *Manager) AgyACPGet(ctx context.Context, userID, hostID int64, sid string) (*proto.AgyACPSessionSnap, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPGet)
	if err != nil {
		return nil, err
	}
	return client.AgyACPGet(ctx, sid)
}

// AgyACPPrompt submits or steers an ACP prompt turn on (userID, hostID).
func (m *Manager) AgyACPPrompt(ctx context.Context, userID, hostID int64, params proto.AgyACPPromptParams) (*proto.AgyACPPromptResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPPrompt)
	if err != nil {
		return nil, err
	}
	return client.AgyACPPrompt(ctx, params)
}

// AgyACPCancel cancels an active ACP turn on (userID, hostID).
func (m *Manager) AgyACPCancel(ctx context.Context, userID, hostID int64, params proto.AgyACPCancelParams) (*proto.AgyACPCancelResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPCancel)
	if err != nil {
		return nil, err
	}
	return client.AgyACPCancel(ctx, params)
}

// AgyACPSetModel changes the active model on an ACP session.
func (m *Manager) AgyACPSetModel(ctx context.Context, userID, hostID int64, params proto.AgyACPSetModelParams) (*proto.AgyACPSetModelResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPSetModel)
	if err != nil {
		return nil, err
	}
	return client.AgyACPSetModel(ctx, params)
}

// AgyACPSetMode changes the active mode on an ACP session.
func (m *Manager) AgyACPSetMode(ctx context.Context, userID, hostID int64, params proto.AgyACPSetModeParams) (*proto.AgyACPSetModeResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPSetMode)
	if err != nil {
		return nil, err
	}
	return client.AgyACPSetMode(ctx, params)
}

// AgyACPSetEffort changes the active `thought_level` on an ACP session.
func (m *Manager) AgyACPSetEffort(ctx context.Context, userID, hostID int64, params proto.AgyACPSetEffortParams) (*proto.AgyACPSetEffortResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPSetEffort)
	if err != nil {
		return nil, err
	}
	return client.AgyACPSetEffort(ctx, params)
}

// AgyACPRetryAuth re-probes authentication on an ACP session.
func (m *Manager) AgyACPRetryAuth(ctx context.Context, userID, hostID int64, params proto.AgyACPRetryAuthParams) (*proto.AgyACPRetryAuthResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPRetryAuth)
	if err != nil {
		return nil, err
	}
	return client.AgyACPRetryAuth(ctx, params)
}

// AgyACPClose stops an ACP session and its detached worker cleanly.
func (m *Manager) AgyACPClose(ctx context.Context, userID, hostID int64, params proto.AgyACPCloseParams) (*proto.AgyACPCloseResult, error) {
	client, err := m.agyACPClient(userID, hostID, proto.MethodAgyACPClose)
	if err != nil {
		return nil, err
	}
	return client.AgyACPClose(ctx, params)
}

func (m *Manager) filterAgyACPScopeRefs(refs []HostUserRef) []HostUserRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]HostUserRef, 0, len(refs))
	for _, ref := range refs {
		if ref.UserID > 0 && ref.HostID > 0 && m.SupportsAgyACP(ref.UserID, ref.HostID) {
			out = append(out, ref)
		}
	}
	return out
}

func (m *Manager) handleAgyACPUpdatedEvent(sc *sharedConn, ev proto.Event) {
	if len(ev.Data) == 0 {
		return
	}
	var data proto.AgyACPUpdatedEvent
	if err := json.Unmarshal(ev.Data, &data); err != nil || data.SID == "" {
		return
	}
	refs := m.filterAgyACPScopeRefs(m.connHostRefs(sc))
	if len(refs) == 0 {
		return
	}
	m.watchCbMu.RLock()
	fn := m.onAgyACPUpdated
	m.watchCbMu.RUnlock()
	if fn != nil {
		fn(refs, data)
	}
}
