//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr/wire"
)

const (
	defaultHerdrKickSettle        = 250 * time.Millisecond
	defaultHerdrRetryBase         = time.Second
	defaultHerdrRetryMax          = 30 * time.Second
	defaultHerdrSafetyTick        = 30 * time.Second
	defaultHerdrSnapshotFailGrace = 30 * time.Second
	maxHerdrAlertScreenSize       = 16 << 10
)

// errIncompleteHerdrSnapshot marks a malformed/partial session.snapshot response
// (e.g. missing or null panes/workspaces). The herdr server is still reachable,
// so the monitor must ignore this snapshot without accumulating fail-grace time
// or emitting spurious "gone" events (P1-新8).
var errIncompleteHerdrSnapshot = errors.New("herdr snapshot incomplete")

type herdrSnapshot struct {
	Workspaces []herdrWorkspace `json:"workspaces"`
	Panes      []herdrPane      `json:"panes"`
	Agents     []herdrPane      `json:"agents"`
}

type herdrWorkspace struct {
	ID    string `json:"workspace_id"`
	Label string `json:"label"`
}

type herdrAgentSession struct {
	Value string `json:"value"`
}

type herdrPane struct {
	ID           string             `json:"pane_id"`
	WorkspaceID  string             `json:"workspace_id"`
	AgentStatus  string             `json:"agent_status"`
	Agent        string             `json:"agent,omitempty"`
	Label        string             `json:"label,omitempty"`
	Title        string             `json:"terminal_title_stripped,omitempty"`
	AgentSession *herdrAgentSession `json:"agent_session,omitempty"`
	TerminalID   string             `json:"terminal_id,omitempty"`
	StateSeq     int64              `json:"state_change_seq,omitempty"`
}

type herdrSockRunner struct {
	cancel  context.CancelFunc
	removed atomic.Bool
}

type herdrStatusMonitor struct {
	herdr             *HerdrExecutor
	rd                *capReader
	emit              WatchEmitter
	lookupLog         func(socket, paneID string) string
	nowFn             func() time.Time
	kickSettle        time.Duration
	retryBase         time.Duration
	safetyTick        time.Duration
	snapshotFailGrace time.Duration

	mu      sync.Mutex
	runners map[string]*herdrSockRunner
	wg      sync.WaitGroup
}

func newHerdrStatusMonitor(
	herdr *HerdrExecutor,
	rd *capReader,
	emit WatchEmitter,
	lookupLog func(socket, paneID string) string,
	nowFn func() time.Time,
	kickSettle time.Duration,
	retryBase time.Duration,
) *herdrStatusMonitor {
	if kickSettle <= 0 {
		kickSettle = defaultHerdrKickSettle
	}
	if retryBase <= 0 {
		retryBase = defaultHerdrRetryBase
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &herdrStatusMonitor{
		herdr:             herdr,
		rd:                rd,
		emit:              emit,
		lookupLog:         lookupLog,
		nowFn:             nowFn,
		kickSettle:        kickSettle,
		retryBase:         retryBase,
		safetyTick:        defaultHerdrSafetyTick,
		snapshotFailGrace: defaultHerdrSnapshotFailGrace,
		runners:           make(map[string]*herdrSockRunner),
	}
}

func (m *herdrStatusMonitor) snapshotFailGraceDur() time.Duration {
	if m != nil && m.snapshotFailGrace > 0 {
		return m.snapshotFailGrace
	}
	return defaultHerdrSnapshotFailGrace
}

func (m *herdrStatusMonitor) socketMissing(sockPath string, err error) bool {
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if m.rd != nil {
		_, lerr := m.rd.lstat(proto.ReadPaneScreenHerdr, sockPath)
		if errors.Is(lerr, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

func (m *herdrStatusMonitor) sync(parent context.Context, sockets []string) {
	if m == nil || m.herdr == nil || parent.Err() != nil {
		return
	}
	want := make(map[string]struct{}, len(sockets))
	for _, s := range sockets {
		if isCleanAbsPath(s) {
			want[s] = struct{}{}
		}
	}

	m.mu.Lock()
	for sock, r := range m.runners {
		if _, ok := want[sock]; !ok {
			r.removed.Store(true)
			r.cancel()
			delete(m.runners, sock)
		}
	}
	for sock := range want {
		if _, exists := m.runners[sock]; exists {
			continue
		}
		rctx, rcancel := context.WithCancel(parent)
		r := &herdrSockRunner{cancel: rcancel}
		m.runners[sock] = r
		m.wg.Add(1)
		go func(sockPath string, ctx context.Context, runner *herdrSockRunner) {
			defer m.wg.Done()
			m.watchSocket(parent, ctx, sockPath, runner)
		}(sock, rctx, r)
	}
	m.mu.Unlock()
}

func (m *herdrStatusMonitor) stopAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	for sock, r := range m.runners {
		r.cancel()
		delete(m.runners, sock)
	}
	m.mu.Unlock()
	m.wg.Wait()
}

func (m *herdrStatusMonitor) watchSocket(parent, ctx context.Context, sockPath string, runner *herdrSockRunner) {
	backoff := m.retryBase
	var prev *herdrSnapshot
	var snapshotFailSince time.Time
	defer func() {
		if parent.Err() == nil && runner != nil && runner.removed.Load() && prev != nil && len(prev.Panes) > 0 {
			m.emitAllGone(parent, sockPath, prev)
		}
	}()

	for ctx.Err() == nil {
		began := m.nowFn()
		nextPrev, hadSnapOK, snapshotFailed, err := m.watchOnce(ctx, sockPath, prev)
		if nextPrev != nil {
			prev = nextPrev
		}
		if ctx.Err() != nil {
			return
		}
		if hadSnapOK || errors.Is(err, errIncompleteHerdrSnapshot) {
			snapshotFailSince = time.Time{}
		}
		if err == nil || m.nowFn().Sub(began) > 30*time.Second {
			backoff = m.retryBase
		}
		if err != nil {
			// Emit "gone" for all panes ONLY when the socket file is missing,
			// or session.snapshot has failed continuously for snapshotFailGrace
			// (30 s). Transient snapshot errors, incomplete/malformed snapshots,
			// and closed events.subscribe streams keep prev and retry, diffing
			// against prev on recovery.
			if snapshotFailed && !errors.Is(err, errIncompleteHerdrSnapshot) && prev != nil {
				now := m.nowFn()
				if m.socketMissing(sockPath, err) {
					if len(prev.Panes) > 0 {
						m.emitAllGone(ctx, sockPath, prev)
					}
					prev = nil
					snapshotFailSince = time.Time{}
				} else if len(prev.Panes) > 0 {
					if snapshotFailSince.IsZero() {
						snapshotFailSince = now
					}
					if now.Sub(snapshotFailSince) >= m.snapshotFailGraceDur() {
						m.emitAllGone(ctx, sockPath, prev)
						// Keep a non-nil empty snapshot (not nil) so the first
						// successful snapshot after a 30 s failure outage emits
						// blocked for panes that are blocked in it, instead of
						// treating it as a silent baseline.
						prev = &herdrSnapshot{}
						snapshotFailSince = time.Time{}
					}
				}
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, defaultHerdrRetryMax)
		}
	}
}

func (m *herdrStatusMonitor) emitAllGone(ctx context.Context, sockPath string, prev *herdrSnapshot) {
	if prev == nil || m.emit == nil || ctx.Err() != nil {
		return
	}
	labels := make(map[string]string, len(prev.Workspaces))
	for _, ws := range prev.Workspaces {
		labels[ws.ID] = ws.Label
	}
	for _, p := range prev.Panes {
		m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], p.AgentStatus, "gone", nil)
	}
}

func (m *herdrStatusMonitor) fetchSnapshot(ctx context.Context, sockPath string) (*herdrSnapshot, error) {
	c, err := m.herdr.Dial(ctx, sockPath)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var res struct {
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := c.CallWithin(ctx, m.herdr.callTimeoutDur(), "session.snapshot", nil, &res); err != nil {
		return nil, err
	}
	if len(res.Snapshot) == 0 {
		return nil, fmt.Errorf("%w: missing snapshot field", errIncompleteHerdrSnapshot)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(res.Snapshot, &fields); err != nil {
		return nil, fmt.Errorf("%w: invalid snapshot object: %v", errIncompleteHerdrSnapshot, err)
	}
	if _, hasPanes := fields["panes"]; !hasPanes {
		return nil, fmt.Errorf("%w: missing panes field", errIncompleteHerdrSnapshot)
	}
	if _, hasWS := fields["workspaces"]; !hasWS {
		return nil, fmt.Errorf("%w: missing workspaces field", errIncompleteHerdrSnapshot)
	}
	var snapObj herdrSnapshot
	if err := json.Unmarshal(res.Snapshot, &snapObj); err != nil {
		return nil, fmt.Errorf("%w: decode snapshot: %v", errIncompleteHerdrSnapshot, err)
	}
	if snapObj.Panes == nil || snapObj.Workspaces == nil {
		return nil, fmt.Errorf("%w: null panes or workspaces field", errIncompleteHerdrSnapshot)
	}
	wsIDs := make(map[string]struct{}, len(snapObj.Workspaces))
	for _, ws := range snapObj.Workspaces {
		if ws.ID != "" {
			wsIDs[ws.ID] = struct{}{}
		}
	}
	for _, p := range snapObj.Panes {
		if p.ID != "" {
			if p.WorkspaceID == "" {
				return nil, fmt.Errorf("%w: pane %s missing workspace_id", errIncompleteHerdrSnapshot, p.ID)
			}
			if _, ok := wsIDs[p.WorkspaceID]; !ok {
				return nil, fmt.Errorf("%w: pane %s references unknown workspace_id %s", errIncompleteHerdrSnapshot, p.ID, p.WorkspaceID)
			}
		}
	}
	for _, a := range snapObj.Agents {
		if a.ID != "" {
			if a.WorkspaceID == "" {
				return nil, fmt.Errorf("%w: agent %s missing workspace_id", errIncompleteHerdrSnapshot, a.ID)
			}
			if _, ok := wsIDs[a.WorkspaceID]; !ok {
				return nil, fmt.Errorf("%w: agent %s references unknown workspace_id %s", errIncompleteHerdrSnapshot, a.ID, a.WorkspaceID)
			}
		}
	}
	snap := &snapObj
	mergeHerdrAgentInfo(snap)
	return snap, nil
}

func mergeHerdrAgentInfo(snap *herdrSnapshot) {
	if snap == nil || len(snap.Agents) == 0 {
		return
	}
	byID := make(map[string]herdrPane, len(snap.Agents))
	for _, a := range snap.Agents {
		if a.ID != "" {
			byID[a.ID] = a
		}
	}
	for i := range snap.Panes {
		a, ok := byID[snap.Panes[i].ID]
		if !ok {
			continue
		}
		if snap.Panes[i].Agent == "" {
			snap.Panes[i].Agent = a.Agent
		}
		if snap.Panes[i].Label == "" {
			snap.Panes[i].Label = a.Label
		}
		if snap.Panes[i].Title == "" {
			snap.Panes[i].Title = a.Title
		}
		if snap.Panes[i].AgentSession == nil {
			snap.Panes[i].AgentSession = a.AgentSession
		}
		if snap.Panes[i].TerminalID == "" {
			snap.Panes[i].TerminalID = a.TerminalID
		}
		if snap.Panes[i].StateSeq == 0 {
			snap.Panes[i].StateSeq = a.StateSeq
		}
	}
}

func herdrPaneSetKey(snap *herdrSnapshot) string {
	if snap == nil || len(snap.Panes) == 0 {
		return ""
	}
	ids := make([]string, 0, len(snap.Panes))
	for _, p := range snap.Panes {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += id
	}
	return out
}

func (m *herdrStatusMonitor) watchOnce(ctx context.Context, sockPath string, prev *herdrSnapshot) (*herdrSnapshot, bool, bool, error) {
	snap, err := m.fetchSnapshot(ctx, sockPath)
	if err != nil {
		if errors.Is(err, errIncompleteHerdrSnapshot) {
			return prev, false, false, err
		}
		return prev, false, true, err
	}
	prev = m.diffAndEmit(ctx, sockPath, prev, snap)

	baseSubs := []map[string]any{
		{"type": "workspace.created"}, {"type": "workspace.updated"}, {"type": "workspace.closed"}, {"type": "workspace.renamed"},
		{"type": "tab.created"}, {"type": "tab.closed"}, {"type": "tab.renamed"},
		{"type": "pane.created"}, {"type": "pane.closed"}, {"type": "pane.exited"}, {"type": "pane.agent_detected"},
	}
	extSubs := append(append([]map[string]any(nil), baseSubs...),
		map[string]any{"type": "pane.moved"},
		map[string]any{"type": "pane.updated"},
	)
	for _, p := range snap.Panes {
		perPane := map[string]any{"type": "pane.agent_status_changed", "pane_id": p.ID}
		baseSubs = append(baseSubs, perPane)
		extSubs = append(extSubs, perPane)
	}

	probeAfterStreamErr := func(streamErr error) (*herdrSnapshot, bool, bool, error) {
		if ctx.Err() != nil {
			return prev, true, false, nil
		}
		next, serr := m.fetchSnapshot(ctx, sockPath)
		if serr != nil {
			if errors.Is(serr, errIncompleteHerdrSnapshot) {
				return prev, true, false, serr
			}
			return prev, true, true, serr
		}
		// Server is still alive; only the events.subscribe stream closed.
		// Diff against prev and return snapshotFailed=false so watchSocket
		// reconnects the stream without emitting spurious "gone" events.
		prev = m.diffAndEmit(ctx, sockPath, prev, next)
		return prev, true, false, streamErr
	}

	evConn, err := m.herdr.Dial(ctx, sockPath)
	if err != nil {
		return probeAfterStreamErr(err)
	}
	if err := evConn.CallWithin(ctx, m.herdr.callTimeoutDur(), "events.subscribe", map[string]any{"subscriptions": extSubs}, nil); err != nil {
		_ = evConn.Close()
		var apiErr *wire.APIError
		if !errors.As(err, &apiErr) {
			return probeAfterStreamErr(err)
		}
		evConn, err = m.herdr.Dial(ctx, sockPath)
		if err != nil {
			return probeAfterStreamErr(err)
		}
		if err := evConn.CallWithin(ctx, m.herdr.callTimeoutDur(), "events.subscribe", map[string]any{"subscriptions": baseSubs}, nil); err != nil {
			_ = evConn.Close()
			return probeAfterStreamErr(err)
		}
	}
	defer evConn.Close()

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	kick := make(chan struct{}, 1)
	errc := make(chan error, 1)
	go func() {
		errc <- evConn.ReadEvents(sctx, func(json.RawMessage) {
			select {
			case kick <- struct{}{}:
			default:
			}
		})
	}()

	paneKey := herdrPaneSetKey(snap)
	tick := time.NewTicker(m.safetyTick)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return prev, true, false, nil
		case err := <-errc:
			if err == nil {
				err = errors.New("herdr event stream ended")
			}
			return probeAfterStreamErr(err)
		case <-kick:
			t := time.NewTimer(m.kickSettle)
			select {
			case <-ctx.Done():
				t.Stop()
				return prev, true, false, nil
			case err := <-errc:
				t.Stop()
				if err == nil {
					err = errors.New("herdr event stream ended")
				}
				return probeAfterStreamErr(err)
			case <-t.C:
			}
			for len(kick) > 0 {
				<-kick
			}
		case <-tick.C:
		}

		next, err := m.fetchSnapshot(ctx, sockPath)
		if err != nil {
			if errors.Is(err, errIncompleteHerdrSnapshot) {
				// Ignore incomplete snapshot and preserve last trusted prev state.
				continue
			}
			return prev, true, true, err
		}
		prev = m.diffAndEmit(ctx, sockPath, prev, next)
		if herdrPaneSetKey(prev) != paneKey {
			return prev, true, false, nil
		}
	}
}

func (m *herdrStatusMonitor) diffAndEmit(ctx context.Context, sockPath string, prev, snap *herdrSnapshot) *herdrSnapshot {
	if snap == nil {
		return prev
	}
	if prev == nil || m.emit == nil {
		return snap
	}
	before := make(map[string]herdrPane, len(prev.Panes))
	for _, p := range prev.Panes {
		before[p.ID] = p
	}
	labels := make(map[string]string, len(snap.Workspaces))
	for _, ws := range prev.Workspaces {
		labels[ws.ID] = ws.Label
	}
	for _, ws := range snap.Workspaces {
		labels[ws.ID] = ws.Label
	}
	effective := &herdrSnapshot{
		Workspaces: snap.Workspaces,
		Panes:      append([]herdrPane(nil), snap.Panes...),
		Agents:     snap.Agents,
	}
	seen := make(map[string]bool, len(snap.Panes))
	for _, p := range snap.Panes {
		seen[p.ID] = true
		prevP, ok := before[p.ID]
		var changed bool
		var from string
		if !ok {
			// After the initial baseline (prev != nil), a pane that is new in
			// this snapshot and already blocked is a transition from "not there".
			changed = p.AgentStatus == "blocked"
		} else {
			from = prevP.AgentStatus
			changed = prevP.AgentStatus != p.AgentStatus ||
				(p.AgentStatus == "blocked" && (p.TerminalID != "" || p.StateSeq > 0) &&
					(prevP.TerminalID != p.TerminalID || prevP.StateSeq != p.StateSeq))
		}
		if changed {
			if recheckSnap := m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], from, p.AgentStatus, snap); recheckSnap != nil {
				// A blocked alert was aborted after re-checking a fresher
				// snapshot where the pane had already moved on. Update this
				// pane in effective to the re-checked state (or remove it if
				// gone) so a subsequent blocked transition with a new seq is
				// not masked by a stale blocked prev.
				fresh, freshWS := applyRecheckPane(effective, p.ID, recheckSnap)
				// If the pane was previously blocked, emit the transition out
				// of blocked so the gateway clears its in-memory blocked state
				// instead of swallowing it when updating the baseline.
				if from == "blocked" {
					if fresh != nil && fresh.AgentStatus != "" {
						ws := freshWS
						if ws == "" {
							ws = labels[fresh.WorkspaceID]
						}
						if ws == "" {
							ws = labels[p.WorkspaceID]
						}
						m.emitTransition(ctx, sockPath, *fresh, ws, "blocked", fresh.AgentStatus, nil)
					} else {
						m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], "blocked", "gone", nil)
					}
				}
			}
		}
	}
	for _, p := range prev.Panes {
		if !seen[p.ID] {
			m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], p.AgentStatus, "gone", nil)
		}
	}
	return effective
}

func applyRecheckPane(effective *herdrSnapshot, paneID string, recheckSnap *herdrSnapshot) (*herdrPane, string) {
	if effective == nil || recheckSnap == nil {
		return nil, ""
	}
	var fresh *herdrPane
	for i := range recheckSnap.Panes {
		if recheckSnap.Panes[i].ID == paneID {
			cp := recheckSnap.Panes[i]
			fresh = &cp
			break
		}
	}
	wsLabel := ""
	if fresh != nil {
		for _, ws := range recheckSnap.Workspaces {
			if ws.ID == fresh.WorkspaceID {
				wsLabel = ws.Label
				break
			}
		}
	}
	for i := range effective.Panes {
		if effective.Panes[i].ID == paneID {
			if fresh != nil {
				effective.Panes[i] = *fresh
			} else {
				effective.Panes = append(effective.Panes[:i], effective.Panes[i+1:]...)
			}
			return fresh, wsLabel
		}
	}
	return fresh, wsLabel
}

func liveAgentPanesFromSnapshot(snap *herdrSnapshot) []proto.AgentLivePane {
	if snap == nil {
		return nil
	}
	seen := make(map[string]bool, len(snap.Panes))
	out := make([]proto.AgentLivePane, 0, len(snap.Panes))
	add := func(p herdrPane) {
		if p.ID == "" || seen[p.ID] || p.Agent == "" || p.AgentStatus == "gone" {
			return
		}
		seen[p.ID] = true
		sess := ""
		if p.AgentSession != nil {
			sess = p.AgentSession.Value
		}
		out = append(out, proto.AgentLivePane{
			PaneID:       p.ID,
			Agent:        p.Agent,
			AgentStatus:  p.AgentStatus,
			TerminalID:   p.TerminalID,
			AgentSession: sess,
		})
	}
	for _, p := range snap.Panes {
		add(p)
	}
	for _, p := range snap.Agents {
		add(p)
	}
	return out
}

func (m *herdrStatusMonitor) emitTransition(ctx context.Context, sockPath string, p herdrPane, workspace, from, to string, snap *herdrSnapshot) *herdrSnapshot {
	ev := proto.AgentStatusEventData{
		Socket:     sockPath,
		PaneID:     p.ID,
		Workspace:  workspace,
		Agent:      p.Agent,
		Label:      p.Label,
		Title:      p.Title,
		TerminalID: p.TerminalID,
		StateSeq:   p.StateSeq,
		From:       from,
		To:         to,
	}
	if p.AgentSession != nil {
		ev.AgentSession = p.AgentSession.Value
	}
	if to == "blocked" {
		liveSnap := snap
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		text, err := m.herdr.ReadPane(rctx, sockPath, p.ID, "visible", 80, false)
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		if err == nil && text != "" {
			if len(text) > maxHerdrAlertScreenSize {
				text = text[len(text)-maxHerdrAlertScreenSize:]
			}
			ev.ScreenText = text
		}
		// Re-check that the pane is still blocked after the screen read.
		if recheck, serr := m.fetchSnapshot(ctx, sockPath); serr == nil && recheck != nil {
			stillBlocked := false
			for _, cur := range recheck.Panes {
				if cur.ID == p.ID {
					if cur.AgentStatus == "blocked" {
						stillBlocked = true
						if cur.TerminalID != "" {
							ev.TerminalID = cur.TerminalID
						}
						if cur.StateSeq > 0 {
							ev.StateSeq = cur.StateSeq
						}
					}
					break
				}
			}
			if !stillBlocked {
				return recheck
			}
			liveSnap = recheck
		}
		ev.LivePanes = liveAgentPanesFromSnapshot(liveSnap)
	}
	if to == "done" && (from == "working" || from == "blocked") && m.lookupLog != nil {
		if logPath := m.lookupLog(sockPath, p.ID); logPath != "" {
			ev.LogPath = logPath
			if m.rd != nil {
				if info, err := m.rd.stat(inferLogCap(logPath), logPath); err == nil {
					ev.LogMtimeMs = info.ModTime().UnixMilli()
					ev.HostNowMs = m.nowFn().UnixMilli()
				}
			}
		}
	}
	_, _ = m.emit(proto.EventAgentStatus, ev)
	return nil
}
