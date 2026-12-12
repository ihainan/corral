package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	lineageKeptFor       = 30 * 24 * time.Hour
	lineagePruneInterval = time.Hour
	lineageProbeCooldown = 10 * time.Second
	lineageProbeTimeout  = 10 * time.Second
	lineageProbeMaxFiles = 24
	lineageProbePerFile  = 4 << 20  // 4 MiB tail per candidate parent log (covers heavy Claude/Codex logs)
	lineageProbeMaxBytes = 12 << 20 // 12 MiB total budget per probe run
	lineageMetadataTTLMs = 86400000 // 24h (herdr max ttl_ms)
	lineageLocateCool    = 15 * time.Second
)

var lineageRetryAfter = []time.Duration{3 * time.Second, 15 * time.Second, 60 * time.Second}

type livePaneInfo struct {
	PaneID      string
	WorkspaceID string
	TerminalID  string
	Session     string
	Aliases     []string
	Agent       string
	Status      string
	Tokens      map[string]string
}

type knownPaneLog struct {
	agent   string
	session string
	termID  string
	logPath string
}

// lineageTracker maintains the confirmed/rejected parent-child edges for one
// watched herdr server, synchronized with SQLite.
type lineageTracker struct {
	srv          *Server
	sess         *term.Session
	ownerID      int64
	hostID       int64
	server       string
	socket       string
	herdrSession string

	mu          sync.Mutex
	rows        []store.AgentLineage
	live        map[string]livePaneInfo // pane_id -> latest snapshot info
	termToPane  map[string]string       // terminal_id -> pane_id
	knownPanes  map[string]bool         // agent panes already seen in snapshots
	paneLogs    map[string]knownPaneLog // pane_id -> located log path (zero extra SSH)
	lastPruneAt time.Time
	loaded      bool
	poke        func()
	changedCh   chan struct{} // closed and replaced whenever lineage rows/live change

	// When each pane came into being, on the gateway's clock (unix ms): by
	// its terminal, as first seen in a snapshot after the first one (the
	// panes there before have no known birth). With clockOff, the host's
	// clock ahead of the gateway's (clockKnown: measured), it is held against
	// the windows of the parents' calls (RecordWindow).
	born       map[string]int64
	bornReady  bool
	clockOff   int64
	clockKnown bool
	retries    map[string]int // child pane -> delayed probes scheduled

	probeMu      sync.Mutex
	probeRunning bool
	lastProbeAt  time.Time
	probedSize   map[string]int64 // logPath -> last scanned file size
	pendingProbe []string         // newly-appeared panes queued during active probe / cooldown
	pendingTimer *time.Timer
	onNeedLogs   func(context.Context) // bounded on-demand locate when live parent logs are missing
	lastNeedLogs time.Time
}

func (s *Server) newLineageTracker(sess *term.Session, server, socket, herdrSession string) *lineageTracker {
	return &lineageTracker{
		srv:          s,
		sess:         sess,
		ownerID:      sess.OwnerID,
		hostID:       sess.HostID,
		server:       server,
		socket:       socket,
		herdrSession: herdrSession,
		live:         map[string]livePaneInfo{},
		termToPane:   map[string]string{},
		knownPanes:   map[string]bool{},
		paneLogs:     map[string]knownPaneLog{},
		probedSize:   map[string]int64{},
	}
}

func (t *lineageTracker) setPoke(fn func()) {
	t.mu.Lock()
	t.poke = fn
	t.mu.Unlock()
}

func (t *lineageTracker) setNeedLogs(fn func(context.Context)) {
	t.probeMu.Lock()
	t.onNeedLogs = fn
	t.probeMu.Unlock()
}

func (t *lineageTracker) notify() {
	t.mu.Lock()
	fn := t.poke
	t.signalLocked()
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (t *lineageTracker) signalLocked() {
	if t.changedCh != nil {
		close(t.changedCh)
		t.changedCh = nil
	}
}

func (t *lineageTracker) watchLocked() <-chan struct{} {
	if t.changedCh == nil {
		t.changedCh = make(chan struct{})
	}
	return t.changedCh
}

func (t *lineageTracker) notePaneLog(pane, agent, session, logPath string) {
	if pane == "" || logPath == "" || (agent != "claude" && agent != "codex" && agent != "agy") {
		return
	}
	var trigger []string
	t.mu.Lock()
	termID := t.live[pane].TerminalID
	prev, had := t.paneLogs[pane]
	t.paneLogs[pane] = knownPaneLog{agent: agent, session: session, termID: termID, logPath: logPath}
	if !had || prev.logPath != logPath {
		for _, p := range t.live {
			if p.Agent != "" && p.PaneID != pane && !t.hasRowForLocked(p.PaneID, p.TerminalID) {
				trigger = append(trigger, p.PaneID)
			}
		}
	}
	t.mu.Unlock()
	if len(trigger) > 0 && t.sess != nil {
		go t.probeCandidateParents(context.Background(), trigger)
	}
}

func (t *lineageTracker) liveOf(pane string) (livePaneInfo, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	info, ok := t.live[pane]
	return info, ok
}

// paneLogOf returns the last located log path for pane if its occupant
// terminal matches the currently live pane.
func (t *lineageTracker) paneLogOf(pane string) (agent, session, logPath string, ok bool) {
	if t == nil || pane == "" {
		return "", "", "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	kl, has := t.paneLogs[pane]
	if !has || kl.logPath == "" {
		return "", "", "", false
	}
	if live, hasLive := t.live[pane]; hasLive && kl.termID != "" && live.TerminalID != "" && kl.termID != live.TerminalID {
		return "", "", "", false
	}
	return kl.agent, kl.session, kl.logPath, true
}

func (t *lineageTracker) reloadLocked(ctx context.Context) error {
	rows, err := t.srv.store.ListAgentLineage(ctx, t.ownerID, t.hostID, t.server)
	if err != nil {
		return err
	}
	t.rows = rows
	t.loaded = true
	t.signalLocked()
	return nil
}

// OnEvent handles decoded herdr event stream envelopes (specifically pane_moved)
// so pane renames/moves migrate persisted edges immediately.
func (t *lineageTracker) OnEvent(ctx context.Context, event string, data json.RawMessage) {
	if event != "pane_moved" || len(data) == 0 {
		return
	}
	var payload struct {
		PreviousPaneID string `json:"previous_pane_id"`
		Pane           *struct {
			PaneID     string `json:"pane_id"`
			TerminalID string `json:"terminal_id"`
		} `json:"pane"`
	}
	if json.Unmarshal(data, &payload) != nil || payload.Pane == nil {
		return
	}
	newPane := payload.Pane.PaneID
	termID := sanitizeTermID(payload.Pane.TerminalID)
	if termID == "" || !herdrPaneID.MatchString(newPane) || newPane == payload.PreviousPaneID {
		return
	}
	mctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	changed, err := t.srv.store.MigrateAgentLineagePanes(mctx, t.ownerID, t.hostID, t.server, map[string]string{termID: newPane}, time.Now().UnixMilli())
	if err != nil {
		if t.srv.log != nil {
			t.srv.log.Warn("agent lineage pane move failed", "err", err)
		}
		return
	}
	if changed {
		t.mu.Lock()
		_ = t.reloadLocked(mctx)
		t.mu.Unlock()
		t.notify()
	}
}

// OnSnapshot reconciles live terminal_id -> pane_id mappings, upgrades pending
// empty-term edges, ingests explicit metadata tokens, prunes retired old rows,
// and triggers a bounded on-demand probe when new unlinked agent panes appear.
func (t *lineageTracker) OnSnapshot(ctx context.Context, snap *herdr.Snapshot) {
	if snap == nil {
		return
	}
	now := time.Now()
	nowMs := now.UnixMilli()

	live := map[string]livePaneInfo{}
	termToPane := map[string]string{}
	aliveTerms := map[string]bool{}

	mergePane := func(p herdr.Pane) {
		if p.ID == "" {
			return
		}
		cur := live[p.ID]
		cur.PaneID = p.ID
		if p.WorkspaceID != "" {
			cur.WorkspaceID = p.WorkspaceID
		}
		if p.TerminalID != "" {
			cur.TerminalID = sanitizeTermID(p.TerminalID)
		}
		if t.srv != nil && isTrackedProcAgent(p.Agent) {
			info := t.srv.paneClaudeSession(t.sess, p)
			if info.Current != "" {
				cur.Session = info.Current
			}
			if all := info.all(); len(all) > 0 {
				cur.Aliases = all
			}
		} else if s := agentSession(p); s != "" {
			cur.Session = s
		}
		if p.Agent != "" {
			cur.Agent = p.Agent
		}
		if p.AgentStatus != "" {
			cur.Status = p.AgentStatus
		}
		if len(p.Tokens) > 0 {
			if cur.Tokens == nil {
				cur.Tokens = map[string]string{}
			}
			for k, v := range p.Tokens {
				cur.Tokens[k] = v
			}
		}
		live[p.ID] = cur
		if cur.TerminalID != "" {
			termToPane[cur.TerminalID] = cur.PaneID
			aliveTerms[cur.TerminalID] = true
		}
	}
	for _, p := range snap.Panes {
		mergePane(p)
	}
	for _, p := range snap.Agents {
		mergePane(p)
	}

	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// 1. Snapshot-driven migration of moved terminals (covers both confirmed and rejected rows).
	changed := false
	if moved, err := t.srv.store.MigrateAgentLineagePanes(sctx, t.ownerID, t.hostID, t.server, termToPane, nowMs); err != nil {
		if t.srv.log != nil {
			t.srv.log.Warn("agent lineage migrate failed", "err", err)
		}
	} else if moved {
		changed = true
	}

	// 2. Active-aware TTL pruning (never prunes rows whose terminal is still alive),
	//    and always reload authoritative rows from SQLite so multi-watcher sessions
	//    immediately observe links/unlinks performed by another tab/watcher.
	t.mu.Lock()
	shouldPrune := t.lastPruneAt.IsZero() || now.Sub(t.lastPruneAt) >= lineagePruneInterval
	t.mu.Unlock()
	if shouldPrune {
		cutoff := now.Add(-lineageKeptFor).UnixMilli()
		if err := t.srv.store.PruneRetiredAgentLineage(sctx, t.ownerID, t.hostID, t.server, cutoff, aliveTerms); err == nil {
			t.mu.Lock()
			t.lastPruneAt = now
			t.mu.Unlock()
		}
	}

	t.mu.Lock()
	if err := t.reloadLocked(sctx); err != nil && t.srv.log != nil {
		t.srv.log.Warn("agent lineage load failed", "err", err)
	}
	snapshotRows := append([]store.AgentLineage(nil), t.rows...)
	t.mu.Unlock()

	// 3. Upgrade confirmed rows missing child_term_id / parent_term_id / session from live snapshot.
	// Uses UpgradeAgentLineageIdentity so concurrent manual unlinks can never be resurrected.
	for _, r := range snapshotRows {
		if r.State != store.LineageConfirmed {
			continue
		}
		childLive, hasChild := live[r.ChildPane]
		if !hasChild {
			continue
		}
		if !sameOccupantWithAliases(r.ChildTermID, r.ChildSession, childLive.TerminalID, childLive.Session, childLive.Aliases) {
			continue
		}
		needUpgrade := (r.ChildTermID == "" && childLive.TerminalID != "") ||
			(r.ChildSession == "" && childLive.Session != "")
		parentTerm := r.ParentTermID
		parentSess := r.ParentSession
		if pLive, hasParent := live[r.ParentPane]; hasParent {
			parentCompatible := sameOccupantWithAliases(r.ParentTermID, r.ParentSession, pLive.TerminalID, pLive.Session, pLive.Aliases)
			if parentCompatible {
				if parentTerm == "" && pLive.TerminalID != "" {
					parentTerm = pLive.TerminalID
					needUpgrade = true
				}
				if parentSess == "" && pLive.Session != "" {
					parentSess = pLive.Session
					needUpgrade = true
				}
			}
		}
		if !needUpgrade {
			continue
		}
		up := r
		if up.ChildTermID == "" {
			up.ChildTermID = childLive.TerminalID
		}
		if up.ChildSession == "" {
			up.ChildSession = childLive.Session
		}
		up.ParentTermID = parentTerm
		up.ParentSession = parentSess
		up.UpdatedAt = nowMs
		if c, err := t.srv.store.UpgradeAgentLineageIdentity(sctx, up); err == nil && c {
			changed = true
		}
	}

	// 4. Signal 1: Ingest explicit metadata tokens from live panes (zero extra SSH).
	for _, p := range live {
		if len(p.Tokens) == 0 {
			continue
		}
		parentPane := p.Tokens["corral_parent_pane"]
		parentTerm := sanitizeTermID(p.Tokens["corral_parent_term"])
		parentSess := clipLineageSession(p.Tokens["corral_parent_session"])
		childSessTok := clipLineageSession(p.Tokens["corral_child_session"])
		spawnOp := clipLineageSession(p.Tokens["corral_spawn_op"])

		if parentPane == "" && parentTerm == "" {
			continue
		}
		// Resolve moved parent by terminal_id if available.
		if parentTerm != "" {
			if resolved, ok := termToPane[parentTerm]; ok {
				parentPane = resolved
			}
		}
		if !herdrPaneID.MatchString(parentPane) || parentPane == p.PaneID {
			continue
		}
		// Symmetric occupant session check: stale token from a previous occupant must not re-bind.
		if childSessTok != "" && !paneSessionMatches(p.Session, p.Aliases, childSessTok) {
			continue
		}
		if pLive, hasParent := live[parentPane]; hasParent {
			if parentTerm != "" && pLive.TerminalID != "" && parentTerm != pLive.TerminalID {
				continue
			}
			if parentSess != "" && !paneSessionMatches(pLive.Session, pLive.Aliases, parentSess) {
				continue
			}
			if parentTerm == "" {
				parentTerm = pLive.TerminalID
			}
			if parentSess == "" {
				parentSess = pLive.Session
			}
		}
		childSess := p.Session
		if childSess == "" {
			childSess = childSessTok
		}
		edge := store.AgentLineage{
			OwnerID:       t.ownerID,
			HostID:        t.hostID,
			Server:        t.server,
			ChildPane:     p.PaneID,
			ChildTermID:   p.TerminalID,
			ChildSession:  childSess,
			ParentPane:    parentPane,
			ParentTermID:  parentTerm,
			ParentSession: parentSess,
			Source:        store.LineageMetadata,
			State:         store.LineageConfirmed,
			EvidenceKey:   spawnOp,
			CreatedAt:     nowMs,
			UpdatedAt:     nowMs,
		}
		if c, err := t.srv.store.UpsertAgentLineage(sctx, edge); err == nil && c {
			changed = true
		}
	}

	// 5. Update in-memory state and detect newly-appeared unlinked agent panes for bounded probe.
	var newUnlinked []string
	t.mu.Lock()
	if changed {
		_ = t.reloadLocked(sctx)
	}
	t.noteBornLocked(live, nowMs)
	t.live = live
	t.termToPane = termToPane
	for _, p := range live {
		if p.Agent == "" {
			continue
		}
		if !t.knownPanes[p.PaneID] {
			t.knownPanes[p.PaneID] = true
			if !t.hasRowForLocked(p.PaneID, p.TerminalID) {
				newUnlinked = append(newUnlinked, p.PaneID)
			}
		}
	}
	// Forget closed panes (and evict stale paneLogs when a pane disappears or its terminal changes).
	for pane := range t.knownPanes {
		if p, ok := live[pane]; !ok || p.Agent == "" {
			delete(t.knownPanes, pane)
		}
	}
	for pane, kl := range t.paneLogs {
		p, ok := live[pane]
		if !ok || p.Agent == "" || (kl.termID != "" && p.TerminalID != "" && kl.termID != p.TerminalID) || (kl.session != "" && !paneSessionMatches(p.Session, p.Aliases, kl.session)) {
			delete(t.paneLogs, pane)
		}
	}
	t.mu.Unlock()

	if len(newUnlinked) > 0 && t.sess != nil {
		go t.probeCandidateParents(ctx, newUnlinked)
	}
}

func (t *lineageTracker) hasRowForLocked(pane, termID string) bool {
	for _, r := range t.rows {
		if r.ChildPane == pane && (r.ChildTermID == "" || termID == "" || r.ChildTermID == termID) {
			return true
		}
		if termID != "" && r.ChildTermID == termID {
			return true
		}
	}
	return false
}

func bornKey(p livePaneInfo) string {
	if p.TerminalID != "" {
		return p.TerminalID
	}
	return "pane:" + p.PaneID
}

// noteBornLocked notes the panes of a snapshot not in the last one as come
// into being now (from the second snapshot on), and forgets the gone.
func (t *lineageTracker) noteBornLocked(live map[string]livePaneInfo, nowMs int64) {
	if t.born == nil {
		t.born = map[string]int64{}
	}
	before := make(map[string]bool, len(t.live))
	for _, p := range t.live {
		before[bornKey(p)] = true
	}
	now := make(map[string]bool, len(live))
	for _, p := range live {
		k := bornKey(p)
		now[k] = true
		if !t.bornReady || before[k] {
			continue
		}
		// The same pane, known by its id before and by its terminal now (herdr
		// telling it only once an agent is seen in it): not come into being,
		// its birth (if any) carried over.
		if prev, ok := t.live[p.PaneID]; ok && prev.TerminalID == "" && p.TerminalID != "" {
			if at, had := t.born[bornKey(prev)]; had {
				t.born[k] = at
			}
			continue
		}
		if _, had := t.born[k]; !had {
			t.born[k] = nowMs
		}
	}
	for k := range t.born {
		if !now[k] {
			delete(t.born, k)
		}
	}
	t.bornReady = true
}

// noteClock keeps the host's clock ahead of the gateway's by off ms. First
// measured, or found moved, the parents' logs are read again (a window held
// against the old reckoning is weighed anew, though no log grew), once the
// probe's cooldown is past.
func (t *lineageTracker) noteClock(off int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	moved := !t.clockKnown || off-t.clockOff > windowSlackMs || t.clockOff-off > windowSlackMs
	t.clockOff, t.clockKnown = off, true
	var again []string
	if moved {
		for pane, p := range t.live {
			if _, born := t.born[bornKey(p)]; born && !t.hasRowForLocked(pane, p.TerminalID) {
				again = append(again, pane)
			}
		}
	}
	t.mu.Unlock()
	if len(again) == 0 {
		return
	}
	t.probeMu.Lock()
	clear(t.probedSize)
	t.probeMu.Unlock()
	if t.sess != nil {
		time.AfterFunc(lineageProbeCooldown, func() { t.probeCandidateParents(context.Background(), again) })
	}
}

// clockOffset returns the measured host-minus-gateway clock offset in ms.
func (t *lineageTracker) clockOffset() (int64, bool) {
	if t == nil {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.clockOff, t.clockKnown
}

const (
	windowSlackMs   = 3000  // (the host's clock measured: what the measure and a snapshot's lag may be out by)
	windowUnknownMs = 30000 // (not measured yet)
	windowLagMs     = 2000  // (a pane made is seen in the snapshot read after the event: up to this late)
)

// RecordWindow links to parentPane each pane w's output names that came into
// being while its call ran, and has no edge yet (one confirmed, or refused by
// the person, stands). A pane there before the call — named by a listing in
// its output — or born when the gateway was not watching, is not linked.
func (t *lineageTracker) RecordWindow(ctx context.Context, parentPane, parentTerm, parentSess string, w lineageWindow) {
	if !herdrPaneID.MatchString(parentPane) || w.To < w.From {
		return
	}
	type hit struct{ pane, term string }
	var hits []hit
	t.mu.Lock()
	slack := int64(windowUnknownMs)
	if t.clockKnown {
		slack = windowSlackMs
	}
	from, to := w.From-t.clockOff-slack, w.To-t.clockOff+slack+windowLagMs
	pLive, hasParent := t.live[parentPane]
	for _, pane := range w.Panes {
		info, ok := t.live[pane]
		if !ok || pane == parentPane || (hasParent && info.TerminalID != "" && info.TerminalID == pLive.TerminalID) {
			continue
		}
		at, known := t.born[bornKey(info)]
		if !known || at < from || at > to || t.hasRowForLocked(pane, info.TerminalID) {
			continue
		}
		hits = append(hits, hit{pane, info.TerminalID})
	}
	t.mu.Unlock()
	for _, h := range hits {
		// (Its own evidence key: one call makes many panes, each its own edge.)
		t.RecordToolLog(ctx, parentPane, parentTerm, parentSess, lineageDiscovery{ChildPane: h.pane, ChildTermID: h.term, EvidenceKey: w.Key + ":" + h.pane, Action: "window"})
	}
}

// RecordCorralSpawn persists a confirmed corral_spawn edge from POST /api/sessions/{id}/agents.
func (t *lineageTracker) RecordCorralSpawn(ctx context.Context, childPane, childTerm, parentPane, parentTerm, parentSess, evidenceKey string) {
	if !herdrPaneID.MatchString(childPane) || !herdrPaneID.MatchString(parentPane) || childPane == parentPane {
		return
	}
	nowMs := time.Now().UnixMilli()
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	changed, err := t.srv.store.UpsertAgentLineage(sctx, store.AgentLineage{
		OwnerID:       t.ownerID,
		HostID:        t.hostID,
		Server:        t.server,
		ChildPane:     childPane,
		ChildTermID:   sanitizeTermID(childTerm),
		ParentPane:    parentPane,
		ParentTermID:  sanitizeTermID(parentTerm),
		ParentSession: clipLineageSession(parentSess),
		Source:        store.LineageCorralSpawn,
		State:         store.LineageConfirmed,
		EvidenceKey:   evidenceKey,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	})
	if err != nil {
		if t.srv.log != nil {
			t.srv.log.Warn("agent lineage corral_spawn persist failed", "err", err)
		}
		return
	}
	if changed {
		t.mu.Lock()
		_ = t.reloadLocked(sctx)
		t.mu.Unlock()
		t.notify()
		t.srv.herdrSocks.reloadLineageForServer(sctx, t)
	}
}

// RecordToolLog validates occupant identity and persists a tool_log discovery
// emitted by lineageExtractor.
func (t *lineageTracker) RecordToolLog(ctx context.Context, parentPane, expectedParentTerm, expectedParentSession string, d lineageDiscovery) {
	if !herdrPaneID.MatchString(parentPane) || !herdrPaneID.MatchString(d.ChildPane) || parentPane == d.ChildPane {
		return
	}

	// Re-verify live parent occupant identity before committing.
	t.mu.Lock()
	pLive, hasParent := t.live[parentPane]
	cLive, hasChild := t.live[d.ChildPane]
	if d.ChildTermID != "" {
		if movedPane, ok := t.termToPane[d.ChildTermID]; ok {
			d.ChildPane = movedPane
			cLive, hasChild = t.live[movedPane]
		}
	}
	t.mu.Unlock()

	if hasParent {
		if expectedParentTerm != "" && pLive.TerminalID != "" && expectedParentTerm != pLive.TerminalID {
			return
		}
		if expectedParentSession != "" && !paneSessionMatches(pLive.Session, pLive.Aliases, expectedParentSession) {
			return
		}
	}

	parentTerm := expectedParentTerm
	parentSess := expectedParentSession
	if hasParent {
		if parentTerm == "" {
			parentTerm = pLive.TerminalID
		}
		if parentSess == "" {
			parentSess = pLive.Session
		}
	}

	childTerm := d.ChildTermID
	childSess := d.ChildSession
	if hasChild {
		if childTerm != "" && cLive.TerminalID != "" && childTerm != cLive.TerminalID {
			// A newer terminal now occupies that pane_id; keep original childTerm
			// (do not bind to the newer occupant).
		} else {
			if childTerm == "" {
				childTerm = cLive.TerminalID
			}
			if childSess == "" {
				childSess = cLive.Session
			}
		}
	}

	nowMs := time.Now().UnixMilli()
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// agent_started enrichment only updates an already-confirmed edge for this parent.
	if d.Action == "agent_started" {
		if childSess == "" {
			return
		}
		t.mu.Lock()
		var match *store.AgentLineage
		for i := range t.rows {
			r := &t.rows[i]
			if r.State == store.LineageConfirmed && r.ParentPane == parentPane &&
				((childTerm != "" && r.ChildTermID == childTerm) || r.ChildPane == d.ChildPane) {
				cp := *r
				match = &cp
				break
			}
		}
		t.mu.Unlock()
		if match == nil || match.ChildSession != "" {
			return
		}
		match.ChildSession = childSess
		match.UpdatedAt = nowMs
		// Use UpgradeAgentLineageIdentity (never UpsertAgentLineage) so a cached
		// manual row can never resurrect a concurrent manual unlink.
		if changed, err := t.srv.store.UpgradeAgentLineageIdentity(sctx, *match); err == nil && changed {
			t.mu.Lock()
			_ = t.reloadLocked(sctx)
			t.mu.Unlock()
			t.notify()
			t.srv.herdrSocks.reloadLineageForServer(sctx, t)
		}
		return
	}

	changed, err := t.srv.store.UpsertAgentLineage(sctx, store.AgentLineage{
		OwnerID:       t.ownerID,
		HostID:        t.hostID,
		Server:        t.server,
		ChildPane:     d.ChildPane,
		ChildTermID:   childTerm,
		ChildSession:  clipLineageSession(childSess),
		ParentPane:    parentPane,
		ParentTermID:  sanitizeTermID(parentTerm),
		ParentSession: clipLineageSession(parentSess),
		Source:        store.LineageToolLog,
		State:         store.LineageConfirmed,
		EvidenceKey:   d.EvidenceKey,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	})
	if err != nil {
		return
	}
	if changed {
		t.mu.Lock()
		_ = t.reloadLocked(sctx)
		t.mu.Unlock()
		t.notify()
		t.srv.herdrSocks.reloadLineageForServer(sctx, t)
	}
}

type lineageEdge struct {
	parentPane    string
	parentTermID  string
	parentSession string
	source        string
	createdAt     int64
}

// resolveLineageEdges computes valid, cycle-free confirmed parent-child edges
// with symmetric occupant identity binding for both child and parent.
func resolveLineageEdges(rows []store.AgentLineage, live map[string]livePaneInfo, liveAgents map[string]bool) map[string]lineageEdge {
	byChild := map[string]lineageEdge{}
	for _, r := range rows {
		if r.State != store.LineageConfirmed {
			continue
		}
		childLive, hasChild := live[r.ChildPane]
		if !hasChild {
			continue
		}
		// Child identity match.
		if !sameOccupantWithAliases(r.ChildTermID, r.ChildSession, childLive.TerminalID, childLive.Session, childLive.Aliases) {
			continue
		}
		// Require the parent pane to still be a live agent; keep the persisted
		// SQLite row intact for transient reconnects, but never publish a
		// dangling parent pointer on a top-level agent.
		if !liveAgents[r.ParentPane] {
			continue
		}
		// Symmetric parent identity match (when parent pane is live).
		if parentLive, hasParent := live[r.ParentPane]; hasParent && !sameOccupantWithAliases(r.ParentTermID, r.ParentSession, parentLive.TerminalID, parentLive.Session, parentLive.Aliases) {
			continue
		}
		byChild[r.ChildPane] = lineageEdge{
			parentPane:    r.ParentPane,
			parentTermID:  r.ParentTermID,
			parentSession: r.ParentSession,
			source:        r.Source,
			createdAt:     r.CreatedAt,
		}
	}
	if len(byChild) == 0 {
		return nil
	}
	safe := make(map[string]lineageEdge, len(byChild))
	for pane, e := range byChild {
		cur := e.parentPane
		reachedRoot := false
		for depth := 0; depth < 16; depth++ {
			if cur == pane {
				break
			}
			next, has := byChild[cur]
			if !has {
				reachedRoot = true
				break
			}
			cur = next.parentPane
		}
		if reachedRoot {
			safe[pane] = e
		}
	}
	return safe
}

// parentOfLocked resolves pane's confirmed live parent while t.mu is held.
func (t *lineageTracker) parentOfLocked(pane string) (string, bool) {
	liveAgents := make(map[string]bool, len(t.live))
	for k, v := range t.live {
		if v.Agent != "" && v.Status != herdr.StatusGone {
			liveAgents[k] = true
		}
	}
	edges := resolveLineageEdges(t.rows, t.live, liveAgents)
	if e, ok := edges[pane]; ok {
		return e.parentPane, true
	}
	return "", false
}

// parentOf reports the confirmed live parent pane of pane, applying the same
// symmetric occupant and cycle checks as decorate.
func (t *lineageTracker) parentOf(pane string) (string, bool) {
	if t == nil || pane == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.parentOfLocked(pane)
}

// hasDecidedLocked reports whether waiting for a delayed lineage probe for pane
// is pointless: pane already has a row for its current occupant (confirmed or
// rejected), or there is no other live agent on this server that could own it.
func (t *lineageTracker) hasDecidedLocked(pane string) bool {
	if info, ok := t.live[pane]; ok {
		if t.hasRowForLocked(pane, info.TerminalID) {
			return true
		}
	}
	otherAgents := 0
	for id, info := range t.live {
		if id != pane && info.Agent != "" && info.Status != herdr.StatusGone {
			otherAgents++
		}
	}
	return otherAgents == 0
}

// waitParent returns pane's confirmed live parent pane, waiting up to ctx when
// lineage has not yet been decided (e.g. a newly spawned subagent awaiting log
// probe). Checking parentOfLocked, hasDecidedLocked, and watchLocked under one
// lock eliminates the race where a confirmed row lands between parentOf and
// hasDecidedLocked.
func (t *lineageTracker) waitParent(ctx context.Context, pane string) (string, bool) {
	if t == nil || pane == "" {
		return "", false
	}
	for {
		t.mu.Lock()
		if parent, ok := t.parentOfLocked(pane); ok {
			t.mu.Unlock()
			return parent, true
		}
		if t.hasDecidedLocked(pane) {
			t.mu.Unlock()
			return "", false
		}
		ch := t.watchLocked()
		t.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return t.parentOf(pane)
		}
	}
}

// bornTimes returns a snapshot of known pane birth timestamps (unix ms) keyed
// by pane_id for currently live panes.
func (t *lineageTracker) bornTimes() map[string]int64 {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]int64, len(t.live))
	for pane, info := range t.live {
		if at := t.born[bornKey(info)]; at > 0 {
			out[pane] = at
		}
	}
	return out
}

// decorate populates ParentPane, ParentTermID, ParentSession, LineageSource,
// TerminalID, and CreatedAt on each live herdrAgent in sum, enforcing symmetric
// occupant identity binding for both child and parent.
func (t *lineageTracker) decorate(sum *herdrSummary) {
	if t == nil || sum == nil {
		return
	}
	t.mu.Lock()
	rows := append([]store.AgentLineage(nil), t.rows...)
	live := make(map[string]livePaneInfo, len(t.live))
	for k, v := range t.live {
		live[k] = v
	}
	born := make(map[string]int64, len(t.born))
	for k, v := range t.born {
		born[k] = v
	}
	t.mu.Unlock()

	// Collect live agent panes present in this summary so we never emit a
	// dangling ParentPane when the parent pane has closed or no longer runs an agent.
	liveAgentsInSum := map[string]bool{}
	for wi := range sum.Workspaces {
		for ai := range sum.Workspaces[wi].Agents {
			if pid := sum.Workspaces[wi].Agents[ai].PaneID; pid != "" {
				liveAgentsInSum[pid] = true
			}
		}
	}

	safe := resolveLineageEdges(rows, live, liveAgentsInSum)

	for wi := range sum.Workspaces {
		for ai := range sum.Workspaces[wi].Agents {
			a := &sum.Workspaces[wi].Agents[ai]
			var bornAt int64
			if info, ok := live[a.PaneID]; ok {
				if info.TerminalID != "" {
					a.TerminalID = info.TerminalID
				}
				bornAt = born[bornKey(info)]
			}
			if e, ok := safe[a.PaneID]; ok {
				a.ParentPane = e.parentPane
				a.ParentTermID = e.parentTermID
				a.ParentSession = e.parentSession
				a.LineageSource = e.source
				if e.createdAt > 0 && (bornAt <= 0 || e.createdAt <= bornAt) {
					a.CreatedAt = e.createdAt
				} else if bornAt > 0 {
					a.CreatedAt = bornAt
				}
			} else if bornAt > 0 {
				a.CreatedAt = bornAt
			}
		}
	}
}

// sameWorkspaceParents returns the set of live panes whose confirmed parent
// pane is currently live in the same workspace (mirroring decorate and the
// sidebar's sameWsParent rule in AgentsChat.tsx).
func (t *lineageTracker) sameWorkspaceParents(snapIdx *herdrSnapIndex) map[string]bool {
	if t == nil || snapIdx == nil {
		return nil
	}
	t.mu.Lock()
	rows := append([]store.AgentLineage(nil), t.rows...)
	t.mu.Unlock()

	byChild := map[string]string{}
	for _, r := range rows {
		if r.State != store.LineageConfirmed {
			continue
		}
		child, hasChild := snapIdx.panes[r.ChildPane]
		if !hasChild || child.AgentStatus == herdr.StatusGone {
			continue
		}
		childInfo := t.resolveLivePaneSession(child)
		if !sameOccupantWithAliases(r.ChildTermID, r.ChildSession, child.TerminalID, childInfo.Current, childInfo.all()) {
			continue
		}
		if !snapIdx.agentPanes[r.ParentPane] {
			continue
		}
		parent, hasParent := snapIdx.panes[r.ParentPane]
		if !hasParent || parent.AgentStatus == herdr.StatusGone {
			continue
		}
		parentInfo := t.resolveLivePaneSession(parent)
		if !sameOccupantWithAliases(r.ParentTermID, r.ParentSession, parent.TerminalID, parentInfo.Current, parentInfo.all()) {
			continue
		}
		byChild[r.ChildPane] = r.ParentPane
	}
	if len(byChild) == 0 {
		return nil
	}
	out := map[string]bool{}
	for childPane, parentPane := range byChild {
		// Cycle guard (mirrors decorate's safeEdge).
		cur := parentPane
		cyclic := false
		for depth := 0; depth < 16; depth++ {
			if cur == childPane {
				cyclic = true
				break
			}
			next, has := byChild[cur]
			if !has {
				break
			}
			cur = next
		}
		if cyclic {
			continue
		}
		child := snapIdx.panes[childPane]
		parent := snapIdx.panes[parentPane]
		if child.WorkspaceID != "" && child.WorkspaceID == parent.WorkspaceID {
			out[childPane] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RecordEnvLink records a confirmed parent-child edge when a process running
// inside childPane inherited a parent agent's session ID in its environment.
// Only links when a unique live parent pane matches parentSession (never guesses).
func (t *lineageTracker) RecordEnvLink(ctx context.Context, childPane, parentSession string) {
	if t == nil || !herdrPaneID.MatchString(childPane) || !convoUUID.MatchString(parentSession) {
		return
	}
	parentSession = strings.ToLower(strings.TrimSpace(parentSession))
	t.mu.Lock()
	childLive, hasChild := t.live[childPane]
	if !hasChild || t.hasRowForLocked(childPane, childLive.TerminalID) {
		t.mu.Unlock()
		return
	}
	var match *livePaneInfo
	ambiguous := false
	for _, p := range t.live {
		if p.PaneID == childPane || p.Agent == "" || !paneSessionExactMatches(p.Session, p.Aliases, parentSession) {
			continue
		}
		if match != nil {
			ambiguous = true
			break
		}
		cp := p
		match = &cp
	}
	t.mu.Unlock()
	if match == nil || ambiguous {
		return
	}
	t.RecordToolLog(ctx, match.PaneID, match.TerminalID, match.Session, lineageDiscovery{
		ChildPane:    childPane,
		ChildTermID:  childLive.TerminalID,
		ChildSession: childLive.Session,
		EvidenceKey:  "env:" + parentSession + ":" + childPane,
		Action:       "env",
	})
}

type lineageProbeCandidate struct {
	pane    string
	termID  string
	session string
	agent   string
	logPath string
	sameWS  bool
	active  bool
}

// selectProbeCandidates picks up to lineageProbeMaxFiles candidate parent logs
// deterministically: same-workspace panes first, then active (working/done/blocked)
// panes, then by pane ID, so large servers (>6 panes) never drop the real parent
// due to Go map iteration randomization.
func (t *lineageTracker) selectProbeCandidatesLocked(newSet map[string]bool) (cands []lineageProbeCandidate, missingLogs bool) {
	newWS := map[string]bool{}
	for p := range newSet {
		if info, ok := t.live[p]; ok && info.WorkspaceID != "" {
			newWS[info.WorkspaceID] = true
		}
	}
	for pane, info := range t.live {
		if newSet[pane] || info.Agent == "" {
			continue
		}
		if _, ok := t.paneLogs[pane]; !ok {
			a := strings.ToLower(info.Agent)
			if strings.Contains(a, "claude") || strings.Contains(a, "codex") || strings.Contains(a, "agy") || strings.Contains(a, "antigravity") {
				missingLogs = true
			}
		}
	}
	for pane, kl := range t.paneLogs {
		if newSet[pane] {
			continue
		}
		info, ok := t.live[pane]
		if !ok || info.Agent == "" {
			continue
		}
		if kl.termID != "" && info.TerminalID != "" && kl.termID != info.TerminalID {
			continue
		}
		if kl.session != "" && !paneSessionMatches(info.Session, info.Aliases, kl.session) {
			continue
		}
		sess := info.Session
		if sess == "" {
			sess = kl.session
		}
		active := info.Status == herdr.StatusWorking || info.Status == herdr.StatusDone || info.Status == herdr.StatusBlocked
		cands = append(cands, lineageProbeCandidate{
			pane:    pane,
			termID:  info.TerminalID,
			session: sess,
			agent:   kl.agent,
			logPath: kl.logPath,
			sameWS:  info.WorkspaceID != "" && newWS[info.WorkspaceID],
			active:  active,
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].sameWS != cands[j].sameWS {
			return cands[i].sameWS
		}
		if cands[i].active != cands[j].active {
			return cands[i].active
		}
		return cands[i].pane < cands[j].pane
	})
	if len(cands) > lineageProbeMaxFiles {
		cands = cands[:lineageProbeMaxFiles]
	}
	return cands, missingLogs
}

func appendUniquePanes(dst, src []string) []string {
	seen := make(map[string]bool, len(dst))
	for _, p := range dst {
		seen[p] = true
	}
	for _, p := range src {
		if p != "" && !seen[p] {
			seen[p] = true
			dst = append(dst, p)
		}
	}
	return dst
}

// probeCandidateParents performs a strictly bounded SFTP tail scan (zero extra
// SSH exec calls) over known live parent logs when a newly-appeared agent pane
// has no lineage yet.
func (t *lineageTracker) probeCandidateParents(ctx context.Context, newPanes []string) {
	t.probeMu.Lock()
	if t.probeRunning {
		t.pendingProbe = appendUniquePanes(t.pendingProbe, newPanes)
		t.probeMu.Unlock()
		return
	}
	if since := time.Since(t.lastProbeAt); since < lineageProbeCooldown {
		t.pendingProbe = appendUniquePanes(t.pendingProbe, newPanes)
		if t.pendingTimer == nil {
			wait := lineageProbeCooldown - since
			t.pendingTimer = time.AfterFunc(wait, func() {
				if ctx.Err() != nil {
					return
				}
				t.probeMu.Lock()
				t.pendingTimer = nil
				queued := t.pendingProbe
				t.pendingProbe = nil
				t.probeMu.Unlock()
				if len(queued) > 0 {
					t.probeCandidateParents(ctx, queued)
				}
			})
		}
		t.probeMu.Unlock()
		return
	}
	if len(t.pendingProbe) > 0 {
		newPanes = appendUniquePanes(newPanes, t.pendingProbe)
		t.pendingProbe = nil
	}
	if t.pendingTimer != nil {
		t.pendingTimer.Stop()
		t.pendingTimer = nil
	}
	t.probeRunning = true
	t.lastProbeAt = time.Now()
	needLogsFn := t.onNeedLogs
	canNeedLogs := needLogsFn != nil && (t.lastNeedLogs.IsZero() || time.Since(t.lastNeedLogs) >= lineageLocateCool)
	t.probeMu.Unlock()

	defer func() {
		t.probeMu.Lock()
		t.probeRunning = false
		queued := t.pendingProbe
		t.pendingProbe = nil
		if len(queued) > 0 && t.pendingTimer == nil {
			t.pendingProbe = queued
			wait := max(0, lineageProbeCooldown-time.Since(t.lastProbeAt))
			t.pendingTimer = time.AfterFunc(wait, func() {
				if ctx.Err() != nil {
					return
				}
				t.probeMu.Lock()
				t.pendingTimer = nil
				q := t.pendingProbe
				t.pendingProbe = nil
				t.probeMu.Unlock()
				if len(q) > 0 {
					t.probeCandidateParents(ctx, q)
				}
			})
		}
		t.probeMu.Unlock()
	}()

	newSet := map[string]bool{}
	for _, p := range newPanes {
		newSet[p] = true
	}

	t.mu.Lock()
	cands, missingLogs := t.selectProbeCandidatesLocked(newSet)
	t.mu.Unlock()

	if missingLogs && canNeedLogs {
		t.probeMu.Lock()
		t.lastNeedLogs = time.Now()
		t.probeMu.Unlock()
		lctx, lcancel := context.WithTimeout(ctx, lineageProbeTimeout)
		needLogsFn(lctx)
		lcancel()
		t.mu.Lock()
		cands, _ = t.selectProbeCandidatesLocked(newSet)
		t.mu.Unlock()
	}

	t.mu.Lock()
	inUse := make(map[string]bool, len(t.paneLogs))
	for _, kl := range t.paneLogs {
		inUse[kl.logPath] = true
	}
	t.mu.Unlock()

	// (Forget the sizes of logs no pane writes now: else one per log ever seen.)
	t.probeMu.Lock()
	for path := range t.probedSize {
		if !inUse[path] {
			delete(t.probedSize, path)
		}
	}
	t.probeMu.Unlock()

	if len(cands) == 0 {
		return
	}

	pctx, cancel := context.WithTimeout(ctx, lineageProbeTimeout)
	defer cancel()

	var totalBytes int64
	_ = t.srv.withSFTPBackground(pctx, t.sess, lineageProbeTimeout, func(c *sftplite.Client) error {
		for _, cand := range cands {
			if pctx.Err() != nil || totalBytes >= lineageProbeMaxBytes {
				break
			}
			fi, err := c.Stat(cand.logPath)
			if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
				continue
			}
			t.probeMu.Lock()
			prevSize, seen := t.probedSize[cand.logPath]
			t.probeMu.Unlock()
			if seen && prevSize == fi.Size() {
				continue
			}

			readLen := min(fi.Size(), int64(lineageProbePerFile))
			if totalBytes+readLen > lineageProbeMaxBytes {
				readLen = lineageProbeMaxBytes - totalBytes
			}
			if readLen <= 0 {
				break
			}
			off := fi.Size() - readLen
			data, err := c.ReadRange(cand.logPath, off, int(readLen))
			if err != nil {
				continue
			}
			totalBytes += int64(len(data))
			t.probeMu.Lock()
			t.probedSize[cand.logPath] = fi.Size()
			t.probeMu.Unlock()

			// Skip partial first line when reading from mid-file.
			if off > 0 {
				if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
					data = data[idx+1:]
				} else {
					continue
				}
			}

			ex := newLineageExtractor(cand.agent, t.socket, t.herdrSession)
			for _, d := range ex.Feed(data) {
				t.RecordToolLog(pctx, cand.pane, cand.termID, cand.session, d)
			}
			for _, w := range ex.TakeWindows() {
				t.RecordWindow(pctx, cand.pane, cand.termID, cand.session, w)
			}
		}
		return nil
	})

	// Schedule up to 3 delayed retries (3s, 15s, 60s later) for any newly-appeared
	// pane still unlinked: the parent's tool_result is written when its whole
	// command ends (a `sleep` after the pane is made, an agent started in it).
	var retry []string
	var wait time.Duration
	t.mu.Lock()
	if t.retries == nil {
		t.retries = map[string]int{}
	}
	for _, p := range newPanes {
		info, ok := t.live[p]
		if !ok || t.hasRowForLocked(p, info.TerminalID) {
			delete(t.retries, p)
			continue
		}
		n := t.retries[p]
		if n >= len(lineageRetryAfter) {
			continue
		}
		t.retries[p] = n + 1
		retry = append(retry, p)
		wait = max(wait, lineageRetryAfter[n])
	}
	for p := range t.retries {
		if _, ok := t.live[p]; !ok {
			delete(t.retries, p)
		}
	}
	t.mu.Unlock()

	if len(retry) > 0 {
		time.AfterFunc(wait, func() {
			if ctx.Err() != nil {
				return
			}
			t.probeMu.Lock()
			// Allow this single delayed retry to bypass cooldown once.
			t.lastProbeAt = time.Time{}
			t.probeMu.Unlock()
			t.probeCandidateParents(ctx, retry)
		})
	}
}

// sameOccupantWithAliases says a live pane is still held by the process an
// edge was recorded for. Its terminal decides where the edge and the pane both
// know one: an agent in it may begin a new conversation — Antigravity does, a
// new session id for each brief it is sent — and is still the same child (or
// parent). Only where a terminal id is missing does the agent session decide,
// and then any session ID observed for the same live process (pid + start,
// e.g. across Claude Code /branch or /clear) still matches the recorded edge.
func sameOccupantWithAliases(rowTerm, rowSess, liveTerm, liveSess string, liveAliases []string) bool {
	if rowTerm != "" && liveTerm != "" {
		return rowTerm == liveTerm
	}
	return paneSessionMatches(liveSess, liveAliases, rowSess)
}

func paneSessionMatches(liveSess string, liveAliases []string, want string) bool {
	if want == "" || (liveSess == "" && len(liveAliases) == 0) {
		return true
	}
	return paneSessionExactMatches(liveSess, liveAliases, want)
}

func paneSessionExactMatches(liveSess string, liveAliases []string, want string) bool {
	if want == "" {
		return false
	}
	if liveSess != "" && strings.EqualFold(liveSess, want) {
		return true
	}
	for _, a := range liveAliases {
		if a != "" && strings.EqualFold(a, want) {
			return true
		}
	}
	return false
}

func (t *lineageTracker) resolveLivePaneSession(p herdr.Pane) claudeSessionInfo {
	if t != nil && t.srv != nil && isTrackedProcAgent(p.Agent) {
		return t.srv.paneClaudeSession(t.sess, p)
	}
	if s := agentSession(p); s != "" {
		return claudeSessionInfo{Current: s, Aliases: []string{s}}
	}
	return claudeSessionInfo{}
}

func clipLineageSession(s string) string {
	if len(s) > 128 {
		return ""
	}
	return s
}

// feedConvoLineage piggybacks on raw JSONL bytes already read by conversation.go
// (zero extra SSH) and forwards confirmed child-creation discoveries to the
// session's lineageTracker.
func (s *Server) feedConvoLineage(sess *term.Session, st *convoState, raw []byte) {
	if sess == nil || sess.CurrentPersistence() != "herdr" || st == nil || st.sub || st.pane == "" || len(raw) == 0 {
		return
	}
	if st.agent != "claude" && st.agent != "codex" && st.agent != "agy" {
		return
	}
	lt := s.herdrSocks.lineageOf(sess.ID)
	if lt == nil {
		return
	}
	if st.lineage == nil || st.lineageAgent != st.agent || st.lineageSocket != lt.socket {
		st.lineage = newLineageExtractor(st.agent, lt.socket, lt.herdrSession)
		st.lineageAgent = st.agent
		st.lineageSocket = lt.socket
	}
	discoveries := st.lineage.Feed(raw)
	windows := st.lineage.TakeWindows()
	if len(discoveries) == 0 && len(windows) == 0 {
		return
	}
	parentPane := st.pane
	parentSess := st.sid
	parentTerm := ""
	if info, ok := lt.liveOf(parentPane); ok {
		parentTerm = info.TerminalID
		if parentSess == "" {
			parentSess = info.Session
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, d := range discoveries {
		lt.RecordToolLog(ctx, parentPane, parentTerm, parentSess, d)
	}
	for _, w := range windows {
		lt.RecordWindow(ctx, parentPane, parentTerm, parentSess, w)
	}
}

// POST /api/sessions/{id}/herdr/lineage
// {"action":"link"|"unlink","child_pane":"w1:p2","child_term_id":"...","child_session":"...","parent_pane":"w1:p1","parent_term_id":"...","parent_session":"..."}
func (s *Server) apiHerdrLineage(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Action        string `json:"action"`
		ChildPane     string `json:"child_pane"`
		ChildTermID   string `json:"child_term_id"`
		ChildSession  string `json:"child_session"`
		ParentPane    string `json:"parent_pane"`
		ParentTermID  string `json:"parent_term_id"`
		ParentSession string `json:"parent_session"`
	}
	if err := readJSON(r, &b); err != nil || !herdrPaneID.MatchString(b.ChildPane) ||
		(b.Action != "link" && b.Action != "unlink") ||
		(b.ChildTermID != "" && !herdrTermIDRe.MatchString(b.ChildTermID)) ||
		len(b.ChildSession) > 128 ||
		(b.ParentTermID != "" && !herdrTermIDRe.MatchString(b.ParentTermID)) ||
		len(b.ParentSession) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "valid action and child_pane are required")
		return
	}
	if b.Action == "link" && (!herdrPaneID.MatchString(b.ParentPane) || b.ParentPane == b.ChildPane) {
		writeError(w, http.StatusBadRequest, "bad_request", "valid parent_pane different from child_pane is required")
		return
	}

	sess, _ := s.herdrSession(w, r)
	if sess == nil {
		return
	}
	lt := s.herdrSocks.lineageOf(sess.ID)
	if lt == nil {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}

	// Validate live occupant identity so stale UI actions cannot mutate a replaced pane.
	childLive, hasChild := lt.liveOf(b.ChildPane)
	if !hasChild {
		writeError(w, http.StatusConflict, "pane_gone", "the target pane is no longer present")
		return
	}
	if b.ChildTermID != "" && childLive.TerminalID != "" && b.ChildTermID != childLive.TerminalID {
		writeError(w, http.StatusConflict, "occupant_changed", "the target pane's terminal changed; refresh and try again")
		return
	}
	if b.ChildSession != "" && !paneSessionMatches(childLive.Session, childLive.Aliases, b.ChildSession) {
		writeError(w, http.StatusConflict, "occupant_changed", "the target pane's agent session changed; refresh and try again")
		return
	}

	childTerm := childLive.TerminalID
	if childTerm == "" {
		childTerm = b.ChildTermID
	}
	childSess := childLive.Session
	if childSess == "" {
		childSess = b.ChildSession
	}

	nowMs := time.Now().UnixMilli()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	switch b.Action {
	case "link":
		parentLive, hasParent := lt.liveOf(b.ParentPane)
		if !hasParent {
			writeError(w, http.StatusConflict, "pane_gone", "the parent pane is no longer present")
			return
		}
		if b.ParentTermID != "" && parentLive.TerminalID != "" && b.ParentTermID != parentLive.TerminalID {
			writeError(w, http.StatusConflict, "occupant_changed", "the parent pane's terminal changed; refresh and try again")
			return
		}
		if b.ParentSession != "" && !paneSessionMatches(parentLive.Session, parentLive.Aliases, b.ParentSession) {
			writeError(w, http.StatusConflict, "occupant_changed", "the parent pane's agent session changed; refresh and try again")
			return
		}
		parentTerm := parentLive.TerminalID
		if parentTerm == "" {
			parentTerm = b.ParentTermID
		}
		parentSess := parentLive.Session
		if parentSess == "" {
			parentSess = b.ParentSession
		}
		_, err := s.store.UpsertAgentLineage(ctx, store.AgentLineage{
			OwnerID:       lt.ownerID,
			HostID:        lt.hostID,
			Server:        lt.server,
			ChildPane:     b.ChildPane,
			ChildTermID:   childTerm,
			ChildSession:  childSess,
			ParentPane:    b.ParentPane,
			ParentTermID:  parentTerm,
			ParentSession: parentSess,
			Source:        store.LineageManual,
			State:         store.LineageConfirmed,
			CreatedAt:     nowMs,
			UpdatedAt:     nowMs,
		})
		if errors.Is(err, store.ErrLineageCycle) {
			writeError(w, http.StatusConflict, "lineage_cycle", "linking these panes would create a cycle")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		lt.mu.Lock()
		_ = lt.reloadLocked(ctx)
		lt.mu.Unlock()
		lt.notify()
		s.herdrSocks.reloadLineageForServer(ctx, lt)
		s.audit(r, "herdr.lineage.link", sess.HostName, map[string]any{"session": sess.ID, "child_pane": b.ChildPane, "parent_pane": b.ParentPane})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "unlink":
		if err := s.store.RejectAgentLineage(ctx, lt.ownerID, lt.hostID, lt.server, b.ChildPane, childTerm, childSess, nowMs); err != nil {
			s.internalError(w, r, err)
			return
		}
		lt.mu.Lock()
		_ = lt.reloadLocked(ctx)
		lt.mu.Unlock()
		lt.notify()
		s.herdrSocks.reloadLineageForServer(ctx, lt)
		s.audit(r, "herdr.lineage.unlink", sess.HostName, map[string]any{"session": sess.ID, "child_pane": b.ChildPane})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}
