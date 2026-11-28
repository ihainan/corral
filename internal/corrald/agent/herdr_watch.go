//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr/wire"
)

const (
	defaultHerdrKickSettle  = 250 * time.Millisecond
	defaultHerdrRetryBase   = time.Second
	defaultHerdrRetryMax    = 30 * time.Second
	defaultHerdrSafetyTick  = 30 * time.Second
	maxHerdrAlertScreenSize = 16 << 10
)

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
	herdr      *HerdrExecutor
	rd         *capReader
	emit       WatchEmitter
	lookupLog  func(socket, paneID string) string
	nowFn      func() time.Time
	kickSettle time.Duration
	retryBase  time.Duration
	safetyTick time.Duration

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
		herdr:      herdr,
		rd:         rd,
		emit:       emit,
		lookupLog:  lookupLog,
		nowFn:      nowFn,
		kickSettle: kickSettle,
		retryBase:  retryBase,
		safetyTick: defaultHerdrSafetyTick,
		runners:    make(map[string]*herdrSockRunner),
	}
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

	for ctx.Err() == nil {
		began := m.nowFn()
		nextPrev, serverGone, err := m.watchOnce(ctx, sockPath, prev)
		if nextPrev != nil {
			prev = nextPrev
		}
		if ctx.Err() != nil {
			if parent.Err() == nil && runner != nil && runner.removed.Load() && prev != nil {
				m.emitAllGone(parent, sockPath, prev)
			}
			return
		}
		if err == nil || m.nowFn().Sub(began) > 30*time.Second {
			backoff = m.retryBase
		}
		if err != nil {
			// Emit "gone" for all panes ONLY when the socket is missing or
			// session.snapshot itself failed; a closed events.subscribe stream
			// simply reconnects and re-snapshots, diffing against prev.
			if serverGone && prev != nil {
				m.emitAllGone(ctx, sockPath, prev)
				prev = nil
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
		m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], p.AgentStatus, "gone")
	}
}

// snapshotPanes fetches a one-time report of watched panes across all watched
// herdr sockets after a (re)connect. Blocked panes include their screen read
// (with a post-read re-check) so the gateway can re-announce them quietly.
// Sockets whose snapshot fails or times out are simply skipped.
func (m *herdrStatusMonitor) snapshotPanes(ctx context.Context) []proto.AgentStatusPane {
	if m == nil || m.herdr == nil {
		return nil
	}
	m.mu.Lock()
	socks := make([]string, 0, len(m.runners))
	for sock := range m.runners {
		socks = append(socks, sock)
	}
	m.mu.Unlock()
	sort.Strings(socks)
	out := make([]proto.AgentStatusPane, 0)
	for _, sock := range socks {
		sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		snap, err := m.fetchSnapshot(sctx, sock)
		cancel()
		if err != nil || snap == nil {
			continue
		}
		labels := make(map[string]string, len(snap.Workspaces))
		for _, ws := range snap.Workspaces {
			labels[ws.ID] = ws.Label
		}
		for _, p := range snap.Panes {
			item := proto.AgentStatusPane{
				Socket:     sock,
				PaneID:     p.ID,
				Workspace:  labels[p.WorkspaceID],
				Agent:      p.Agent,
				Label:      p.Label,
				Title:      p.Title,
				Status:     p.AgentStatus,
				TerminalID: p.TerminalID,
				StateSeq:   p.StateSeq,
			}
			if p.AgentSession != nil {
				item.AgentSession = p.AgentSession.Value
			}
			if p.AgentStatus == "blocked" {
				rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
				text, rerr := m.herdr.ReadPane(rctx, sock, p.ID, "visible", 80, false)
				rcancel()
				if ctx.Err() != nil {
					return out
				}
				if rerr == nil && text != "" {
					if len(text) > maxHerdrAlertScreenSize {
						text = text[len(text)-maxHerdrAlertScreenSize:]
					}
					item.ScreenText = text
				}
				// Re-check that the pane is still blocked after the screen read.
				cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
				recheck, serr := m.fetchSnapshot(cctx, sock)
				ccancel()
				if serr == nil && recheck != nil {
					stillBlocked := false
					for _, cur := range recheck.Panes {
						if cur.ID == p.ID {
							if cur.AgentStatus == "blocked" {
								stillBlocked = true
								if cur.TerminalID != "" {
									item.TerminalID = cur.TerminalID
								}
								if cur.StateSeq > 0 {
									item.StateSeq = cur.StateSeq
								}
							}
							break
						}
					}
					if !stillBlocked {
						continue
					}
				}
			}
			out = append(out, item)
		}
	}
	return out
}

func (m *herdrStatusMonitor) fetchSnapshot(ctx context.Context, sockPath string) (*herdrSnapshot, error) {
	c, err := m.herdr.Dial(ctx, sockPath)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var res struct {
		Snapshot herdrSnapshot `json:"snapshot"`
	}
	if err := c.CallWithin(ctx, m.herdr.callTimeoutDur(), "session.snapshot", nil, &res); err != nil {
		return nil, err
	}
	snap := &res.Snapshot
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

func (m *herdrStatusMonitor) watchOnce(ctx context.Context, sockPath string, prev *herdrSnapshot) (*herdrSnapshot, bool, error) {
	snap, err := m.fetchSnapshot(ctx, sockPath)
	if err != nil {
		return prev, true, err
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

	probeAfterStreamErr := func(streamErr error) (*herdrSnapshot, bool, error) {
		if ctx.Err() != nil {
			return prev, false, nil
		}
		next, serr := m.fetchSnapshot(ctx, sockPath)
		if serr != nil {
			// Socket missing or session.snapshot itself failed: server is gone.
			return prev, true, serr
		}
		// Server is still alive; only the events.subscribe stream closed.
		// Diff against prev and return serverGone=false so watchSocket reconnects
		// the stream without emitting spurious "gone" events.
		prev = m.diffAndEmit(ctx, sockPath, prev, next)
		return prev, false, streamErr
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
			return prev, false, nil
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
				return prev, false, nil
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
			return prev, true, err
		}
		prev = m.diffAndEmit(ctx, sockPath, prev, next)
		if herdrPaneSetKey(prev) != paneKey {
			return prev, false, nil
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
	before := make(map[string]string, len(prev.Panes))
	for _, p := range prev.Panes {
		before[p.ID] = p.AgentStatus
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
		if from, ok := before[p.ID]; ok && from != p.AgentStatus {
			if recheckSnap := m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], from, p.AgentStatus); recheckSnap != nil {
				// A blocked alert was aborted after re-checking a fresher
				// snapshot where the pane had already moved on. Update this
				// pane in effective to the re-checked state (or remove it if
				// gone) so a subsequent blocked transition with a new seq is
				// not masked by a stale blocked prev.
				applyRecheckPane(effective, p.ID, recheckSnap)
			}
		}
	}
	for _, p := range prev.Panes {
		if !seen[p.ID] {
			m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], p.AgentStatus, "gone")
		}
	}
	return effective
}

func applyRecheckPane(effective *herdrSnapshot, paneID string, recheckSnap *herdrSnapshot) {
	if effective == nil || recheckSnap == nil {
		return
	}
	var fresh *herdrPane
	for i := range recheckSnap.Panes {
		if recheckSnap.Panes[i].ID == paneID {
			cp := recheckSnap.Panes[i]
			fresh = &cp
			break
		}
	}
	for i := range effective.Panes {
		if effective.Panes[i].ID == paneID {
			if fresh != nil {
				effective.Panes[i] = *fresh
			} else {
				effective.Panes = append(effective.Panes[:i], effective.Panes[i+1:]...)
			}
			return
		}
	}
}

func (m *herdrStatusMonitor) emitTransition(ctx context.Context, sockPath string, p herdrPane, workspace, from, to string) *herdrSnapshot {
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
		if snap, serr := m.fetchSnapshot(ctx, sockPath); serr == nil && snap != nil {
			stillBlocked := false
			for _, cur := range snap.Panes {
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
				return snap
			}
		}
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
