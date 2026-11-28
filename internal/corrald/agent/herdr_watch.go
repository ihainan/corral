//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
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
	cancel context.CancelFunc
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
			r.cancel()
			delete(m.runners, sock)
		}
	}
	for sock := range want {
		if _, exists := m.runners[sock]; exists {
			continue
		}
		rctx, rcancel := context.WithCancel(parent)
		m.runners[sock] = &herdrSockRunner{cancel: rcancel}
		m.wg.Add(1)
		go func(sockPath string, ctx context.Context) {
			defer m.wg.Done()
			m.watchSocket(ctx, sockPath)
		}(sock, rctx)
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

func (m *herdrStatusMonitor) watchSocket(ctx context.Context, sockPath string) {
	backoff := m.retryBase
	var prev *herdrSnapshot

	for ctx.Err() == nil {
		began := m.nowFn()
		nextPrev, err := m.watchOnce(ctx, sockPath, prev)
		if nextPrev != nil {
			prev = nextPrev
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil || m.nowFn().Sub(began) > 30*time.Second {
			backoff = m.retryBase
		}
		if err != nil {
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

func (m *herdrStatusMonitor) watchOnce(ctx context.Context, sockPath string, prev *herdrSnapshot) (*herdrSnapshot, error) {
	snap, err := m.fetchSnapshot(ctx, sockPath)
	if err != nil {
		return prev, err
	}
	m.diffAndEmit(ctx, sockPath, prev, snap)
	prev = snap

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

	evConn, err := m.herdr.Dial(ctx, sockPath)
	if err != nil {
		return prev, err
	}
	if err := evConn.CallWithin(ctx, m.herdr.callTimeoutDur(), "events.subscribe", map[string]any{"subscriptions": extSubs}, nil); err != nil {
		_ = evConn.Close()
		var apiErr *wire.APIError
		if !errors.As(err, &apiErr) {
			return prev, err
		}
		evConn, err = m.herdr.Dial(ctx, sockPath)
		if err != nil {
			return prev, err
		}
		if err := evConn.CallWithin(ctx, m.herdr.callTimeoutDur(), "events.subscribe", map[string]any{"subscriptions": baseSubs}, nil); err != nil {
			_ = evConn.Close()
			return prev, err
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
			return prev, nil
		case err := <-errc:
			if err == nil {
				err = errors.New("herdr event stream ended")
			}
			return prev, err
		case <-kick:
			t := time.NewTimer(m.kickSettle)
			select {
			case <-ctx.Done():
				t.Stop()
				return prev, nil
			case err := <-errc:
				t.Stop()
				if err == nil {
					err = errors.New("herdr event stream ended")
				}
				return prev, err
			case <-t.C:
			}
			for len(kick) > 0 {
				<-kick
			}
		case <-tick.C:
		}

		next, err := m.fetchSnapshot(ctx, sockPath)
		if err != nil {
			return prev, err
		}
		m.diffAndEmit(ctx, sockPath, prev, next)
		prev = next
		if herdrPaneSetKey(next) != paneKey {
			return prev, nil
		}
	}
}

func (m *herdrStatusMonitor) diffAndEmit(ctx context.Context, sockPath string, prev, snap *herdrSnapshot) {
	if prev == nil || snap == nil || m.emit == nil {
		return
	}
	before := make(map[string]string, len(prev.Panes))
	for _, p := range prev.Panes {
		before[p.ID] = p.AgentStatus
	}
	labels := make(map[string]string, len(snap.Workspaces))
	for _, ws := range snap.Workspaces {
		labels[ws.ID] = ws.Label
	}
	seen := make(map[string]bool, len(snap.Panes))
	for _, p := range snap.Panes {
		seen[p.ID] = true
		if from, ok := before[p.ID]; ok && from != p.AgentStatus {
			m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], from, p.AgentStatus)
		}
	}
	for _, p := range prev.Panes {
		if !seen[p.ID] {
			m.emitTransition(ctx, sockPath, p, labels[p.WorkspaceID], p.AgentStatus, "gone")
		}
	}
}

func (m *herdrStatusMonitor) emitTransition(ctx context.Context, sockPath string, p herdrPane, workspace, from, to string) {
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
			return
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
					stillBlocked = cur.AgentStatus == "blocked"
					break
				}
			}
			if !stillBlocked {
				return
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
}
