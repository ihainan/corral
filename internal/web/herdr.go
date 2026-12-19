package web

// herdr integration: for sessions attached to herdr, the gateway watches the
// herdr server over the same SSH connection and pushes a compact summary of
// workspaces and agents to the browser alongside the terminal stream.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

type herdrAgent struct {
	PaneID string `json:"pane_id"`
	Agent  string `json:"agent"`
	Name   string `json:"name,omitempty"` // herdr agent name (from `herdr agent start <name>`)
	Status string `json:"status"`
	Title  string `json:"title"`
	Cwd    string `json:"cwd"`
	// Session is the agent's own id of what runs there (Claude Code's
	// session id), as herdr's integration reports it, when it does.
	Session string `json:"session,omitempty"`
	// Since is when its status last changed, as this gateway saw it (unix
	// milliseconds): when it was first seen, for one that has not changed
	// since the gateway began watching.
	Since int64 `json:"since,omitempty"`
	// Round: which round of its status it is in, as this watcher numbers
	// them (see seenRounds): what the browser names when it marks one
	// "done" seen.
	Round int64 `json:"round,omitempty"`
	// Bg: for a Claude Code agent done or idle, what it left running (see
	// bgProber): "checking", "none", "running" (BgN subagents out, since
	// BgSince, unix ms), "unknown".
	Bg      string `json:"bg,omitempty"`
	BgN     int    `json:"bg_n,omitempty"`
	BgSince int64  `json:"bg_since,omitempty"`
	// Failed: for a Claude Code agent done or idle, the kind of the API
	// error its turn ended on, as Claude Code wrote it ("rate_limit",
	// "server_error", …; "unknown" for one not named so); "" where it did
	// not, or is not known (see failedIn).
	Failed string `json:"failed,omitempty"`
	// Model: for a Claude Code agent, the model its last turn read was
	// answered by (see modelIn), kept while the pane runs the same agent
	// session; "" until a turn of it has been read.
	Model string `json:"model,omitempty"`
	// BgCmds: for a Claude Code agent done or idle, how many commands it
	// left running in the background, the first of them listed (see
	// cmdProber); none where not known.
	BgCmds     int      `json:"bg_cmds,omitempty"`
	BgCmdList  []bgCmd  `json:"bg_cmd_list,omitempty"`
	BgCmdTasks []string `json:"bg_cmd_tasks,omitempty"`
	// (While a Claude Code agent is at work, BgCmds and BgCmdList tell those
	// commands it set going in the background, not what it runs in front.)
	// BgAgentList: for a Claude Code agent, the subagents it sent off in the
	// background still at it, the latest first (see parseBgSubScan, subsShown).
	BgAgentList []bgAgent `json:"bg_agent_list,omitempty"`
	// Tab: the tab it is in, its name, and how many tabs its workspace
	// has; Label: the name the pane was given, if one was (pane.rename).
	Tab      string `json:"tab,omitempty"`
	TabLabel string `json:"tab_label,omitempty"`
	Tabs     int    `json:"tabs,omitempty"`
	Label    string `json:"label,omitempty"`
	// ChimeDone, ChimeNeeds: how many times it finished, came to need the
	// person, as this watcher counted (see chimeCounts).
	ChimeDone  int64 `json:"chime_done,omitempty"`
	ChimeNeeds int64 `json:"chime_needs,omitempty"`
	// Mark: which status of herdr's this is (see statusMark); the gateway's
	// own, not sent.
	Mark string `json:"-"`
	// For a Codex: BareTitle, its title names only where it runs (or
	// nothing); ThreadTitle, its thread's name — out of its title, or, the
	// title bare, as Codex's database has it (see codexTitler). "" where
	// not known.
	ThreadTitle string `json:"thread_title,omitempty"`
	BareTitle   bool   `json:"bare_title,omitempty"`
	// TerminalID is herdr's terminal instance id for this pane (when reported),
	// used for occupant-checked lineage actions.
	TerminalID string `json:"terminal_id,omitempty"`
	// ParentPane, ParentTermID, ParentSession, LineageSource describe a
	// confirmed parent-child relation within the same herdr server.
	ParentPane    string `json:"parent_pane,omitempty"`
	ParentTermID  string `json:"parent_term_id,omitempty"`
	ParentSession string `json:"parent_session,omitempty"`
	LineageSource string `json:"lineage_source,omitempty"`
	// CreatedAt is when this pane's agent (or its confirmed lineage edge) was
	// created (unix milliseconds): for a confirmed child, the earlier of its
	// tracked pane birth time and its persisted agent_lineage.created_at; for a
	// non-child pane born while watched, its tracked birth time. 0 when unknown.
	CreatedAt int64 `json:"created_at,omitempty"`
	// WaitKind: when Status is "blocked", the classified wait kind
	// ("approve", "question", "plan", "confirm", "relogin", "waiting") matching
	// the shared askTextData.json table; "" when not yet read.
	WaitKind string `json:"wait_kind,omitempty"`
	// Interrupted: true when the pane's latest ended turn was interrupted by
	// the user so the sidebar and header show "已中断" instead of "已完成".
	Interrupted bool `json:"interrupted,omitempty"`
	// Exited / ExitCode / ExitSignal / ExitAbnormal / InstanceID: populated for
	// agent instance identity and exited-agent classification (normal exit ->
	// leaves "Needs you", marked "Exited" in normal list; abnormal exit -> stays
	// in "Needs you" with "Error" tag until viewed/marked read, then stays in
	// normal list marked "Exited" with abnormal detail).
	InstanceID        string `json:"instance_id,omitempty"`
	Exited            bool   `json:"exited,omitempty"`
	ExitCode          *int   `json:"exit_code,omitempty"`
	ExitSignal        string `json:"exit_signal,omitempty"`
	ExitReason        string `json:"-"` // server-internal exit reason preserved across summarize -> decorateExits
	ExitUnknownReason string `json:"exit_unknown_reason,omitempty"`
	ExitAbnormal      bool   `json:"exit_abnormal,omitempty"`
	// Tmux-only metadata (omitted for herdr panes): pane index inside its
	// window and the pane's foreground command (`pane_current_command`).
	PaneIndex  *int   `json:"pane_index,omitempty"`
	CurrentCmd string `json:"current_cmd,omitempty"`
	// Worktree is populated asynchronously by the gateway when Cwd is confirmed
	// to lie inside a linked git worktree (omitted for main checkouts, non-repos,
	// or while unknown).
	Worktree *agentWorktree `json:"worktree,omitempty"`
}

// statusMark names a pane's status as herdr counts them: its terminal and
// herdr's count of status changes at the last one ("" where herdr says
// neither). The same mark later is the same status, not a new one of the
// same name — what tells a "done" looked at before a watcher began (a
// gateway started again, a session reconnected) from one since, where the
// agent's log cannot tell it (see seenRounds).
func statusMark(p herdr.Pane) string {
	if p.TerminalID == "" || p.StateSeq <= 0 || len(p.TerminalID) > 100 {
		return ""
	}
	return p.TerminalID + "#" + strconv.FormatInt(p.StateSeq, 10)
}

// sameTerminal: two marks are of one terminal (so their counts compare).
func sameTerminal(a, b string) bool {
	i, j := strings.LastIndexByte(a, '#'), strings.LastIndexByte(b, '#')
	return i > 0 && j > 0 && a[:i] == b[:j]
}

type herdrWorkspace struct {
	ID         string       `json:"id"`
	Label      string       `json:"label"`
	Number     int          `json:"number"`
	Status     string       `json:"status"`
	Focused    bool         `json:"focused"`
	AutoRename *bool        `json:"auto_rename,omitempty"` // tmux #{automatic-rename} option (nil for herdr)
	Agents     []herdrAgent `json:"agents"`
}

type herdrSummary struct {
	T          string           `json:"t"`
	Session    string           `json:"session"`
	Version    string           `json:"version"`
	Workspaces []herdrWorkspace `json:"workspaces"`
	Waiting    int              `json:"waiting"` // agents blocked on the user
	// The agent in the focused pane ("claude", "codex"…), if any.
	FocusedAgent string `json:"focused_agent,omitempty"`
	FocusedPane  string `json:"focused_pane,omitempty"` // (what closing a pane closes)
	// ScanSeq increments on each fresh snapshot read from herdr (not on
	// decoration-only re-sends or lost notices). FGInputSeq is the session's
	// foreground-changing input sequence captured before that snapshot began.
	ScanSeq    uint64 `json:"scan_seq,omitempty"`
	FGInputSeq uint64 `json:"fg_input_seq,omitempty"`
	// Lost: the gateway lost herdr after this summary; it is what was so
	// then, not now, until the next one. LostAt is when the current disconnect
	// began (unix ms). LostReason optionally identifies why (e.g. "streamlocal_prohibited").
	Lost       bool   `json:"lost,omitempty"`
	LostAt     int64  `json:"lost_at,omitempty"`
	LostReason string `json:"lost_reason,omitempty"`
	// Keys: the bindings of herdr.KeyNames the host's config.toml sets
	// (read when the watch began), for the shortcut panel's keys; until
	// read, or if it could not be, KeysUnknown (none are pressed then).
	Keys        map[string]string `json:"keys,omitempty"`
	KeysUnknown bool              `json:"keys_unknown,omitempty"`
	// Internal snapshot metadata populated by summarize() for monotonic exit
	// reconciliation (never serialized).
	snapEventSeq    uint64
	hasSnapEventSeq bool
	incompleteSnap  bool // true when snapshot lacked panes or workspaces (P1-11)
	serverLifecycle string
	shellPanes      map[string]string // paneID -> terminalID for live panes with no running agent
}

// agentTimes holds when each pane's agent last changed status, as seen by
// one watcher (see herdrAgent.Since).
type agentTimes struct {
	mu sync.Mutex
	at map[string]agentTime
	// primed: the first summary was made. What it found was so since a time
	// not known (the gateway began watching then, say after a restart): no
	// time is given for it until it changes. An agent that shows up later
	// came then.
	primed bool
	// wrote: when each pane's agent last wrote to its log, as the last
	// look over the host found it (unix milliseconds). It is what a pane
	// the gateway never saw change is shown by, so that a restart does not
	// leave every agent without a time; missing counts the panes that
	// needed one, looking that a look is under way, and lookedAt when the
	// last one was.
	wrote    map[string]int64
	missing  int
	looking  bool
	lookedAt time.Time
}

// lookEvery is how often the gateway looks over a host for when each
// agent last wrote to its log (only while some pane has no time of its own).
const lookEvery = 60 * time.Second

// lastWrote is when the pane's agent last wrote to its log, 0 when that is
// not known. Asking says a look is wanted, whether or not there is a time
// already: a log goes on being written, so one found before goes stale.
func (a *agentTimes) lastWrote(pane string) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.missing++
	return a.wrote[pane]
}

// due: some pane has no time of its own and no look is under way or was
// made just now. It marks the look as begun.
func (a *agentTimes) due(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.missing == 0 || a.looking || now.Sub(a.lookedAt) < lookEvery {
		return false
	}
	a.looking, a.missing = true, 0
	return true
}

// found takes in what a look over the host found, by pane; nil: the look
// failed, and what was found before stands.
func (a *agentTimes) found(at map[string]int64, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.looking, a.lookedAt = false, now
	if at != nil {
		a.wrote = at
	}
}

type agentTime struct {
	status string
	t      time.Time
}

// changed notes a pane's agent going to status to (gone: forgotten). The
// same status told again (by another watcher of the server, or late) moves
// nothing.
func (a *agentTimes) changed(pane, to string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if to == herdr.StatusGone {
		delete(a.at, pane)
	} else if r, ok := a.at[pane]; !ok || r.status != to {
		a.at[pane] = agentTime{to, time.Now()}
	}
}

// of says when pane's agent came to status: now, for one not seen before
// or found in another status than noted (it changed while no one watched).
// old: the status is of a snapshot no longer current (its watcher lost
// herdr): it notes nothing, another watcher may know better.
func (a *agentTimes) of(pane, status string, old bool) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.at[pane]
	if old {
		if ok && r.status == status && !r.t.IsZero() {
			return r.t.UnixMilli()
		}
		return 0
	}
	if !ok && !a.primed {
		a.at[pane] = agentTime{status: status} // (since a time not known)
		return 0
	}
	if !ok || r.status != status {
		r = agentTime{status, time.Now()}
		a.at[pane] = r
	}
	if r.t.IsZero() {
		return 0
	}
	return r.t.UnixMilli()
}

// prime says the first summary is made (see agentTimes.primed).
func (a *agentTimes) prime() {
	a.mu.Lock()
	a.primed = true
	a.mu.Unlock()
}

// herdrServers holds the agentTimes of each herdr server (by where the host
// is and the socket), so a second session watching one goes by what the
// first saw.
type herdrServers struct {
	mu sync.Mutex
	m  map[string]*agentTimes
}

func (h *herdrServers) of(host *store.Host, socket string) *agentTimes {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = map[string]*agentTimes{}
	}
	k := herdrServerKey(host, socket)
	t := h.m[k]
	if t == nil {
		t = &agentTimes{at: map[string]agentTime{}}
		h.m[k] = t
	}
	return t
}

// herdrServerKey names a herdr server by where it is, not only which host
// record: a record edited to another machine is another server.
func herdrServerKey(host *store.Host, socket string) string {
	jump := int64(0)
	if host.JumpHostID != nil {
		jump = *host.JumpHostID
	}
	return fmt.Sprint(host.ID, "\x00", host.Username, "@", host.Address, ":", host.Port, "\x00", jump, "\x00", socket)
}

// paneSince is when a pane's agent last changed, as the gateway saw it;
// where it never saw it change (it began watching after, as a restart
// does), when that agent last wrote to its log instead, which is when it
// last said anything or was told anything.
func paneSince(p herdr.Pane, times *agentTimes, old bool) int64 {
	t := times.of(p.ID, p.AgentStatus, old)
	if t > 0 || old {
		// (Lost: the status is of a snapshot no longer current. A time of
		// its own is all it may be shown by; a log's would be of what the
		// pane does now, which this status is not.)
		return t
	}
	return times.lastWrote(p.ID)
}

// classifyAgentExit distinguishes normal vs abnormal process exit across all
// supported coding agents (Claude Code, Codex, Devin, OpenCode, Antigravity):
//   - killed by signal (non-empty, non-"0") -> abnormal ("exit_signal:<SIG>")
//   - non-zero exit code -> abnormal ("exit_code:<N>")
//   - explicit exit code 0 -> normal ("")
//   - explicit crash/fatal reason -> abnormal ("crash")
//   - missing code and signal -> abnormal ("exit_unknown")
func classifyAgentExit(code *int, signal, reason string) (abnormal bool, failKind string) {
	abn, fk, _ := classifyAgentExitDetailed(code, signal, reason, false)
	return abn, fk
}

func summarize(session string, s *herdr.Snapshot, times *agentTimes, old bool, exitedEnabled ...bool) herdrSummary {
	trackExits := len(exitedEnabled) > 0 && exitedEnabled[0]
	var srvLife string
	if trackExits {
		if s.ServerID != "" {
			srvLife = s.ServerID
		} else if s.StartedAt > 0 {
			srvLife = strconv.FormatInt(s.StartedAt, 10)
		}
	}
	out := herdrSummary{
		T:               "herdr",
		Session:         session,
		Version:         s.Version,
		Workspaces:      []herdrWorkspace{},
		snapEventSeq:    s.EventSeq,
		hasSnapEventSeq: s.HasEventSeq || s.EventSeq > 0,
		incompleteSnap:  s.Panes == nil || s.Workspaces == nil,
		serverLifecycle: srvLife,
	}
	idx := map[string]int{}
	for _, w := range s.Workspaces {
		idx[w.ID] = len(out.Workspaces)
		out.Workspaces = append(out.Workspaces, herdrWorkspace{ID: w.ID, Label: w.Label, Number: w.Number,
			Status: w.AgentStatus, Focused: w.Focused || w.ID == s.FocusedWorkspace, Agents: []herdrAgent{}})
	}
	tabs, tabCount := map[string]string{}, map[string]int{}
	for _, t := range s.Tabs {
		tabs[t.ID] = t.Label
		tabCount[t.WorkspaceID]++
	}
	// (A pane's own name is in the panes' list: the agents' has none;
	// foreground_cwd may likewise be present only on the panes' entry.)
	named := map[string]string{}
	paneFgCwd := map[string]string{}
	var paneTermID map[string]string
	if trackExits {
		paneTermID = map[string]string{}
	}
	for _, p := range s.Panes {
		named[p.ID] = p.Label
		if p.ForegroundCwd != "" {
			paneFgCwd[p.ID] = p.ForegroundCwd
		}
		if trackExits {
			if p.ID != "" {
				if p.WorkspaceID == "" {
					out.incompleteSnap = true
				} else if _, ok := idx[p.WorkspaceID]; !ok {
					out.incompleteSnap = true
				}
			}
			if p.TerminalID != "" {
				paneTermID[p.ID] = p.TerminalID
			}
			if p.Agent == "" && !p.Exited && p.ID != "" {
				if out.shellPanes == nil {
					out.shellPanes = map[string]string{}
				}
				out.shellPanes[p.ID] = sanitizeTermID(p.TerminalID)
			}
		}
	}
	agents := s.Agents
	if len(agents) == 0 {
		for _, p := range s.Panes {
			if p.Agent != "" {
				agents = append(agents, p)
			}
		}
	}
	for _, p := range agents {
		i, ok := idx[p.WorkspaceID]
		if !ok {
			if trackExits && p.ID != "" {
				out.incompleteSnap = true
			}
			continue
		}
		if p.ForegroundCwd == "" {
			p.ForegroundCwd = paneFgCwd[p.ID]
		}
		if trackExits && p.TerminalID == "" {
			p.TerminalID = paneTermID[p.ID]
		}
		cwd := p.WorkCwd()
		thread, bare := codexTitleParts(p.Agent, p.Title, cwd)
		if isCodexAgent(p.Agent) && thread == "" && codexTitleWaits(p.Title) {
			// (Waiting for an answer with no parsed thread name: a state, not
			// a name — look its thread up as for a bare title rather than
			// showing the state text.)
			bare = true
		}
		if !bare && agyTitleBare(p.Agent, p.Title, cwd) {
			bare = true
		}
		ag := herdrAgent{ThreadTitle: truncate(thread, 120), BareTitle: bare, PaneID: p.ID, Agent: p.Agent, Name: truncate(p.Name, 120), Status: p.AgentStatus, Title: truncate(p.Title, 120), Cwd: cwd, Session: agentSession(p), Since: paneSince(p, times, old),
			Tab: p.TabID, TabLabel: truncate(tabs[p.TabID], 120), Tabs: tabCount[p.WorkspaceID], Label: truncate(named[p.ID], 120), Mark: statusMark(p)}
		if trackExits {
			ag.TerminalID = p.TerminalID
		}
		if trackExits && (p.Exited || p.AgentStatus == "exited") {
			abnormal, failKind := classifyAgentExit(p.ExitCode, p.ExitSignal, p.ExitReason)
			ag.Exited = true
			ag.ExitCode = cloneIntPtr(p.ExitCode)
			ag.ExitSignal = strings.TrimSpace(p.ExitSignal)
			ag.ExitReason = strings.TrimSpace(p.ExitReason)
			ag.ExitAbnormal = abnormal
			if abnormal {
				ag.Status = herdr.StatusDone
				ag.Failed = failKind
			} else {
				ag.Status = herdr.StatusIdle
				ag.Failed = ""
			}
		}
		out.Workspaces[i].Agents = append(out.Workspaces[i].Agents, ag)
		if ag.Status == herdr.StatusBlocked {
			out.Waiting++
		}
	}
	if !old {
		times.prime()
	}
	out.FocusedPane = s.FocusedPane
	for _, p := range s.Panes {
		if out.FocusedPane == "" && p.Focused {
			out.FocusedPane = p.ID
		}
	}
	for _, list := range [][]herdr.Pane{s.Panes, agents} {
		for _, p := range list {
			if p.Agent != "" && (p.ID == s.FocusedPane || (s.FocusedPane == "" && p.Focused)) {
				out.FocusedAgent = p.Agent
			}
		}
	}
	return out
}

func agentSession(p herdr.Pane) string {
	if p.AgentSession == nil || len(p.AgentSession.Value) > 128 || !herdrSessionOK(p.Agent, p.AgentSession.Source, p.AgentSession.Agent, p.AgentSession.Value) {
		return ""
	}
	return p.AgentSession.Value
}

// herdrSessionOK says whether a session herdr gives a pane can be taken as
// its agent's. Claude Code's hooks are run by others that honour them, Devin
// CLI among them, and herdr's hook for Claude Code reports the session they
// are given as Claude Code's: a Devin started inside (or under) a Claude Code
// pane, its environment that pane's, has its session ("cuddly-dime") taken as
// that pane's (herdr 0.8 drops such a report only for a pane it sees as
// Devin's). Claude Code's own ids are UUIDs: one that is not, said of Claude
// Code, is some other agent's, and none is taken.
func herdrSessionOK(paneAgent, source, agent, value string) bool {
	claude := strings.Contains(strings.ToLower(paneAgent), "claude") || strings.EqualFold(agent, "claude") || strings.EqualFold(source, "herdr:claude")
	return !claude || convoUUID.MatchString(value)
}

// herdrSockets remembers which herdr socket each terminal session is
// watching, and the agent sessions its panes run, as herdr last said.
type herdrSockets struct {
	// Lock order: seenRounds.mu may call back into herdrSockets.mu (via
	// sameSessionLocked -> paneSameClaudeProcess -> paneOf). NEVER acquire
	// seenRounds.mu while holding herdrSockets.mu.
	mu     sync.Mutex
	path   map[string]string
	sids   map[string]map[string]string // terminal session → pane → the agent's session id
	rounds map[string]*seenRounds       // terminal session → its watcher's rounds
	bg     map[string]*bgProber         // terminal session → what its Claude panes left running
	chimes map[string]*chimeCounts      // terminal session → its watcher's chime counts
	cmds   map[string]*cmdProber        // terminal session → what its agents left running, as the host's processes tell
	// located: terminal session → pane → the Claude Code session reading
	// its conversation found it at, and when that was looked for (kept for
	// the session's life, bounded; "" none found there).
	located map[string]map[string]locatedAt
	// livePanes: terminal session → set of pane IDs present in the watcher's
	// latest snapshot (used for closed-pane-first eviction under h.mu).
	livePanes map[string]map[string]bool
	// bootID: terminal session → remote Linux boot_id observed during locate.
	bootID map[string]string
	// inView: terminal session → the panes herdr shows now (its focused
	// tab's), as its last snapshot says; none where that is not known.
	inView map[string]map[string]bool
	// server: terminal session → the herdr server it watches (its key, see
	// herdrServerKey) and whose session it is.
	server map[string]watchedServer
	// acct: terminal session → canonical host account identity for its server.
	acct map[string]hostAccountID
	// lineage: terminal session → parent-child lineage tracker for its herdr server.
	lineage   map[string]*lineageTracker
	titles    map[string]*codexTitler
	agyTitles map[string]*agyTitler
	waitKinds map[string]*waitKindTracker
	// watches: terminal session → active watchHerdr cancellation handle.
	watches map[string]*herdrWatchHandle
	// exitTrack: terminal session → instance-keyed exited-agent tracker.
	exitTrack map[string]*herdrExitTracker
}

var herdrTrackerLifecycleSeq atomic.Uint64

type herdrExitScope struct {
	ownerID         int64
	hostID          int64
	serverKey       string
	serviceBootID   string
	muxSession      string
	persistedLoaded bool
}

type herdrActiveInst struct {
	instanceID    string
	stablePaneID  string
	serviceBootID string
	procPID       int64
	procStart     int64
	paneID        string
	terminalID    string
	agent         string
	status        string
	round         int64
	wsID          string
	wsLabel       string
	wsNum         int
	lastAgent     herdrAgent
}

type herdrExitedInst struct {
	instanceID      string
	stablePaneID    string
	procPID         int64
	procStart       int64
	paneID          string
	terminalID      string
	wsID            string
	wsLabel         string
	wsNum           int
	agent           herdrAgent
	code            *int
	signal          string
	reason          string
	abnormal        bool
	failKind        string
	confidence      int
	source          string
	seq             uint64
	lifecycleID     uint64 // non-zero only for exits observed in current watcher lifecycle (0 = loaded from SQLite, R3-4)
	serviceBootID   string // herdr service lifecycle identifier when observed (R3-4)
	round           int64
	seen            bool
	seenAt          int64
	exitedAt        int64
	expiresAt       int64
	returnedToShell bool
}

type herdrPendingExit struct {
	paneID     string
	terminalID string
	code       *int
	signal     string
	reason     string
	seq        uint64
	at         int64
	expiresAt  int64
}

type herdrExitTracker struct {
	lifecycleID     uint64
	eventSeq        uint64
	roundSeq        int64
	active          map[string]*herdrActiveInst
	paneToStable    map[string]string
	returnedToShell map[string]bool
	exited          map[string]*herdrExitedInst
	evicted         map[string]int64  // instanceID -> evictedAtMs tombstones (R3-7)
	suppressedDead  map[string]string // serviceBootID+"\x00"+stablePaneID -> evicted instanceID (Review #8)
	runSeq          map[string]uint64 // stablePaneID -> fallback run counter when PID absent (R3-5, Review #6)
	pending         map[string]*herdrPendingExit
	scope           herdrExitScope
}

func newHerdrExitTracker() *herdrExitTracker {
	return &herdrExitTracker{
		lifecycleID:     herdrTrackerLifecycleSeq.Add(1),
		active:          map[string]*herdrActiveInst{},
		paneToStable:    map[string]string{},
		returnedToShell: map[string]bool{},
		exited:          map[string]*herdrExitedInst{},
		evicted:         map[string]int64{},
		suppressedDead:  map[string]string{},
		runSeq:          map[string]uint64{},
		pending:         map[string]*herdrPendingExit{},
	}
}

func herdrDeadSuppressKey(serviceBootID, stablePaneID string) string {
	return serviceBootID + "\x00" + stablePaneID
}

func (t *herdrExitTracker) suppressDeadLocked(serviceBootID, stablePaneID, instID string) {
	if stablePaneID == "" || instID == "" {
		return
	}
	if t.suppressedDead == nil {
		t.suppressedDead = map[string]string{}
	}
	t.suppressedDead[herdrDeadSuppressKey(serviceBootID, stablePaneID)] = instID
}

func (t *herdrExitTracker) isDeadSuppressedLocked(serviceBootID, stablePaneID string) bool {
	if stablePaneID == "" || len(t.suppressedDead) == 0 {
		return false
	}
	return t.suppressedDead[herdrDeadSuppressKey(serviceBootID, stablePaneID)] != ""
}

func (t *herdrExitTracker) clearDeadSuppressedLocked(serviceBootID, stablePaneID string) {
	if stablePaneID == "" || len(t.suppressedDead) == 0 {
		return
	}
	delete(t.suppressedDead, herdrDeadSuppressKey(serviceBootID, stablePaneID))
}

func (t *herdrExitTracker) markEvictedLocked(instID string, nowMs int64) {
	if instID == "" {
		return
	}
	if t.evicted == nil {
		t.evicted = map[string]int64{}
	}
	t.evicted[instID] = nowMs
	if len(t.evicted) > exitedEvictedTombstoneMaxPerHost {
		type kv struct {
			id string
			at int64
		}
		all := make([]kv, 0, len(t.evicted))
		for id, at := range t.evicted {
			all = append(all, kv{id: id, at: at})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].at != all[j].at {
				return all[i].at < all[j].at
			}
			return all[i].id < all[j].id
		})
		for i := 0; i < len(all)-exitedEvictedTombstoneMaxPerHost; i++ {
			delete(t.evicted, all[i].id)
		}
	}
}

func (h *herdrSockets) trackerLocked(sessionID string) *herdrExitTracker {
	if h.exitTrack == nil {
		h.exitTrack = map[string]*herdrExitTracker{}
	}
	t := h.exitTrack[sessionID]
	if t == nil {
		t = newHerdrExitTracker()
		h.exitTrack[sessionID] = t
	}
	return t
}

func (h *herdrSockets) currentEventSeq(sessionID string) uint64 {
	if h == nil || sessionID == "" {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.exitTrack[sessionID]; t != nil {
		return t.eventSeq
	}
	return 0
}

func (h *herdrSockets) setExitScope(sessionID string, ownerID, hostID int64, serverKey, muxSession string) {
	if h == nil || sessionID == "" {
		return
	}
	h.mu.Lock()
	t := h.trackerLocked(sessionID)
	t.scope.ownerID = ownerID
	t.scope.hostID = hostID
	t.scope.serverKey = serverKey
	t.scope.muxSession = muxSession
	h.mu.Unlock()
}

func (t *herdrExitTracker) allocRoundLocked(minRound int64) int64 {
	if minRound > t.roundSeq {
		t.roundSeq = minRound
	}
	t.roundSeq++
	return t.roundSeq
}

func (t *herdrExitTracker) pruneAndCapLocked(nowMs int64) {
	// Prune expired pending events and cap at exitedPendingEventMaxPerSession.
	for k, p := range t.pending {
		if nowMs >= p.expiresAt {
			delete(t.pending, k)
		}
	}
	if len(t.pending) > exitedPendingEventMaxPerSession {
		type pk struct {
			k  string
			at int64
		}
		all := make([]pk, 0, len(t.pending))
		for k, p := range t.pending {
			all = append(all, pk{k: k, at: p.at})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at < all[j].at || (all[i].at == all[j].at && all[i].k < all[j].k) })
		for i := 0; i < len(all)-exitedPendingEventMaxPerSession; i++ {
			delete(t.pending, all[i].k)
		}
	}
	// Prune expired exited records.
	for id, ex := range t.exited {
		if ex.expiresAt > 0 && nowMs >= ex.expiresAt {
			delete(t.exited, id)
			t.markEvictedLocked(id, nowMs)
		}
	}
	// Enforce cap (50): evict oldest seen records first, then oldest unseen.
	if len(t.exited) > exitedAgentMaxPerHost {
		type ek struct {
			id       string
			seen     bool
			exitedAt int64
		}
		all := make([]ek, 0, len(t.exited))
		for id, ex := range t.exited {
			all = append(all, ek{id: id, seen: ex.seen, exitedAt: ex.exitedAt})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].seen != all[j].seen {
				return all[i].seen
			}
			if all[i].exitedAt != all[j].exitedAt {
				return all[i].exitedAt < all[j].exitedAt
			}
			return all[i].id < all[j].id
		})
		for i := 0; i < len(all)-exitedAgentMaxPerHost; i++ {
			if ex := t.exited[all[i].id]; ex != nil {
				t.suppressDeadLocked(ex.serviceBootID, ex.stablePaneID, ex.instanceID)
			}
			delete(t.exited, all[i].id)
			t.markEvictedLocked(all[i].id, nowMs)
		}
	}
}

func (t *herdrExitTracker) effectiveServerKeyLocked(sessionID string) string {
	srvKey := t.scope.serverKey
	if srvKey == "" {
		srvKey = sessionID
	}
	if t.scope.serviceBootID != "" {
		return srvKey + "\x00life:" + t.scope.serviceBootID
	}
	return srvKey
}

func (t *herdrExitTracker) computeInstanceIDLocked(s *Server, sessionID, stable string, procPID, procStart int64, agent, agentSession string) string {
	return exitedAgentInstanceID(
		s, t.scope.ownerID, t.scope.hostID, store.PersistHerdr,
		t.effectiveServerKeyLocked(sessionID), stable, herdrProcIdentityKey(procPID, procStart, agent, agentSession),
	)
}

// computeLiveInstanceIDLocked derives an instance ID for a live herdr agent.
// When /proc PID+start is unavailable (whether AgentSession is present or not),
// a newly live run on stable NEVER reuses an already-exited or evicted ID
// (Review #6: resuming the same Codex session must create a new instance so a
// delayed /seen from Crash 1 can never swallow Crash 2).
func (t *herdrExitTracker) computeLiveInstanceIDLocked(s *Server, sessionID, stable string, procPID, procStart int64, agent, agentSession string, act *herdrActiveInst) string {
	if procPID > 0 && procStart > 0 {
		return t.computeInstanceIDLocked(s, sessionID, stable, procPID, procStart, agent, agentSession)
	}
	normSess := normalizeSessionID(agentSession)
	// Keep the active run's ID if it is still the same live PID-less run under
	// the exact same service lifecycle (Review #6, #7b).
	if act != nil && act.agent == agent && act.procPID == 0 && act.instanceID != "" && act.serviceBootID == t.scope.serviceBootID {
		actSess := normalizeSessionID(act.lastAgent.Session)
		if normSess == "" || actSess == "" || actSess == normSess {
			if t.exited[act.instanceID] == nil && t.evicted[act.instanceID] == 0 {
				return act.instanceID
			}
		}
	}
	base := t.computeInstanceIDLocked(s, sessionID, stable, 0, 0, agent, agentSession)
	if t.exited[base] == nil && t.evicted[base] == 0 {
		return base
	}
	if t.runSeq == nil {
		t.runSeq = map[string]uint64{}
	}
	effSrv := t.effectiveServerKeyLocked(sessionID)
	prefix := "agent:" + agent
	if normSess != "" {
		prefix = "sess:" + normSess
	}
	for {
		t.runSeq[stable]++
		cand := exitedAgentInstanceID(
			s, t.scope.ownerID, t.scope.hostID, store.PersistHerdr,
			effSrv, stable, fmt.Sprintf("%s:run:%d", prefix, t.runSeq[stable]),
		)
		if t.exited[cand] == nil && t.evicted[cand] == 0 {
			return cand
		}
	}
}

// findExitedForStableLocked locates the most recent non-returnedToShell exited
// record on stable matching agent (and agentSession when both non-empty).
// This replaces lastClosedInst and guarantees post-restart snapshots reporting
// an already-exited herdr pane reuse its persisted instance ID (N11).
func (t *herdrExitTracker) findExitedForStableLocked(stable, agent, agentSession string) *herdrExitedInst {
	if stable == "" {
		return nil
	}
	normSess := normalizeSessionID(agentSession)
	var best *herdrExitedInst
	for _, ex := range t.exited {
		if ex == nil || ex.returnedToShell || ex.stablePaneID != stable {
			continue
		}
		if t.scope.serviceBootID != "" && ex.serviceBootID != t.scope.serviceBootID {
			continue
		}
		if agent != "" && ex.agent.Agent != "" && ex.agent.Agent != agent {
			continue
		}
		if normSess != "" {
			exSess := normalizeSessionID(ex.agent.Session)
			if exSess != "" && exSess != normSess {
				continue
			}
		}
		if best == nil || ex.exitedAt > best.exitedAt || (ex.exitedAt == best.exitedAt && ex.seq > best.seq) {
			best = ex
		}
	}
	return best
}

func (t *herdrExitTracker) toStoreRecordLocked(ex *herdrExitedInst) store.ExitedAgent {
	return store.ExitedAgent{
		OwnerID:        t.scope.ownerID,
		HostID:         t.scope.hostID,
		InstanceID:     ex.instanceID,
		Backend:        store.PersistHerdr,
		ServerKey:      t.scope.serverKey,
		ServiceBootID:  ex.serviceBootID,
		MuxSession:     t.scope.muxSession,
		SessionID:      t.scope.muxSession,
		PaneID:         ex.paneID,
		StablePaneID:   ex.stablePaneID,
		ProcPID:        ex.procPID,
		ProcStart:      ex.procStart,
		WorkspaceID:    ex.wsID,
		WorkspaceLabel: ex.wsLabel,
		WorkspaceNum:   ex.wsNum,
		Agent:          ex.agent.Agent,
		Name:           ex.agent.Name,
		Title:          ex.agent.Title,
		ThreadTitle:    ex.agent.ThreadTitle,
		Cwd:            ex.agent.Cwd,
		AgentSession:   ex.agent.Session,
		TerminalID:     ex.terminalID,
		ExitCode:       cloneIntPtr(ex.code),
		ExitSignal:     ex.signal,
		ExitReason:     ex.reason,
		ExitAbnormal:   ex.abnormal,
		FailKind:       ex.failKind,
		Confidence:     ex.confidence,
		Source:         ex.source,
		Seq:            int64(ex.seq),
		Round:          ex.round,
		Seen:           ex.seen,
		SeenAt:         ex.seenAt,
		ExitedAt:       ex.exitedAt,
		ExpiresAt:      ex.expiresAt,
	}
}

func (t *herdrExitTracker) mergeExitLocked(
	instanceID, stablePaneID string, procPID, procStart int64, paneID, termID string,
	wsID, wsLabel string, wsNum int,
	ag *herdrAgent,
	code *int, signal, reason string,
	abnormal bool, failKind string, conf int, source string,
	seq uint64, minRound int64, nowMs int64, returnedToShell bool,
) (*herdrExitedInst, bool) {
	ex := t.exited[instanceID]
	changed := false
	if ex == nil {
		rnd := t.allocRoundLocked(minRound)
		seen := !abnormal
		var seenAt, expiresAt int64
		if abnormal {
			if failKind == "" {
				failKind = "exit_unknown"
			}
			expiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
		} else {
			failKind = ""
			seenAt = nowMs
			expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
		}
		var agCopy herdrAgent
		if ag != nil {
			agCopy = *ag
		}
		ex = &herdrExitedInst{
			instanceID:      instanceID,
			stablePaneID:    stablePaneID,
			procPID:         procPID,
			procStart:       procStart,
			paneID:          paneID,
			terminalID:      termID,
			wsID:            wsID,
			wsLabel:         wsLabel,
			wsNum:           wsNum,
			agent:           agCopy,
			code:            cloneIntPtr(code),
			signal:          strings.TrimSpace(signal),
			reason:          strings.TrimSpace(reason),
			abnormal:        abnormal,
			failKind:        failKind,
			confidence:      conf,
			source:          source,
			seq:             seq,
			lifecycleID:     t.lifecycleID,
			serviceBootID:   t.scope.serviceBootID,
			round:           rnd,
			seen:            seen,
			seenAt:          seenAt,
			exitedAt:        nowMs,
			expiresAt:       expiresAt,
			returnedToShell: returnedToShell,
		}
		t.exited[instanceID] = ex
		changed = true
	} else {
		if procPID > 0 && ex.procPID == 0 {
			ex.procPID = procPID
			ex.procStart = procStart
			changed = true
		}
		if ag != nil && ex.agent.Agent == "" && ag.Agent != "" {
			ex.agent = *ag
			changed = true
		}
		if wsID != "" && ex.wsID == "" {
			ex.wsID, ex.wsLabel, ex.wsNum = wsID, wsLabel, wsNum
			changed = true
		}
		if returnedToShell && !ex.returnedToShell {
			ex.returnedToShell = true
		}
		replace := false
		if conf > ex.confidence {
			replace = true
		} else if conf == ex.confidence {
			if seq > 0 && ex.seq > 0 && seq < ex.seq {
				replace = false
			} else if ex.confidence == exitConfExplicit {
				sig := strings.TrimSpace(signal)
				if ex.signal == "" && sig != "" && sig != "0" {
					ex.signal = sig
					ex.abnormal = true
					ex.failKind = "exit_signal:" + sig
					changed = true
				}
				if ex.code == nil && code != nil {
					ex.code = cloneIntPtr(code)
					changed = true
				}
			} else if abnormal && !ex.abnormal {
				replace = true
			}
		}
		if replace {
			wasAbnormal := ex.abnormal
			ex.code = cloneIntPtr(code)
			ex.signal = strings.TrimSpace(signal)
			ex.reason = strings.TrimSpace(reason)
			ex.abnormal = abnormal
			ex.failKind = failKind
			ex.confidence = conf
			ex.source = source
			if seq > ex.seq {
				ex.seq = seq
			}
			if ex.abnormal {
				if ex.failKind == "" {
					ex.failKind = "exit_unknown"
				}
				if !wasAbnormal {
					ex.round = t.allocRoundLocked(max(ex.round, minRound))
					ex.seen = false
					ex.seenAt = 0
					ex.expiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
				}
			} else {
				ex.failKind = ""
				ex.seen = true
				ex.seenAt = nowMs
				ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
			}
			changed = true
		}
	}
	t.pruneAndCapLocked(nowMs)
	return ex, changed
}

// recordPaneMove updates stable pane identity mappings when herdr moves a pane
// between workspaces/tabs/slots so the move is never mistaken for an exit.
func (h *herdrSockets) recordPaneMove(sessionID, oldPaneID, newPaneID, termID string) {
	if h == nil || sessionID == "" || oldPaneID == "" || newPaneID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.trackerLocked(sessionID)
	t.eventSeq++
	stable := ""
	if termID != "" {
		stable = "term:" + termID
	} else if s, ok := t.paneToStable[oldPaneID]; ok {
		stable = s
	} else {
		stable = "pane:" + oldPaneID
	}
	delete(t.paneToStable, oldPaneID)
	t.paneToStable[newPaneID] = stable
	if act := t.active[stable]; act != nil {
		act.paneID = newPaneID
		act.lastAgent.PaneID = newPaneID
		if termID != "" {
			act.terminalID = termID
			act.lastAgent.TerminalID = termID
		}
	}
}

func (h *herdrSockets) notePaneClosedEvent(sessionID, paneID, termID string) {
	if h == nil || sessionID == "" || paneID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.trackerLocked(sessionID)
	t.eventSeq++
	if termID != "" {
		delete(t.returnedToShell, "term:"+termID)
	}
	if stable, ok := t.paneToStable[paneID]; ok {
		delete(t.returnedToShell, stable)
		delete(t.paneToStable, paneID)
	}
}

func (h *herdrSockets) recordExitEvent(s *Server, sessionID, paneID, termID string, code *int, signal, reason string) {
	if h == nil || sessionID == "" || paneID == "" {
		return
	}
	nowMs := exitedNow().UnixMilli()
	// Read seenRounds BEFORE acquiring h.mu to preserve lock order
	// (seenRounds.mu -> herdrSockets.mu, never the reverse).
	var minRound int64
	if rs := h.roundsOf(sessionID); rs != nil {
		if cur, ok := rs.current(paneID); ok && cur.n > minRound {
			minRound = cur.n
		}
	}

	h.mu.Lock()
	t := h.trackerLocked(sessionID)
	t.eventSeq++
	seq := t.eventSeq

	stable := ""
	if termID != "" {
		stable = "term:" + termID
	} else if mapped, ok := t.paneToStable[paneID]; ok {
		stable = mapped
	}

	var toPersist *store.ExitedAgent
	if stable != "" {
		if act := t.active[stable]; act != nil {
			wasActive := act.status == herdr.StatusWorking || act.status == herdr.StatusBlocked
			abnormal, failKind, conf := classifyAgentExitDetailed(code, signal, reason, wasActive)
			if act.round > minRound {
				minRound = act.round
			}
			agCopy := act.lastAgent
			ex, changed := t.mergeExitLocked(
				act.instanceID, stable, act.procPID, act.procStart, paneID, act.terminalID,
				act.wsID, act.wsLabel, act.wsNum, &agCopy,
				code, signal, reason, abnormal, failKind, conf, "herdr:event",
				seq, minRound, nowMs, false,
			)
			delete(t.active, stable)
			delete(t.returnedToShell, stable)
			if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
				rec := t.toStoreRecordLocked(ex)
				toPersist = &rec
			}
		} else if t.returnedToShell[stable] {
			// The agent already exited back to a live shell in this pane; a later
			// shell exit code (e.g. `exit 7`) belongs to the shell, NOT the agent.
			delete(t.returnedToShell, stable)
		} else if existing := t.findExitedForStableLocked(stable, "", ""); existing != nil {
			wasActive := existing.abnormal && existing.confidence < exitConfExplicit
			abnormal, failKind, conf := classifyAgentExitDetailed(code, signal, reason, wasActive)
			ex, changed := t.mergeExitLocked(
				existing.instanceID, stable, existing.procPID, existing.procStart, paneID, existing.terminalID,
				existing.wsID, existing.wsLabel, existing.wsNum, nil,
				code, signal, reason, abnormal, failKind, conf, "herdr:event",
				seq, minRound, nowMs, false,
			)
			if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
				rec := t.toStoreRecordLocked(ex)
				toPersist = &rec
			}
		} else {
			key := stable
			t.pending[key] = &herdrPendingExit{
				paneID:     paneID,
				terminalID: termID,
				code:       cloneIntPtr(code),
				signal:     strings.TrimSpace(signal),
				reason:     strings.TrimSpace(reason),
				seq:        seq,
				at:         nowMs,
				expiresAt:  nowMs + exitedPendingEventTTL.Milliseconds(),
			}
			t.pruneAndCapLocked(nowMs)
		}
	} else {
		// Pane has not been observed in any snapshot yet: keep in bounded pending map.
		key := "pane:" + paneID
		t.pending[key] = &herdrPendingExit{
			paneID:     paneID,
			terminalID: termID,
			code:       cloneIntPtr(code),
			signal:     strings.TrimSpace(signal),
			reason:     strings.TrimSpace(reason),
			seq:        seq,
			at:         nowMs,
			expiresAt:  nowMs + exitedPendingEventTTL.Milliseconds(),
		}
		t.pruneAndCapLocked(nowMs)
	}
	h.mu.Unlock()

	if toPersist != nil && s != nil {
		s.exitedAgents.recordExit(context.Background(), *toPersist)
	}
}

func (h *herdrSockets) liveInstanceID(sessionID, paneID string) string {
	if h == nil || sessionID == "" || paneID == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.exitTrack[sessionID]
	if t == nil {
		return ""
	}
	if stable, ok := t.paneToStable[paneID]; ok {
		if act := t.active[stable]; act != nil {
			return act.instanceID
		}
	}
	return ""
}

// markExitSeen marks a retained exited record as viewed ONLY when instanceID
// (if provided) and round match strictly (and session matches when non-empty).
func (h *herdrSockets) markExitSeen(s *Server, ctx context.Context, sessionID, paneID, instanceID string, round int64, session string) (matchedExit bool, marked bool, matchedInstID string, err error) {
	if h == nil || sessionID == "" || round <= 0 {
		return false, false, "", nil
	}
	nowMs := exitedNow().UnixMilli()
	var again func()
	var ownerID, hostID int64
	var targetInstID string
	var targetRound int64
	var targetSession string

	h.mu.Lock()
	t := h.exitTrack[sessionID]
	if t == nil {
		h.mu.Unlock()
		return false, false, "", nil
	}
	t.pruneAndCapLocked(nowMs)
	var ex *herdrExitedInst
	if instanceID != "" {
		ex = t.exited[instanceID]
	} else if paneID != "" {
		// Match an exited record on this pane ONLY if its round matches (or no live agent owns paneID).
		for _, cand := range t.exited {
			if cand.paneID != paneID {
				continue
			}
			if cand.round == round {
				ex = cand
				break
			}
		}
		if ex == nil {
			// Check if pane has no live agent and has an exited record with a different round:
			// return matchedExit=true, marked=false so stale round cannot fall through.
			hasLive := false
			if st, ok := t.paneToStable[paneID]; ok && t.active[st] != nil {
				hasLive = true
			}
			if !hasLive {
				for _, cand := range t.exited {
					if cand.paneID == paneID {
						h.mu.Unlock()
						return true, false, cand.instanceID, nil
					}
				}
			}
		}
	}
	if ex == nil {
		h.mu.Unlock()
		return false, false, "", nil
	}
	if ex.seen || ex.round != round {
		id := ex.instanceID
		h.mu.Unlock()
		return true, false, id, nil
	}
	if session != "" && ex.agent.Session != "" && ex.agent.Session != session {
		id := ex.instanceID
		h.mu.Unlock()
		return true, false, id, nil
	}
	ex.seen = true
	ex.seenAt = nowMs
	ex.expiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
	ownerID, hostID = t.scope.ownerID, t.scope.hostID
	targetInstID = ex.instanceID
	targetRound = ex.round
	targetSession = ex.agent.Session
	again = h.server[sessionID].again
	h.mu.Unlock()

	if s != nil && ownerID > 0 && hostID > 0 {
		if _, _, serr := s.exitedAgents.markSeen(ctx, ownerID, hostID, targetInstID, targetRound, targetSession); serr != nil {
			return true, false, targetInstID, serr
		}
	}
	if again != nil {
		again()
	}
	return true, true, targetInstID, nil
}

// markExitUnread marks a retained exited record as unread and advances its round
// monotonically so delayed /seen requests for the prior round cannot undo it.
func (h *herdrSockets) markExitUnread(s *Server, ctx context.Context, sessionID, paneID, instanceID string, expectedRound int64, session string) (matchedExit bool, marked bool, err error) {
	if h == nil || sessionID == "" {
		return false, false, nil
	}
	nowMs := exitedNow().UnixMilli()
	var again func()
	var ownerID, hostID int64
	var targetInstID string
	var targetSession string
	var prevRound int64

	h.mu.Lock()
	t := h.exitTrack[sessionID]
	if t == nil {
		h.mu.Unlock()
		return false, false, nil
	}
	t.pruneAndCapLocked(nowMs)
	var ex *herdrExitedInst
	if instanceID != "" {
		ex = t.exited[instanceID]
	} else if paneID != "" {
		hasLive := false
		if st, ok := t.paneToStable[paneID]; ok && t.active[st] != nil {
			hasLive = true
		}
		if !hasLive {
			for _, cand := range t.exited {
				if cand.paneID != paneID {
					continue
				}
				if ex == nil || cand.exitedAt > ex.exitedAt {
					ex = cand
				}
			}
		}
	}
	if ex == nil {
		h.mu.Unlock()
		return false, false, nil
	}
	if expectedRound > 0 && ex.round != expectedRound {
		h.mu.Unlock()
		return true, false, nil
	}
	if session != "" && ex.agent.Session != "" && ex.agent.Session != session {
		h.mu.Unlock()
		return true, false, nil
	}
	prevRound = ex.round
	ownerID, hostID = t.scope.ownerID, t.scope.hostID
	targetInstID = ex.instanceID
	targetSession = ex.agent.Session
	again = h.server[sessionID].again
	h.mu.Unlock()

	var updatedRound int64
	var updatedExpires int64
	if s != nil && ownerID > 0 && hostID > 0 {
		ok, rec, uerr := s.exitedAgents.markUnread(ctx, ownerID, hostID, targetInstID, prevRound, targetSession)
		if uerr != nil {
			return true, false, uerr
		}
		if !ok || rec == nil {
			return true, false, nil
		}
		updatedRound = rec.Round
		updatedExpires = rec.ExpiresAt
	}

	h.mu.Lock()
	t = h.exitTrack[sessionID]
	if t != nil {
		if ex := t.exited[targetInstID]; ex != nil && ex.round == prevRound {
			if updatedRound > 0 {
				ex.round = updatedRound
				if updatedRound > t.roundSeq {
					t.roundSeq = updatedRound
				}
			} else {
				ex.round = t.allocRoundLocked(ex.round)
			}
			ex.seen = false
			ex.seenAt = 0
			if updatedExpires > 0 {
				ex.expiresAt = updatedExpires
			} else {
				ex.expiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
			}
		} else {
			h.mu.Unlock()
			return true, false, nil
		}
	}
	h.mu.Unlock()

	if again != nil {
		again()
	}
	return true, true, nil
}

func (h *herdrSockets) syncExitedSeenState(ownerID, hostID int64, instanceID string, seen bool, round, expiresAt int64) {
	if h == nil || instanceID == "" {
		return
	}
	var agains []func()
	h.mu.Lock()
	for sid, t := range h.exitTrack {
		if ownerID > 0 && t.scope.ownerID != ownerID {
			continue
		}
		if hostID > 0 && t.scope.hostID != hostID {
			continue
		}
		if ex := t.exited[instanceID]; ex != nil {
			// Enforce strict monotonic round order (#6): ignore stale lower-round
			// updates and within the same round never revert seen=true back to false.
			if round > 0 && round < ex.round {
				continue
			}
			if round > 0 && round == ex.round && !seen && ex.seen {
				continue
			}
			ex.seen = seen
			if round > 0 {
				ex.round = round
				if round > t.roundSeq {
					t.roundSeq = round
				}
			}
			if expiresAt > 0 {
				ex.expiresAt = expiresAt
			}
			if fn := h.server[sid].again; fn != nil {
				agains = append(agains, fn)
			}
		}
	}
	h.mu.Unlock()
	for _, fn := range agains {
		fn()
	}
}

func (h *herdrSockets) evictExitedInstances(ownerID, hostID int64, evicted []string) {
	if h == nil || len(evicted) == 0 {
		return
	}
	nowMs := exitedNow().UnixMilli()
	var agains []func()
	h.mu.Lock()
	for sid, t := range h.exitTrack {
		if ownerID > 0 && t.scope.ownerID != ownerID {
			continue
		}
		if hostID > 0 && t.scope.hostID != hostID {
			continue
		}
		removed := false
		for _, id := range evicted {
			t.markEvictedLocked(id, nowMs)
			if ex, ok := t.exited[id]; ok {
				if ex != nil {
					t.suppressDeadLocked(ex.serviceBootID, ex.stablePaneID, ex.instanceID)
				}
				delete(t.exited, id)
				removed = true
			}
		}
		if removed {
			if fn := h.server[sid].again; fn != nil {
				agains = append(agains, fn)
			}
		}
	}
	h.mu.Unlock()
	for _, fn := range agains {
		fn()
	}
}

// applyExitSeen refreshes retained exited rows on a cloned summary before
// republishing (e.g. when again() replays the cached summary right after /seen,
// /unread, or central cap eviction). Strips any exited rows no longer retained
// by the tracker or central manager (#21).
func (h *herdrSockets) applyExitSeen(s *Server, sessionID string, sum *herdrSummary) {
	if h == nil || sum == nil || sessionID == "" {
		return
	}
	nowMs := exitedNow().UnixMilli()
	h.mu.Lock()
	t := h.exitTrack[sessionID]
	if t == nil {
		h.mu.Unlock()
		return
	}
	t.pruneAndCapLocked(nowMs)
	ownerID, hostID := t.scope.ownerID, t.scope.hostID
	byInst := make(map[string]herdrExitedInst, len(t.exited))
	for k, v := range t.exited {
		byInst[k] = *v
	}
	h.mu.Unlock()

	var centralKept map[string]bool
	if s != nil && ownerID > 0 && hostID > 0 {
		centralKept = s.exitedAgents.keptIDsForHost(ownerID, hostID)
	}

	for i := range sum.Workspaces {
		ws := &sum.Workspaces[i]
		kept := ws.Agents[:0]
		ws.Status = herdr.StatusUnknown
		for _, a := range ws.Agents {
			if a.Exited && a.InstanceID != "" {
				if centralKept != nil && !centralKept[a.InstanceID] {
					continue
				}
				ex, ok := byInst[a.InstanceID]
				if !ok {
					continue
				}
				if ex.expiresAt > 0 && nowMs >= ex.expiresAt {
					continue
				}
				a.Round = ex.round
				a.ExitCode = cloneIntPtr(ex.code)
				a.ExitSignal = ex.signal
				a.ExitAbnormal = ex.abnormal
				if ex.seen {
					a.Status = herdr.StatusIdle
				} else {
					a.Status = herdr.StatusDone
				}
				if ex.abnormal {
					if ex.failKind != "" {
						a.Failed = ex.failKind
					} else {
						a.Failed = "exit_unknown"
					}
				} else {
					a.Failed = ""
				}
			}
			ws.Status = higherAgentStatus(ws.Status, a.Status)
			kept = append(kept, a)
		}
		ws.Agents = kept
	}
}

func (h *herdrSockets) decorateExits(sessionID string, sum *herdrSummary) {
	h.decorateExitsWithServer(nil, sessionID, sum)
}

func (h *herdrSockets) decorateExitsWithServer(s *Server, sessionID string, sum *herdrSummary) {
	if h == nil || sum == nil || sessionID == "" {
		return
	}
	nowMs := exitedNow().UnixMilli()

	// Lazy-load persisted exited records for this herdr scope once after restart,
	// and collect peer session IDs watching the same herdr server so /proc PID
	// observations are shared across multiple watchers (R3-5).
	var loadScope *herdrExitScope
	var peerSessions []string
	h.mu.Lock()
	t := h.trackerLocked(sessionID)
	curOwner, curHost, curSrv := t.scope.ownerID, t.scope.hostID, t.scope.serverKey
	if curSrv == "" {
		curSrv = h.server[sessionID].key
	}
	var peerTrackers []*herdrExitTracker
	if curSrv != "" {
		for sid, other := range h.exitTrack {
			if sid == sessionID || other == nil {
				continue
			}
			otherSrv := other.scope.serverKey
			if otherSrv == "" {
				otherSrv = h.server[sid].key
			}
			if otherSrv == curSrv && (curOwner == 0 || other.scope.ownerID == curOwner) && (curHost == 0 || other.scope.hostID == curHost) {
				peerSessions = append(peerSessions, sid)
				peerTrackers = append(peerTrackers, other)
			}
		}
		sort.Strings(peerSessions)
	}
	// Review #7b/#7c: Reconcile herdr service lifecycle consistently across peer
	// watchers on the same server (preferring explicit ServerID/StartedAt over
	// host bootID) and reset active/pending state whenever lifecycle changes!
	prevLife := t.scope.serviceBootID
	nextLife := prevLife
	if sum.serverLifecycle != "" {
		nextLife = sum.serverLifecycle
	} else {
		// Check peer trackers for an explicit lifecycle first, then any host bootID.
		for _, pt := range peerTrackers {
			if pt.scope.serviceBootID != "" && !strings.HasPrefix(pt.scope.serviceBootID, "host:") {
				nextLife = pt.scope.serviceBootID
				break
			}
		}
		if nextLife == "" {
			if h.bootID != nil && h.bootID[sessionID] != "" {
				nextLife = "host:" + h.bootID[sessionID]
			} else {
				for _, psid := range peerSessions {
					if h.bootID != nil && h.bootID[psid] != "" {
						nextLife = "host:" + h.bootID[psid]
						break
					}
				}
			}
			if nextLife == "" {
				for _, pt := range peerTrackers {
					if pt.scope.serviceBootID != "" {
						nextLife = pt.scope.serviceBootID
						break
					}
				}
			}
		}
	}
	if nextLife != "" && nextLife != prevLife {
		t.scope.serviceBootID = nextLife
		if prevLife != "" {
			// Service lifecycle changed on this watcher (e.g. ServerID svc-1 -> svc-2):
			// clear active/returned/pending maps from the old service lifecycle (Review #7b).
			t.active = map[string]*herdrActiveInst{}
			t.paneToStable = map[string]string{}
			t.returnedToShell = map[string]bool{}
			t.pending = map[string]*herdrPendingExit{}
		}
		// Share learned lifecycle with peer watchers lacking a stronger lifecycle (Review #7c).
		for _, pt := range peerTrackers {
			if pt.scope.serviceBootID == "" ||
				(strings.HasPrefix(pt.scope.serviceBootID, "host:") && !strings.HasPrefix(nextLife, "host:")) {
				pt.scope.serviceBootID = nextLife
			}
		}
	}
	if s != nil && !t.scope.persistedLoaded && t.scope.ownerID > 0 && t.scope.hostID > 0 {
		sc := t.scope
		loadScope = &sc
	}
	h.mu.Unlock()

	if loadScope != nil && s != nil {
		persisted, loaded := s.exitedAgents.listForScope(context.Background(), loadScope.ownerID, loadScope.hostID, store.PersistHerdr, loadScope.serverKey, loadScope.muxSession)
		h.mu.Lock()
		t = h.trackerLocked(sessionID)
		if !t.scope.persistedLoaded && loaded {
			t.scope.persistedLoaded = true
			for _, rec := range persisted {
				if _, exists := t.exited[rec.InstanceID]; exists {
					continue
				}
				if rec.Round > t.roundSeq {
					t.roundSeq = rec.Round
				}
				if uint64(rec.Seq) > t.eventSeq {
					t.eventSeq = uint64(rec.Seq)
				}
				ag := exitedRecordToHerdrAgent(rec)
				t.exited[rec.InstanceID] = &herdrExitedInst{
					instanceID:    rec.InstanceID,
					stablePaneID:  rec.StablePaneID,
					procPID:       rec.ProcPID,
					procStart:     rec.ProcStart,
					paneID:        rec.PaneID,
					terminalID:    rec.TerminalID,
					wsID:          rec.WorkspaceID,
					wsLabel:       rec.WorkspaceLabel,
					wsNum:         rec.WorkspaceNum,
					agent:         ag,
					code:          cloneIntPtr(rec.ExitCode),
					signal:        rec.ExitSignal,
					reason:        rec.ExitReason,
					abnormal:      rec.ExitAbnormal,
					failKind:      rec.FailKind,
					confidence:    rec.Confidence,
					source:        rec.Source,
					seq:           uint64(rec.Seq),
					lifecycleID:   0, // prior gateway lifecycle: never compare against current watcher's eventSeq (R3-4)
					serviceBootID: rec.ServiceBootID,
					round:         rec.Round,
					seen:          rec.Seen,
					seenAt:        rec.SeenAt,
					exitedAt:      rec.ExitedAt,
					expiresAt:     rec.ExpiresAt,
				}
			}
		}
		h.mu.Unlock()
	}

	// Snapshot seenRounds and located /proc PIDs BEFORE acquiring h.mu to preserve
	// strict lock order (seenRounds.mu / peers.mu -> herdrSockets.mu).
	roundSnap := h.roundsOf(sessionID).snapshotAll()
	var paneProcs map[string]herdrPaneProcInfo
	if s != nil {
		paneProcs = s.peers.herdrPaneProcs(sessionID)
		for _, psid := range peerSessions {
			peerMap := s.peers.herdrPaneProcs(psid)
			if len(peerMap) == 0 {
				continue
			}
			if paneProcs == nil {
				paneProcs = map[string]herdrPaneProcInfo{}
			}
			for paneID, pi := range peerMap {
				if cur, exists := paneProcs[paneID]; !exists || cur.pid <= 0 || cur.start <= 0 {
					if pi.pid > 0 && pi.start > 0 {
						paneProcs[paneID] = pi
					}
				}
			}
		}
	}
	lookupProc := func(paneID, termID string) (int64, int64) {
		if paneProcs == nil {
			return 0, 0
		}
		pi, ok := paneProcs[paneID]
		if !ok || pi.pid <= 0 || pi.start <= 0 {
			return 0, 0
		}
		if termID != "" && pi.termID != "" && sanitizeTermID(termID) != sanitizeTermID(pi.termID) {
			return 0, 0
		}
		return pi.pid, pi.start
	}

	var toPersist []store.ExitedAgent
	var scopeOwner, scopeHost int64
	h.mu.Lock()
	t = h.trackerLocked(sessionID)
	scopeOwner, scopeHost = t.scope.ownerID, t.scope.hostID
	snapEvSeq := sum.snapEventSeq
	hasSnapEvSeq := sum.hasSnapEventSeq

	// Identify panes that are still alive in this snapshot as plain shells (no agent).
	shellStable := map[string]bool{}
	for paneID, termID := range sum.shellPanes {
		if termID != "" {
			shellStable["term:"+termID] = true
		}
		if mapped, ok := t.paneToStable[paneID]; ok {
			shellStable[mapped] = true
		}
		shellStable["pane:"+paneID] = true
	}

	liveStable := map[string]bool{}
	renderedInst := map[string]bool{}
	paneMinRound := func(paneID string, fallback int64) int64 {
		r := fallback
		if n, ok := roundSnap[paneID]; ok && n > r {
			r = n
		}
		return r
	}

	// Snapshot central evicted tombstones outside h.mu (R3-7).
	for i := range sum.Workspaces {
		ws := &sum.Workspaces[i]
		ws.Status = herdr.StatusUnknown
		keptAgents := ws.Agents[:0]
		for j := range ws.Agents {
			a := ws.Agents[j]
			// Preserve moved pane identity even when herdr does not report terminal_id.
			var stable string
			if tid := sanitizeTermID(a.TerminalID); tid != "" {
				stable = "term:" + tid
			} else if mapped, ok := t.paneToStable[a.PaneID]; ok && mapped != "" {
				stable = mapped
			} else {
				stable = "pane:" + a.PaneID
			}

			// Check for an early pending exit event matching this pane/terminal.
			var pend *herdrPendingExit
			if p, ok := t.pending[stable]; ok {
				pend = p
				delete(t.pending, stable)
			} else if p, ok := t.pending["pane:"+a.PaneID]; ok {
				if p.terminalID == "" || a.TerminalID == "" || p.terminalID == sanitizeTermID(a.TerminalID) {
					pend = p
					delete(t.pending, "pane:"+a.PaneID)
				}
			}

			// Stale snapshot guard: if this snapshot started BEFORE an exit event
			// in the SAME watcher lifecycle (ex.lifecycleID == t.lifecycleID) for
			// the exact same stable pane and NOT a demonstrably distinct live
			// process/session/agent, do NOT treat this stale live agent as newly started (R3-4).
			if !a.Exited && hasSnapEvSeq {
				livePID, liveStart := lookupProc(a.PaneID, a.TerminalID)
				liveSess := normalizeSessionID(a.Session)
				var newerExit *herdrExitedInst
				for _, ex := range t.exited {
					if ex == nil || ex.returnedToShell || ex.stablePaneID != stable {
						continue
					}
					if ex.lifecycleID == 0 || ex.lifecycleID != t.lifecycleID || snapEvSeq >= ex.seq {
						continue
					}
					if livePID > 0 && ex.procPID > 0 && (livePID != ex.procPID || liveStart != ex.procStart) {
						continue
					}
					if liveSess != "" {
						if exSess := normalizeSessionID(ex.agent.Session); exSess != "" && exSess != liveSess {
							continue
						}
					}
					if a.Agent != "" && ex.agent.Agent != "" && a.Agent != ex.agent.Agent {
						continue
					}
					if newerExit == nil || ex.seq > newerExit.seq {
						newerExit = ex
					}
				}
				if newerExit != nil {
					a.InstanceID = newerExit.instanceID
					a.Exited = true
					a.ExitCode = cloneIntPtr(newerExit.code)
					a.ExitSignal = newerExit.signal
					a.ExitAbnormal = newerExit.abnormal
					a.Round = newerExit.round
					if newerExit.exitedAt > 0 {
						a.Since = newerExit.exitedAt
					}
					if newerExit.seen {
						a.Status = herdr.StatusIdle
					} else {
						a.Status = herdr.StatusDone
					}
					if newerExit.abnormal {
						a.Failed = newerExit.failKind
					} else {
						a.Failed = ""
					}
					renderedInst[newerExit.instanceID] = true
					ws.Status = higherAgentStatus(ws.Status, a.Status)
					keptAgents = append(keptAgents, a)
					continue
				}
			}

			if pend != nil && !a.Exited && (!hasSnapEvSeq || snapEvSeq < pend.seq) {
				// Early exit event arrived for this pane before we had a snapshot of it.
				wasActive := a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked
				abnormal, failKind, conf := classifyAgentExitDetailed(pend.code, pend.signal, pend.reason, wasActive)
				procPID, procStart := lookupProc(a.PaneID, a.TerminalID)
				instID := t.computeInstanceIDLocked(s, sessionID, stable, procPID, procStart, a.Agent, a.Session)
				if t.evicted[instID] > 0 {
					continue
				}
				ex, changed := t.mergeExitLocked(
					instID, stable, procPID, procStart, a.PaneID, sanitizeTermID(a.TerminalID),
					ws.ID, ws.Label, ws.Number, &a,
					pend.code, pend.signal, pend.reason, abnormal, failKind, conf, "herdr:event",
					pend.seq, paneMinRound(a.PaneID, 0), nowMs, false,
				)
				if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
					toPersist = append(toPersist, t.toStoreRecordLocked(ex))
				}
				a.InstanceID = ex.instanceID
				a.Exited = true
				a.ExitCode = cloneIntPtr(ex.code)
				a.ExitSignal = ex.signal
				a.ExitAbnormal = ex.abnormal
				a.Round = ex.round
				a.Since = ex.exitedAt
				if ex.seen {
					a.Status = herdr.StatusIdle
				} else {
					a.Status = herdr.StatusDone
				}
				if ex.abnormal {
					a.Failed = ex.failKind
				} else {
					a.Failed = ""
				}
				renderedInst[ex.instanceID] = true
				ws.Status = higherAgentStatus(ws.Status, a.Status)
				keptAgents = append(keptAgents, a)
				continue
			}

			if a.Exited {
				// Review #8: If a PID-based exited record on this (serviceBootID, stable)
				// was already evicted and no new live process ran on stable since, suppress
				// PID-less dead-pane snapshots from recreating it under a fallback ID!
				if t.active[stable] == nil && t.isDeadSuppressedLocked(t.scope.serviceBootID, stable) {
					continue
				}
				// Snapshot explicitly marks this pane/agent as exited.
				var instID string
				var procPID, procStart int64
				var minRound int64
				wasActive := false
				if act := t.active[stable]; act != nil {
					instID = act.instanceID
					procPID, procStart = act.procPID, act.procStart
					minRound = paneMinRound(a.PaneID, act.round)
					wasActive = act.status == herdr.StatusWorking || act.status == herdr.StatusBlocked
					delete(t.active, stable)
				} else if prevEx := t.findExitedForStableLocked(stable, a.Agent, a.Session); prevEx != nil {
					// Reuse persisted exited instance ID across gateway restarts (N11).
					instID = prevEx.instanceID
					procPID, procStart = prevEx.procPID, prevEx.procStart
					minRound = paneMinRound(a.PaneID, prevEx.round)
				}
				if instID == "" {
					instID = t.computeInstanceIDLocked(s, sessionID, stable, 0, 0, a.Agent, a.Session)
					minRound = paneMinRound(a.PaneID, 0)
				}
				// Never recreate an already-evicted or expired exit record from
				// repeated herdr snapshots reporting the same dead pane (R3-7).
				if t.evicted[instID] > 0 {
					continue
				}
				// Merge any early pending exit event with the snapshot's own exit metadata
				// so an explicit exit_code/signal/reason from an early event is never lost
				// when the first snapshot arrives with bare Exited=true.
				effCode := cloneIntPtr(a.ExitCode)
				effSignal := strings.TrimSpace(a.ExitSignal)
				effReason := strings.TrimSpace(a.ExitReason)
				effSource := "herdr:snapshot"
				t.eventSeq++
				effSeq := t.eventSeq
				if pend != nil {
					if effCode == nil && pend.code != nil {
						effCode = cloneIntPtr(pend.code)
						effSource = "herdr:event"
					}
					if effSignal == "" && pend.signal != "" {
						effSignal = pend.signal
						effSource = "herdr:event"
					}
					if effReason == "" && pend.reason != "" {
						effReason = pend.reason
						effSource = "herdr:event"
					}
					if pend.seq > effSeq {
						effSeq = pend.seq
					}
				}
				abnormal, failKind, conf := classifyAgentExitDetailed(effCode, effSignal, effReason, wasActive)
				ex, changed := t.mergeExitLocked(
					instID, stable, procPID, procStart, a.PaneID, sanitizeTermID(a.TerminalID),
					ws.ID, ws.Label, ws.Number, &a,
					effCode, effSignal, effReason, abnormal, failKind, conf, effSource,
					effSeq, minRound, nowMs, false,
				)
				delete(t.returnedToShell, stable)
				if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
					toPersist = append(toPersist, t.toStoreRecordLocked(ex))
				}
				a.InstanceID = ex.instanceID
				a.Exited = true
				a.ExitCode = cloneIntPtr(ex.code)
				a.ExitSignal = ex.signal
				a.ExitAbnormal = ex.abnormal
				a.Round = ex.round
				if ex.exitedAt > 0 && a.Since == 0 {
					a.Since = ex.exitedAt
				}
				if ex.seen {
					a.Status = herdr.StatusIdle
				} else {
					a.Status = herdr.StatusDone
				}
				if ex.abnormal {
					a.Failed = ex.failKind
				} else {
					a.Failed = ""
				}
				renderedInst[ex.instanceID] = true
				ws.Status = higherAgentStatus(ws.Status, a.Status)
				keptAgents = append(keptAgents, a)
				continue
			}

			// Truly live, non-exited agent: deterministic identity derived from
			// (owner, host, backend, server+lifecycle, stablePane, process/session/agent).
			liveStable[stable] = true
			delete(t.returnedToShell, stable)
			t.clearDeadSuppressedLocked(t.scope.serviceBootID, stable)
			procPID, procStart := lookupProc(a.PaneID, a.TerminalID)
			act := t.active[stable]
			nextInstID := t.computeLiveInstanceIDLocked(s, sessionID, stable, procPID, procStart, a.Agent, a.Session, act)
			sameProcess := false
			if act != nil {
				switch {
				case act.agent != "" && a.Agent != "" && act.agent != a.Agent:
					sameProcess = false
				case act.procPID > 0 && procPID > 0:
					sameProcess = act.procPID == procPID && act.procStart == procStart
				case act.procPID == 0 && procPID > 0:
					// Late /proc discovery for the already-running agent: refine in place.
					sameProcess = true
				case act.procPID > 0 && procPID == 0:
					// Temporary /proc cache miss while still live: keep existing identity.
					sameProcess = true
					procPID, procStart = act.procPID, act.procStart
					nextInstID = act.instanceID
				default:
					// Neither side has /proc PID: distinguish new runs by AgentSession when both present.
					oldSess := normalizeSessionID(act.lastAgent.Session)
					newSess := normalizeSessionID(a.Session)
					if oldSess != "" && newSess != "" && oldSess != newSess {
						sameProcess = false
					} else {
						sameProcess = true
						if newSess == "" && oldSess != "" {
							nextInstID = act.instanceID
						}
					}
				}
			}
			if act == nil || !sameProcess {
				// A different agent/process took over the same terminal directly: finalize the previous one.
				if act != nil {
					wasActive := act.status == herdr.StatusWorking || act.status == herdr.StatusBlocked
					abnormal, failKind, conf := classifyAgentExitDetailed(nil, "", "", wasActive)
					agCopy := act.lastAgent
					ex, changed := t.mergeExitLocked(
						act.instanceID, stable, act.procPID, act.procStart, act.paneID, act.terminalID,
						act.wsID, act.wsLabel, act.wsNum, &agCopy,
						nil, "", "", abnormal, failKind, conf, "herdr:inferred",
						t.eventSeq, paneMinRound(act.paneID, act.round), nowMs, true,
					)
					if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
						toPersist = append(toPersist, t.toStoreRecordLocked(ex))
					}
					// Recompute nextInstID now that act.instanceID is in t.exited (in case no PID/session).
					nextInstID = t.computeLiveInstanceIDLocked(s, sessionID, stable, procPID, procStart, a.Agent, a.Session, nil)
				}
				act = &herdrActiveInst{
					instanceID:    nextInstID,
					stablePaneID:  stable,
					serviceBootID: t.scope.serviceBootID,
					procPID:       procPID,
					procStart:     procStart,
					paneID:        a.PaneID,
					terminalID:    sanitizeTermID(a.TerminalID),
					agent:         a.Agent,
				}
				t.active[stable] = act
			} else {
				act.instanceID = nextInstID
				if procPID > 0 {
					act.procPID = procPID
					act.procStart = procStart
				}
			}
			// Update current pane mapping (handles pane_moved seamlessly even if event missed).
			if act.paneID != "" && act.paneID != a.PaneID && t.paneToStable[act.paneID] == stable {
				delete(t.paneToStable, act.paneID)
			}
			act.paneID = a.PaneID
			act.terminalID = sanitizeTermID(a.TerminalID)
			act.status = a.Status
			if r := paneMinRound(a.PaneID, act.round); r > act.round {
				act.round = r
			}
			act.wsID, act.wsLabel, act.wsNum = ws.ID, ws.Label, ws.Number
			a.InstanceID = act.instanceID
			act.lastAgent = a
			t.paneToStable[a.PaneID] = stable
			ws.Status = higherAgentStatus(ws.Status, a.Status)
			keptAgents = append(keptAgents, a)
		}
		ws.Agents = keptAgents
	}

	// Any previously active instance whose stable pane is no longer live in this snapshot
	// transitions to exited (pane moves kept the same stable pane in liveStable, so zero false exits).
	// P1-11: Never infer exits from an incomplete snapshot missing panes or workspaces.
	if !sum.incompleteSnap {
		for stable, act := range t.active {
			if liveStable[stable] {
				continue
			}
			delete(t.active, stable)
			retShell := shellStable[stable] || shellStable["pane:"+act.paneID]
			if retShell {
				t.returnedToShell[stable] = true
			}
			wasActive := act.status == herdr.StatusWorking || act.status == herdr.StatusBlocked
			abnormal, failKind, conf := classifyAgentExitDetailed(nil, "", "", wasActive)
			agCopy := act.lastAgent
			ex, changed := t.mergeExitLocked(
				act.instanceID, stable, act.procPID, act.procStart, act.paneID, act.terminalID,
				act.wsID, act.wsLabel, act.wsNum, &agCopy,
				nil, "", "", abnormal, failKind, conf, "herdr:inferred",
				t.eventSeq, paneMinRound(act.paneID, act.round), nowMs, retShell,
			)
			if changed && t.scope.ownerID > 0 && t.scope.hostID > 0 {
				toPersist = append(toPersist, t.toStoreRecordLocked(ex))
			}
		}
	}

	t.pruneAndCapLocked(nowMs)

	// Emit all retained exited instances not already rendered in this snapshot.
	var synthIDs []string
	for instID, ex := range t.exited {
		if renderedInst[instID] || ex.agent.Agent == "" {
			continue
		}
		synthIDs = append(synthIDs, instID)
	}
	sort.Slice(synthIDs, func(i, j int) bool {
		a, b := t.exited[synthIDs[i]], t.exited[synthIDs[j]]
		if a.exitedAt != b.exitedAt {
			return a.exitedAt > b.exitedAt
		}
		return a.instanceID < b.instanceID
	})
	for _, instID := range synthIDs {
		ex := t.exited[instID]
		ag := ex.agent
		ag.InstanceID = ex.instanceID
		ag.PaneID = ex.paneID
		ag.TerminalID = ex.terminalID
		ag.Exited = true
		ag.ExitCode = cloneIntPtr(ex.code)
		ag.ExitSignal = ex.signal
		ag.ExitAbnormal = ex.abnormal
		ag.Round = ex.round
		ag.WaitKind = ""
		ag.Interrupted = false
		ag.Bg = ""
		ag.BgN = 0
		if ex.exitedAt > 0 {
			ag.Since = ex.exitedAt
		}
		if ex.seen {
			ag.Status = herdr.StatusIdle
		} else {
			ag.Status = herdr.StatusDone
		}
		if ex.abnormal {
			if ex.failKind != "" {
				ag.Failed = ex.failKind
			} else {
				ag.Failed = "exit_unknown"
			}
		} else {
			ag.Failed = ""
		}
		placed := false
		for i := range sum.Workspaces {
			if sum.Workspaces[i].ID == ex.wsID {
				sum.Workspaces[i].Agents = append(sum.Workspaces[i].Agents, ag)
				sum.Workspaces[i].Status = higherAgentStatus(sum.Workspaces[i].Status, ag.Status)
				placed = true
				break
			}
		}
		if !placed {
			sum.Workspaces = append(sum.Workspaces, herdrWorkspace{
				ID:     ex.wsID,
				Label:  ex.wsLabel,
				Number: ex.wsNum,
				Status: ag.Status,
				Agents: []herdrAgent{ag},
			})
		}
	}
	h.mu.Unlock()

	if s != nil && len(toPersist) > 0 {
		for _, rec := range toPersist {
			s.exitedAgents.recordExit(context.Background(), rec)
		}
	}
	// Filter published summary strictly against the central manager's retained set
	// so even when herdr reports >50 exited panes, summaries never exceed the cap (#21).
	if s != nil && scopeOwner > 0 && scopeHost > 0 {
		if centralKept := s.exitedAgents.keptIDsForHost(scopeOwner, scopeHost); centralKept != nil {
			for i := range sum.Workspaces {
				ws := &sum.Workspaces[i]
				kept := ws.Agents[:0]
				ws.Status = herdr.StatusUnknown
				for _, a := range ws.Agents {
					if a.Exited && a.InstanceID != "" && !centralKept[a.InstanceID] {
						continue
					}
					ws.Status = higherAgentStatus(ws.Status, a.Status)
					kept = append(kept, a)
				}
				ws.Agents = kept
			}
			h.mu.Lock()
			if t := h.exitTrack[sessionID]; t != nil {
				for id := range t.exited {
					if !centralKept[id] {
						delete(t.exited, id)
						t.markEvictedLocked(id, nowMs)
					}
				}
			}
			h.mu.Unlock()
		}
	}
}

type herdrWatchHandle struct {
	cancel      context.CancelFunc
	ready       chan struct{}
	readyClosed bool
	done        chan struct{}
}

type watchedServer struct {
	key    string
	owner  int64
	latest func() (*herdr.Snapshot, time.Time) // (its watcher's last snapshot, and when it was read)
	again  func()                              // (its watcher's: read it again soon)
}

// snapshotOf returns the watcher's latest snapshot for session id.
func (h *herdrSockets) snapshotOf(id string) (*herdr.Snapshot, bool) {
	h.mu.Lock()
	w, ok := h.server[id]
	h.mu.Unlock()
	if !ok || w.latest == nil {
		return nil, false
	}
	snap, _ := w.latest()
	if snap == nil {
		return nil, false
	}
	return snap, true
}

// serverKeyOf returns the herdr server key for session id (or id as fallback).
func (h *herdrSockets) serverKeyOf(id string) string {
	h.mu.Lock()
	w, ok := h.server[id]
	h.mu.Unlock()
	if ok && w.key != "" {
		return w.key
	}
	return id
}

func (h *herdrSockets) rawServerKeyOf(id string) string {
	h.mu.Lock()
	w, ok := h.server[id]
	h.mu.Unlock()
	if ok {
		return w.key
	}
	return ""
}

func (h *herdrSockets) setBootID(id, bootID string) {
	bootID = strings.ToLower(strings.TrimSpace(bootID))
	if h == nil || id == "" || !convoUUID.MatchString(bootID) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return
	}
	if h.bootID == nil {
		h.bootID = map[string]string{}
	}
	h.bootID[id] = bootID
}

func (h *herdrSockets) bootIDOf(id string) string {
	if h == nil || id == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.bootID[id]
}

// paneOf: a pane as its watcher's last snapshot has it (its agent's entry
// before the pane's own); none where it has none.
func (h *herdrSockets) paneOf(id, pane string) (herdr.Pane, bool) {
	snap, ok := h.snapshotOf(id)
	if !ok {
		return herdr.Pane{}, false
	}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == pane {
				return p, true
			}
		}
	}
	return herdr.Pane{}, false
}

// poke has a session's watcher read herdr again soon, if it has one.
func (h *herdrSockets) poke(id string) {
	h.mu.Lock()
	w, ok := h.server[id]
	h.mu.Unlock()
	if ok && w.again != nil {
		w.again()
	}
}

func (h *herdrSockets) setServer(id, key string, owner int64, latest func() (*herdr.Snapshot, time.Time), again func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return
	}
	if h.server == nil {
		h.server = map[string]watchedServer{}
	}
	h.server[id] = watchedServer{key, owner, latest, again}
}

func (h *herdrSockets) setServerAccount(id string, acct hostAccountID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return
	}
	if h.acct == nil {
		h.acct = map[string]hostAccountID{}
	}
	h.acct[id] = acct
}

func (h *herdrSockets) accountOf(id string) hostAccountID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.acct[id]
}

// watchedServersOf returns the set of (hostAccountID, socket) herdr servers
// currently watched by owner's live terminal sessions that have a snapshot
// (leaf lock only).
func (h *herdrSockets) watchedServersOf(owner int64) map[serverIdentity]bool {
	type entry struct {
		w      watchedServer
		acct   hostAccountID
		socket string
	}
	h.mu.Lock()
	var ws []entry
	for sessID, w := range h.server {
		if w.owner == owner && w.latest != nil {
			ws = append(ws, entry{w: w, acct: h.acct[sessID], socket: h.path[sessID]})
		}
	}
	h.mu.Unlock()
	out := make(map[serverIdentity]bool)
	for _, e := range ws {
		if e.acct.fingerprint == "" || e.socket == "" {
			continue
		}
		if snap, _ := e.w.latest(); snap != nil {
			out[serverIdentity{acct: e.acct, socket: e.socket}] = true
		}
	}
	return out
}

type snapshotWithLineage struct {
	snap *herdr.Snapshot
	lt   *lineageTracker
}

func (h *herdrSockets) snapshotsOfWithLineage(owner int64) []snapshotWithLineage {
	h.mu.Lock()
	type entry struct {
		w  watchedServer
		lt *lineageTracker
	}
	var ws []entry
	for sid, w := range h.server {
		if w.owner == owner {
			ws = append(ws, entry{w: w, lt: h.lineage[sid]})
		}
	}
	h.mu.Unlock()
	type read struct {
		snap *herdr.Snapshot
		lt   *lineageTracker
		at   time.Time
	}
	best := map[string]read{}
	for _, e := range ws {
		if snap, at := e.w.latest(); snap != nil && (best[e.w.key].snap == nil || at.After(best[e.w.key].at)) {
			best[e.w.key] = read{snap: snap, lt: e.lt, at: at}
		}
	}
	out := make([]snapshotWithLineage, 0, len(best))
	for _, r := range best {
		out = append(out, snapshotWithLineage{snap: r.snap, lt: r.lt})
	}
	return out
}

type locatedAt struct {
	sid        string
	at         time.Time
	pid        int64
	start      int64
	agent      string
	log        string
	termID     string
	hostConfig string
	herdrInst  string
	bootID     string
	history    []string
	taskSID    string
}

// setLocated notes what a pane was found to run (sid, "" none) by a look
// begun at: one begun before the one noted says less, and is not taken.
func (h *herdrSockets) setLocated(id, pane, sid string, at time.Time) {
	h.setLocatedProc(id, pane, 0, 0, "", sid, "", "", at)
}

func (h *herdrSockets) locatedOf(id, pane string) string {
	sid, _ := h.locatedAtOf(id, pane)
	return sid
}

func (h *herdrSockets) locatedAtOf(id, pane string) (string, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	loc := h.located[id][pane]
	return loc.sid, loc.at
}

// recordHerdrLocatedSIDs updates locatedProcEverywhere for each pane using ONLY
// the primary process chosen by pickConvoProc (stamped with scan start time
// scanAt) so a background child Claude CLI in the same pane cannot overwrite
// its parent's located SID, and clears stale locate entries for panes where no
// tracked agent is running in the full scan.
func (s *Server) recordHerdrLocatedSIDs(sess *term.Session, socket string, procs []convoProc, scanAt time.Time) {
	s.recordHerdrLocatedSIDsWithBoot(sess, socket, procs, "", scanAt)
}

func (s *Server) recordHerdrLocatedSIDsWithBoot(sess *term.Session, socket string, procs []convoProc, bootID string, scanAt time.Time) {
	if bootID != "" {
		s.herdrSocks.setBootID(sess.ID, bootID)
	}
	seenPanes := map[string]struct{}{}
	for _, p := range procs {
		if p.herdrSocket != socket || !herdrPane.MatchString(p.herdrPane) {
			continue
		}
		seenPanes[p.herdrPane] = struct{}{}
	}
	for pane := range seenPanes {
		primary := pickConvoProc(procs, "herdr", pane, socket, "", "", s.herdrWantSID(sess, pane))
		switch {
		case primary != nil && (primary.agent == "claude" || primary.agent == "agy") && isValidLocatedSID(primary.sid):
			termID := ""
			if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
				termID = hp.TerminalID
			}
			s.locatedProcEverywhereWithBoot(sess, pane, primary.pid, primary.start, primary.agent, primary.sid, primary.log, termID, bootID, scanAt)
		case primary != nil && primary.agent == "agy" && isZeroSessionUUID(primary.sid):
			// Agy presence lock temporarily unreadable (all-zero UUID sentinel):
			// never store the zero UUID; preserve an existing valid same-process
			// record, or clear if the pane previously held a different process.
			if prev, ok := s.locatedProcAcross(sess, sess.ID, pane); ok && prev.sid != "" {
				if prev.agent != "agy" || prev.pid != primary.pid || prev.start != primary.start {
					s.clearLocatedProcEverywhere(sess, pane, scanAt)
				}
			}
		default:
			// No tracked Claude/agy primary process in this pane (e.g. switched
			// to Codex/Devin/OpenCode or exited): clear stale locate cache.
			s.clearLocatedProcEverywhere(sess, pane, scanAt)
		}
	}
	// Any pane that previously had a located record on this herdr server but no
	// longer appears in a full host scan has no tracked process running: clear it.
	checked := map[string]struct{}{}
	for _, target := range s.siblingHerdrSessions(sess) {
		for _, pane := range s.herdrSocks.locatedPanesOf(target.ID) {
			if _, ok := seenPanes[pane]; ok {
				continue
			}
			if _, dup := checked[pane]; dup {
				continue
			}
			checked[pane] = struct{}{}
			s.clearLocatedProcEverywhere(sess, pane, scanAt)
		}
	}
}

func (h *herdrSockets) setBg(id string, p *bgProber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.bg == nil {
		h.bg = map[string]*bgProber{}
	}
	h.bg[id] = p
}

func (h *herdrSockets) setCmds(id string, p *cmdProber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmds == nil {
		h.cmds = map[string]*cmdProber{}
	}
	h.cmds[id] = p
}

func (h *herdrSockets) cmdsOf(id string) *cmdProber {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cmds[id]
}

func (h *herdrSockets) bgOf(id string) *bgProber {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.bg[id]
}

func (h *herdrSockets) setRounds(id string, r *seenRounds) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rounds == nil {
		h.rounds = map[string]*seenRounds{}
	}
	h.rounds[id] = r
}

func (h *herdrSockets) roundsOf(id string) *seenRounds {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rounds[id]
}

func (h *herdrSockets) setLineage(id string, lt *lineageTracker) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lineage == nil {
		h.lineage = map[string]*lineageTracker{}
	}
	h.lineage[id] = lt
}

func (h *herdrSockets) lineageOf(id string) *lineageTracker {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lineage[id]
}

func (h *herdrSockets) setTitles(id string, t *codexTitler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.titles == nil {
		h.titles = map[string]*codexTitler{}
	}
	h.titles[id] = t
}

func (h *herdrSockets) codexTitleOf(id, pane string) string {
	h.mu.Lock()
	t := h.titles[id]
	h.mu.Unlock()
	return t.titleOf(pane)
}

func (h *herdrSockets) setAgyTitles(id string, t *agyTitler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agyTitles == nil {
		h.agyTitles = map[string]*agyTitler{}
	}
	h.agyTitles[id] = t
}

func (h *herdrSockets) agyTitleOf(id, pane string) string {
	h.mu.Lock()
	t := h.agyTitles[id]
	h.mu.Unlock()
	return t.titleOf(pane)
}

func (h *herdrSockets) setWaitKinds(id string, wt *waitKindTracker) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waitKinds == nil {
		h.waitKinds = map[string]*waitKindTracker{}
	}
	h.waitKinds[id] = wt
}

func (h *herdrSockets) waitKindsOf(id string) *waitKindTracker {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.waitKinds[id]
}

// reloadLineageForServer refreshes every other active watcher of the same
// owner+host+herdr server after a link/unlink mutation so sibling tabs reflect
// the change immediately.
func (h *herdrSockets) reloadLineageForServer(ctx context.Context, src *lineageTracker) {
	if src == nil {
		return
	}
	h.mu.Lock()
	var peers []*lineageTracker
	for _, lt := range h.lineage {
		if lt != nil && lt != src && lt.ownerID == src.ownerID && lt.hostID == src.hostID && lt.server == src.server {
			peers = append(peers, lt)
		}
	}
	h.mu.Unlock()
	for _, peer := range peers {
		peer.mu.Lock()
		_ = peer.reloadLocked(ctx)
		peer.mu.Unlock()
		peer.notify()
	}
}

func (h *herdrSockets) set(id, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if path == "" {
		delete(h.path, id)
		delete(h.sids, id)
		delete(h.rounds, id)
		delete(h.bg, id)
		delete(h.cmds, id)
		delete(h.chimes, id)
		delete(h.located, id)
		delete(h.livePanes, id)
		delete(h.bootID, id)
		delete(h.inView, id)
		delete(h.server, id)
		delete(h.acct, id)
		delete(h.lineage, id)
		delete(h.titles, id)
		delete(h.agyTitles, id)
		delete(h.waitKinds, id)
		delete(h.exitTrack, id)
	} else {
		h.path[id] = path
		if wh := h.watches[id]; wh != nil && !wh.readyClosed {
			wh.readyClosed = true
			close(wh.ready)
		}
	}
}

// setSids keeps the agent session ids and live pane IDs of a snapshot's panes.
func (h *herdrSockets) setSids(id string, snap *herdr.Snapshot) {
	m := map[string]string{}
	live := map[string]bool{}
	for _, list := range [][]herdr.Pane{snap.Panes, snap.Agents} {
		for _, p := range list {
			if p.ID != "" {
				live[p.ID] = true
			}
			if v := agentSession(p); v != "" {
				m[p.ID] = v
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return // (the watch is over)
	}
	if h.sids == nil {
		h.sids = map[string]map[string]string{}
	}
	if h.livePanes == nil {
		h.livePanes = map[string]map[string]bool{}
	}
	h.sids[id] = m
	h.livePanes[id] = live
}

// setView keeps which panes a snapshot says herdr shows: those of its
// focused tab (herdr 0.8 tells no focused tab: its focused workspace's
// active one). Not known (no focused workspace, say): none kept.
func (h *herdrSockets) setView(id string, snap *herdr.Snapshot) {
	tab := snap.FocusedTab
	if tab == "" {
		for _, w := range snap.Workspaces {
			if w.ID == snap.FocusedWorkspace && snap.FocusedWorkspace != "" {
				tab = w.ActiveTab
			}
		}
	}
	var m map[string]bool
	if tab != "" {
		m = map[string]bool{}
		for _, p := range snap.Panes {
			if p.TabID == tab {
				m[p.ID] = true
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.path[id]; !ok {
		return // (the watch is over)
	}
	if h.inView == nil {
		h.inView = map[string]map[string]bool{}
	}
	if m == nil {
		delete(h.inView, id)
	} else {
		h.inView[id] = m
	}
}

// shows says whether herdr shows pane now, to whoever looks at the session:
// true too where that is not known (all of it taken as shown, as before).
func (h *herdrSockets) shows(id, pane string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, ok := h.inView[id]
	return !ok || m[pane]
}

// sid is the agent session id herdr gives the pane ("" when it gives none).
func (h *herdrSockets) sid(id, pane string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sids[id][pane]
}

func (h *herdrSockets) get(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.path[id]
}

func (h *herdrSockets) registerWatch(id string, cancel context.CancelFunc) *herdrWatchHandle {
	wh := &herdrWatchHandle{cancel: cancel, ready: make(chan struct{}), done: make(chan struct{})}
	h.mu.Lock()
	if h.watches == nil {
		h.watches = map[string]*herdrWatchHandle{}
	}
	prev := h.watches[id]
	h.watches[id] = wh
	h.mu.Unlock()
	if prev != nil {
		prev.cancel()
	}
	return wh
}

func (h *herdrSockets) watchHandle(id string) *herdrWatchHandle {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.watches[id]
}

func (h *herdrSockets) clearWatch(id string, wh *herdrWatchHandle) {
	h.mu.Lock()
	if h.watches[id] == wh {
		delete(h.watches, id)
	}
	h.mu.Unlock()
	close(wh.done)
}

func (h *herdrSockets) cancelWatch(id string) *herdrWatchHandle {
	h.mu.Lock()
	wh := h.watches[id]
	delete(h.watches, id)
	h.mu.Unlock()
	if wh != nil {
		wh.cancel()
	}
	return wh
}

func (h *herdrSockets) setIfWatching(id string, wh *herdrWatchHandle, path string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watches[id] != wh {
		return false
	}
	h.path[id] = path
	if path != "" && !wh.readyClosed {
		wh.readyClosed = true
		close(wh.ready)
	}
	return true
}

func (h *herdrSockets) watching(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.watches[id] != nil
}

// stopHerdrWatch cancels any active watchHerdr for sess and clears its socket,
// background prober mappings, and waiting-agent alert state immediately.
func (s *Server) stopHerdrWatch(sess *term.Session) {
	s.herdrSocks.cancelWatch(sess.ID)
	s.herdrSocks.set(sess.ID, "")
	s.codexPanes.forget(sess.ID)
	s.endSessionAlerts(sess)
}

// startHerdrWatch registers the watch handle synchronously before spawning
// watchHerdrWithHandle so an immediate follow-up request (e.g. POST
// /api/sessions/{id}/agents right after POST /api/sessions) can wait for the
// socket without racing goroutine scheduling.
func (s *Server) startHerdrWatch(sess *term.Session, h *store.Host) {
	ctx, cancel := context.WithCancel(context.Background())
	wh := s.herdrSocks.registerWatch(sess.ID, cancel)
	go s.watchHerdrWithHandle(ctx, cancel, wh, sess, h)
}

// watchHerdrWithHandle runs for the life of a herdr-attached session (or until
// cancelled by a late fallback to a plain shell).
// backfillHerdrTrackedSessions prefers /proc-located session IDs over lagging
// herdr agent_session for live Claude Code / agy panes while strictly skipping
// historical exited records so a.Session is never overwritten by a newer process (N12).
func backfillHerdrTrackedSessions(s *Server, sess *term.Session, snap *herdr.Snapshot, sum *herdrSummary) {
	if s == nil || sess == nil || sum == nil {
		return
	}
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if a.Exited {
				continue
			}
			if isTrackedProcAgent(a.Agent) {
				hp, ok := snapPane(snap, a.PaneID)
				if !ok {
					hp = herdr.Pane{ID: a.PaneID, Agent: a.Agent, TerminalID: a.TerminalID}
				}
				if info := s.paneClaudeSession(sess, hp); info.Current != "" {
					a.Session = info.Current
				}
			}
		}
	}
}

func (s *Server) watchHerdrWithHandle(ctx context.Context, cancel context.CancelFunc, wh *herdrWatchHandle, sess *term.Session, h *store.Host) {
	defer cancel()
	defer s.herdrSocks.clearWatch(sess.ID, wh)
	go func() {
		select {
		case <-sess.Finished():
			cancel()
		case <-ctx.Done():
		}
	}()
	defer func() {
		s.agentWorktrees.forgetSession(sess.OwnerID, sess.HostID, sess.ID)
		s.herdrSocks.set(sess.ID, "") // (before the alerts' end: their count is without it)
		s.codexPanes.forget(sess.ID)
		s.endSessionAlerts(sess) // (its agents wait no more)
	}()
	if sess.CurrentPersistence() != store.PersistHerdr {
		return
	}

	// herdr starts its server when the session attaches; give it a moment.
	var socket string
	for attempt := 0; attempt < 10 && ctx.Err() == nil; attempt++ {
		if sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
		list, err := herdr.Discover(dctx, sess.Client())
		dcancel()
		if errors.Is(err, herdr.ErrNotInstalled) || sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		herdrName := sess.CurrentHerdrSession()
		for _, si := range list {
			if si.Running && ((herdrName == "" && si.Default) || si.Name == herdrName) {
				socket = si.SocketPath
				sess.SetHerdrIdentity(si.SocketPath, si.SessionDir)
				if s.store != nil && (si.SessionDir != "" || si.SocketPath != "") {
					tctx, tcancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
					_ = s.store.UpdateTabRemoteIdentity(tctx, sess.OwnerID, sess.ID, si.SessionDir, si.SocketPath)
					tcancel()
				}
			}
		}
		if socket != "" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	if socket == "" || ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
		return
	}
	if !s.herdrSocks.setIfWatching(sess.ID, wh, socket) {
		return
	}
	s.bindHerdrPermissionLaunches(sess)
	name := sess.CurrentHerdrSession()
	if name == "" {
		name = "default"
	}
	times := s.herdrTimes.of(h, socket)
	// What was looked at before this watcher (read before its first
	// summary: the gateway's own database), and kept as more is (before
	// the look is said noted, so that a watcher begun next reads it).
	server := herdrServerKey(h, socket)
	kctx, kcancel := context.WithTimeout(ctx, 3*time.Second)
	prior, err := s.store.AgentsSeen(kctx, sess.OwnerID, sess.HostID, server, time.Now().Add(-seenKeptFor).UnixMilli())
	kcancel()
	if err != nil {
		s.log.Warn("agents seen not read", "err", err)
	}
	rounds := newSeenRounds(prior, func(pane string, a store.AgentSeen) error {
		kctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := s.store.SetAgentSeen(kctx, sess.OwnerID, sess.HostID, server, pane, a)
		if err != nil {
			s.log.Warn("agent seen not kept", "err", err)
		}
		return err
	})
	rounds.setSameSession(func(pane, a, b string) bool {
		return s.paneSameClaudeProcess(sess, pane, a, b)
	})
	s.herdrSocks.setRounds(sess.ID, rounds)
	bg := newBgProber(func(ctx context.Context, sids []string, tail int) (map[string]bgRecord, error) {
		out, err := sshx.Output(ctx, sess.Client(), bgTailCommand(sids, tail), len(sids)*(tail+256))
		if err != nil {
			s.recordCorraldHintSessionError(sess, HintOpLog, err)
			return nil, err
		}
		return parseBgTails(out), nil
	})
	bg.setSameSession(func(pane, a, b string) bool {
		return s.paneSameClaudeProcess(sess, pane, a, b)
	})
	s.herdrSocks.setBg(sess.ID, bg)
	chimes := newChimeCounts()
	chimes.setSameSession(func(pane, a, b string) bool {
		return s.paneSameClaudeProcess(sess, pane, a, b)
	})
	s.herdrSocks.setChimes(sess.ID, chimes)
	waitKinds := newWaitKindTracker()
	s.herdrSocks.setWaitKinds(sess.ID, waitKinds)
	lineage := s.newLineageTracker(sess, server, socket, name)
	s.herdrSocks.setLineage(sess.ID, lineage)
	lineage.setNeedLogs(func(lctx context.Context) {
		tLoc := time.Now()
		var locOut []byte
		var locErr error
		if cout, ok := s.tryCorraldLocate(lctx, sess, proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: sess.CurrentTmuxSession()}); ok {
			locOut = cout
		} else {
			locOut, locErr = sshx.Output(lctx, sess.Client(), convoLocateCommand(sess.CurrentPersistence(), sess.CurrentTmuxSession(), "")+"; "+hostNowCommand, convoLocateMax)
		}
		if locErr != nil {
			s.recordCorraldHintSessionError(sess, HintOpStatus, locErr)
			return
		}
		got := time.Now().UnixMilli()
		found := parseConvoLocate(string(locOut))
		if !found.noProc {
			s.recordLocatedProcs(sess, found, true, "", tLoc)
		}
		for _, p := range found.procs {
			if p.herdrSocket != socket || !herdrPane.MatchString(p.herdrPane) {
				continue
			}
			if p.log != "" && !isZeroSessionUUID(p.sid) {
				lineage.notePaneLog(p.herdrPane, p.agent, p.sid, p.log)
			}
		}
		if !found.noProc {
			s.recordHerdrLocatedSIDsWithBoot(sess, socket, found.procs, found.bootID, tLoc)
		}
		if off, ok := hostClockAhead(string(locOut), got); ok {
			lineage.noteClock(off)
		}
	})
	go bg.run(ctx)
	rawCmdScan := func(ctx context.Context, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		out, err := sshx.Output(ctx, sess.Client(), cmdScanCommand(watched...), cmdScanMax)
		if err != nil {
			s.recordCorraldHintSessionError(sess, HintOpStatus, err)
			return nil, nil, nil, false, err
		}
		got, whole, budgetCut := parseCmdScanDetail(string(out))
		if budgetCut {
			return nil, nil, nil, false, errScanBudget
		}
		return got, parseBgSubScan(string(out)), parseBgIDs(string(out)), whole, nil
	}
	cmds := newCmdSubProber(nil)
	cmds.setSocket(socket)
	cmds.setOnScanFound(func(found map[string][]bgCmd) {
		s.noteCmdScanAliases(sess, found)
	})
	s.herdrSocks.setCmds(sess.ID, cmds)
	detachCmds := s.herdrCmds.attach(ctx, cmdHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig}, cmds, s.wrapBgCmdScan(sess.HostID, rawCmdScan), func() bool {
		return s.vis.watched(sess.ID)
	})
	defer detachCmds()
	titles := newCodexTitler(func(ctx context.Context) (map[string]string, error) {
		panes, err := s.codexPanes.of(ctx, sess, socket)
		if err != nil {
			return nil, err
		}
		return codexNames(panes), nil
	})
	s.herdrSocks.setTitles(sess.ID, titles)
	go titles.run(ctx)
	agyTitles := s.newServerAgyTitler(sess, socket)
	s.herdrSocks.setAgyTitles(sess.ID, agyTitles)
	go agyTitles.run(ctx)
	// When each agent last wrote to its log: what the panes the gateway
	// never saw change are shown by (see paneSince). Looked for beside the
	// watch, only while a pane needs it, and at most once a minute: a slow
	// host holds up no summary.
	// (Also once at the start where what was looked at before is told by
	// it: see seenRounds.)
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		first := make(chan time.Time, 1)
		if want, _ := rounds.wantsLook(); want {
			first <- time.Now()
		}
		for {
			var now time.Time
			select {
			case <-ctx.Done():
				return
			case now = <-first:
			case now = <-tick.C:
			}
			// (One for what was looked at before: not the one the watchers of
			// the server share, which it leaves as it was.)
			due := times.due(now)
			want, gen := rounds.wantsLook()
			if !due && !want {
				continue
			}
			lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			tLoc := time.Now()
			var locOut []byte
			var locErr error
			tmuxName := sess.CurrentTmuxSession()
			if cout, ok := s.tryCorraldLocate(lctx, sess, proto.AgentLocateParams{Mode: sess.CurrentPersistence(), TmuxName: tmuxName, Times: true}); ok {
				locOut = cout
			} else {
				out, err := sshx.Output(lctx, sess.Client(), convoLocateTimesCommand(sess.CurrentPersistence(), tmuxName)+"; "+hostNowCommand, convoLocateMax)
				locOut, locErr = out, err
			}
			out, err := locOut, locErr
			got := time.Now().UnixMilli()
			cancel()
			if err != nil {
				s.recordCorraldHintSessionError(sess, HintOpStatus, err)
			}
			var at map[string]int64
			if err == nil {
				at = map[string]int64{}
				found := parseConvoLocate(string(out))
				if !found.noProc {
					s.recordLocatedProcs(sess, found, true, "", tLoc)
				}
				s.perfLocate("locate.times", tLoc, nil, len(found.procs), sess.HostID)
				for _, p := range found.procs {
					// (Of this herdr server: another on the host names
					// its panes as this one does.)
					if p.herdrSocket != socket || !herdrPane.MatchString(p.herdrPane) {
						continue
					}
					if p.log != "" && !isZeroSessionUUID(p.sid) {
						lineage.notePaneLog(p.herdrPane, p.agent, p.sid, p.log)
					}
					if w := procWrote(p, found.cands); w > at[p.herdrPane] {
						at[p.herdrPane] = w
					}
				}
				if !found.noProc {
					s.recordHerdrLocatedSIDsWithBoot(sess, socket, found.procs, found.bootID, tLoc)
				}
				pctx, pcancel := context.WithTimeout(ctx, 15*time.Second)
				if panes, perr := s.codexPanes.of(pctx, sess, socket); perr == nil {
					resumedWrote(at, panes, found.cands)
				}
				pcancel()
			} else {
				s.perfLocate("locate.times", tLoc, err, 0, sess.HostID)
			}
			if due {
				times.found(at, time.Now())
			}
			if want {
				rounds.lookedOver(onGatewayClock(at, string(out), got), gen)
			}
			if err == nil {
				if off, ok := hostClockAhead(string(out), got); ok {
					lineage.noteClock(off)
				}
			}
		}
	}()
	// The bindings are read beside the watch, not before it: a slow host
	// holds up no summary. The last summary sent goes again with them.
	var (
		mu         sync.Mutex
		last       *herdrSummary
		keys       map[string]string
		keysRead   bool
		scanSeq    uint64
		fgInputSeq uint64
	)
	var lastPublished []byte
	send := func(sum herdrSummary) { // (with mu held: none goes out of order)
		if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		sum.Keys, sum.KeysUnknown = keys, !keysRead
		last = &sum
		told := rounds.withSeen(sum)
		if s.exitedAgentsEnabled() {
			s.herdrSocks.applyExitSeen(s, sess.ID, &told)
		}
		bg.decorate(&told)
		cmds.decorate(&told)
		chimes.decorate(&told)
		titles.decorate(&told)
		agyTitles.decorate(&told)
		lineage.decorate(&told)
		waitKinds.decorate(&told)
		s.agentWorktrees.decorateWorkspaces(sess.OwnerID, sess.HostID, told.Workspaces)
		if b, err := json.Marshal(told); err == nil {
			sess.PublishMeta(b)
			semantic := semanticHerdrSummary(told)
			if sb, serr := json.Marshal(semantic); serr == nil && !bytes.Equal(sb, lastPublished) {
				lastPublished = append(lastPublished[:0], sb...)
				s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
			}
		}
	}
	publish := func(sum herdrSummary) {
		mu.Lock()
		defer mu.Unlock()
		if !sum.Lost {
			scanSeq++
			if sum.FGInputSeq > fgInputSeq {
				fgInputSeq = sum.FGInputSeq
			}
		}
		sum.ScanSeq = scanSeq
		sum.FGInputSeq = fgInputSeq
		send(sum)
	}
	go func() {
		for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
			kctx, kcancel := context.WithTimeout(ctx, 10*time.Second)
			k, err := herdr.ReadKeys(kctx, sess.Client())
			kcancel()
			if err == nil {
				mu.Lock()
				keys, keysRead = k, true
				if last != nil {
					send(*last)
				}
				mu.Unlock()
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(attempt+1) * 5 * time.Second):
			}
		}
	}()
	var latest func() *herdr.Snapshot // (the watcher's, once made)
	// An agent looked at: the last summary goes again, with it no longer
	// "done"; or what one left running told.
	again := func() {
		mu.Lock()
		defer mu.Unlock()
		if last != nil && ctx.Err() == nil {
			send(*last)
		}
	}
	w := herdr.NewWatcher(sess.Client(), socket,
		func(snap *herdr.Snapshot) {
			defer func() {
				if r := recover(); r != nil {
					if s.log != nil {
						s.log.Error("herdr watcher snapshot panic; stopping watcher", "session", sess.ID, "panic", r)
					}
					cancel()
				}
			}()
			if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
				return
			}
			s.herdrSocks.setSids(sess.ID, snap)
			s.herdrSocks.setView(sess.ID, snap)
			lineage.OnSnapshot(ctx, snap)
			sum := summarize(name, snap, times, false, s.exitedAgentsEnabled())
			backfillHerdrTrackedSessions(s, sess, snap, &sum)
			if s.exitedAgentsEnabled() {
				s.herdrSocks.decorateExitsWithServer(s, sess.ID, &sum)
			}
			sum.FGInputSeq = snap.InputSeq
			rounds.number(&sum, false)
			titles.track(&sum)
			agyTitles.track(&sum)
			hasDevin, hasOpenCode := false, false
			for _, w := range sum.Workspaces {
				for _, a := range w.Agents {
					if a.Exited {
						continue
					}
					if isDevinAgent(a.Agent) {
						hasDevin = true
					} else if isOpenCodeAgent(a.Agent) {
						hasOpenCode = true
					}
					hp, ok := snapPane(snap, a.PaneID)
					if !ok {
						hp = herdr.Pane{ID: a.PaneID, Agent: a.Agent, TerminalID: a.TerminalID}
					}
					info := s.paneClaudeSession(sess, hp)
					sid := info.Current
					if sid == "" {
						sid = s.bgSession(sess, a.PaneID, a.Session)
					}
					bg.consider(a.PaneID, a.Agent, a.Status, sid, a.Round)
					cmdSID := s.cmdSession(sess, a.PaneID, a.Agent, a.Title, sid)
					if isTrackedProcAgent(a.Agent) {
						cmds.considerProc(a.PaneID, a.Agent, a.Status, cmdSID, info.all(), info.PID, info.Start)
					} else {
						cmds.consider(a.PaneID, a.Agent, a.Status, cmdSID)
					}
				}
			}
			if hasDevin {
				s.readDevinQuotaPassive(sess)
			}
			if hasOpenCode {
				s.recordOpenCodeHostSeen(sess)
			}
			publish(sum)
			s.agentWorktrees.observeWorkspaces(sess.OwnerID, sess.HostID, sess.Client(), sum.Workspaces, sess.ID, again)
		},
		// (A change is told before the snapshot that has it.)
		func(tr herdr.Transition) {
			defer func() {
				if r := recover(); r != nil {
					if s.log != nil {
						s.log.Error("herdr watcher transition panic; stopping watcher", "session", sess.ID, "panic", r)
					}
					cancel()
				}
			}()
			if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
				return
			}
			// (What herdr shows as of the snapshot that has this change, not
			// the one before: the focus may have moved in the same reading.)
			if snap := latest(); snap != nil {
				s.herdrSocks.setView(sess.ID, snap)
			}
			times.changed(tr.Pane.ID, tr.To)
			trInfo := s.paneClaudeSession(sess, tr.Pane)
			trSID := trInfo.Current
			if trSID == "" {
				trSID = agentSession(tr.Pane)
			}
			rounds.changed(tr.Pane.ID, tr.To, trSID)
			r, _ := rounds.current(tr.Pane.ID)
			sid := trInfo.Current
			if sid == "" {
				sid = s.bgSession(sess, tr.Pane.ID, r.session)
			}
			bg.consider(tr.Pane.ID, tr.Pane.Agent, tr.To, sid, r.n)
			cmdSID := s.cmdSession(sess, tr.Pane.ID, tr.Pane.Agent, tr.Pane.Title, sid)
			if isTrackedProcAgent(tr.Pane.Agent) {
				cmds.considerProc(tr.Pane.ID, tr.Pane.Agent, tr.To, cmdSID, trInfo.all(), trInfo.PID, trInfo.Start)
			} else {
				cmds.consider(tr.Pane.ID, tr.Pane.Agent, tr.To, cmdSID)
			}
			if isAgyAgent(tr.Pane.Agent) && (tr.To == herdr.StatusWorking || tr.To == herdr.StatusDone || tr.To == herdr.StatusIdle) {
				agyTitles.nudge(tr.Pane.ID)
			}
			if isDevinAgent(tr.Pane.Agent) {
				switch tr.To {
				case herdr.StatusWorking, herdr.StatusGone:
					waitKinds.clearOverrideBlocked(tr.Pane.ID)
				case herdr.StatusDone, herdr.StatusIdle:
					// Herdr may misclassify Devin 3000.16+ approval menus as done/idle,
					// or report done after an interrupted stream or canceled approval.
					// Probe the screen & DB turn state right away to flip approvals to
					// blocked, interrupted turns to "已中断", and startup/no-user turns to idle.
					if tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked {
						pane := tr.Pane
						toStatus := tr.To
						roundN := r.n
						go func() {
							parsed, _, ok := s.probeDevinScreen(ctx, sess, pane.ID)
							if cur, okCur := rounds.current(pane.ID); !okCur || (roundN > 0 && cur.n != roundN) {
								return
							}
							if ok && parsed.State == convo.DevinStateApproval {
								waitKinds.setOverrideBlocked(pane.ID, waitKindApprove)
								return
							}
							waitKinds.clearOverrideBlocked(pane.ID)
							if toStatus == herdr.StatusDone {
								outcome := s.devinTurnOutcomeForPane(sess, pane, roundN)
								if cur, okCur := rounds.current(pane.ID); !okCur || roundN <= 0 || cur.n != roundN {
									return
								}
								if outcome.interrupted {
									s.mayMarkRoundInterrupted(sess.ID, pane.ID, roundN, outcome.interruptEv)
								} else if outcome.compactOnly {
									s.maySuppressDone(sess.ID, pane.ID, roundN, outcome.compactEv)
								} else if ev := s.startupSuppressEvidence(ctx, sess, pane, roundN, outcome); ev.allowedFor(roundN) {
									s.maySuppressDone(sess.ID, pane.ID, roundN, ev)
								}
							}
						}()
					}
				}
			} else if tr.To == herdr.StatusDone && (tr.From == herdr.StatusWorking || tr.From == herdr.StatusBlocked) &&
				(s.paneWatched(sess.ID, tr.Pane.ID) || (s.notifier == nil && getSendAlertHook() == nil)) {
				// For watched panes (or when push notifications are disabled),
				// run the same screen/user-turn check so startup dialogs never
				// flash "已完成" in the sidebar/header.
				pane := tr.Pane
				roundN := r.n
				trCopy := tr
				go func() {
					_ = s.bgAwait(sess.ID, pane.ID, roundN)
					outcome := s.turnOutcomeFor(sess, trCopy, roundN)
					if cur, okCur := rounds.current(pane.ID); !okCur || roundN <= 0 || cur.n != roundN {
						return
					}
					if outcome.interrupted {
						s.mayMarkRoundInterrupted(sess.ID, pane.ID, roundN, outcome.interruptEv)
					} else if outcome.compactOnly {
						s.maySuppressDone(sess.ID, pane.ID, roundN, outcome.compactEv)
					} else if ev := s.startupSuppressEvidence(ctx, sess, pane, roundN, outcome); ev.allowedFor(roundN) {
						s.maySuppressDone(sess.ID, pane.ID, roundN, ev)
					}
				}()
			}
			s.onAgentTransition(sess, h, tr)
		},
	)
	latest = w.Latest
	w.SessionID = sess.ID
	w.ServerName = name
	w.Log = s.log
	go s.recheckSeen(ctx, sess, rounds, w.Latest) // (see recheck)
	// Fast Devin 3000.16+ approval prober: herdr leaves Devin in StatusWorking
	// (~15-20s) while Devin sits on a new approval menu. Probing working Devin
	// panes every 2s over the local herdr Unix socket (~1ms, zero SSH execs)
	// surfaces the approval card and push alert within seconds without relaxing
	// any reply verification.
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			snap := w.Latest()
			if snap == nil || sess.CurrentPersistence() != store.PersistHerdr {
				continue
			}
			wsLabels := map[string]string{}
			for _, ws := range snap.Workspaces {
				wsLabels[ws.ID] = ws.Label
			}
			seenDevin := map[string]bool{}
			for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
				for _, p := range list {
					if !isDevinAgent(p.Agent) || seenDevin[p.ID] {
						continue
					}
					seenDevin[p.ID] = true
					hadOverride := waitKinds.hasOverrideBlocked(p.ID)
					if p.AgentStatus != herdr.StatusWorking && !hadOverride {
						continue
					}
					parsed, _, ok := s.probeDevinScreen(ctx, sess, p.ID)
					if !ok {
						continue
					}
					if parsed.State == convo.DevinStateApproval && parsed.Approval != nil {
						if !hadOverride {
							waitKinds.setOverrideBlocked(p.ID, waitKindApprove)
							bp := p
							bp.AgentStatus = herdr.StatusBlocked
							if title := convo.DevinApprovalSummary(parsed.Approval); title != "" {
								bp.Title = title
							}
							s.onHerdrTransition(sess, h, herdr.Transition{
								Pane:      bp,
								Workspace: wsLabels[p.WorkspaceID],
								From:      herdr.StatusWorking,
								To:        herdr.StatusBlocked,
							})
						}
					} else if hadOverride {
						waitKinds.clearOverrideBlocked(p.ID)
					}
				}
			}
		}
	}()
	s.herdrSocks.setServer(sess.ID, server, sess.OwnerID, w.LatestAt, w.Again)
	s.herdrSocks.setExitScope(sess.ID, sess.OwnerID, sess.HostID, server, name)
	acct := s.hostAccountOf(ctx, sess.OwnerID, sess.HostID, h)
	s.herdrSocks.setServerAccount(sess.ID, acct)
	rounds.setPoke(again)
	bg.setPoke(again)
	bg.setOnInterrupt(func(pane string, round int64, ev doneDecisionEvidence) {
		s.mayMarkRoundInterrupted(sess.ID, pane, round, ev)
	})
	bg.setOnCompact(func(pane string, round int64, ev doneDecisionEvidence) {
		s.maySuppressDone(sess.ID, pane, round, ev)
	})
	cmds.setPoke(func() {
		for _, link := range cmds.envPaneLinks(socket) {
			lineage.RecordEnvLink(ctx, link.ChildPane, link.ParentSession)
		}
		again()
	})
	chimes.setPoke(again)
	titles.setPoke(again)
	agyTitles.setPoke(again)
	lineage.setPoke(again)
	waitKinds.setPoke(again)
	w.BeforeSnapshot = sess.ForegroundInputSeq
	w.BeforeSnapshotEventSeq = func() uint64 { return s.herdrSocks.currentEventSeq(sess.ID) }
	w.OnEvent = func(event string, data json.RawMessage) {
		if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		lineage.OnEvent(ctx, event, data)
		s.noteHerdrPaneEvent(sess.ID, event, data)
	}
	// Subagents found back by the prober's own look, the turn's end that
	// would have told it not seen (two changes in one snapshot): the
	// "finished" held back goes, as for a turn ending now, if it is done
	// still (see onHerdrTransition).
	bg.setBack(func(pane string) {
		if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		snap := w.Latest()
		if snap == nil {
			return
		}
		label := map[string]string{}
		for _, ws := range snap.Workspaces {
			label[ws.ID] = ws.Label
		}
		for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
			for _, p := range list {
				if p.ID == pane && p.AgentStatus == herdr.StatusDone {
					s.onAgentTransition(sess, h, herdr.Transition{Pane: p, Workspace: label[p.WorkspaceID], From: herdr.StatusWorking, To: herdr.StatusDone})
					return
				}
				// (Idle — looked at as it finished: no alert, but the sound —
				// review585-6.)
				if p.ID == pane && p.AgentStatus == herdr.StatusIdle {
					s.chimeOn(sess, herdr.Transition{Pane: p, Workspace: label[p.WorkspaceID], From: herdr.StatusWorking, To: herdr.StatusIdle})
					return
				}
			}
		}
	})
	// The browser holds the last summary as current until told otherwise;
	// it keeps it (a page opened meanwhile gets it too), marked as old.
	w.OnLost = func() {
		if ctx.Err() != nil || sess.CurrentPersistence() != store.PersistHerdr {
			return
		}
		rounds.lostHerdr()
		snap := w.Latest()
		var sum herdrSummary
		if snap == nil {
			sum = herdrSummary{
				T:          "herdr",
				Session:    name,
				Workspaces: []herdrWorkspace{},
				Lost:       true,
				LostReason: w.LostReason(),
			}
		} else {
			sum = summarize(name, snap, times, true, s.exitedAgentsEnabled())
			rounds.number(&sum, true)
			sum.Lost = true
			sum.LostReason = w.LostReason()
		}
		if at := w.LostAt(); !at.IsZero() {
			sum.LostAt = at.UnixMilli()
		}
		publish(sum)
	}
	w.OnDisconnect = func(step string, busy bool) {
		if busy {
			step += "_busy"
		}
		s.perf.Count("herdr.watch_disconnect", step, sess.HostID)
	}
	w.OnReconnect = func(downFor time.Duration, _ int) {
		s.perf.Observe("herdr.watch_reconnect", downFor, "ok", sess.HostID, "")
	}
	w.Run(ctx)
	s.corraldNotify.noteHerdrWatcherStopped(sess.ID, sess.OwnerID, acct, socket, w.Latest())
}

func (s *Server) onAgentTransition(sess *term.Session, h *store.Host, tr herdr.Transition) {
	if sess.CurrentPersistence() == store.PersistNone {
		return
	}
	s.chimeOn(sess, tr)
	s.onHerdrTransition(sess, h, tr)
}

// herdrConn connects to the herdr server of one of the user's running
// sessions, or writes the error and returns nil. The caller closes it.
// herdr answers one request per connection (subscriptions aside).
func (s *Server) herdrConn(w http.ResponseWriter, r *http.Request, ctx context.Context) (*herdr.Client, *term.Session) {
	sess, socket := s.herdrSession(w, r)
	if sess == nil {
		return nil, nil
	}
	return herdrDial(w, ctx, sess, socket), sess
}

// herdrSessionWait behaves like herdrSession, except when a newly opened herdr
// session is still discovering its socket via watchHerdr it waits up to wait
// for discovery (or watch/session termination) before returning herdr_unavailable.
func (s *Server) herdrSessionWait(w http.ResponseWriter, r *http.Request, wait time.Duration) (*term.Session, string) {
	u := currentUser(r)
	sess, err := s.terms.Get(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return nil, ""
	}
	if socket := s.herdrSocks.get(sess.ID); socket != "" && sess.State() == term.StateRunning {
		return sess, socket
	}
	if wait > 0 && sess.CurrentPersistence() == store.PersistHerdr && sess.State() == term.StateRunning {
		if wh := s.herdrSocks.watchHandle(sess.ID); wh != nil {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-wh.ready:
			case <-wh.done:
			case <-sess.Finished():
			case <-r.Context().Done():
				return nil, ""
			case <-timer.C:
			}
		}
		if socket := s.herdrSocks.get(sess.ID); socket != "" && sess.State() == term.StateRunning {
			return sess, socket
		}
	}
	writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
	return nil, ""
}

// herdrSession is one of the user's running sessions with herdr, and its
// socket; or nil, with the error written.
func (s *Server) herdrSession(w http.ResponseWriter, r *http.Request) (*term.Session, string) {
	return s.herdrSessionWait(w, r, 0)
}

// herdrDial connects to a session's herdr, or writes the error and returns nil.
func herdrDial(w http.ResponseWriter, ctx context.Context, sess *term.Session, socket string) *herdr.Client {
	return herdrDialWait(w, ctx, sess, socket, 0)
}

// herdrDialWait is herdrDial waiting up to await for a side operation's
// slot: an answer the person pressed, right after another whose channels the
// host has not closed yet, waits for them rather than being refused (11-15:
// refused so, under load, about one time in three in the tests).
func herdrDialWait(w http.ResponseWriter, ctx context.Context, sess *term.Session, socket string, await time.Duration) *herdr.Client {
	// herdr traffic is a side operation on the terminal's connection: while
	// too many earlier ones are unfinished, new ones are refused.
	c, err := herdr.DialWait(ctx, sess.Client(), socket, await)
	if errors.Is(err, sshx.ErrBusy) {
		writeError(w, http.StatusTooManyRequests, "herdr_busy", "herdr is still answering earlier actions")
		return nil
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "herdr_unavailable", "cannot reach herdr")
		return nil
	}
	return c
}

// writeHerdrError reports an error of a herdr request.
func writeHerdrError(w http.ResponseWriter, err error) {
	var apiErr *herdr.APIError
	if errors.As(err, &apiErr) {
		writeError(w, http.StatusUnprocessableEntity, "herdr_error", apiErr.Message)
		return
	}
	writeError(w, http.StatusBadGateway, "herdr_unavailable", "cannot reach herdr")
}

// POST /api/sessions/{id}/herdr {"action":"focus_workspace"|"focus_pane"|"zoom_pane","target":"…"}
// zoom_pane focuses a pane and has it fill its tab. Without a target, on the
// focused pane or tab (the shortcut panel's): unzoom ends a zoom,
// zoom_toggle starts or ends one, new_tab, split_right, split_down,
// focus_left/right/up/down (the pane next to it), next_tab, prev_tab,
// new_workspace. close_pane closes the pane given (the one the browser was
// told is focused, which the user confirmed), not whichever is focused by then.
var herdrUntargeted = map[string]bool{"unzoom": true, "zoom_toggle": true, "new_tab": true, "split_right": true, "split_down": true,
	"focus_left": true, "focus_right": true, "focus_up": true, "focus_down": true, "next_tab": true, "prev_tab": true, "new_workspace": true}

func (s *Server) apiHerdrAction(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Action string `json:"action"`
		Target string `json:"target"`
		Other  string `json:"other"` // (swap_panes: second pane id)
		Label  string `json:"label"` // (rename_*: the new name)
	}
	if err := readJSON(r, &b); err != nil || len(b.Target) > 64 || (b.Target == "") != herdrUntargeted[b.Action] {
		writeError(w, http.StatusBadRequest, "bad_request", "action and target are required")
		return
	}
	// Renaming: of a workspace or tab a name is required (herdr would show
	// an empty one); of a pane, none takes its own away.
	label := herdrLabel(b.Label)
	if strings.HasPrefix(b.Action, "rename_") && (!herdrPaneID.MatchString(b.Target) || len(b.Label) > 1024 || label == "" && b.Action != "rename_pane") {
		writeError(w, http.StatusBadRequest, "bad_request", "a name is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	sess, socket := s.herdrSession(w, r)
	if sess == nil {
		return
	}
	c := herdrDial(w, ctx, sess, socket)
	if c == nil {
		return
	}
	defer c.Close()
	var err error
	switch b.Action {
	case "focus_workspace":
		err = c.FocusWorkspace(ctx, b.Target)
	case "focus_pane":
		err = c.FocusPane(ctx, b.Target)
	case "zoom_pane":
		err = c.ZoomPane(ctx, b.Target, "on")
	case "zoom_pane_toggle":
		if !herdrPaneID.MatchString(b.Target) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
			return
		}
		err = c.ZoomPane(ctx, b.Target, "toggle")
	case "swap_panes":
		if !herdrPaneID.MatchString(b.Target) || !herdrPaneID.MatchString(b.Other) {
			writeError(w, http.StatusBadRequest, "bad_request", "two valid panes are required")
			return
		}
		err = c.SwapPanes(ctx, b.Target, b.Other)
	case "interrupt_pane":
		if !herdrPaneID.MatchString(b.Target) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
			return
		}
		err = c.SendKeys(ctx, b.Target, []string{"esc"})
		if err == nil {
			s.notePaneInput(sess.ID, b.Target)
		}
	case "unzoom":
		err = c.ZoomPane(ctx, "", "off")
	case "zoom_toggle":
		err = c.ToggleZoom(ctx)
	case "new_tab":
		err = c.NewTab(ctx, "")
	case "split_right", "split_down":
		err = c.Split(ctx, strings.TrimPrefix(b.Action, "split_"))
	case "close_pane":
		if !herdrPaneID.MatchString(b.Target) {
			writeError(w, http.StatusBadRequest, "bad_request", "bad pane")
			return
		}
		err = c.ClosePane(ctx, b.Target)
	case "new_workspace":
		// (One request per connection: the snapshot for the focused
		// workspace, whose folder the new one follows, then a new one.)
		var snap *herdr.Snapshot
		if snap, err = c.Snapshot(ctx); err == nil {
			c2 := herdrDial(w, ctx, sess, socket)
			if c2 == nil {
				return
			}
			defer c2.Close()
			err = c2.NewWorkspace(ctx, snap.FocusedWorkspace)
		}
	case "rename_workspace":
		err = c.RenameWorkspace(ctx, b.Target, label)
	case "rename_tab":
		err = c.RenameTab(ctx, b.Target, label)
	case "rename_pane":
		// (herdr tells no event of it: the watch is told to look again.)
		if err = c.RenamePane(ctx, b.Target, label); err == nil {
			s.herdrSocks.poke(sess.ID)
		}
	case "focus_left", "focus_right", "focus_up", "focus_down":
		err = c.FocusDirection(ctx, strings.TrimPrefix(b.Action, "focus_"))
	case "next_tab", "prev_tab":
		// (herdr answers one request per connection: the snapshot, then a new one.)
		var tab string
		if tab, err = stepTab(ctx, c, b.Action == "next_tab"); err == nil && tab != "" {
			c2 := herdrDial(w, ctx, sess, socket)
			if c2 == nil {
				return
			}
			defer c2.Close()
			err = c2.FocusTab(ctx, tab)
		}
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "unknown action")
		return
	}
	if err != nil {
		writeHerdrError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// herdrLabel: a name for a workspace, tab or pane as asked for: without
// control characters or the spaces around it, at most maxAgentLabel.
func herdrLabel(l string) string {
	l = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, l))
	if utf8.RuneCountInString(l) > maxAgentLabel {
		l = strings.TrimSpace(string([]rune(l)[:maxAgentLabel]))
	}
	return l
}

// stepTab is the next (or previous) tab of the focused workspace, by number,
// wrapping around; "" when there is no other.
func stepTab(ctx context.Context, c *herdr.Client, next bool) (string, error) {
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	ws := snap.FocusedWorkspace
	var tabs []herdr.Tab
	cur := -1
	for _, t := range snap.Tabs {
		if t.WorkspaceID == ws {
			tabs = append(tabs, t)
		}
	}
	sort.Slice(tabs, func(i, j int) bool {
		if tabs[i].Number != tabs[j].Number {
			return tabs[i].Number < tabs[j].Number
		}
		return tabs[i].ID < tabs[j].ID
	})
	for i, t := range tabs {
		if t.Focused {
			cur = i
		}
	}
	if len(tabs) < 2 || cur < 0 {
		return "", nil
	}
	step := 1
	if !next {
		step = len(tabs) - 1
	}
	return tabs[(cur+step)%len(tabs)].ID, nil
}

// Answering an agent from the browser: the user sees a pane's screen, picks
// an answer, and it is typed into that pane only if the screen is still the
// one the user saw (the prompt has not moved on or changed meanwhile).

var (
	herdrPaneID = regexp.MustCompile(`^[A-Za-z0-9:_.-]{1,64}$`)
	// replyKeys are the keys an answer may press: choices, confirming,
	// cancelling, moving in a list.
	replyKeys = map[string]bool{"enter": true, "esc": true, "tab": true, "space": true,
		"up": true, "down": true, "left": true, "right": true, "ctrl+e": true, "ctrl+u": true}
)

const (
	maxReplyText   = 2000 // characters
	maxScreenBytes = 64 << 10
)

func init() {
	for c := '1'; c <= '9'; c++ {
		replyKeys[string(c)] = true
	}
}

func paneScreenCutFor(ctx context.Context, c *herdr.Client, pane string, agy bool) (text, digest string, cut bool, err error) {
	_, text, digest, cut, err = paneScreenFullFor(ctx, c, pane, agy)
	return text, digest, cut, err
}

func paneScreenFullFor(ctx context.Context, c *herdr.Client, pane string, agy bool) (full, text, digest string, cut bool, err error) {
	if agy {
		full, err = c.ReadPaneSource(ctx, pane, "recent", 60)
		if err != nil {
			full, err = c.ReadPane(ctx, pane, 0)
		}
	} else {
		full, err = c.ReadPane(ctx, pane, 0)
	}
	if err != nil {
		return "", "", "", false, err
	}
	full = strings.TrimRight(strings.ReplaceAll(full, "\r\n", "\n"), " \t\n")
	sum := sha256.Sum256(steadyScreen([]byte(full)))
	text = full
	if len(text) > maxScreenBytes {
		at := len(text) - maxScreenBytes
		for at < len(text) && !utf8.RuneStart(text[at]) {
			at++
		}
		text, cut = text[at:], true
	}
	return full, text, hex.EncodeToString(sum[:]), cut, nil
}

// answeredFor is how long an answered screen stays answered: the same
// screen once more within it is taken for a repeated answer (a double tap,
// or a program that has not redrawn yet), not a new one.
const answeredFor = 10 * time.Second

// paneReplies serializes the answers to each pane and remembers the screen
// last answered there.
type paneReplies struct {
	mu sync.Mutex
	m  map[string]*paneReply
}

type paneReply struct {
	turn         chan struct{} // holds a token while an answer is under way
	users        int           // holding or waiting for the turn
	digest       string
	digests      map[string]struct{} // every digest accepted for the last answer (requested + resized live)
	agentSession string              // agent session/thread ID that was answered
	instanceID   string
	stateHash    string // the prompt (question, tab and interaction state) answered from: its FullHash (sem gate / codex dedup)
	at           time.Time
}

func (r *paneReply) record(reqDigest, liveDigest, agentSession, instanceID, stateHash string, at time.Time) {
	r.digest = reqDigest
	r.digests = make(map[string]struct{}, 2)
	if reqDigest != "" {
		r.digests[reqDigest] = struct{}{}
	}
	if liveDigest != "" {
		r.digests[liveDigest] = struct{}{}
	}
	r.agentSession = strings.TrimSpace(agentSession)
	r.instanceID = instanceID
	r.stateHash = stateHash
	r.at = at
}

func (r *paneReply) hasDigest(digest string) bool {
	if digest == "" {
		return false
	}
	if r.digest == digest {
		return true
	}
	_, ok := r.digests[digest]
	return ok
}

// repeats reports whether a reply would answer again what this pane's last
// answer answered: any digest accepted for that answer, or the same prompt
// instance showing the same question in the same interaction state. The same
// instance in another state is the next step of one answer (Enter after a
// cursor move, the next tab, the review's Submit). Distinct agent sessions on
// the same pane never collide.
func (r *paneReply) repeats(digest, agentSession, instanceID, promptHash string) bool {
	agentSession = strings.TrimSpace(agentSession)
	if agentSession != "" && r.agentSession != "" && agentSession != r.agentSession {
		return false
	}
	if instanceID != "" && r.instanceID != "" && instanceID != r.instanceID {
		return false // (two prompts that read the same: the next one is not a repeat)
	}
	if r.hasDigest(digest) {
		return true
	}
	return instanceID != "" && r.instanceID == instanceID && promptHash != "" && r.stateHash == promptHash
}

// lock takes a pane's turn, waiting for an answer under way, or gives up
// with ctx.
func (p *paneReplies) lock(ctx context.Context, key string) (*paneReply, error) {
	p.mu.Lock()
	if p.m == nil {
		p.m = map[string]*paneReply{}
	}
	for k, e := range p.m { // forget panes nobody answers any more
		if e.users == 0 && time.Since(e.at) > answeredFor {
			delete(p.m, k)
		}
	}
	e := p.m[key]
	if e == nil {
		e = &paneReply{turn: make(chan struct{}, 1)}
		p.m[key] = e
	}
	e.users++
	p.mu.Unlock()
	select {
	case e.turn <- struct{}{}:
		return e, nil
	case <-ctx.Done():
		p.mu.Lock()
		e.users--
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *paneReplies) unlock(e *paneReply) {
	<-e.turn
	p.mu.Lock()
	e.users--
	p.mu.Unlock()
}

// GET /api/sessions/{id}/herdr/panes/{pane}/screen
func (s *Server) apiHerdrScreen(w http.ResponseWriter, r *http.Request) {
	pane := r.PathValue("pane")
	if !herdrPaneID.MatchString(pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid pane")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	c, sess := s.herdrConn(w, r, ctx)
	if c == nil {
		return
	}
	defer c.Close()
	agyPane := s.isAgyHerdrPane(sess.ID, pane)
	hp, hasHP := s.herdrSocks.paneOf(sess.ID, pane)
	if !hasHP || strings.TrimSpace(hp.Agent) == "" {
		if socket := s.herdrSocks.get(sess.ID); socket != "" {
			if snapCli, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second); derr == nil {
				if snap, serr := snapCli.Snapshot(ctx); serr == nil && snap != nil {
					if liveP, found := herdrSnapshotPane(snap, pane); found {
						hp = liveP
					}
				}
				_ = snapCli.Close()
			}
		}
	}
	agentKind := canonicalAgentKind(hp.Agent)
	if s.isDevinHerdrPane(sess.ID, pane) {
		agentKind = "devin"
	} else if agyPane && agentKind == "" {
		agentKind = "agy"
	}
	var full, ansiScreen, text, digest string
	var cut bool
	var err error
	var ocFocusedChoice string
	if agentKind == "opencode" {
		ansiRaw, aerr := c.ReadPaneANSI(ctx, pane, "visible", 0)
		if aerr == nil {
			ansiScreen = strings.TrimRight(strings.ReplaceAll(ansiRaw, "\r\n", "\n"), " \t\n")
			full = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(ansiScreen), ""), " \t\n")
			if s.screenMatchV2On() {
				digest = ocV2ScreenDigest(full, ansiScreen)
			} else {
				sum := sha256.Sum256(steadyScreen([]byte(full)))
				digest = hex.EncodeToString(sum[:])
			}
			text = full
			if len(text) > maxScreenBytes {
				at := len(text) - maxScreenBytes
				for at < len(text) && !utf8.RuneStart(text[at]) {
					at++
				}
				text, cut = text[at:], true
			}
			if m, ok := convo.ParseChoiceMenuFor("opencode", ansiScreen); ok && m.Kind == "opencode_horizontal" && m.Selected >= 0 && m.Selected < len(m.Options) {
				ocFocusedChoice = m.Options[m.Selected].Target
			}
		} else {
			if fb, derr := herdr.Dial(ctx, sess.Client(), s.herdrSocks.get(sess.ID)); derr == nil {
				full, text, digest, cut, err = paneScreenFullFor(ctx, fb, pane, false)
				_ = fb.Close()
			} else {
				err = aerr
			}
		}
	} else {
		full, text, digest, cut, err = paneScreenFullFor(ctx, c, pane, agyPane)
	}
	if err != nil {
		writeHerdrError(w, err)
		return
	}
	if !agyPane && !s.isDevinHerdrPane(sess.ID, pane) && !s.screenMatchV2On() {
		s.countdowns.remember(digest, []byte(full))
	}
	// Shown with the lines the terminal wrapped joined (see unwrapScreen);
	// its digest still that of the screen as shown, as an answer checks it.
	if !cut {
		text = s.herdrJoined(ctx, sess, pane, text)
	}
	resp := map[string]any{"text": text, "digest": digest, "cut": cut}
	if s.attachReadonlyApprovalFieldsWithIdentity(ctx, sess, pane, agentKind, "", hp.WorkCwd(), readonlyApprovalIdentity{
		SID:        agentSession(hp),
		TerminalID: hp.TerminalID,
		ForScreen:  true,
	}, resp) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if s.screenMatchV2On() {
		if agentKind == "" && !agyPane && !s.isDevinHerdrPane(sess.ID, pane) {
			agentKind = s.probeHerdrV2AgentKind(ctx, sess, s.herdrSocks.get(sess.ID), pane, hp, full)
		}
		if agentKind == "claude" || agentKind == "codex" || agentKind == "opencode" {
			evalScreen := full
			if agentKind == "opencode" {
				if ansiScreen != "" {
					evalScreen = ansiScreen
				} else if ac, derr := herdrDialWaitFn(ctx, sess.Client(), s.herdrSocks.get(sess.ID), 2*time.Second); derr == nil {
					if aScr, aPlain, _, aerr := readHerdrOpenCodeANSI(ctx, ac, pane); aerr == nil && aScr != "" {
						evalScreen = aScr
						aText, _, aCut := screenOf([]byte(aPlain))
						text, cut = aText, aCut
						digest = ocV2ScreenDigest(aPlain, aScr)
						resp["text"] = text
						resp["cut"] = cut
						resp["digest"] = digest
						if m, ok := convo.ParseChoiceMenuFor("opencode", aScr); ok && m.Kind == "opencode_horizontal" && m.Selected >= 0 && m.Selected < len(m.Options) {
							ocFocusedChoice = m.Options[m.Selected].Target
						}
					}
					_ = ac.Close()
				}
			}
			s.populateHerdrScreenV2(ctx, sess, s.herdrSocks.get(sess.ID), pane, agentKind, hp, evalScreen, text, digest, resp)
			if agentKind == "opencode" && resp["screen_not_ready"] != true && resp["approval_readonly"] != true {
				if ocFocusedChoice != "" {
					resp["focused_choice"] = ocFocusedChoice
				}
				if evalScreen != "" && strings.Contains(evalScreen, "\x1b[") {
					resp["ansi_text"] = clipANSIScreen(evalScreen)
				}
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, resp)
			return
		}
	}
	if agentKind == "codex" {
		cxLog := s.codexLogPathForHerdrPane(ctx, sess, s.herdrSocks.get(sess.ID), pane)
		cxMatch := s.resolveCodexPendingCall(ctx, sess, pane, cxLog)
		switch cxMatch.Status {
		case convo.InstanceOK:
			if cxMatch.CallID != "" && convo.CodexPendingCallMatchesScreen(cxMatch, full) {
				// Confirm the live screen did not change while reading the log
				// so a stale screenshot is never paired with a newer call_id.
				screenStillSame := false
				if vc, derr := herdr.Dial(ctx, sess.Client(), s.herdrSocks.get(sess.ID)); derr == nil {
					_, _, afterDigest, _, verr := paneScreenFullFor(ctx, vc, pane, false)
					_ = vc.Close()
					screenStillSame = verr == nil && afterDigest == digest
				}
				if screenStillSame {
					s.codexScreens.remember(semScreenKey(sess.ID, pane, digest), codexPaneKey(sess.ID, pane), full, cxMatch.CallID)
					resp["instance_id"] = cxMatch.CallID
					resp["instance_status"] = cxMatch.Status
					if cxMatch.Cmd != "" {
						resp["log_command"] = cxMatch.Cmd
					}
				}
			}
		case convo.InstanceNotFound:
			s.codexScreens.invalidatePane(codexPaneKey(sess.ID, pane))
		}
	}
	if ocFocusedChoice != "" {
		resp["focused_choice"] = ocFocusedChoice
	}
	if !agyPane && !s.isDevinHerdrPane(sess.ID, pane) {
		if (agentKind == "claude" || agentKind == "") && s.corraldNeedsOwnDraftUpdate(sess) {
			resp["own_draft_corrald_outdated"] = true
		}
		if (agentKind == "claude" || agentKind == "") && s.corraldSemanticNeedsOwnDraftUpdate(sess) {
			resp["own_draft_corrald_sem_outdated"] = true
		}
		if (agentKind == "claude" || agentKind == "") && !isClaudeNonToolMenu(full) {
			if sem, semOK := convo.ParseClaudePromptSemanticWithJoined(full, text); semOK {
				resp["prompt_kind"] = sem.Kind
				if info := s.resolveHerdrScreenClaudeInfo(ctx, sess, s.herdrSocks.get(sess.ID), pane, hp, sem); info.instID != "" {
					resp["instance_id"] = info.instID
					if info.status != "" {
						resp["instance_status"] = info.status
					}
					if info.status == convo.InstanceOK && len(info.toolInput) > 0 {
						if kind, primary, desc := convo.ClaudeToolInputDisplay(info.toolName, info.toolInput); primary != "" {
							resp["log_tool_name"] = info.toolName
							resp["log_command_kind"] = kind
							resp["log_command"] = primary
							if desc != "" {
								resp["log_description"] = desc
							}
						}
					}
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// herdrJoined: shown (a pane's screen as shown) with the lines the
// terminal wrapped joined, as herdr's recent_unwrapped has them (see
// unwrapScreen); shown, as it is, where that cannot be told. On a
// connection of its own: herdr answers one request on each, and closes one
// on a source it does not have (an older herdr).
func (s *Server) herdrJoined(ctx context.Context, sess *term.Session, pane, shown string) string {
	c, err := herdr.Dial(ctx, sess.Client(), s.herdrSocks.get(sess.ID))
	if err != nil {
		return shown
	}
	defer c.Close()
	j, err := c.ReadPaneSource(ctx, pane, "recent_unwrapped", 0)
	if err != nil {
		return shown
	}
	if len(j) > unwrapMax {
		j = j[len(j)-unwrapMax:]
	}
	if u, ok := unwrapScreen(shown, j); ok {
		return u
	}
	return shown
}

// POST /api/sessions/{id}/herdr/panes/{pane}/reply
// {"digest": "<of the screen the user saw>", "keys": ["1"]} or {"digest": …, "text": "…"}
// The text is typed and Enter pressed. A screen that changed since, or that
// was answered moments ago, is answered with 409 and the screen as it is;
// nothing is typed then.
//
// herdr cannot compare and type in one step: what happens on the host
// between the check and the typing (another terminal answering in that
// moment) is not seen. The gap is kept short: answers to a pane go one at a
// time, and the connection that types is open before the screen is read.
// A pane's turn is taken before connecting, so answers waiting for it hold
// no connections.
// POST /api/sessions/{id}/herdr/panes/{pane}/seen {"round":…,"session":…}
// — the pane's agent, "done" in that round of that agent session (as the
// summary said), was looked at on the agents page: no longer "done" on any
// screen of Corral's (herdr's own badge is untouched: see seenRounds).
// {"seen":false}: that round is over, and nothing changed.
func (s *Server) apiHerdrSeen(w http.ResponseWriter, r *http.Request) {
	pane := r.PathValue("pane")
	var round int64
	var session, instanceID string
	if s.exitedAgentsEnabled() {
		var b struct {
			Round      int64  `json:"round"`
			Session    string `json:"session"`
			InstanceID string `json:"instance_id"`
		}
		if err := readJSON(r, &b); err != nil || b.Round <= 0 || len(b.Session) > 128 || (b.InstanceID != "" && !validExitInstanceID(b.InstanceID)) {
			writeError(w, http.StatusBadRequest, "bad_request", "pane and round are required")
			return
		}
		round, session, instanceID = b.Round, b.Session, b.InstanceID
	} else {
		var b struct {
			Round   int64  `json:"round"`
			Session string `json:"session"`
		}
		if err := readJSON(r, &b); err != nil || b.Round <= 0 || len(b.Session) > 128 {
			writeError(w, http.StatusBadRequest, "bad_request", "pane and round are required")
			return
		}
		round, session = b.Round, b.Session
	}
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	if !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "pane and round are required")
		return
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		marked, markedExited, markedInstID, err := s.tmuxWatch.markSeenRoundInst(r.Context(), sess, pane, round, session, instanceID)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
			return
		}
		if marked {
			if s.exitedAgentsEnabled() {
				s.onInstanceMarkedSeen(sess, pane, markedInstID, markedExited)
			} else {
				s.onPaneMarkedSeen(sess, pane)
			}
		}
		writeJSON(w, http.StatusOK, map[string]bool{"seen": marked})
		return
	}
	if sess.CurrentPersistence() != store.PersistHerdr {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}
	socket := s.herdrSocks.get(sess.ID)
	if socket == "" {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}
	rs := s.herdrSocks.roundsOf(sess.ID)
	if rs == nil {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}
	if s.exitedAgentsEnabled() {
		matchedExit, exitMarked, matchedInstID, err := s.herdrSocks.markExitSeen(s, r.Context(), sess.ID, pane, instanceID, round, session)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
			return
		}
		if matchedExit {
			if exitMarked {
				s.onInstanceMarkedSeen(sess, pane, matchedInstID, true)
			}
			writeJSON(w, http.StatusOK, map[string]bool{"seen": exitMarked})
			return
		}
		if instanceID != "" {
			if liveID := s.herdrSocks.liveInstanceID(sess.ID, pane); liveID != "" && liveID != instanceID {
				writeJSON(w, http.StatusOK, map[string]bool{"seen": false})
				return
			}
		}
	}
	marked, wasHerdrDone, err := rs.markSeenWithSource(pane, round, session)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
		return
	}
	if marked {
		if s.exitedAgentsEnabled() {
			liveInst := instanceID
			if liveInst == "" {
				liveInst = s.herdrSocks.liveInstanceID(sess.ID, pane)
			}
			s.onInstanceMarkedSeen(sess, pane, liveInst, false)
		} else {
			s.onPaneMarkedSeen(sess, pane)
		}
		if wasHerdrDone {
			go s.syncHerdrSeen(sess, socket, pane)
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"seen": marked})
}

// POST /api/sessions/{id}/herdr/panes/{pane}/unread {"session":…,"instance_id":…}
// Explicitly marks a completed/idle agent pane (or exited instance) as unread
// for the current user, persisted in SQLite and synced across devices.
func (s *Server) apiHerdrUnread(w http.ResponseWriter, r *http.Request) {
	pane := r.PathValue("pane")
	var session, instanceID string
	var round int64
	if s.exitedAgentsEnabled() {
		var b struct {
			Session    string `json:"session"`
			InstanceID string `json:"instance_id"`
			Round      int64  `json:"round"`
		}
		if err := readJSON(r, &b); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
			return
		}
		if len(b.Session) > 128 || (b.InstanceID != "" && !validExitInstanceID(b.InstanceID)) || b.Round < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid session or instance_id")
			return
		}
		session, instanceID, round = b.Session, b.InstanceID, b.Round
	} else {
		var b struct {
			Session string `json:"session"`
		}
		if err := readJSON(r, &b); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
			return
		}
		if len(b.Session) > 128 {
			writeError(w, http.StatusBadRequest, "bad_request", "session is too long")
			return
		}
		session = b.Session
	}
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	if !validSessionPane(sess.CurrentPersistence(), pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "valid pane is required")
		return
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		marked, err := s.tmuxWatch.markUnreadInst(r.Context(), sess, pane, session, instanceID, round)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"unread": marked})
		return
	}
	if sess.CurrentPersistence() != store.PersistHerdr {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}
	rs := s.herdrSocks.roundsOf(sess.ID)
	if rs == nil {
		writeError(w, http.StatusConflict, "herdr_unavailable", "herdr is not available in this session")
		return
	}
	if s.exitedAgentsEnabled() {
		matchedExit, exitMarked, err := s.herdrSocks.markExitUnread(s, r.Context(), sess.ID, pane, instanceID, round, session)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
			return
		}
		if matchedExit {
			writeJSON(w, http.StatusOK, map[string]bool{"unread": exitMarked})
			return
		}
		if instanceID != "" {
			if liveID := s.herdrSocks.liveInstanceID(sess.ID, pane); liveID != "" && liveID != instanceID {
				writeJSON(w, http.StatusOK, map[string]bool{"unread": false})
				return
			}
		}
	}
	marked, err := rs.markUnread(pane, session)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"unread": marked})
}

// syncHerdrSeen mirrors a Chat Mode "seen" acknowledgment to Herdr CLI so the
// green "done" dot also clears in CLI Mode. Herdr only exposes tab-seen via
// focus commands (no headless mark_seen RPC), so when pane is currently "done"
// and not focused we briefly focus pane and immediately restore the previously
// focused pane under a per-server mutex.
func (s *Server) syncHerdrSeen(sess *term.Session, socket, pane string) {
	if sess == nil || socket == "" || !herdrPaneID.MatchString(pane) || sess.State() != term.StateRunning {
		return
	}
	// Fast-path skip if cached snapshot already shows pane is not "done" or is focused.
	if snap, ok := s.herdrSocks.snapshotOf(sess.ID); ok && snap != nil {
		if snap.FocusedPane == pane {
			return
		}
		isDone := false
		for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
			for _, p := range list {
				if p.ID == pane && p.AgentStatus == herdr.StatusDone {
					isDone = true
					break
				}
			}
			if isDone {
				break
			}
		}
		if !isDone {
			return
		}
	}

	key := s.herdrSocks.serverKeyOf(sess.ID)
	v, _ := s.herdrSeenSync.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	// Helper to run one RPC on a fresh connection when needed (herdr closes
	// connections after some errors or single-request modes).
	callOn := func(c *herdr.Client, fn func(*herdr.Client) error) (*herdr.Client, error) {
		if c != nil {
			if err := fn(c); err == nil {
				return c, nil
			}
			_ = c.Close()
		}
		c2, err := herdr.Dial(ctx, sess.Client(), socket)
		if err != nil {
			return nil, err
		}
		if err := fn(c2); err != nil {
			_ = c2.Close()
			return nil, err
		}
		return c2, nil
	}

	c, err := herdr.Dial(ctx, sess.Client(), socket)
	if err != nil {
		return
	}
	defer func() {
		if c != nil {
			_ = c.Close()
		}
	}()

	var liveSnap *herdr.Snapshot
	c, err = callOn(c, func(cl *herdr.Client) error {
		var e error
		liveSnap, e = cl.Snapshot(ctx)
		return e
	})
	if err != nil || liveSnap == nil {
		return
	}
	prevPane := liveSnap.FocusedPane
	prevWS := liveSnap.FocusedWorkspace
	if prevPane == pane {
		return
	}
	stillDone := false
	for _, list := range [][]herdr.Pane{liveSnap.Agents, liveSnap.Panes} {
		for _, p := range list {
			if p.ID == pane && p.AgentStatus == herdr.StatusDone {
				stillDone = true
				break
			}
		}
		if stillDone {
			break
		}
	}
	if !stillDone {
		return
	}

	c, err = callOn(c, func(cl *herdr.Client) error {
		return cl.FocusPane(ctx, pane)
	})
	if err != nil {
		return
	}
	if prevPane != "" {
		c, _ = callOn(c, func(cl *herdr.Client) error {
			return cl.FocusPane(ctx, prevPane)
		})
	} else if prevWS != "" {
		c, _ = callOn(c, func(cl *herdr.Client) error {
			return cl.FocusWorkspace(ctx, prevWS)
		})
	}
}

// hostNowCommand prints the host's time (unix ms; seconds where its date
// has no %N, or prints nothing for it) as a record of its own, "now=…", after what came before it.
const hostNowCommand = `sh -c 'n=$(date +%s%3N 2>/dev/null); case $n in ""|*[!0-9]*) n=$(date +%s)000;; esac; printf "now=%s\0" "$n"'`

// onGatewayClock puts times of the host's clock (unix ms, by pane) on the
// gateway's: by the host's time printed last in out (hostNowCommand), got
// when out came. nil, or no host time: nil (nothing known).
func onGatewayClock(at map[string]int64, out string, got int64) map[string]int64 {
	if at == nil {
		return nil
	}
	off, ok := hostClockAhead(out, got)
	if !ok {
		return nil
	}
	m := make(map[string]int64, len(at))
	for p, t := range at {
		m[p] = t - off
	}
	return m
}

// hostClockAhead reads hostNowCommand's answer in out, got (gateway unix ms)
// when it came: how far the host's clock is ahead of the gateway's.
func hostClockAhead(out string, got int64) (int64, bool) {
	i := strings.LastIndex(out, "now=")
	if i < 0 {
		return 0, false
	}
	v, _, _ := strings.Cut(out[i+len("now="):], "\x00")
	now, err := strconv.ParseInt(v, 10, 64)
	if err != nil || now <= 0 {
		return 0, false
	}
	if now < 1e11 { // (seconds: a date with no %N leaves it out, digits all the same)
		now *= 1000
	}
	return now - got, true // (the host ahead by; a little less than it is, by the way back)
}

func (s *Server) apiHerdrReply(w http.ResponseWriter, r *http.Request) {
	pane := r.PathValue("pane")
	var b struct {
		Digest     string   `json:"digest"`
		Keys       []string `json:"keys"`
		Text       string   `json:"text"`
		Choice     string   `json:"choice"`
		InstanceID string   `json:"instance_id"`
	}
	if err := readJSON(r, &b); err != nil || !herdrPaneID.MatchString(pane) || len(b.Digest) != 64 {
		writeError(w, http.StatusBadRequest, "bad_request", "pane, digest and an answer are required")
		return
	}
	var text string
	switch {
	case b.Text != "" && len(b.Keys) == 0:
		norm, code := replyTextCheck(b.Digest, nil, b.Text)
		if code != "" {
			switch code {
			case "text_too_long":
				writeError(w, http.StatusBadRequest, "text_too_long", "the reply text is too long")
			case "text_invalid":
				writeError(w, http.StatusBadRequest, "text_invalid", "the reply text is empty or cannot be sent")
			default:
				writeError(w, http.StatusBadRequest, "bad_request", "pane, digest and an answer are required")
			}
			return
		}
		text = norm
	case b.Text == "" && len(b.Keys) >= 1:
		for _, k := range b.Keys {
			if !replyKeys[k] {
				writeError(w, http.StatusBadRequest, "bad_request", "key not allowed: "+k)
				return
			}
		}
		if !validReplyKeys(b.Keys) {
			msg := "too many keys"
			if convo.KeysHaveDigit(b.Keys) {
				msg = "digit keys must be sent alone"
			}
			writeError(w, http.StatusBadRequest, "bad_request", msg)
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "send either keys or text")
		return
	}
	sess, socket := s.herdrSession(w, r)
	if sess == nil {
		return
	}
	s.replyToPaneWithInstance(w, r, sess, socket, pane, b.Digest, b.Keys, text, b.Choice, s.normalizeInstanceID(b.InstanceID), nil, nil)
}

// answerSettle is how long a pane's turn is held after an answer that may
// still reach it (see replyToPaneWithInstance).
const answerSettle = 3 * time.Second

// herdrDialWaitFn is herdr.DialWait (overridable in unit tests to simulate
// dial-wait contention on SSH auxiliary channels).
var herdrDialWaitFn = herdr.DialWait

type herdrAlertVerify struct {
	instanceID         string
	promptKind         string
	promptTool         string
	logPath            string
	releasedSubagentID string
}

// replyToPaneWithInstance types an answer (keys, or text and Enter) into a
// herdr pane if its screen is still the one named by digest (and, with still,
// while it says so: checked right before typing), and writes the outcome.
func (s *Server) replyToPaneWithInstance(w http.ResponseWriter, r *http.Request, sess *term.Session, socket, pane, digest string, keys []string, text, wantChoice, wantInstanceID string, still func(context.Context, *herdr.Client, string) bool, alertBind *herdrAlertVerify) {
	// Bound to the login: signing out (or being signed out) cancels an
	// answer still waiting or connecting, and it is checked once more right
	// before typing.
	expiry, err := s.auth.LoginExpiry(r.Context(), loginHash(r))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), expiry)
	defer cancel()
	ctx, cancelStep := context.WithTimeout(ctx, 10*time.Second)
	defer cancelStep()
	untrack := s.trackPending(currentUser(r).ID, &liveSocket{loginHash: loginHash(r), hostID: sess.HostID, cancel: cancel})
	defer untrack()
	replyRW := newReplyRefusalWriter(w)
	w = replyRW
	refAgent := ""
	if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
		refAgent = hp.Agent
	}
	if s.isDevinHerdrPane(sess.ID, pane) {
		refAgent = "devin"
	} else if s.isAgyHerdrPane(sess.ID, pane) && refAgent == "" {
		refAgent = "agy"
	}
	refStage := "pre_submit"
	refKeysSent := 0
	refReason := ""
	refScreenText := ""
	refAgentVersion := ""
	var refLogExpected *ReplyRefusalLogExpected
	defer func() {
		status, errCode, errMsg, errDetail := replyRW.parsedError()
		if status >= 400 && status != http.StatusUnauthorized && status != http.StatusBadRequest {
			reason := refReason
			if reason == "" {
				reason = errDetail
			}
			if reason == "" {
				reason = errCode
			}
			if reason == "herdr_busy" {
				reason = "busy"
			}
			if reason != "" {
				var uid int64
				if u := currentUser(r); u != nil {
					uid = u.ID
				}
				rec := ReplyRefusalRecord{
					UserID:        uid,
					HostID:        sess.HostID,
					HostName:      sess.HostName,
					Pane:          pane,
					Agent:         refAgent,
					AgentVersion:  refAgentVersion,
					GateType:      "herdr",
					Stage:         refStage,
					Reason:        reason,
					ErrorCode:     errCode,
					ErrorMessage:  errMsg,
					ParserVersion: convo.PromptSemanticVersion,
					KeysSent:      refKeysSent,
					ScreenText:    refScreenText,
					LogExpected:   refLogExpected,
				}
				s.enrichReplyRefusalFromSession(sess, pane, &rec)
				if s.enqueueReplyRefusal(rec) {
					replyRW.markRefusalRecorded()
				}
			}
		}
		replyRW.writeResponse()
	}()
	lock, err := s.replies.lock(ctx, s.convoReplyKey(sess, pane)) // (the pane's, whichever connection: as the conversation's answer)
	if err != nil {
		writeError(w, http.StatusTooManyRequests, "herdr_busy", "an earlier answer to this pane is still under way")
		return
	}
	locked := true
	release := func() {
		if locked {
			locked = false
			s.replies.unlock(lock)
		}
	}
	defer release()
	// (One thing at a time to a pane: a message from the agents page, its
	// keys, or an answer. Two at once would interleave: a message's text, an
	// answer's Enter.)
	turn, ok := convoSending.take(ctx, convoTurnKey(sess.ID, pane))
	if !ok {
		writeError(w, http.StatusTooManyRequests, "herdr_busy", "an earlier answer to this pane is still under way")
		return
	}
	defer func() { turn() }() // (once only: given back below, as soon as it may be)
	reader := herdrDialWait(w, ctx, sess, socket, 2*time.Second)
	if reader == nil {
		return
	}
	typer := herdrDialWait(w, ctx, sess, socket, 2*time.Second)
	if typer == nil {
		reader.Close()
		return
	}
	defer typer.Close()
	hp, hasHP := s.herdrSocks.paneOf(sess.ID, pane)
	agentHint := hp.Agent
	// If watcher has no pane/agent metadata yet, query live herdr snapshot
	// over the forwarded Unix socket (zero SSH execs) BEFORE deciding agent
	// kind or screen read mode so stale agyPanes markers never override a live
	// Claude pane.
	if !hasHP || strings.TrimSpace(agentHint) == "" {
		if snapCli, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second); derr == nil {
			if snap, serr := snapCli.Snapshot(ctx); serr == nil && snap != nil {
				if liveP, found := herdrSnapshotPane(snap, pane); found {
					hp, hasHP = liveP, true
					agentHint = liveP.Agent
				}
			}
			_ = snapCli.Close()
		}
	}
	agentKind := canonicalAgentKind(agentHint)
	if agentKind != "" && agentKind != "agy" {
		s.noteAgyPane(sess.ID, pane, false)
	}
	devinPane := isDevinAgent(agentHint) || s.isDevinHerdrPane(sess.ID, pane)
	if devinPane {
		agentKind = "devin"
	}
	// Only treat a pane as confirmed agy when live watcher/snapshot reports
	// agy (never trust a potentially stale agyPanes marker to skip Claude
	// verification). cachedAgyHint is used only for screen read mode.
	agyPane := !devinPane && isAgyAgent(agentHint)
	if agyPane {
		agentKind = "agy"
	}
	if agentKind != "" {
		refAgent = agentKind
	}
	cachedAgyHint := false
	if !agyPane && !devinPane && agentKind == "" {
		if v, ok := s.agyPanes.Load(sess.ID + "\x00" + pane); ok && v.(bool) {
			cachedAgyHint = true
		}
	}
	if agyPane || devinPane {
		reader.Close()
		refReason = errCodeApprovalTerminalOnly
		writeApprovalTerminalOnly(w)
		return
	}
	if agentKind == "opencode" {
		if s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
			SID:        agentSession(hp),
			TerminalID: hp.TerminalID,
		}) {
			reader.Close()
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
	} else if agentKind != "" && agentKind != "claude" && agentKind != "codex" {
		reader.Close()
		refReason = errCodeApprovalTerminalOnly
		writeApprovalTerminalOnly(w)
		return
	}
	readAsAgy := false
	readAsOCAnsi := agentKind == "opencode"
	var fullShown, menuInitScreen, shown, shownDigest string
	var shownCut bool
	if readAsOCAnsi {
		ansiRaw, aerr := reader.ReadPaneANSI(ctx, pane, "visible", 0)
		if aerr != nil {
			fullShown, shown, shownDigest, shownCut, err = paneScreenFullFor(ctx, reader, pane, false)
			menuInitScreen = fullShown
		} else {
			ansiRaw = strings.TrimRight(strings.ReplaceAll(ansiRaw, "\r\n", "\n"), " \t\n")
			menuInitScreen = ansiRaw
			fullShown = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(ansiRaw), ""), " \t\n")
			if s.screenMatchV2On() {
				shownDigest = ocV2ScreenDigest(fullShown, menuInitScreen)
			} else {
				sum := sha256.Sum256(steadyScreen([]byte(fullShown)))
				shownDigest = hex.EncodeToString(sum[:])
			}
			shown = fullShown
			if len(shown) > maxScreenBytes {
				at := len(shown) - maxScreenBytes
				for at < len(shown) && !utf8.RuneStart(shown[at]) {
					at++
				}
				shown, shownCut = shown[at:], true
			}
		}
	} else {
		fullShown, shown, shownDigest, shownCut, err = paneScreenFullFor(ctx, reader, pane, readAsAgy)
		menuInitScreen = fullShown
	}
	if err != nil {
		reader.Close()
		writeHerdrError(w, err)
		return
	}
	refScreenText = fullShown
	defer reader.Close()
	screen := map[string]any{"text": shown, "digest": shownDigest, "cut": shownCut}
	if readAsOCAnsi && menuInitScreen != "" {
		if m, ok := convo.ParseChoiceMenuFor("opencode", menuInitScreen); ok && m.Kind == "opencode_horizontal" && m.Selected >= 0 && m.Selected < len(m.Options) {
			screen["focused_choice"] = m.Options[m.Selected].Target
		}
	}
	if !agyPane && !devinPane && !s.screenMatchV2On() {
		s.countdowns.remember(shownDigest, []byte(fullShown))
	}
	reqInstID := s.normalizeInstanceID(wantInstanceID)
	if reqInstID == "" && alertBind != nil {
		if alertBind.releasedSubagentID != "" {
			reqInstID = convo.FormatReleasedSubagentInstanceID(alertBind.releasedSubagentID)
		} else {
			reqInstID = s.normalizeInstanceID(alertBind.instanceID)
		}
	}
	if s.screenMatchV2On() && still == nil {
		if agentKind == "" && !agyPane && !devinPane {
			agentKind = s.probeHerdrV2AgentKind(ctx, sess, socket, pane, hp, fullShown)
		}
		if agentKind == "claude" || agentKind == "codex" || agentKind == "opencode" {
			_ = reader.Close()
			evalShown := fullShown
			if agentKind == "opencode" {
				if readAsOCAnsi && menuInitScreen != "" {
					evalShown = menuInitScreen
				} else if ac, derr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second); derr == nil {
					// Herdr serves one RPC per connection: dial a fresh client
					// when an unlabeled pane is discovered to be OpenCode.
					if aScr, aPlain, _, aerr := readHerdrOpenCodeANSI(ctx, ac, pane); aerr == nil && aScr != "" {
						evalShown = aScr
						shownDigest = ocV2ScreenDigest(aPlain, aScr)
					}
					_ = ac.Close()
				}
			}
			s.replyToPaneV2(w, r, ctx, sess, socket, pane, agentKind, hp, digest, evalShown, shown, shownDigest, shownCut, keys, text, wantChoice, reqInstID, typer, lock, release, &turn, &refStage, &refKeysSent, &refReason, &refScreenText)
			return
		}
		if agentKind == "" {
			_ = reader.Close()
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
	}
	liveCodexCallID := ""
	liveCodexCellID := ""
	liveCodexToolName := ""
	liveCodexCmd := ""
	codexStateHash := ""
	codexLogPath := ""
	codexAgentSID := ""
	var liveCodexProc *convoProc
	if agentKind == "codex" {
		codexStateHash = codexDedupStateHash(fullShown, keys, text)
		liveCodexProc = s.codexFrontForHerdrPane(ctx, sess, socket, pane)
		if liveCodexProc != nil {
			codexLogPath = liveCodexProc.log
			codexAgentSID = strings.TrimSpace(liveCodexProc.sid)
		}
		cxMatch, cxCellID := s.verifyCodexLiveCallWithCell(ctx, sess, pane, codexLogPath, reqInstID)
		switch cxMatch.Status {
		case convo.InstanceAnswered:
			if reqInstID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				writeErrorExtra(w, http.StatusConflict, "already_answered", "this prompt was already answered", screen)
				return
			}
		case convo.InstanceSuperseded:
			if reqInstID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
				return
			}
		case convo.InstanceOK:
			if reqInstID != "" && cxMatch.CallID != reqInstID {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
				return
			}
			if convo.CodexPendingCallMatchesScreen(cxMatch, fullShown) {
				liveCodexCallID = cxMatch.CallID
				liveCodexCellID = cxCellID
				liveCodexToolName = cxMatch.Name
				if !isQuestionToolName(cxMatch.Name) {
					liveCodexCmd = cxMatch.Cmd
				}
				if liveCodexCallID != "" {
					screen["instance_id"] = liveCodexCallID
					if cxMatch.Cmd != "" {
						screen["log_command"] = cxMatch.Cmd
					}
				}
			} else if reqInstID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
				return
			}
		case convo.InstanceLogUnreadable:
			// Unreadable or absent log: fall back strictly to exact digest matching.
		default:
			// Readable log returned InstanceAmbiguous or InstanceNotFound:
			// never fall back to digest matching when the reply carried an instance_id.
			if reqInstID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), reqInstID)
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", screen)
				return
			}
		}
	}
	verifiedDigest := digest
	if shownDigest != digest {
		codexResized := agentKind == "codex" && reqInstID != "" && liveCodexCallID != "" &&
			s.codexScreens.matchesResize(semScreenKey(sess.ID, pane, digest), fullShown, reqInstID, liveCodexCallID)
		if codexResized {
			verifiedDigest = shownDigest
		} else if agyPane || devinPane || !s.countdowns.matches(digest, []byte(fullShown), time.Now()) {
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", screen)
			return
		}
	}
	dedupInstID := reqInstID
	if dedupInstID == "" && liveCodexCallID != "" {
		dedupInstID = liveCodexCallID
	}
	// Item 14 + N4: When v2 switches are OFF, keep exact b2267e81 dedup order
	// and pane-wide key (empty agentSession). When enabled, Claude herdr paths
	// defer 10-second dedup until AFTER the live foreground Claude probe resolves
	// verifiedClaude.sid so stale herdr pane cache never blocks a newly switched
	// Claude session.
	deferClaudeDedup := s.verbatimCallIDs() && !agyPane && !devinPane && (agentKind == "claude" || agentKind == "")
	if !deferClaudeDedup {
		dedupAgentSID := codexAgentSID
		if dedupAgentSID == "" {
			dedupAgentSID = strings.TrimSpace(agentSession(hp))
		}
		dedupKeySID := s.dedupAgentSession(dedupAgentSID)
		if time.Since(lock.at) < answeredFor &&
			(lock.repeats(digest, dedupKeySID, dedupInstID, codexStateHash) || lock.repeats(shownDigest, dedupKeySID, dedupInstID, codexStateHash)) {
			writeErrorExtra(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering", screen)
			return
		}
	}
	if _, err := s.auth.CheckLogin(ctx, loginHash(r)); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	if still != nil && !still(ctx, reader, fullShown) {
		writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
		return
	}
	var menuWant string
	_ = reader.Close()
	if text == "" && convo.KeysHaveDigit(keys) && !convo.IsMenuDigitKeys(keys) {
		writeErrorExtra(w, http.StatusBadRequest, "bad_request", "digit keys must be sent alone", screen)
		return
	}
	if text == "" && convo.KeysHaveOwnDraftClear(keys) && s.corraldNeedsOwnDraftUpdate(sess) {
		writeHerdrReplyRefusal(w, &herdrReplyRefusal{
			status: http.StatusConflict,
			code:   "cannot_verify",
			detail: "own_draft_corrald_outdated",
			msgEn:  "The corrald agent on this host is outdated; update it to edit drafts here, or edit in the terminal.",
			msgZh:  "这台主机上的组件版本较旧，更新后才能在这里修改草稿；现在可以在终端里修改",
		})
		return
	}
	isEscOnly := text == "" && len(keys) == 1 && keys[0] == "esc"
	isSubmitAction := text != "" || keysHasEnter(keys) || convo.KeysHaveDigit(keys) || keysHasSpace(keys) || convo.KeysHaveOwnDraftClear(keys)
	var liveSem *convo.PromptSemantic
	semParsed := false
	isNonToolMenu := false
	if !agyPane && !devinPane && (agentKind == "claude" || agentKind == "") {
		isNonToolMenu = isClaudeNonToolMenu(fullShown)
		if !isNonToolMenu {
			liveSem, semParsed = convo.ParseClaudePromptSemantic(fullShown)
			if semParsed && liveSem.TopClipped && !isEscOnly {
				writeHerdrReplyRefusal(w, &herdrReplyRefusal{
					status: http.StatusConflict,
					code:   "cannot_verify",
					detail: "clipped_unverifiable",
					msgEn:  "Cannot confirm the command to approve because the prompt is clipped; check and answer in the terminal.",
					msgZh:  "审批提示内容已被截断，无法核对要批准的命令，请到终端查看并回复",
				})
				return
			}
		}
		if text == "" && convo.KeysHaveOwnDraftClear(keys) && (!semParsed || !convo.IsSemanticCursorOnOwnRow(liveSem)) {
			writeErrorExtra(w, http.StatusConflict, "state_changed", "cursor is not on the custom input row; look again before answering", screen)
			return
		}
	}
	runMenuCheck := func() bool {
		if text == "" && len(keys) > 0 && (devinPane || keysHasEnter(keys) || convo.IsMenuDigitKeys(keys)) {
			var code, msg string
			var ok bool
			// Verify against the same full screen input whose digest was served to
			// the page, so >64 KiB truncated screens do not fail digest re-checking.
			menuWant, code, msg, ok = s.replyMenuTargetForScreen(agentKind, []byte(menuInitScreen), verifiedDigest, keys, wantChoice)
			if !ok {
				writeErrorExtra(w, http.StatusConflict, code, msg, screen)
				return false
			}
		}
		return true
	}
	menuChecked := false
	if alertBind == nil || alertBind.instanceID == "" {
		if !runMenuCheck() {
			return
		}
		menuChecked = true
	}
	// Pre-submit verification for Claude Code (and unknown-agent panes where
	// watcher/snapshot have no Agent metadata yet):
	//   - Lightweight re-locate of the foreground Claude process (pid, start,
	//     sessions/<pid>.json sessionId, log) merged with the log tail read in
	//     one remote invocation; clears stale locate cache when no foreground
	//     Claude process is found.
	//   - Non-tool Claude menus (folder trust, login, update, exit, /model)
	//     have no pending tool_use and do not require sessions/<pid>.json,
	//     but MUST still confirm a live foreground Claude Code process by
	//     process identity (/proc on Linux, or herdr pane.process_info on
	//     non-/proc hosts; fail-closed otherwise) alongside screen menu
	//     verification.
	//   - Non-/proc hosts (macOS, BSD) fall back to verifying the pending
	//     tool_use in the non-symlink project log for herdr's UUID session id
	//     (or herdr pane.process_info for non-tool menus), failing closed when
	//     unverifiable.
	//   - Fails closed with bilingual (EN + ZH) reasons when no verified
	//     foreground Claude process or pending tool_use / released-subagent
	//     instance can be confirmed.
	var verifiedClaude verifiedClaudeReply
	var probedOCPID, probedOCStart int64
	if !agyPane && !devinPane && ((agentKind == "claude" && isSubmitAction) || agentKind == "" || agentKind == "opencode") {
		if hp.ID == "" {
			hp.ID = pane
		}
		herdrSID := normalizeSessionID(agentSession(hp))

		notifyTimingMu.RLock()
		hasLogHook := alertInstanceLogHook != nil
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()

		var probe herdrClaudeProbeResult
		probed := false
		if hasProbeHook || !hasLogHook {
			probe, probed = s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, claudeInstanceTailBytes)
		}

		if agentKind == "opencode" {
			if probed && !probe.noProc {
				if probe.fgClaude != nil || probe.fgClaudeNoSess != nil || canonicalAgentKind(probe.otherFGAgent) != "opencode" || probe.otherFGPID <= 0 {
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}
				probedOCPID, probedOCStart = probe.otherFGPID, probe.otherFGStart
				if s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
					SID:        agentSession(hp),
					PID:        probedOCPID,
					Start:      probedOCStart,
					TerminalID: hp.TerminalID,
				}) {
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}
			} else if !probed {
				if hasProbeHook || (sess != nil && sess.Client() != nil) {
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}
			}
		} else {
			if probed && !probe.noProc {
				if probe.fgClaude != nil {
					agentKind = "claude"
					hp.Agent = "claude"
					cachedAgyHint = false
					s.noteAgyPane(sess.ID, pane, false)
					termID := sanitizeTermID(hp.TerminalID)
					s.locatedProcEverywhereWithBoot(sess, pane, probe.fgClaude.pid, probe.fgClaude.start, "claude", probe.fgClaude.sid, probe.fgClaude.log, termID, probe.bootID, probe.scanAt)
					if herdrSID != "" && !strings.EqualFold(herdrSID, probe.fgClaude.sid) {
						infoNow := s.paneTrackedSession(sess, sess.ID, hp)
						if infoNow.HasLocated && !infoNow.has(herdrSID) {
							if proven, _ := s.proveLaggingHerdrSID(ctx, sess, socket, pane, termID, herdrSID, probe); proven {
								s.noteProvenAliasEverywhere(sess, pane, probe.fgClaude.pid, probe.fgClaude.start, herdrSID, termID, probe.bootID, probe.scanAt)
							}
						}
					}
				} else if probe.fgClaudeNoSess != nil {
					agentKind = "claude"
					hp.Agent = "claude"
					cachedAgyHint = false
					s.noteAgyPane(sess.ID, pane, false)
				} else {
					s.clearLocatedProcEverywhere(sess, pane, probe.scanAt)
					if agentKind == "" && probe.otherFGAgent != "" {
						agentKind = canonicalAgentKind(probe.otherFGAgent)
						refAgent = agentKind
						if agentKind == "devin" || agentKind == "agy" {
							refReason = errCodeApprovalTerminalOnly
							writeApprovalTerminalOnly(w)
							return
						}
						if agentKind == "opencode" {
							probedOCPID, probedOCStart = probe.otherFGPID, probe.otherFGStart
							if probedOCPID <= 0 || s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, readonlyApprovalIdentity{
								SID:        agentSession(hp),
								PID:        probedOCPID,
								Start:      probedOCStart,
								TerminalID: hp.TerminalID,
							}) {
								refReason = errCodeApprovalTerminalOnly
								writeApprovalTerminalOnly(w)
								return
							}
						} else if agentKind != "" && agentKind != "codex" && agentKind != "claude" {
							refReason = errCodeApprovalTerminalOnly
							writeApprovalTerminalOnly(w)
							return
						}
					}
				}
			}
			if agentKind != "" {
				refAgent = agentKind
			}

			// Non-submit keys (such as Esc, arrows, Tab) on an initially unlabeled
			// pane must NEVER bypass foreground identification: if probing still
			// did not confirm an allowed agent (claude, codex, or verified non-A+
			// opencode), fail closed with approval_terminal_only before sending keys.
			if !isSubmitAction {
				if agentKind == "" || (agentKind != "claude" && agentKind != "codex" && agentKind != "opencode") {
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}
			} else {
				looksLikeClaude := semParsed || isNonToolMenu || isClaudeLikePromptScreen(fullShown) || (probed && probe.claudeUnreadable)
				if agentKind == "" && cachedAgyHint && !looksLikeClaude {
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}
				needClaudeVerify := agentKind == "claude" || semParsed || (agentKind == "" && probed && looksLikeClaude)
				if !needClaudeVerify && agentKind == "" {
					if !probed {
						writeHerdrReplyRefusal(w, &herdrReplyRefusal{
							status: http.StatusConflict,
							code:   "cannot_verify",
							detail: "agent_unverified",
							msgEn:  "Cannot verify which agent is running in this pane; check and answer in the terminal.",
							msgZh:  "无法确认该窗格当前运行的智能体，无法核对命令，请到终端查看并回复",
						})
						return
					}
					refReason = errCodeApprovalTerminalOnly
					writeApprovalTerminalOnly(w)
					return
				}

				if needClaudeVerify && isNonToolMenu {
					if !probed {
						writeHerdrReplyRefusal(w, &herdrReplyRefusal{
							status: http.StatusConflict,
							code:   "cannot_verify",
							detail: "locate_unreadable",
							msgEn:  "Cannot verify the live Claude Code process in this pane; check and answer in the terminal.",
							msgZh:  "无法定位该窗格当前的 Claude Code 进程以核对提示，请到终端查看并回复",
						})
						return
					}
					if probe.noProc {
						pi := s.herdrPaneProcessInfoForReply(ctx, sess, socket, pane)
						fgPID, ok := findNoProcForegroundClaudePID(pi)
						if !ok {
							writeHerdrReplyRefusal(w, &herdrReplyRefusal{
								status: http.StatusConflict,
								code:   "cannot_verify",
								detail: "no_claude_process",
								msgEn:  "No foreground Claude Code process was confirmed in this pane; check and answer in the terminal.",
								msgZh:  "该窗格未确认到前台 Claude Code 进程，无法核对提示，请到终端查看并回复",
							})
							return
						}
						verifiedClaude = verifiedClaudeReply{
							required:    true,
							verified:    true,
							nonToolMenu: true,
							noProc:      true,
							pid:         fgPID,
							termID:      sanitizeTermID(hp.TerminalID),
						}
					} else {
						fg := probe.foregroundClaudeProc()
						if fg == nil {
							writeHerdrReplyRefusal(w, &herdrReplyRefusal{
								status: http.StatusConflict,
								code:   "cannot_verify",
								detail: "no_claude_process",
								msgEn:  "No foreground Claude Code process was found in this pane; check and answer in the terminal.",
								msgZh:  "该窗格未检测到前台 Claude Code 进程，无法核对提示，请到终端查看并回复",
							})
							return
						}
						verifiedClaude = verifiedClaudeReply{
							required:    true,
							verified:    true,
							nonToolMenu: true,
							noProc:      false,
							pid:         fg.pid,
							start:       fg.start,
							bootID:      probe.bootID,
							termID:      sanitizeTermID(hp.TerminalID),
						}
					}
				} else if needClaudeVerify {
					if probed && !probe.noProc && probe.fgClaude == nil {
						writeHerdrReplyRefusal(w, &herdrReplyRefusal{
							status: http.StatusConflict,
							code:   "cannot_verify",
							detail: "no_claude_process",
							msgEn:  "No foreground Claude Code process was found in this pane; check and answer in the terminal.",
							msgZh:  "该窗格未检测到前台 Claude Code 进程，无法核对要批准的命令，请到终端查看并回复",
						})
						return
					}
					if !semParsed {
						writeHerdrReplyRefusal(w, &herdrReplyRefusal{
							status: http.StatusConflict,
							code:   "cannot_verify",
							detail: "prompt_unverifiable",
							msgEn:  "Cannot identify and verify the Claude Code prompt on this screen; check and answer in the terminal.",
							msgZh:  "无法识别并核对当前屏幕上的 Claude Code 审批提示，请到终端查看并回复",
						})
						return
					}
					if !probed && !hasLogHook {
						writeHerdrReplyRefusal(w, &herdrReplyRefusal{
							status: http.StatusConflict,
							code:   "cannot_verify",
							detail: "locate_unreadable",
							msgEn:  "Cannot verify the live Claude Code process in this pane; check and answer in the terminal.",
							msgZh:  "无法定位该窗格当前的 Claude Code 进程以核对命令，请到终端查看并回复",
						})
						return
					}

					if strings.TrimSpace(liveSem.AgentType) != "" {
						// Subagent approval ("· from the <type> agent"): must match an
						// active released-subagent hook instance (and not conflict with
						// the pane's current Claude session/process).
						hpForResolve := hp
						hpForResolve.Agent = "claude"
						if !(probed && probe.noProc) {
							if _, conflict := s.resolveClaudeLogForPane(sess, sess.ID, hpForResolve); conflict != "" {
								if alertBind != nil && alertBind.instanceID != "" {
									writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
									return
								}
								writeHerdrReplyRefusal(w, &herdrReplyRefusal{
									status: http.StatusConflict,
									code:   "cannot_verify",
									detail: conflict,
									msgEn:  "Cannot verify the subagent approval because the Claude Code session or process in this pane changed. Check and answer in the terminal.",
									msgZh:  "该窗格的 Claude Code 会话或进程已变化，无法核对子代理审批命令，请到终端查看并回复",
								})
								return
							}
						}
						pctx := s.permSessionCtx(sess, pane)
						if probed && !probe.noProc && probe.fgClaude != nil {
							pctx.ProcPID = probe.fgClaude.pid
							pctx.ProcStart = probe.fgClaude.start
							if probe.bootID != "" {
								pctx.BootID = probe.bootID
							}
						}
						match := s.permHooks.matchReleasedSubagent(pctx, liveSem)
						if alertBind != nil && alertBind.instanceID != "" {
							if match.Status != convo.InstanceOK || match.ID != alertBind.instanceID {
								writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
								return
							}
						}
						if match.Status != convo.InstanceOK {
							detail := "subagent_instance_not_found"
							msgEn := "No matching pending subagent permission request was found; check and answer in the terminal."
							msgZh := "未找到对应的待审批子代理权限请求，无法核对命令，请到终端查看并回复"
							if match.Status == convo.InstanceAmbiguous {
								detail = "subagent_instance_ambiguous"
								msgEn = "Multiple pending subagent permission requests match this prompt; check and answer in the terminal."
								msgZh = "存在多个匹配的子代理权限请求，无法唯一确认此卡片，请到终端查看并回复"
							}
							writeHerdrReplyRefusal(w, &herdrReplyRefusal{
								status: http.StatusConflict,
								code:   "cannot_verify",
								detail: detail,
								msgEn:  msgEn,
								msgZh:  msgZh,
							})
							return
						}
						if still == nil && (alertBind == nil || alertBind.instanceID == "") {
							if wantInstanceID == "" {
								writeHerdrReplyRefusal(w, &herdrReplyRefusal{
									status: http.StatusConflict,
									code:   "cannot_verify",
									detail: "missing_instance_id",
									msgEn:  "Cannot verify which Claude Code approval instance this reply targets; check and answer in the terminal.",
									msgZh:  "缺少待审批实例编号，无法核对此回复对应的是哪次 Claude Code 审批，请到终端查看并回复",
								})
								return
							}
							if wantInstanceID != match.ID {
								writeHerdrReplyRefusal(w, &herdrReplyRefusal{
									status: http.StatusConflict,
									code:   "cannot_verify",
									detail: "instance_changed",
									msgEn:  "The pending Claude Code approval changed since this dialog opened; check and answer in the terminal.",
									msgZh:  "待审批的 Claude Code 请求自打开对话框后已变化，请到终端查看并回复",
								})
								return
							}
						}
						relReqID, _ := convo.ParseReleasedSubagentInstanceID(match.ID)
						vc := verifiedClaudeReply{
							required:      true,
							verified:      true,
							noProc:        probed && probe.noProc,
							instID:        match.ID,
							relSubagentID: relReqID,
							termID:        sanitizeTermID(hp.TerminalID),
							sem:           liveSem,
						}
						if probed && !probe.noProc && probe.fgClaude != nil {
							vc.pid = probe.fgClaude.pid
							vc.start = probe.fgClaude.start
							vc.sid = probe.fgClaude.sid
							vc.bootID = probe.bootID
						}
						verifiedClaude = vc
					} else {
						var logPath, conflict string
						var initRaw []byte
						var initOK bool
						var initSize int64
						if probed && probe.noProc {
							// Non-/proc host (macOS, BSD): verify against the sole
							// non-symlink project log for herdr's UUID session ID.
							logPath = probe.noProcLog
							if probe.logOK && logPath != "" {
								initRaw, initOK, initSize = probe.logBytes, true, probe.logSize
							}
						} else {
							hpForResolve := hp
							hpForResolve.Agent = "claude"
							logPath, conflict = s.resolveClaudeLogForPane(sess, sess.ID, hpForResolve)
							if conflict == "" && logPath == "" && hasLogHook && !hasProbeHook && alertBind != nil && alertBind.logPath != "" {
								logPath = alertBind.logPath
							}
							if conflict != "" {
								if alertBind != nil && alertBind.instanceID != "" {
									writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
									return
								}
								writeHerdrReplyRefusal(w, &herdrReplyRefusal{
									status: http.StatusConflict,
									code:   "cannot_verify",
									detail: conflict,
									msgEn:  "Cannot verify the command to approve because the Claude Code session or process in this pane changed. Check and answer in the terminal.",
									msgZh:  "该窗格的 Claude Code 会话或进程已变化，无法核对要批准的命令，请到终端查看并回复",
								})
								return
							}
							if probed && probe.fgClaude != nil && probe.logOK && probe.fgClaude.log == logPath {
								initRaw, initOK, initSize = probe.logBytes, true, probe.logSize
							}
						}
						if alertBind != nil && alertBind.instanceID != "" {
							// Merged alert instance verification: reuse the probe's
							// log tail directly (zero extra SSH calls) and return 410
							// alert_gone if the bound instance is no longer pending.
							if strings.TrimSpace(logPath) == "" {
								writeHerdrReplyRefusal(w, &herdrReplyRefusal{
									status:    http.StatusConflict,
									code:      "cannot_verify",
									detail:    "log_unavailable",
									msgEn:     "Cannot locate the current Claude Code session log to verify the command. Check and answer in the terminal.",
									msgZh:     "无法定位当前 Claude Code 会话日志以核对命令，请到终端查看并回复",
									refusalAs: "log_unavailable",
								})
								return
							}
							raw, ok := initRaw, initOK
							if !ok {
								raw, ok = s.readClaudeLogTailForAlert(ctx, sess, logPath)
							}
							if !ok {
								writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
								return
							}
							usedTail := claudeInstanceTailBytes
							chk := s.verifyClaudeToolUsePendingRaw(raw, alertBind.instanceID, convo.PromptKind(alertBind.promptKind), alertBind.promptTool)
							if chk.Status == convo.InstanceNotFound && (initSize > int64(claudeInstanceTailBytes) || len(raw) >= claudeInstanceTailBytes) {
								usedTail = s.expandedClaudeTailSize(sess, pane, logPath, initSize)
								if expRaw, expOK := s.readClaudeLogTailBytesForAlert(ctx, sess, logPath, usedTail); expOK {
									raw = expRaw
									chk = s.verifyClaudeToolUsePendingRaw(raw, alertBind.instanceID, convo.PromptKind(alertBind.promptKind), alertBind.promptTool)
								}
							}
							if exp := logExpectedFromClaudeCheck(chk); exp != nil {
								refLogExpected = exp
							}
							if chk.Version != "" {
								refAgentVersion = chk.Version
							}
							if !chk.OK() || !convo.ClaudeToolInputMatchesPromptVersion(chk.ToolName, chk.ToolInput, chk.CWD, chk.Version, liveSem) {
								writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
								return
							}
							vc := verifiedClaudeReply{
								required:    true,
								verified:    true,
								noProc:      probed && probe.noProc,
								instID:      alertBind.instanceID,
								logPath:     logPath,
								tailBytes:   usedTail,
								termID:      sanitizeTermID(hp.TerminalID),
								sem:         liveSem,
								logExpected: logExpectedFromClaudeCheck(chk),
							}
							if probed && probe.noProc {
								vc.sid = probe.noProcSID
							} else if probed && probe.fgClaude != nil {
								vc.pid = probe.fgClaude.pid
								vc.start = probe.fgClaude.start
								vc.sid = probe.fgClaude.sid
								vc.bootID = probe.bootID
							}
							verifiedClaude = vc
						} else {
							vc, ref := s.verifyClaudePromptLogInstance(ctx, sess, pane, logPath, initRaw, initOK, initSize, liveSem)
							if ref != nil {
								if ref.refusalAs != "" {
									refReason = ref.refusalAs
								}
								if ref.logExpected != nil {
									refLogExpected = ref.logExpected
									if ref.logExpected.Version != "" {
										refAgentVersion = ref.logExpected.Version
									}
								}
								writeHerdrReplyRefusal(w, ref)
								return
							}
							if vc.logExpected != nil {
								refLogExpected = vc.logExpected
								if vc.logExpected.Version != "" {
									refAgentVersion = vc.logExpected.Version
								}
							}
							liveInstToken := vc.instID
							if liveInstToken == "" && vc.ambiguous && len(vc.candidates) > 0 {
								liveInstToken = herdrAmbiguousInstanceToken(vc.candidates)
							}
							if still == nil {
								if wantInstanceID == "" {
									writeHerdrReplyRefusal(w, &herdrReplyRefusal{
										status: http.StatusConflict,
										code:   "cannot_verify",
										detail: "missing_instance_id",
										msgEn:  "Cannot verify which Claude Code approval instance this reply targets; check and answer in the terminal.",
										msgZh:  "缺少待审批实例编号，无法核对此回复对应的是哪次 Claude Code 审批，请到终端查看并回复",
									})
									return
								}
								if liveInstToken == "" || wantInstanceID != liveInstToken {
									writeHerdrReplyRefusal(w, &herdrReplyRefusal{
										status: http.StatusConflict,
										code:   "cannot_verify",
										detail: "instance_changed",
										msgEn:  "The pending Claude Code approval changed since this dialog opened; check and answer in the terminal.",
										msgZh:  "待审批的 Claude Code 请求自打开对话框后已变化，请到终端查看并回复",
									})
									return
								}
							}
							vc.noProc = probed && probe.noProc
							if probed && probe.noProc {
								vc.sid = probe.noProcSID
							} else if probed && probe.fgClaude != nil {
								vc.pid = probe.fgClaude.pid
								vc.start = probe.fgClaude.start
								vc.sid = probe.fgClaude.sid
								vc.bootID = probe.bootID
							}
							vc.termID = sanitizeTermID(hp.TerminalID)
							verifiedClaude = vc
						}
					}
				}
			}
		}
	}
	// B14: When v2 switches are enabled, Esc cancellation on Claude herdr panes
	// must also resolve the live foreground Claude session ID (never falling
	// back to stale herdr pane cache) for 10-second dedup and lock recording.
	escProbedSID := ""
	if deferClaudeDedup && isEscOnly {
		herdrSID := normalizeSessionID(agentSession(hp))
		notifyTimingMu.RLock()
		hasLogHook := alertInstanceLogHook != nil
		hasProbeHook := herdrReplyProbeHook != nil
		notifyTimingMu.RUnlock()
		if hasProbeHook || !hasLogHook {
			if probe, probed := s.runHerdrClaudeProbe(ctx, sess, socket, pane, herdrSID, 64); probed {
				// Only trust a live foreground Claude process from /proc; on
				// no-/proc hosts (macOS/BSD), probe.noProcSID is merely the
				// stale cached herdrSID echoed back after locating an old log
				// file on disk and MUST NOT be used to block Esc via dedup.
				if !probe.noProc && probe.fgClaude != nil && probe.fgClaude.fg {
					escProbedSID = strings.TrimSpace(probe.fgClaude.sid)
				}
			}
		}
	}
	if deferClaudeDedup {
		claudeDedupSID := strings.TrimSpace(verifiedClaude.sid)
		if claudeDedupSID == "" && isEscOnly {
			claudeDedupSID = escProbedSID
		} else if claudeDedupSID == "" {
			claudeDedupSID = strings.TrimSpace(agentSession(hp))
		}
		// On Esc cancellation, if the live Claude session is still unknown,
		// do NOT fall back to stale herdr pane cache for 10-second dedup.
		if !isEscOnly || claudeDedupSID != "" {
			claudeDedupInst := dedupInstID
			if claudeDedupInst == "" && verifiedClaude.instID != "" {
				claudeDedupInst = verifiedClaude.instID
			}
			claudeDedupState := codexStateHash
			if verifiedClaude.sem != nil {
				claudeDedupState = verifiedClaude.sem.FullHash
			}
			dedupKeySID := s.dedupAgentSession(claudeDedupSID)
			if time.Since(lock.at) < answeredFor &&
				(lock.repeats(digest, dedupKeySID, claudeDedupInst, claudeDedupState) || lock.repeats(shownDigest, dedupKeySID, claudeDedupInst, claudeDedupState)) {
				writeErrorExtra(w, http.StatusConflict, "already_answered", "this screen was just answered; look again before answering", screen)
				return
			}
		}
	}
	if !menuChecked {
		if !runMenuCheck() {
			return
		}
	}
	roundBeforePress := s.paneRound(sess.ID, pane)
	errHerdrAlertGone := errors.New("herdr alert gone")
	errCodexFinalInstanceChanged := errors.New("codex final instance changed")
	errOpenCodeApprovalTerminalOnly := errors.New("opencode approval terminal only")
	verifyOpenCodeStillAllowed := func(pctx context.Context) bool {
		if agentKind != "opencode" {
			return true
		}
		liveHP := hp
		if curHP, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
			liveHP = curHP
		}
		ocID := readonlyApprovalIdentity{
			SID:        agentSession(liveHP),
			PID:        probedOCPID,
			Start:      probedOCStart,
			TerminalID: liveHP.TerminalID,
		}
		if ocID.PID == 0 {
			if loc, hasLoc := s.locatedProcAcross(sess, sess.ID, pane); hasLoc {
				ocID.PID, ocID.Start = loc.pid, loc.start
			}
		}
		return !s.shouldRefuseOpenCodeHerdrReplyWithIdentity(sess, pane, ocID)
	}
	// verifyFinalHerdrInstance re-verifies the bound notification state (via
	// still, which checks alert currency and herdr snapshot state_change_seq),
	// the bound Codex rollout call_id + screen command, the bound OpenCode
	// version/session identity, and the initially-bound Claude process +
	// pending instance on the final live screen right before sending Enter,
	// digit, text, or Space.
	verifyFinalHerdrInstance := func(pctx context.Context, reReader *herdr.Client, afterFull, afterDigest string, moved bool) error {
		if still != nil && !still(pctx, reReader, afterFull) {
			return errHerdrAlertGone
		}
		if agentKind == "opencode" && !verifyOpenCodeStillAllowed(pctx) {
			return errOpenCodeApprovalTerminalOnly
		}
		if agentKind == "codex" {
			wantCodexID := reqInstID
			if wantCodexID == "" {
				wantCodexID = liveCodexCallID
			}
			if wantCodexID != "" {
				cxFinal := s.verifyCodexLiveCall(pctx, sess, pane, codexLogPath, wantCodexID)
				switch cxFinal.Status {
				case convo.InstanceOK:
					if cxFinal.CallID != wantCodexID || !convo.CodexPendingCallMatchesScreen(cxFinal, afterFull) {
						s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), wantCodexID)
						return errCodexFinalInstanceChanged
					}
				case convo.InstanceLogUnreadable:
					// Unreadable or absent log at final check: match initial
					// check's rule — strict exact-digest only (no resize
					// tolerance), no refusal just because the id cannot be
					// confirmed.
					if !moved {
						if afterDigest != shownDigest {
							return convo.ErrMenuChanged
						}
					} else if !codexCursorOnlyDiff(fullShown, afterFull) {
						return convo.ErrMenuChanged
					}
				default:
					// Readable log returned InstanceAnswered, InstanceSuperseded,
					// InstanceAmbiguous, or InstanceNotFound: never fall back to digest.
					s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), wantCodexID)
					return errCodexFinalInstanceChanged
				}
			}
		}
		// Every final submit re-locates the foreground Claude process and
		// re-checks the pending instance: a screen-only check would let the
		// keys answer the next identical prompt (a new tool_use id).
		if verr := s.reverifyClaudeBeforeFinalSubmit(pctx, sess, socket, pane, afterFull, verifiedClaude, true); verr != nil {
			if alertBind != nil && alertBind.instanceID != "" && errors.Is(verr, errClaudeFinalVerifyFailed) {
				return errHerdrAlertGone
			}
			return verr
		}
		return nil
	}
	receiptToolName := verifiedClaude.toolName
	if receiptToolName == "" && agentKind == "codex" {
		receiptToolName = liveCodexToolName
	}
	var preSubmitCursor logReceiptCursor
	if s.approvalReceiptsOn() && still == nil {
		if _, _, ok := isApprovalReceiptEligibleReply(agentKind, receiptToolName, keys, text); ok {
			preInstID := reqInstID
			if preInstID == "" {
				if verifiedClaude.instID != "" {
					preInstID = verifiedClaude.instID
				} else if liveCodexCallID != "" {
					preInstID = liveCodexCallID
				}
			}
			if preInstID != "" {
				preLogPath := verifiedClaude.logPath
				if preLogPath == "" && agentKind == "codex" {
					preLogPath = codexLogPath
				}
				preSubmitCursor = s.captureLogReceiptCursor(ctx, sess, socket, pane, agentKind, preLogPath, true)
			}
		}
	}
	if text != "" {
		refStage = "before_text"
		// Re-read the live screen right before sending text + Enter and verify
		// the prompt subject / semantic state / screen digest and bound Claude
		// instance did not change while checking or dialing.
		reReader, rerr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
		if rerr != nil {
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "menu_unreadable",
				detail: "menu_unreadable",
				msgEn:  convo.ErrMenuUnreadable.Error(),
				msgZh:  "无法读取当前屏幕以核对回复目标，请到终端查看并回复",
			})
			return
		}
		afterFull, _, afterDigest, _, rerr := paneScreenFullFor(ctx, reReader, pane, readAsAgy)
		if rerr != nil {
			reReader.Close()
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "menu_unreadable",
				detail: "menu_unreadable",
				msgEn:  convo.ErrMenuUnreadable.Error(),
				msgZh:  "无法读取当前屏幕以核对回复目标，请到终端查看并回复",
			})
			return
		}
		refScreenText = afterFull
		finalErr := verifyFinalHerdrInstance(ctx, reReader, afterFull, afterDigest, false)
		reReader.Close()
		if errors.Is(finalErr, errOpenCodeApprovalTerminalOnly) {
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
		if errors.Is(finalErr, errHerdrAlertGone) {
			writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
			return
		}
		if errors.Is(finalErr, errCodexFinalInstanceChanged) {
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", map[string]any{
				"text":   shown,
				"digest": shownDigest,
				"cut":    shownCut,
			})
			return
		}
		if errors.Is(finalErr, errClaudeFinalVerifyFailed) {
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "cannot_verify",
				detail: "instance_changed",
				msgEn:  "The pending Claude Code approval changed before confirmation; check and answer in the terminal.",
				msgZh:  "待审批的 Claude Code 请求在确认前已变化，请到终端查看并回复",
			})
			return
		}
		textChanged := errors.Is(finalErr, convo.ErrMenuChanged)
		if !textChanged {
			if verifiedClaude.required && verifiedClaude.sem != nil {
				liveAfterSem, okAfter := convo.ParseClaudePromptSemantic(afterFull)
				if !okAfter || liveAfterSem.Kind != verifiedClaude.sem.Kind || liveAfterSem.ContentHash != verifiedClaude.sem.ContentHash || liveAfterSem.StateHash != verifiedClaude.sem.StateHash {
					textChanged = true
				}
			} else if _, hasInitMenu := convo.ParseChoiceMenuFor(agentKind, fullShown); hasInitMenu {
				if (agentKind == "codex" && afterDigest != shownDigest && liveCodexCallID == "") ||
					!convo.MenuPromptSameFor(agentKind, fullShown, afterFull) ||
					!convo.MenuSelectedSameFor(agentKind, fullShown, afterFull) {
					textChanged = true
				}
			} else if afterDigest != shownDigest {
				if agyPane || devinPane || !s.countdowns.matches(digest, []byte(afterFull), time.Now()) {
					textChanged = true
				}
			}
		}
		if textChanged {
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", map[string]any{
				"text":       shown,
				"digest":     shownDigest,
				"cut":        shownCut,
				"message_zh": "屏幕提示已变化，请重新查看后再回复",
			})
			return
		}
		err = typer.SendInput(ctx, pane, text, []string{"enter"})
	} else if keysHasEnter(keys) {
		refStage = "before_enter"
		// All approval/choice-menu Enter replies go through the single unified
		// convo.PressMenuEnterFor verifier (never allowing an empty target):
		// send arrow keys first (if any), pause briefly for repaint, dial the
		// Enter connection BEFORE the final check, re-read the live screen, and
		// verify prompt subject + highlighted option + pending instance before
		// pressing Enter.
		moved := len(keys) > 1
		if moved {
			if !verifyOpenCodeStillAllowed(ctx) {
				refReason = errCodeApprovalTerminalOnly
				writeApprovalTerminalOnly(w)
				return
			}
			err = typer.SendKeys(ctx, pane, keys[:len(keys)-1])
			typer.Close()
			if err == nil {
				refKeysSent = len(keys) - 1
			}
		}
		if err == nil {
			var enterTyper *herdr.Client
			err = convo.PressMenuEnterFor(
				ctx,
				agentKind,
				menuInitScreen,
				menuWant,
				moved,
				func(pctx context.Context) (string, error) {
					if moved {
						var terr error
						enterTyper, terr = herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
						if terr != nil {
							return "", terr
						}
					} else {
						enterTyper = typer
					}
					reReader, rerr := herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
					if rerr != nil {
						if moved && enterTyper != nil {
							enterTyper.Close()
							enterTyper = nil
						}
						return "", convo.ErrMenuUnreadable
					}
					var afterFull, afterMenu, afterDigest string
					if readAsOCAnsi {
						ansiRaw, aerr := reReader.ReadPaneANSI(pctx, pane, "visible", 0)
						if aerr != nil {
							afterFull, _, afterDigest, _, rerr = paneScreenFullFor(pctx, reReader, pane, false)
							afterMenu = afterFull
						} else {
							afterMenu = strings.TrimRight(strings.ReplaceAll(ansiRaw, "\r\n", "\n"), " \t\n")
							afterFull = strings.TrimRight(panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(afterMenu), ""), " \t\n")
							_, afterDigest, _ = screenOf([]byte(afterFull))
						}
					} else {
						afterFull, _, afterDigest, _, rerr = paneScreenFullFor(pctx, reReader, pane, readAsAgy)
						afterMenu = afterFull
					}
					if rerr != nil {
						reReader.Close()
						if moved && enterTyper != nil {
							enterTyper.Close()
							enterTyper = nil
						}
						return "", convo.ErrMenuUnreadable
					}
					refScreenText = afterFull
					verr := verifyFinalHerdrInstance(pctx, reReader, afterFull, afterDigest, moved)
					reReader.Close()
					if verr != nil {
						if moved && enterTyper != nil {
							enterTyper.Close()
							enterTyper = nil
						}
						return "", verr
					}
					return afterMenu, nil
				},
				func(pctx context.Context) error {
					sendErr := enterTyper.SendKeys(pctx, pane, []string{"enter"})
					if moved && enterTyper != nil {
						enterTyper.Close()
						enterTyper = nil
					}
					return sendErr
				},
			)
			if moved && enterTyper != nil {
				enterTyper.Close()
			}
			if errors.Is(err, errOpenCodeApprovalTerminalOnly) {
				refReason = errCodeApprovalTerminalOnly
				writeApprovalTerminalOnly(w)
				return
			}
			if errors.Is(err, errHerdrAlertGone) {
				writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
				return
			}
			if errors.Is(err, errCodexFinalInstanceChanged) {
				writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", map[string]any{
					"text":   shown,
					"digest": shownDigest,
					"cut":    shownCut,
				})
				return
			}
			if errors.Is(err, errClaudeFinalVerifyFailed) {
				writeHerdrReplyRefusal(w, &herdrReplyRefusal{
					status: http.StatusConflict,
					code:   "cannot_verify",
					detail: "instance_changed",
					msgEn:  "The pending Claude Code approval changed before confirmation; check and answer in the terminal.",
					msgZh:  "待审批的 Claude Code 请求在确认前已变化，请到终端查看并回复",
				})
				return
			}
			if errors.Is(err, convo.ErrMenuUnreadable) {
				writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
				return
			}
			if errors.Is(err, convo.ErrMenuChanged) {
				writeError(w, http.StatusConflict, "menu_changed", "the approval menu changed; choose again")
				return
			}
		}
	} else if convo.IsMenuDigitKeys(keys) {
		refStage = "before_key"
		// Re-read the live screen right before pressing a single digit key and
		// verify the prompt subject, cursor state, printed digit option and the
		// pending (or released-subagent) instance still match fullShown/menuWant.
		err = convo.PressMenuDigitFor(
			ctx,
			agentKind,
			fullShown,
			keys,
			menuWant,
			func(pctx context.Context) (string, error) {
				reReader, rerr := herdrDialWaitFn(pctx, sess.Client(), socket, 2*time.Second)
				if rerr != nil {
					return "", convo.ErrMenuUnreadable
				}
				afterFull, _, afterDigest, _, rerr := paneScreenFullFor(pctx, reReader, pane, readAsAgy)
				if rerr != nil {
					reReader.Close()
					return "", convo.ErrMenuUnreadable
				}
				refScreenText = afterFull
				verr := verifyFinalHerdrInstance(pctx, reReader, afterFull, afterDigest, false)
				reReader.Close()
				if verr != nil {
					return "", verr
				}
				return afterFull, nil
			},
			func(pctx context.Context) error {
				return typer.SendKeys(pctx, pane, keys)
			},
		)
		if errors.Is(err, errOpenCodeApprovalTerminalOnly) {
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
		if errors.Is(err, errHerdrAlertGone) {
			if devinPane {
				s.devinPressed(sess, pane)
			}
			writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
			return
		}
		if errors.Is(err, errCodexFinalInstanceChanged) {
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", map[string]any{
				"text":   shown,
				"digest": shownDigest,
				"cut":    shownCut,
			})
			return
		}
		if errors.Is(err, errClaudeFinalVerifyFailed) {
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "cannot_verify",
				detail: "instance_changed",
				msgEn:  "The pending Claude Code approval changed before confirmation; check and answer in the terminal.",
				msgZh:  "待审批的 Claude Code 请求在确认前已变化，请到终端查看并回复",
			})
			return
		}
		if errors.Is(err, convo.ErrMenuUnreadable) {
			if devinPane {
				s.devinPressed(sess, pane)
			}
			writeError(w, http.StatusConflict, "menu_unreadable", convo.ErrMenuUnreadable.Error())
			return
		}
		if errors.Is(err, convo.ErrMenuChanged) {
			if devinPane {
				s.devinPressed(sess, pane)
			}
			writeError(w, http.StatusConflict, "menu_changed", "the approval menu changed; choose again")
			return
		}
	} else if (keysHasSpace(keys) && (verifiedClaude.required || still != nil || (agentKind == "codex" && (reqInstID != "" || liveCodexCallID != "")))) || convo.KeysHaveOwnDraftClear(keys) {
		refStage = "before_key"
		// Re-read the live screen right before sending Space or Ctrl+U and
		// re-verify the prompt state, cursor position (for Ctrl+U), and bound
		// pending instance.
		reReader, rerr := herdrDialWaitFn(ctx, sess.Client(), socket, 2*time.Second)
		if rerr != nil {
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "menu_unreadable",
				detail: "menu_unreadable",
				msgEn:  convo.ErrMenuUnreadable.Error(),
				msgZh:  "无法读取当前屏幕以核对回复目标，请到终端查看并回复",
			})
			return
		}
		afterFull, _, afterDigest, _, rerr := paneScreenFullFor(ctx, reReader, pane, readAsAgy)
		if rerr != nil {
			reReader.Close()
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "menu_unreadable",
				detail: "menu_unreadable",
				msgEn:  convo.ErrMenuUnreadable.Error(),
				msgZh:  "无法读取当前屏幕以核对回复目标，请到终端查看并回复",
			})
			return
		}
		refScreenText = afterFull
		finalErr := verifyFinalHerdrInstance(ctx, reReader, afterFull, afterDigest, false)
		reReader.Close()
		if errors.Is(finalErr, errOpenCodeApprovalTerminalOnly) {
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
		if errors.Is(finalErr, errHerdrAlertGone) {
			writeError(w, http.StatusGone, "alert_gone", "the agent no longer waits as the alert said")
			return
		}
		if errors.Is(finalErr, errCodexFinalInstanceChanged) {
			writeErrorExtra(w, http.StatusConflict, "instance_changed", "a newer prompt appeared; look again before answering", map[string]any{
				"text":   shown,
				"digest": shownDigest,
				"cut":    shownCut,
			})
			return
		}
		if errors.Is(finalErr, errClaudeFinalVerifyFailed) {
			writeHerdrReplyRefusal(w, &herdrReplyRefusal{
				status: http.StatusConflict,
				code:   "cannot_verify",
				detail: "instance_changed",
				msgEn:  "The pending Claude Code approval changed before confirmation; check and answer in the terminal.",
				msgZh:  "待审批的 Claude Code 请求在确认前已变化，请到终端查看并回复",
			})
			return
		}
		spaceChanged := errors.Is(finalErr, convo.ErrMenuChanged)
		if !spaceChanged {
			if convo.KeysHaveOwnDraftClear(keys) {
				liveAfterSem, okAfter := convo.ParseClaudePromptSemantic(afterFull)
				if !okAfter || !convo.IsSemanticCursorOnOwnRow(liveAfterSem) {
					spaceChanged = true
				} else if verifiedClaude.required && verifiedClaude.sem != nil &&
					(liveAfterSem.Kind != verifiedClaude.sem.Kind || liveAfterSem.ContentHash != verifiedClaude.sem.ContentHash || liveAfterSem.StateHash != verifiedClaude.sem.StateHash) {
					spaceChanged = true
				}
			} else if verifiedClaude.required && verifiedClaude.sem != nil {
				liveAfterSem, okAfter := convo.ParseClaudePromptSemantic(afterFull)
				if !okAfter || liveAfterSem.Kind != verifiedClaude.sem.Kind || liveAfterSem.ContentHash != verifiedClaude.sem.ContentHash || liveAfterSem.StateHash != verifiedClaude.sem.StateHash {
					spaceChanged = true
				}
			} else if afterDigest != shownDigest {
				codexSame := agentKind == "codex" && liveCodexCallID != "" && convo.MenuPromptSameFor("codex", fullShown, afterFull) && codexCursorSame(fullShown, afterFull)
				if !codexSame && (agyPane || devinPane || !s.countdowns.matches(digest, []byte(afterFull), time.Now())) {
					spaceChanged = true
				}
			}
		}
		if spaceChanged {
			writeErrorExtra(w, http.StatusConflict, "screen_changed", "the screen changed; look again before answering", map[string]any{
				"text":       shown,
				"digest":     shownDigest,
				"cut":        shownCut,
				"message_zh": "屏幕提示已变化，请重新查看后再回复",
			})
			return
		}
		err = typer.SendKeys(ctx, pane, keys)
	} else {
		if !verifyOpenCodeStillAllowed(ctx) {
			refReason = errCodeApprovalTerminalOnly
			writeApprovalTerminalOnly(w)
			return
		}
		err = typer.SendKeys(ctx, pane, keys)
	}
	// Whether it was typed: herdr said so, herdr refused, or the answer was
	// lost on the way (then it may have been typed). Every attempt is
	// audited, also when the browser has gone.
	var apiErr *herdr.APIError
	outcome := "typed"
	switch {
	case errors.As(err, &apiErr):
		outcome = "refused"
	case err != nil:
		outcome = "unknown"
	}
	var answeredInstID string
	if outcome != "refused" {
		if verifiedClaude.relSubagentID != "" {
			s.permHooks.consumeReleasedSubagent(sess.OwnerID, sess.HostID, verifiedClaude.relSubagentID)
		}
		answeredInstID = reqInstID
		if answeredInstID == "" {
			if verifiedClaude.relSubagentID != "" {
				answeredInstID = convo.FormatReleasedSubagentInstanceID(verifiedClaude.relSubagentID)
			} else if verifiedClaude.instID != "" {
				answeredInstID = verifiedClaude.instID
			} else if verifiedClaude.ambiguous && len(verifiedClaude.candidates) > 0 {
				answeredInstID = herdrAmbiguousInstanceToken(verifiedClaude.candidates)
			} else if liveCodexCallID != "" {
				answeredInstID = liveCodexCallID
			}
		}
		recAgentSID := strings.TrimSpace(verifiedClaude.sid)
		if recAgentSID == "" && escProbedSID != "" {
			recAgentSID = escProbedSID
		}
		if recAgentSID == "" && agentKind == "codex" {
			recAgentSID = codexAgentSID
		}
		if recAgentSID == "" && !(deferClaudeDedup && isEscOnly) {
			recAgentSID = strings.TrimSpace(agentSession(hp))
		}
		// Keep b2267e81 cross-endpoint dedup behavior when v2 switches are OFF:
		// only record Claude semantic FullHash when verbatim/v2 switches are ON.
		recStateHash := codexStateHash
		if s.verbatimCallIDs() && verifiedClaude.sem != nil {
			recStateHash = verifiedClaude.sem.FullHash
		}
		if !(deferClaudeDedup && isEscOnly && recAgentSID == "") {
			lock.record(digest, shownDigest, s.dedupAgentSession(recAgentSID), answeredInstID, recStateHash, time.Now())
		}
		if agentKind == "codex" {
			if answeredInstID != "" {
				s.codexScreens.invalidateCall(codexPaneKey(sess.ID, pane), answeredInstID)
			}
			s.codexScreens.invalidateKey(semScreenKey(sess.ID, pane, digest))
		}
		s.notePaneInput(sess.ID, pane)
		if devinPane && len(keys) == 1 && keys[0] == "esc" {
			s.mayMarkRoundInterrupted(sess.ID, pane, roundBeforePress, doneDecisionEvidence{
				LiveRead: true,
				Complete: true,
				Positive: true,
				Round:    roundBeforePress,
				ArmNext:  true,
				Source:   "user_stop",
			})
		}
	}
	typer.Close()
	if err == nil {
		turn()
	} else {
		// (Not known to have been typed: closing does not wait for herdr to
		// be done with what reached it. A while, before the pane's next.)
		hold := turn
		turn = func() {}
		time.AfterFunc(answerSettle, hold)
	}
	// (The pane's next answer need not wait for the audit; not known to have
	// been typed, it waits as the pane's turn does, from any connection.)
	if err != nil && locked {
		locked = false // (the deferred release then does nothing: this one gives it back)
		time.AfterFunc(answerSettle, func() { s.replies.unlock(lock) })
	} else {
		release()
	}
	detail := map[string]any{"session": sess.ID, "pane": pane, "outcome": outcome}
	if text != "" {
		detail["text_length"] = utf8.RuneCountInString(text) // what was typed may be private
	} else {
		detail["keys"] = strings.Join(keys, " ")
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer acancel()
	s.audit(r.WithContext(actx), "herdr.reply", sess.HostName, detail)
	if err != nil {
		writeHerdrError(w, err)
		return
	}
	resp := map[string]any{"ok": true}
	if choiceKey, isFreeTextAnswer, ok := isApprovalReceiptEligibleReply(agentKind, receiptToolName, keys, text); ok && still == nil && answeredInstID != "" {
		choiceLabel := ""
		intendedVerdict := ""
		receiptTool := receiptToolName
		receiptCmd := ""
		if isFreeTextAnswer {
			intendedVerdict = store.ReceiptVerdictAnswered
		} else {
			choiceLabel = resolveWebChoiceLabelForReceipt(agentKind, fullShown, keys, choiceKey, menuWant, wantChoice)
			intendedVerdict = inferIntendedReceiptVerdict(agentKind, receiptTool, choiceKey, choiceLabel)
			if len(verifiedClaude.toolInput) > 0 && !isQuestionToolName(verifiedClaude.toolName) {
				if kind, primary, _ := convo.ClaudeToolInputDisplay(verifiedClaude.toolName, verifiedClaude.toolInput); kind == "run" && primary != "" {
					receiptCmd = primary
				}
			} else if agentKind == "codex" && liveCodexCmd != "" {
				receiptCmd = liveCodexCmd
			}
		}
		u := currentUser(r)
		var actorID int64
		actorUser := ""
		if u != nil {
			actorID = u.ID
			actorUser = u.Username
		}
		// Item 7: logPath and agentSession must come from the same live probe.
		// Never mix a live Codex rollout path with a stale herdr pane session ID.
		receiptAgentKind := agentKind
		agentSID := ""
		receiptLogPath := ""
		var expectedPID, expectedStart int64
		switch agentKind {
		case "codex":
			agentSID = codexAgentSID
			receiptLogPath = codexLogPath
			if liveCodexProc != nil {
				expectedPID = liveCodexProc.pid
				expectedStart = liveCodexProc.start
			}
		case "claude", "":
			if verifiedClaude.verified {
				receiptAgentKind = "claude"
				agentSID = strings.TrimSpace(verifiedClaude.sid)
				receiptLogPath = verifiedClaude.logPath
				expectedPID = verifiedClaude.pid
				expectedStart = verifiedClaude.start
			}
		}
		s.startLogApprovalConfirm(logReceiptConfirmReq{
			sess:            sess,
			socket:          socket,
			pane:            pane,
			agentKind:       receiptAgentKind,
			agentSession:    agentSID,
			logPath:         receiptLogPath,
			origInstID:      answeredInstID,
			toolName:        receiptTool,
			command:         receiptCmd,
			choiceKey:       choiceKey,
			choiceLabel:     choiceLabel,
			intendedVerdict: intendedVerdict,
			initialCellID:   liveCodexCellID,
			cursor:          preSubmitCursor,
			expectedPID:     expectedPID,
			expectedStart:   expectedStart,
			actorID:         actorID,
			actorUsername:   actorUser,
			isHerdr:         true,
		})
	}
	writeJSON(w, http.StatusOK, resp)
}
