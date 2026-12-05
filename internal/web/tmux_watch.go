package web

// tmux per-pane agent watcher: shares one read-only host scan across all open
// tmux sessions of a (user, host, host_config) tuple, associates tmux panes
// with /proc agent processes, infers agent status, publishes tmuxSummary via
// sess.PublishMeta, and feeds status transitions into the existing
// onHerdrTransition notification pipeline.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

const (
	tmuxIntervalActive     = 5 * time.Second
	tmuxIntervalIdle       = 15 * time.Second
	tmuxIntervalOffline    = 30 * time.Second
	tmuxNudgeDebounce      = 300 * time.Millisecond
	tmuxScanTimeout        = 12 * time.Second
	tmuxActiveWriteWindow  = 8 * time.Second
	tmuxConvoStatusFresh   = 10 * time.Second
	tmuxLostFailCount      = 3
	tmuxLostFailDuration   = 20 * time.Second
	tmuxRecentSnapTTL      = 2 * time.Second
	tmuxWatchMaxOutput     = convoLocateMax + (256 << 10)
	tmuxListPanesFieldCols = 19
)

var tmuxWindowIDRE = regexp.MustCompile(`^@[0-9]+$`)

// tmuxSummary is published on term.Session.PublishMeta for tmux sessions.
// Its workspaces/agents layout mirrors herdrSummary so the frontend list,
// sorting, badges, grouping and search work uniformly across both multiplexers.
type tmuxSummary struct {
	T             string           `json:"t"`
	Session       string           `json:"session"`
	SessionID     string           `json:"session_id,omitempty"`
	ServerPID     string           `json:"server_pid,omitempty"`
	Workspaces    []herdrWorkspace `json:"workspaces"`
	Waiting       int              `json:"waiting"`
	FocusedWindow string           `json:"focused_window,omitempty"`
	FocusedPane   string           `json:"focused_pane,omitempty"`
	FocusedAgent  string           `json:"focused_agent,omitempty"`
	Lost          bool             `json:"lost,omitempty"`
	LostAt        int64            `json:"lost_at,omitempty"`
}

// tmuxPaneRecord is one row from the fixed read-only `tmux list-panes -a -F ...` query.
type tmuxPaneRecord struct {
	SocketPath   string
	ServerPID    string
	SessionID    string
	SessionName  string
	Attached     int
	WindowID     string
	WindowIndex  int
	WindowName   string
	WindowActive bool
	PaneID       string
	PaneIndex    int
	PanePID      int64
	PaneTTY      string
	CurrentCmd   string
	CurrentPath  string
	PaneActive   bool
	PaneDead     bool
	Ephemeral    bool
	PaneTitle    string
}

func sanitizeTmuxText(s string, maxRunes int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return truncate(cleaned, maxRunes)
}

// parseTmuxListPanes parses the \x1f-separated output of the fixed read-only
// `tmux list-panes -a -F ...` query. Pane title is the last column and split
// with SplitN so any \x1f injected via OSC title sequences stays inside it.
func parseTmuxListPanes(raw string) []tmuxPaneRecord {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []tmuxPaneRecord
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\x1f", tmuxListPanesFieldCols)
		if len(f) < tmuxListPanesFieldCols {
			continue
		}
		serverPID := f[1]
		sessionID := f[2]
		windowID := f[5]
		paneID := f[9]
		if !isDigits(serverPID) || !tmuxSessionIDRE.MatchString(sessionID) || !tmuxWindowIDRE.MatchString(windowID) || !tmuxPane.MatchString(paneID) {
			continue
		}
		paneDead := f[16] == "1"
		ephemeral := f[17] == "1"
		if paneDead || ephemeral {
			continue
		}
		attached, _ := strconv.Atoi(f[4])
		winIdx, _ := strconv.Atoi(f[6])
		paneIdx, _ := strconv.Atoi(f[10])
		panePID, _ := strconv.ParseInt(f[11], 10, 64)
		tty := f[12]
		if !strings.HasPrefix(tty, "/dev/") || strings.ContainsAny(tty, " \t\r\n") {
			tty = ""
		}
		cwd := f[14]
		if strings.ContainsAny(cwd, "\r\n\x00") {
			cwd = ""
		}
		out = append(out, tmuxPaneRecord{
			SocketPath:   sanitizeTmuxText(f[0], 256),
			ServerPID:    serverPID,
			SessionID:    sessionID,
			SessionName:  sanitizeTmuxText(f[3], 128),
			Attached:     attached,
			WindowID:     windowID,
			WindowIndex:  winIdx,
			WindowName:   sanitizeTmuxText(f[7], 128),
			WindowActive: f[8] == "1",
			PaneID:       paneID,
			PaneIndex:    paneIdx,
			PanePID:      panePID,
			PaneTTY:      tty,
			CurrentCmd:   sanitizeTmuxText(f[13], 64),
			CurrentPath:  cwd,
			PaneActive:   f[15] == "1",
			PaneDead:     paneDead,
			Ephemeral:    ephemeral,
			PaneTitle:    sanitizeTmuxText(f[18], 120),
		})
	}
	return out
}

func tmuxPaneMatchKey(serverPID, paneID string) string {
	return serverPID + "\x00" + paneID
}

// matchTmuxPaneProcs associates each tmux pane with its primary foreground
// agent process from /proc. It enforces server_pid + TMUX_PANE + TTY on the
// primary path so nested tmux servers sharing "%0" never collide, and falls
// back to ancestor PID + TTY only when TMUX/TMUX_PANE were stripped and no
// nested tmux sits between the pane shell and the process.
func matchTmuxPaneProcs(panes []tmuxPaneRecord, procs []convoProc) map[string]*convoProc {
	if len(panes) == 0 || len(procs) == 0 {
		return nil
	}
	ttyServers := make(map[string]map[string]struct{}, len(panes))
	for _, p := range panes {
		if p.PaneTTY == "" {
			continue
		}
		m := ttyServers[p.PaneTTY]
		if m == nil {
			m = map[string]struct{}{}
			ttyServers[p.PaneTTY] = m
		}
		m[p.ServerPID] = struct{}{}
	}

	out := make(map[string]*convoProc)
	for _, pane := range panes {
		var cands []*convoProc
		for i := range procs {
			p := &procs[i]
			if p.tmuxPane != "" || p.tmuxServerPID != "" {
				if p.tmuxPane == pane.PaneID && p.tmuxServerPID == pane.ServerPID && (pane.PaneTTY == "" || p.tty == pane.PaneTTY) {
					cands = append(cands, p)
				}
				continue
			}
			// Ancestor fallback when env vars were cleared (e.g. env -i).
			if pane.PaneTTY == "" || p.tty != pane.PaneTTY || pane.PanePID <= 0 {
				continue
			}
			// If another tmux server owns this TTY, do not guess.
			if servers := ttyServers[pane.PaneTTY]; len(servers) > 1 {
				continue
			}
			if tmuxAncestorMatch(p.anc, pane.PanePID) {
				cands = append(cands, p)
			}
		}
		if len(cands) == 0 {
			continue
		}
		if best := pickBestTmuxPaneProc(cands); best != nil {
			out[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)] = best
		}
	}
	return out
}

// tmuxAncestorMatch returns true if panePID appears in anc without any nested
// tmux server/client process sitting strictly between the agent and panePID.
func tmuxAncestorMatch(anc []convoAnc, panePID int64) bool {
	for _, a := range anc {
		if a.pid == panePID {
			return true
		}
		if a.comm == "tmux" || strings.HasPrefix(a.comm, "tmux:") {
			return false
		}
	}
	return false
}

func pickBestTmuxPaneProc(cands []*convoProc) *convoProc {
	if len(cands) == 0 {
		return nil
	}
	if len(cands) == 1 {
		return cands[0]
	}
	under := func(p *convoProc) bool {
		for _, q := range cands {
			if q == p {
				continue
			}
			for _, a := range p.anc {
				if a.pid == q.pid {
					return true
				}
			}
		}
		return false
	}
	rank := func(p *convoProc) [2]bool {
		return [2]bool{!under(p), p.fg}
	}
	ahead := func(a, b [2]bool) bool {
		for i := range a {
			if a[i] != b[i] {
				return a[i]
			}
		}
		return false
	}
	var best *convoProc
	var bestRank [2]bool
	for _, p := range cands {
		r := rank(p)
		if best == nil || ahead(r, bestRank) || (r == bestRank && p.start > best.start) {
			best, bestRank = p, r
		}
	}
	return best
}

func tmuxOccupantID(p *convoProc) string {
	return fmt.Sprintf("%s:%d:%d", p.agent, p.pid, p.start)
}

func tmuxTerminalID(serverPID, paneID string, p *convoProc) string {
	return fmt.Sprintf("%s:%s:%d:%d", serverPID, paneID, p.pid, p.start)
}

func tmuxWaitingAnswerable(wf string) bool {
	switch strings.ToLower(strings.TrimSpace(wf)) {
	case "permission prompt", "input needed", "sandbox request", "worker request":
		return true
	default:
		return false
	}
}

func tmuxWaitKindFor(agent, wf string) string {
	switch strings.ToLower(strings.TrimSpace(wf)) {
	case "input needed":
		return string(waitKindQuestion)
	case "permission prompt", "sandbox request", "worker request":
		return string(waitKindApprove)
	}
	if isCodexAgent(agent) {
		return string(waitKindApprove)
	}
	return ""
}

func tmuxPollInterval(hasActive, frontendOnline bool) time.Duration {
	if !frontendOnline {
		return tmuxIntervalOffline
	}
	if hasActive {
		return tmuxIntervalActive
	}
	return tmuxIntervalIdle
}

// tmuxPaneState tracks one agent pane's occupant, status, round, and live
// conversation overrides inside a watched tmux session.
type tmuxPaneState struct {
	occupantID string
	serverPID  string
	agent      string
	pid        int64
	start      int64
	sid        string
	status     string
	waitKind   string
	round      int64
	seenRound  int64
	since      int64
	turnStart  int64

	lastTitle  string
	lastCwd    string
	lastWindow string

	convoStatus     string
	convoWaitingFor string
	convoAt         time.Time
	convoPID        int64
	convoStart      int64
}

type tmuxSessionTracker struct {
	primed        bool
	roundSeq      int64
	serverPID     string
	sessionID     string
	sessionName   string
	focusedWindow string
	focusedPane   string
	inView        map[string]bool
	panes         map[string]*tmuxPaneState
	lastSummary   *tmuxSummary
	lastJSON      []byte
}

func newTmuxSessionTracker() *tmuxSessionTracker {
	return &tmuxSessionTracker{
		panes: map[string]*tmuxPaneState{},
	}
}

type tmuxTransitionResult struct {
	summary      tmuxSummary
	summaryBytes []byte
	changed      bool
	transitions  []herdr.Transition
	relocPanes   []string
	boundID      string
}

func inferTmuxRawStatus(pane tmuxPaneRecord, p *convoProc, cands []convoCand, hostNow int64, prev *tmuxPaneState, now time.Time) (status, waitKind string) {
	// Prefer fresh live conversation status when it matches the exact same process.
	if prev != nil && prev.convoPID == p.pid && prev.convoStart == p.start && prev.convoStatus != "" && now.Sub(prev.convoAt) < tmuxConvoStatusFresh {
		switch prev.convoStatus {
		case "waiting":
			if tmuxWaitingAnswerable(prev.convoWaitingFor) {
				return herdr.StatusBlocked, tmuxWaitKindFor(p.agent, prev.convoWaitingFor)
			}
			return herdr.StatusIdle, ""
		case "busy", "shell":
			return herdr.StatusWorking, ""
		case "idle":
			return herdr.StatusIdle, ""
		}
	}

	switch p.agent {
	case "claude":
		switch p.procStatus {
		case "waiting":
			if tmuxWaitingAnswerable(p.waitingFor) {
				return herdr.StatusBlocked, tmuxWaitKindFor(p.agent, p.waitingFor)
			}
			return herdr.StatusIdle, ""
		case "busy", "shell":
			return herdr.StatusWorking, ""
		case "idle":
			return herdr.StatusIdle, ""
		}
		if p.wrote > 0 && hostNow > 0 && hostNow-p.wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return herdr.StatusWorking, ""
		}
		return herdr.StatusIdle, ""
	case "codex":
		if codexTitleWaits(pane.PaneTitle) {
			return herdr.StatusBlocked, string(waitKindApprove)
		}
		wrote := procWrote(*p, cands)
		if wrote > 0 && hostNow > 0 && hostNow-wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return herdr.StatusWorking, ""
		}
		return herdr.StatusIdle, ""
	default:
		if p.wrote > 0 && hostNow > 0 && hostNow-p.wrote <= tmuxActiveWriteWindow.Milliseconds() {
			return herdr.StatusWorking, ""
		}
		return herdr.StatusIdle, ""
	}
}

func makeTmuxHerdrPane(paneID, agent, status, title, cwd, sid, termID string) herdr.Pane {
	hp := herdr.Pane{
		ID:          paneID,
		Agent:       agent,
		AgentStatus: status,
		Title:       title,
		Cwd:         cwd,
		TerminalID:  termID,
	}
	if sid != "" && sid != convoNoSession {
		hp.AgentSession = &herdr.AgentSessionInfo{Value: sid}
	}
	return hp
}

// applyScan updates the session tracker from one combined list-panes + /proc
// snapshot and returns the new tmuxSummary, whether its JSON changed, any
// status transitions that should trigger notifications, and panes whose
// conversation cache should relocate.
func (tr *tmuxSessionTracker) applyScan(sessionName, boundID string, panes []tmuxPaneRecord, matched map[string]*convoProc, cands []convoCand, hostNow int64, now time.Time) tmuxTransitionResult {
	var res tmuxTransitionResult
	// Resolve session_id if not yet bound.
	targetID := boundID
	if targetID == "" && tr.sessionID != "" {
		targetID = tr.sessionID
	}
	if targetID == "" && sessionName != "" {
		for _, p := range panes {
			if p.SessionName == sessionName {
				targetID = p.SessionID
				res.boundID = targetID
				break
			}
		}
	}

	var sessPanes []tmuxPaneRecord
	for _, p := range panes {
		if targetID != "" {
			if p.SessionID == targetID {
				sessPanes = append(sessPanes, p)
			}
		} else if sessionName != "" && p.SessionName == sessionName {
			sessPanes = append(sessPanes, p)
		}
	}

	resolvedName := sessionName
	serverPID := tr.serverPID
	focusedWindow := ""
	focusedPane := ""
	inView := map[string]bool{}
	for _, p := range sessPanes {
		if p.SessionName != "" {
			resolvedName = p.SessionName
		}
		if p.ServerPID != "" {
			serverPID = p.ServerPID
		}
		if p.WindowActive {
			focusedWindow = p.WindowID
			inView[p.PaneID] = true
			if p.PaneActive {
				focusedPane = p.PaneID
			}
		}
	}
	if targetID != "" {
		tr.sessionID = targetID
	}
	if resolvedName != "" {
		tr.sessionName = resolvedName
	}
	if serverPID != "" {
		tr.serverPID = serverPID
	}
	tr.focusedWindow = focusedWindow
	tr.focusedPane = focusedPane
	if len(inView) > 0 {
		tr.inView = inView
	} else {
		tr.inView = nil
	}

	// Sort panes deterministically by window index, pane index, pane id.
	sort.Slice(sessPanes, func(i, j int) bool {
		if sessPanes[i].WindowIndex != sessPanes[j].WindowIndex {
			return sessPanes[i].WindowIndex < sessPanes[j].WindowIndex
		}
		if sessPanes[i].PaneIndex != sessPanes[j].PaneIndex {
			return sessPanes[i].PaneIndex < sessPanes[j].PaneIndex
		}
		return sessPanes[i].PaneID < sessPanes[j].PaneID
	})

	presentAgents := map[string]bool{}
	wsOrder := []string{}
	wsMap := map[string]*herdrWorkspace{}
	waiting := 0
	focusedAgent := ""

	for _, pane := range sessPanes {
		proc := matched[tmuxPaneMatchKey(pane.ServerPID, pane.PaneID)]
		if proc == nil {
			continue
		}
		presentAgents[pane.PaneID] = true
		occID := tmuxOccupantID(proc)
		prev := tr.panes[pane.PaneID]
		cwd := proc.cwd
		if cwd == "" {
			cwd = pane.CurrentPath
		}
		sid := proc.sid
		if sid == convoNoSession {
			sid = ""
		}
		winLabel := pane.WindowName
		if winLabel == "" {
			winLabel = fmt.Sprintf("window %d", pane.WindowIndex)
		}
		termID := tmuxTerminalID(pane.ServerPID, pane.PaneID, proc)

		rawStatus, waitKind := inferTmuxRawStatus(pane, proc, cands, hostNow, prev, now)

		var st *tmuxPaneState
		var nextStatus string

		if prev == nil || prev.occupantID != occID {
			// New agent pane or restarted/switched agent in the same pane.
			if prev != nil {
				res.relocPanes = append(res.relocPanes, pane.PaneID)
				if tr.primed && prev.status == herdr.StatusBlocked {
					res.transitions = append(res.transitions, herdr.Transition{
						Pane:      makeTmuxHerdrPane(pane.PaneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, pane.PaneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
						Workspace: prev.lastWindow,
						From:      herdr.StatusBlocked,
						To:        herdr.StatusGone,
					})
				}
			}
			nextStatus = rawStatus
			tr.roundSeq++
			since := int64(0)
			if tr.primed {
				since = now.UnixMilli()
			} else if w := procWrote(*proc, cands); w > 0 {
				since = w
			}
			st = &tmuxPaneState{
				occupantID: occID,
				serverPID:  pane.ServerPID,
				agent:      proc.agent,
				pid:        proc.pid,
				start:      proc.start,
				sid:        sid,
				status:     nextStatus,
				waitKind:   waitKind,
				round:      tr.roundSeq,
				since:      since,
				lastTitle:  pane.PaneTitle,
				lastCwd:    cwd,
				lastWindow: winLabel,
			}
			if nextStatus == herdr.StatusWorking {
				st.turnStart = now.UnixMilli()
			}
			tr.panes[pane.PaneID] = st
			if tr.primed && nextStatus == herdr.StatusBlocked {
				res.transitions = append(res.transitions, herdr.Transition{
					Pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
					Workspace: winLabel,
					From:      "",
					To:        herdr.StatusBlocked,
				})
			}
		} else {
			// Same occupant in the same pane.
			st = prev
			sameSession := st.sid == sid
			if !sameSession {
				// /clear, /new, /resume inside the same agent process.
				st.sid = sid
				tr.roundSeq++
				st.round = tr.roundSeq
				st.seenRound = 0
				res.relocPanes = append(res.relocPanes, pane.PaneID)
			}
			prevStatus := st.status
			switch rawStatus {
			case herdr.StatusBlocked:
				nextStatus = herdr.StatusBlocked
			case herdr.StatusWorking:
				nextStatus = herdr.StatusWorking
			default: // idle
				if sameSession && (prevStatus == herdr.StatusWorking || prevStatus == herdr.StatusBlocked) {
					nextStatus = herdr.StatusDone
				} else if sameSession && prevStatus == herdr.StatusDone && st.seenRound < st.round {
					nextStatus = herdr.StatusDone
				} else {
					nextStatus = herdr.StatusIdle
				}
			}
			if nextStatus != prevStatus {
				tr.roundSeq++
				st.round = tr.roundSeq
				st.status = nextStatus
				if tr.primed {
					st.since = now.UnixMilli()
				}
				if nextStatus == herdr.StatusWorking {
					st.turnStart = now.UnixMilli()
				}
				if tr.primed {
					if nextStatus == herdr.StatusBlocked || prevStatus == herdr.StatusBlocked || (prevStatus == herdr.StatusWorking && nextStatus == herdr.StatusDone) {
						res.transitions = append(res.transitions, herdr.Transition{
							Pane:      makeTmuxHerdrPane(pane.PaneID, proc.agent, nextStatus, pane.PaneTitle, cwd, sid, termID),
							Workspace: winLabel,
							From:      prevStatus,
							To:        nextStatus,
						})
					}
				}
			} else if st.since == 0 {
				if w := procWrote(*proc, cands); w > 0 {
					st.since = w
				}
			}
			st.waitKind = waitKind
			st.lastTitle = pane.PaneTitle
			st.lastCwd = cwd
			st.lastWindow = winLabel
		}

		if st.status == herdr.StatusBlocked {
			waiting++
		}
		if pane.PaneID == focusedPane {
			focusedAgent = proc.agent
		}

		ws := wsMap[pane.WindowID]
		if ws == nil {
			ws = &herdrWorkspace{
				ID:      pane.WindowID,
				Label:   winLabel,
				Number:  pane.WindowIndex,
				Status:  herdr.StatusUnknown,
				Focused: pane.WindowActive,
			}
			wsMap[pane.WindowID] = ws
			wsOrder = append(wsOrder, pane.WindowID)
		}
		ws.Status = higherAgentStatus(ws.Status, st.status)
		ws.Agents = append(ws.Agents, herdrAgent{
			PaneID:     pane.PaneID,
			Agent:      proc.agent,
			Status:     st.status,
			Title:      pane.PaneTitle,
			Cwd:        cwd,
			Session:    sid,
			Since:      st.since,
			Round:      st.round,
			TerminalID: termID,
			WaitKind:   st.waitKind,
		})
	}

	// Detect panes that disappeared or returned to a plain shell.
	var goneIDs []string
	for paneID := range tr.panes {
		if !presentAgents[paneID] {
			goneIDs = append(goneIDs, paneID)
		}
	}
	sort.Strings(goneIDs)
	for _, paneID := range goneIDs {
		prev := tr.panes[paneID]
		delete(tr.panes, paneID)
		res.relocPanes = append(res.relocPanes, paneID)
		if tr.primed {
			res.transitions = append(res.transitions, herdr.Transition{
				Pane:      makeTmuxHerdrPane(paneID, prev.agent, herdr.StatusGone, prev.lastTitle, prev.lastCwd, prev.sid, tmuxTerminalID(prev.serverPID, paneID, &convoProc{agent: prev.agent, pid: prev.pid, start: prev.start})),
				Workspace: prev.lastWindow,
				From:      prev.status,
				To:        herdr.StatusGone,
			})
		}
	}

	tr.primed = true

	workspaces := make([]herdrWorkspace, 0, len(wsOrder))
	for _, wid := range wsOrder {
		workspaces = append(workspaces, *wsMap[wid])
	}
	sum := tmuxSummary{
		T:             "tmux",
		Session:       resolvedName,
		SessionID:     tr.sessionID,
		ServerPID:     tr.serverPID,
		Workspaces:    workspaces,
		Waiting:       waiting,
		FocusedWindow: focusedWindow,
		FocusedPane:   focusedPane,
		FocusedAgent:  focusedAgent,
	}
	b, _ := json.Marshal(sum)
	changed := !bytes.Equal(b, tr.lastJSON)
	tr.lastSummary = &sum
	tr.lastJSON = b
	res.summary = sum
	res.summaryBytes = b
	res.changed = changed
	return res
}

func (tr *tmuxSessionTracker) markSeen(paneID string) ([]byte, bool) {
	st := tr.panes[paneID]
	if st == nil || st.status != herdr.StatusDone || st.seenRound >= st.round {
		return nil, false
	}
	st.seenRound = st.round
	st.status = herdr.StatusIdle
	return tr.rebuildSummaryLocked()
}

func (tr *tmuxSessionTracker) noteConvoStatus(paneID string, pid, start int64, status, waitingFor string, now time.Time) ([]byte, bool) {
	st := tr.panes[paneID]
	if st == nil || st.pid != pid || st.start != start {
		return nil, false
	}
	st.convoStatus = status
	st.convoWaitingFor = waitingFor
	st.convoAt = now
	st.convoPID = pid
	st.convoStart = start
	return nil, false
}

func (tr *tmuxSessionTracker) rebuildSummaryLocked() ([]byte, bool) {
	if tr.lastSummary == nil {
		return nil, false
	}
	sum := *tr.lastSummary
	sum.Workspaces = make([]herdrWorkspace, len(tr.lastSummary.Workspaces))
	waiting := 0
	for i, w := range tr.lastSummary.Workspaces {
		nw := w
		nw.Status = herdr.StatusUnknown
		nw.Agents = make([]herdrAgent, len(w.Agents))
		for j, a := range w.Agents {
			na := a
			if ps := tr.panes[a.PaneID]; ps != nil {
				na.Status = ps.status
				na.Round = ps.round
				na.Since = ps.since
				na.WaitKind = ps.waitKind
			}
			if na.Status == herdr.StatusBlocked {
				waiting++
			}
			nw.Status = higherAgentStatus(nw.Status, na.Status)
			nw.Agents[j] = na
		}
		sum.Workspaces[i] = nw
	}
	sum.Waiting = waiting
	b, _ := json.Marshal(sum)
	if bytes.Equal(b, tr.lastJSON) {
		return nil, false
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	return b, true
}

func (tr *tmuxSessionTracker) hasActivePane() bool {
	for _, p := range tr.panes {
		if p.status == herdr.StatusWorking || p.status == herdr.StatusBlocked {
			return true
		}
	}
	return false
}

func (tr *tmuxSessionTracker) markLost(lostAt int64) ([]byte, bool) {
	if tr.lastSummary == nil {
		return nil, false
	}
	if tr.lastSummary.Lost && tr.lastSummary.LostAt == lostAt {
		return nil, false
	}
	sum := *tr.lastSummary
	sum.Lost = true
	sum.LostAt = lostAt
	b, _ := json.Marshal(sum)
	if bytes.Equal(b, tr.lastJSON) {
		return nil, false
	}
	tr.lastSummary = &sum
	tr.lastJSON = b
	return b, true
}

func statusRank(st string) int {
	switch st {
	case herdr.StatusBlocked:
		return 5
	case herdr.StatusWorking:
		return 4
	case herdr.StatusDone:
		return 3
	case herdr.StatusIdle:
		return 2
	default:
		return 1
	}
}

func higherAgentStatus(a, b string) string {
	if statusRank(b) > statusRank(a) {
		return b
	}
	return a
}

// Host-level shared tmux watcher manager -----------------------------------

type tmuxHostKey struct {
	ownerID    int64
	hostID     int64
	hostConfig string
}

type tmuxWatchedSession struct {
	sess    *term.Session
	host    *store.Host
	tracker *tmuxSessionTracker
}

type tmuxHostWatcher struct {
	mgr *tmuxWatchManager
	key tmuxHostKey

	mu          sync.Mutex
	sessions    map[string]*tmuxWatchedSession // sess.ID → state
	cancel      context.CancelFunc
	nudgeCh     chan struct{}
	failCount   int
	firstFailAt time.Time
	lastSnapAt  time.Time
	lastPanes   []tmuxPaneRecord
	lastLocated convoLocated
}

type tmuxWatchManager struct {
	s *Server

	mu         sync.Mutex
	hosts      map[tmuxHostKey]*tmuxHostWatcher
	sessToHost map[string]*tmuxHostWatcher

	// Test hooks (nil in production).
	scanFn func(ctx context.Context, client *ssh.Client) ([]byte, error)
	nowFn  func() time.Time
}

func (m *tmuxWatchManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *tmuxWatchManager) add(sess *term.Session, h *store.Host) {
	if m == nil || sess == nil {
		return
	}
	key := tmuxHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig}
	m.mu.Lock()
	if m.hosts == nil {
		m.hosts = map[tmuxHostKey]*tmuxHostWatcher{}
		m.sessToHost = map[string]*tmuxHostWatcher{}
	}
	// If already tracked (e.g. duplicate call), ignore.
	if _, exists := m.sessToHost[sess.ID]; exists {
		m.mu.Unlock()
		return
	}
	w := m.hosts[key]
	startLoop := false
	var loopCtx context.Context
	if w == nil {
		var cancel context.CancelFunc
		loopCtx, cancel = context.WithCancel(context.Background())
		w = &tmuxHostWatcher{
			mgr:      m,
			key:      key,
			sessions: map[string]*tmuxWatchedSession{},
			cancel:   cancel,
			nudgeCh:  make(chan struct{}, 1),
		}
		m.hosts[key] = w
		startLoop = true
	}
	w.mu.Lock()
	w.sessions[sess.ID] = &tmuxWatchedSession{
		sess:    sess,
		host:    h,
		tracker: newTmuxSessionTracker(),
	}
	w.mu.Unlock()
	m.sessToHost[sess.ID] = w
	m.mu.Unlock()

	if startLoop {
		go w.run(loopCtx)
	} else {
		w.nudge()
	}

	go func() {
		<-sess.Finished()
		m.remove(sess)
	}()
}

func (m *tmuxWatchManager) remove(sess *term.Session) {
	if m == nil || sess == nil {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	if w == nil {
		m.mu.Unlock()
		return
	}
	delete(m.sessToHost, sess.ID)
	w.mu.Lock()
	delete(w.sessions, sess.ID)
	empty := len(w.sessions) == 0
	var cancel context.CancelFunc
	if empty {
		cancel = w.cancel
		delete(m.hosts, w.key)
	}
	w.mu.Unlock()
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if m.s != nil {
		m.s.endSessionAlerts(sess)
	}
}

func (m *tmuxWatchManager) nudge(sessID string) {
	if m == nil || sessID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w != nil {
		w.nudge()
	}
}

func (w *tmuxHostWatcher) nudge() {
	select {
	case w.nudgeCh <- struct{}{}:
	default:
	}
}

// shows reports whether pane is in the focused window of the watched tmux
// session (or true when unknown, matching herdrSockets.shows).
func (m *tmuxWatchManager) shows(sessID, paneID string) bool {
	if m == nil || sessID == "" {
		return true
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil || len(ws.tracker.inView) == 0 {
		return true
	}
	return ws.tracker.inView[paneID]
}

// waitingCount returns the deduplicated number of blocked tmux panes for userID.
func (m *tmuxWatchManager) waitingCount(userID int64) int {
	if m == nil || userID <= 0 {
		return 0
	}
	m.mu.Lock()
	var watchers []*tmuxHostWatcher
	for k, w := range m.hosts {
		if k.ownerID == userID {
			watchers = append(watchers, w)
		}
	}
	m.mu.Unlock()

	seen := map[string]struct{}{}
	for _, w := range watchers {
		w.mu.Lock()
		for _, ws := range w.sessions {
			if ws.tracker == nil || ws.tracker.lastSummary == nil || ws.tracker.lastSummary.Lost {
				continue
			}
			for paneID, ps := range ws.tracker.panes {
				if ps.status == herdr.StatusBlocked {
					k := fmt.Sprintf("%d\x00%s\x00%s", w.key.hostID, ps.serverPID, paneID)
					seen[k] = struct{}{}
				}
			}
		}
		w.mu.Unlock()
	}
	return len(seen)
}

// currentRound returns the current round, status, and turn start time for a
// watched tmux pane (used by onHerdrTransition's still/moved closures).
func (m *tmuxWatchManager) currentRound(sessID, paneID string) (round int64, status string, turnStart time.Time, ok bool) {
	if m == nil || sessID == "" || paneID == "" {
		return 0, "", time.Time{}, false
	}
	m.mu.Lock()
	w := m.sessToHost[sessID]
	m.mu.Unlock()
	if w == nil {
		return 0, "", time.Time{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ws := w.sessions[sessID]
	if ws == nil || ws.tracker == nil {
		return 0, "", time.Time{}, false
	}
	ps := ws.tracker.panes[paneID]
	if ps == nil {
		return 0, "", time.Time{}, false
	}
	var ts time.Time
	if ps.turnStart > 0 {
		ts = time.UnixMilli(ps.turnStart)
	}
	return ps.round, ps.status, ts, true
}

// markSeen marks a "done" tmux pane as seen (→ idle) when the user views its
// conversation on the Agents page.
func (m *tmuxWatchManager) markSeen(sess *term.Session, paneID string) {
	if m == nil || sess == nil || paneID == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	ws := w.sessions[sess.ID]
	var b []byte
	var changed bool
	if ws != nil && ws.tracker != nil {
		b, changed = ws.tracker.markSeen(paneID)
	}
	w.mu.Unlock()
	if changed && len(b) > 0 {
		sess.PublishMeta(b)
		if m.s != nil && m.s.events != nil {
			m.s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
		}
	}
}

// noteConvoStatus feeds live conversation status (waiting/busy/idle) back into
// the tmux watcher so sidebar and open conversation stay aligned.
func (m *tmuxWatchManager) noteConvoStatus(sess *term.Session, paneID string, pid, start int64, status, waitingFor string) {
	if m == nil || sess == nil || paneID == "" || pid <= 0 || start <= 0 || status == "" {
		return
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	ws := w.sessions[sess.ID]
	if ws != nil && ws.tracker != nil {
		ws.tracker.noteConvoStatus(paneID, pid, start, status, waitingFor, m.now())
	}
	w.mu.Unlock()
}

type tmuxPaneCacheState int

const (
	tmuxCacheMiss tmuxPaneCacheState = iota
	tmuxCacheHit
	tmuxCacheForbidden
)

// recentPane returns a cached pane record and located snapshot if the host
// watcher scanned within maxAge and confirms paneID belongs to sess's bound
// tmux session_id. If paneID exists in another tmux session in the fresh
// snapshot, it returns tmuxCacheForbidden so cross-session reads are rejected.
func (m *tmuxWatchManager) recentPane(sess *term.Session, paneID string, maxAge time.Duration) (tmuxPaneRecord, convoLocated, time.Time, tmuxPaneCacheState) {
	if m == nil || sess == nil || paneID == "" {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	m.mu.Lock()
	w := m.sessToHost[sess.ID]
	m.mu.Unlock()
	if w == nil {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastSnapAt.IsZero() || m.now().Sub(w.lastSnapAt) > maxAge {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	ws := w.sessions[sess.ID]
	if ws == nil || ws.tracker == nil {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	boundID := sess.CurrentTmuxSessionID()
	if boundID == "" {
		boundID = ws.tracker.sessionID
	}
	if boundID == "" {
		return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
	}
	for _, p := range w.lastPanes {
		if p.PaneID == paneID {
			if p.SessionID != boundID {
				return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheForbidden
			}
			return p, w.lastLocated, w.lastSnapAt, tmuxCacheHit
		}
	}
	return tmuxPaneRecord{}, convoLocated{}, time.Time{}, tmuxCacheMiss
}

func (w *tmuxHostWatcher) hasBoundSession() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.sessions {
		if ws.sess != nil && ws.sess.CurrentTmuxSessionID() != "" {
			return true
		}
	}
	return false
}

func (w *tmuxHostWatcher) run(ctx context.Context) {
	// Run an immediate initial scan when attach already resolved session_id;
	// if attach-time tmux probing could not resolve session_id (e.g. tmux not
	// on aux PATH), wait one interval before polling.
	if w.hasBoundSession() {
		w.scanOnce(ctx)
	}
	for {
		interval := w.nextInterval()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			w.scanOnce(ctx)
		case <-w.nudgeCh:
			timer.Stop()
			// Coalesce bursts of actions (e.g. send + reply) within 300ms.
			deb := time.NewTimer(tmuxNudgeDebounce)
			select {
			case <-ctx.Done():
				deb.Stop()
				return
			case <-deb.C:
			}
			// Drain any extra nudge queued during debounce.
			select {
			case <-w.nudgeCh:
			default:
			}
			w.scanOnce(ctx)
		}
	}
}

func (w *tmuxHostWatcher) nextInterval() time.Duration {
	w.mu.Lock()
	hasActive := false
	sessIDs := make([]string, 0, len(w.sessions))
	for id, ws := range w.sessions {
		sessIDs = append(sessIDs, id)
		if ws.tracker != nil && ws.tracker.hasActivePane() {
			hasActive = true
		}
	}
	w.mu.Unlock()

	online := false
	if w.mgr != nil && w.mgr.s != nil {
		if w.mgr.s.events != nil && w.mgr.s.events.HasFocusedFrontend(w.key.ownerID) {
			online = true
		} else {
			for _, id := range sessIDs {
				if w.mgr.s.vis.watched(id) {
					online = true
					break
				}
			}
		}
	}
	return tmuxPollInterval(hasActive, online)
}

func (w *tmuxHostWatcher) pickClient() *ssh.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.sessions {
		if ws.sess != nil && sessRunning(ws.sess) && ws.sess.Client() != nil {
			return ws.sess.Client()
		}
	}
	return nil
}

func (w *tmuxHostWatcher) scanOnce(ctx context.Context) {
	client := w.pickClient()
	if client == nil && (w.mgr == nil || w.mgr.scanFn == nil) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, tmuxScanTimeout)
	var out []byte
	var err error
	if w.mgr != nil && w.mgr.scanFn != nil {
		out, err = w.mgr.scanFn(rctx, client)
	} else {
		var res sshx.ExecResult
		res, err = sshx.Exec(rctx, client, convoLocateTmuxAllCommand(), tmuxWatchMaxOutput, sshx.ExecOptions{Interactive: false, AwaitSlot: 0})
		out = res.Out
	}
	cancel()
	if ctx.Err() != nil {
		return
	}
	now := w.mgr.now()
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			// Low-priority non-interactive backoff: yield to interactive requests.
			return
		}
		w.handleFailure(now)
		return
	}

	located := parseConvoLocate(string(out))
	panes := parseTmuxListPanes(located.tmuxPanesRaw)
	matched := matchTmuxPaneProcs(panes, located.procs)
	hostNow := located.now()

	type publishItem struct {
		sess        *term.Session
		host        *store.Host
		bytes       []byte
		changed     bool
		transitions []herdr.Transition
		relocPanes  []string
		boundID     string
	}

	w.mu.Lock()
	w.failCount = 0
	w.firstFailAt = time.Time{}
	w.lastSnapAt = now
	w.lastPanes = panes
	w.lastLocated = located
	items := make([]publishItem, 0, len(w.sessions))
	for _, ws := range w.sessions {
		if ws.sess == nil || !sessRunning(ws.sess) || ws.sess.CurrentPersistence() != store.PersistTmux {
			continue
		}
		res := ws.tracker.applyScan(ws.sess.CurrentTmuxSession(), ws.sess.CurrentTmuxSessionID(), panes, matched, located.cands, hostNow, now)
		items = append(items, publishItem{
			sess:        ws.sess,
			host:        ws.host,
			bytes:       res.summaryBytes,
			changed:     res.changed,
			transitions: res.transitions,
			relocPanes:  res.relocPanes,
			boundID:     res.boundID,
		})
	}
	w.mu.Unlock()

	for _, it := range items {
		if it.boundID != "" && tmuxSessionIDRE.MatchString(it.boundID) {
			it.sess.SetTmuxSessionID(it.boundID)
		}
		if it.changed && len(it.bytes) > 0 {
			it.sess.PublishMeta(it.bytes)
			if w.mgr != nil && w.mgr.s != nil && w.mgr.s.events != nil {
				w.mgr.s.events.NotifyAgentsChanged(it.sess.OwnerID, it.sess.HostID)
			}
		}
		if w.mgr != nil && w.mgr.s != nil {
			for _, p := range it.relocPanes {
				w.mgr.s.convoRelocNow(it.sess, p)
			}
			for _, tr := range it.transitions {
				w.mgr.s.onHerdrTransition(it.sess, it.host, tr)
			}
		}
	}
}

func (w *tmuxHostWatcher) handleFailure(now time.Time) {
	type lostItem struct {
		sess  *term.Session
		bytes []byte
	}
	w.mu.Lock()
	w.failCount++
	if w.firstFailAt.IsZero() {
		w.firstFailAt = now
	}
	markLost := w.failCount >= tmuxLostFailCount || now.Sub(w.firstFailAt) >= tmuxLostFailDuration
	var items []lostItem
	if markLost {
		lostAt := w.firstFailAt.UnixMilli()
		for _, ws := range w.sessions {
			if ws.sess == nil || !sessRunning(ws.sess) {
				continue
			}
			if b, changed := ws.tracker.markLost(lostAt); changed {
				items = append(items, lostItem{sess: ws.sess, bytes: b})
			}
		}
	}
	w.mu.Unlock()

	for _, it := range items {
		it.sess.PublishMeta(it.bytes)
		if w.mgr != nil && w.mgr.s != nil && w.mgr.s.events != nil {
			w.mgr.s.events.NotifyAgentsChanged(it.sess.OwnerID, it.sess.HostID)
		}
	}
}

// Server helpers -----------------------------------------------------------

func (s *Server) startTmuxWatch(sess *term.Session, h *store.Host) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.add(sess, h)
}

func (s *Server) stopTmuxWatch(sess *term.Session) {
	if s == nil || sess == nil {
		return
	}
	s.tmuxWatch.remove(sess)
}

func (s *Server) nudgeTmuxWatch(sess *term.Session) {
	if s == nil || sess == nil || sess.CurrentPersistence() != store.PersistTmux {
		return
	}
	s.tmuxWatch.nudge(sess.ID)
}
