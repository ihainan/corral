package web

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Commands a Claude Code agent left running in the background (plans/4e):
// what it ran with run_in_background, or was sent there (Ctrl+B), and is
// still at it. Claude Code runs each in a shell of its own whose output
// goes to <tmp>/claude-<uid>/<folder>/<session>/tasks/<task>.output, so
// they are read off the host's processes, not the log: one is running for
// as long as such a process of a Claude Code is. A Monitor's output comes
// through a pipe, not a file: one is told by its shell (Claude Code's own,
// running the command by eval), its session by the CLAUDE_CODE_SESSION_ID
// Claude Code gave it — the only one of its environment read.
//
// Looked at apart from the subagents (bgProber): a look that fails says
// nothing of these, and changes nothing there, nor any "finished" alert.
// Looked at only while a Claude Code pane is done or idle: once a minute,
// and a few seconds after one comes to it (what it set going as its turn
// ended may only just have begun). One look tells of every session on the
// host; what it found stands in for what was found before.

// cmdEvery: how often it is looked at while a viewer is active;
// cmdIdleViewerEvery: how often when no viewer is watching the host;
// cmdSoon: how soon after a pane transitions to working/done/idle;
// cmdKept / cmdIdleViewerKept: how long a look's results are kept before
// expiring; cmdViewerStale / cmdViewerDebounce: catch-up scan window when a
// viewer arrives; cmdRetryDelay: single retry delay on transient failures
// while a viewer is active. (A prober's own: tests may override.)
const (
	cmdEvery            = time.Minute
	cmdIdleViewerEvery  = 3 * time.Minute
	cmdSoon             = 5 * time.Second
	cmdKept             = 3 * time.Minute
	cmdIdleViewerKept   = 2*cmdIdleViewerEvery + time.Minute
	cmdViewerStale      = 10 * time.Second
	cmdViewerDebounce   = 500 * time.Millisecond
	cmdRetryDelay       = 10 * time.Second
	cmdScanCallTimeout  = 15 * time.Second
	cmdScanRoundTimeout = 20 * time.Second
)

type cmdScanFunc func(ctx context.Context, watched []string) (cmds map[string][]bgCmd, subs map[string][]bgAgent, bgIDs map[string]map[string]bool, whole bool, err error)

type cmdClock interface {
	Now() time.Time
	NewTimer(d time.Duration) cmdTimer
}

type cmdTimer interface {
	C() <-chan time.Time
	Reset(d time.Duration) bool
	Stop() bool
}

type realCmdClock struct{}

func (realCmdClock) Now() time.Time { return time.Now() }

func (realCmdClock) NewTimer(d time.Duration) cmdTimer {
	return realCmdTimer{t: time.NewTimer(d)}
}

type realCmdTimer struct{ t *time.Timer }

func (r realCmdTimer) C() <-chan time.Time        { return r.t.C }
func (r realCmdTimer) Reset(d time.Duration) bool { return r.t.Reset(d) }
func (r realCmdTimer) Stop() bool                 { return r.t.Stop() }

type cmdClockTimeoutCtx struct {
	context.Context
	deadline time.Time
	timedOut func() bool
}

func (c *cmdClockTimeoutCtx) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *cmdClockTimeoutCtx) Err() error {
	if c.timedOut() {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

// withCmdTimeout creates a child context that expires after d on clk. In
// production (realCmdClock or nil) it delegates directly to context.WithTimeout;
// with a test fake clock it drives expiry via clk.NewTimer so timeout tests
// remain deterministic without real sleeps.
func withCmdTimeout(parent context.Context, clk cmdClock, d time.Duration) (context.Context, context.CancelFunc) {
	if clk == nil {
		return context.WithTimeout(parent, d)
	}
	if _, isReal := clk.(realCmdClock); isReal {
		return context.WithTimeout(parent, d)
	}
	deadline := clk.Now().Add(d)
	if pd, ok := parent.Deadline(); ok && pd.Before(deadline) {
		deadline = pd
		d = deadline.Sub(clk.Now())
	}
	cctx, cancel := context.WithCancel(parent)
	var mu sync.Mutex
	timedOut := false
	isTimedOut := func() bool {
		mu.Lock()
		v := timedOut
		mu.Unlock()
		return v
	}
	if d <= 0 {
		mu.Lock()
		timedOut = true
		mu.Unlock()
		cancel()
		return &cmdClockTimeoutCtx{Context: cctx, deadline: deadline, timedOut: isTimedOut}, cancel
	}
	timer := clk.NewTimer(d)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-timer.C():
			mu.Lock()
			if cctx.Err() == nil {
				timedOut = true
			}
			mu.Unlock()
			cancel()
		case <-cctx.Done():
		}
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			timer.Stop()
			cancel()
			<-done
		})
	}
	return &cmdClockTimeoutCtx{Context: cctx, deadline: deadline, timedOut: isTimedOut}, stop
}

func isTransientCmdScanErr(err error) bool {
	return errors.Is(err, sshx.ErrBusy) || errors.Is(err, context.DeadlineExceeded)
}

type cmdScanSchedule struct {
	last      time.Time
	retryAt   time.Time
	retryUsed bool
	viewerDue time.Time
	rescanNow bool
}

func (sc *cmdScanSchedule) nextWait(now time.Time, hasTargets, viewerAware, viewerActive bool, every, idleEvery time.Duration, soon time.Time) time.Duration {
	if !hasTargets {
		return time.Hour
	}
	if sc.rescanNow {
		return 0
	}
	cadence := every
	if cadence <= 0 {
		cadence = cmdEvery
	}
	if viewerAware && !viewerActive && idleEvery > cadence {
		cadence = idleEvery
	}
	next := sc.last.Add(cadence)
	if viewerAware && viewerActive && !sc.viewerDue.IsZero() {
		if !sc.last.IsZero() && next.Before(sc.viewerDue) {
			// Returning from idle after >every: honor the short viewer debounce
			// instead of firing immediately at 0ms.
			next = sc.viewerDue
		} else if sc.viewerDue.Before(next) {
			next = sc.viewerDue
		}
	}
	if !soon.IsZero() && soon.Before(next) {
		next = soon
	}
	if viewerAware && viewerActive && !sc.retryAt.IsZero() && sc.retryAt.Before(next) {
		next = sc.retryAt
	}
	return max(0, next.Sub(now))
}

func (sc *cmdScanSchedule) markBegan(began time.Time) bool {
	wasRetry := !sc.retryAt.IsZero() && !sc.retryAt.After(began)
	sc.retryAt = time.Time{}
	sc.viewerDue = time.Time{}
	sc.rescanNow = false
	sc.last = began
	if !wasRetry {
		sc.retryUsed = false
	}
	return wasRetry
}

func (sc *cmdScanSchedule) noteResult(now time.Time, err error, wasRetry, allowRetry bool, retryDelay time.Duration) {
	if err == nil {
		sc.retryUsed = false
		sc.retryAt = time.Time{}
		return
	}
	if allowRetry && !wasRetry && !sc.retryUsed && isTransientCmdScanErr(err) && retryDelay > 0 {
		sc.retryAt = now.Add(retryDelay)
		sc.retryUsed = true
		return
	}
	sc.retryAt = time.Time{}
}

func (sc *cmdScanSchedule) noteViewerActive(now time.Time, staleAfter, debounce time.Duration) {
	if !sc.last.IsZero() && now.Sub(sc.last) > staleAfter && sc.viewerDue.IsZero() {
		sc.viewerDue = now.Add(debounce)
	}
}

const (
	maxCmdsShown           = 8                   // listed per agent (all are counted; the card lists each, 11-15)
	cmdScanMax             = 512 << 10           // (with the subagents out and the background ids of those at work: review of 11-25)
	cmdScanTotalBudget     = cmdScanMax - 16<<10 // unified script output budget below cmdScanMax so overflow is prevented
	cliScanBudget          = 64 << 10            // total byte budget for cli\t lines per scan
	cliScanMaxLines        = 64                  // max cli\t lines emitted per scan
	maxBgCmdMatchBytes     = 4 << 10             // max full command length kept for synthetic task exact matching
	subCandPerSession      = 128                 // max candidate subagent files streamed per watched session
	subCandBytesPerSession = 32 << 10            // max cumulative candidate path bytes streamed per watched session
	subCandTotalMax        = 1024                // max candidate subagent files streamed across all watched sessions
	subCandTotalBytes      = 256 << 10           // max cumulative candidate path bytes across all watched sessions
	cliLogKeep             = 30 * time.Minute    // keep verified CLI log paths briefly so an open panel stays readable after exit
	cliLogsMax             = 512
)

// errScanBudget marks a scan cut short specifically by the script's unified
// output byte budget ("budget" marker), as distinct from SSH/host failures or
// >256-process truncation ("more").
var errScanBudget = errors.New("background scan hit output budget")

// bgCLI is a known agent CLI process ("agy", "claude", "codex") discovered
// inside a background command's process tree (or via inherited parent session
// environment when detached/reparented), with its verified session UUID and
// host log path (kept server-side, never sent to the browser).
type bgCLI struct {
	Agent       string
	Session     string
	Log         string
	HerdrPane   string
	HerdrSocket string
}

// envPaneLink is a child herdr pane -> parent agent session link discovered
// from a running CLI process's inherited environment variables.
type envPaneLink struct {
	ChildPane     string
	ParentSession string
}

type bgCLILogEntry struct {
	log    string
	seenAt time.Time
}

// bgCmd is a command running in the background: its task, what it runs
// (as far as it could be told), and when it began (unix ms).
type bgCmd struct {
	Task  string `json:"task"`
	Title string `json:"title,omitempty"`
	Since int64  `json:"since,omitempty"`
	// Out: the file its output goes to (none for a Monitor's), for the page
	// to show its end, as of one the log told of.
	Out string `json:"out,omitempty"`
	// Desc: what the agent said the command does (a Claude Code call's
	// description), where its log tells it; the page names it so.
	Desc string `json:"desc,omitempty"`
	// AgentHint: display-only icon hint (e.g. "agy") when a plain background
	// command's command line explicitly invokes an agent CLI binary whose
	// session identity could not be strictly verified. Strictly visual; never
	// creates a clickable subagent session binding.
	AgentHint string `json:"agent_hint,omitempty"`
	// quiet: a Monitor's — in the background by its nature, whatever the
	// agent's log says (see bgTaskIDs). (Not sent.)
	quiet bool
	// clis: known agent CLIs with resolvable sessions found in this command's
	// process tree. Non-empty promotes the command to background subagent(s).
	clis []bgCLI
	// matchCmd: cleaned full command (up to maxBgCmdMatchBytes) kept separately
	// from the 80-char display Title for exact synthetic task matching.
	// matchCut is true when the raw command exceeded maxBgCmdMatchBytes so it
	// must not participate in synthetic upgrade matching.
	matchCmd string
	matchCut bool
	// TreeCut is true when this background command's process subtree hit the
	// per-tree 64-PID / 16-depth scan limit ("tree_budget" marker). Sibling
	// subtrees and recognized CLIs are still retained, while agyRunGone skips
	// absence-based reaping so hidden tasks are never falsely marked exited.
	TreeCut bool `json:"-"`
	// Process ownership discovered by cmdScanCommand (unexported, never sent):
	// attributes Claude Code background tasks and Monitors to their owning
	// Claude process (pid + start ticks) even after /branch or /clear changes
	// the process's active session ID while task dirs stay on startup SID A.
	ownerPID   int64
	ownerStart int64
	ownerSID   string
	sessionKey string
}

type cmdProber struct {
	mu    sync.Mutex
	ended map[string]cmdPane // the Claude panes done or idle
	// read: the conversations a chat page reads, at rest by their own logs
	// (Codex's: what they left running checked against the host), by
	// their session; looked for while read (see readAt), not after.
	read map[string]cmdPane
	// working: the Claude panes at work — what they set going in the
	// background meanwhile (a dev server begun, a subagent sent off) is told
	// too, for the side list (UI item 8, 11-25).
	working map[string]cmdPane
	cmds    map[string][]bgCmd   // agent session → its commands, as last found
	subs    map[string][]bgAgent // agent session → its subagents at work in the background, as last found (see parseBgSubScan)
	// endedSubs: parent session → (subagent UUID → host-confirmed end unix sec)
	// reported via asub_end lines in cmdScanCommand so agyRunningOnHost can
	// clear crashed/stale native subagents from convo.Agy.Running().
	endedSubs map[string]map[string]int64
	// cliLogs: server-side verified log paths of CLI subagents seen in recent
	// scans, keyed by "<agent>\x00<session>".
	cliLogs     map[string]bgCLILogEntry
	at          time.Time // when they were found (zero: not known)
	soon        time.Time // a look due soon (a pane came to done or idle)
	wake        chan struct{}
	poke        func()
	pokePending bool
	pokeRunning bool
	scan        cmdScanFunc
	// bgIDs: of the sessions at work, which of their commands running the
	// last look found their log says they set going in the background.
	bgIDs map[string]map[string]bool
	// checking: AGY panes currently held in bgChecking while awaiting a
	// post-end cmdProber scan (p.at < e.from), so applyScanResult pokes
	// watchHerdr even when the post-end scan finds 0 background commands.
	checking map[string]bool

	every, idleEvery, soonBy, kept, idleKept time.Duration
	viewerStale, viewerDebounce, retryDelay  time.Duration
	// atKept remembers the retention window effective for the current p.at so
	// switching from idle back to active never flashes empty before the catch-up
	// scan completes.
	atKept time.Duration
	// budgetTruncated is true when the latest scan stopped early due to global
	// output budget limits so readSeen refuses to reap log-tracked tasks based
	// on an incomplete snapshot while decorate still keeps prior display items
	// intact. treeBudgetCut records a localized per-tree 64-PID truncation
	// ("tree_budget") where sibling subtrees/CLIs remain valid and retained,
	// while agyRunGone conservatively skips absence-based reaping.
	budgetTruncated bool
	treeBudgetCut   bool
	// forget: a pane not considered again for this long is no longer looked
	// for (0: kept till it is said to work again). For panes whose status is
	// told only while someone reads them (a tmux session's chat): none read,
	// no looks.
	forget time.Duration
	// socket: the herdr server socket this prober decorates summaries for,
	// so live-pane dedup only suppresses CLIs running on the same server.
	socket string

	clock       cmdClock
	hasViewer   func() bool
	wakeFn      func()
	host        *cmdHostRunner
	sched       cmdScanSchedule
	onScanFound func(map[string][]bgCmd)
}

type cmdPane struct {
	session string
	aliases []string  // all lowercase session IDs observed for this same process (includes session)
	pid     int64     // located OS process PID (0 if unknown)
	start   int64     // located OS process start ticks (0 if unknown)
	mark    string    // (a read conversation's: what it left running, as read)
	from    time.Time // when it came to done or idle: what a look begun before found is not told of it
	told    time.Time // when it was last considered (see forget)
}

func (e cmdPane) allSessions() []string {
	var out []string
	if e.session != "" {
		out = append(out, strings.ToLower(e.session))
	}
	for _, a := range e.aliases {
		al := strings.ToLower(strings.TrimSpace(a))
		if al != "" && !slices.Contains(out, al) {
			out = append(out, al)
		}
	}
	return out
}

func (e cmdPane) matchesSession(session string) bool {
	if session == "" {
		return true
	}
	sl := strings.ToLower(strings.TrimSpace(session))
	if strings.EqualFold(e.session, sl) {
		return true
	}
	for _, a := range e.aliases {
		if strings.EqualFold(a, sl) {
			return true
		}
	}
	return false
}

func (e cmdPane) watchedGroup() string {
	all := e.allSessions()
	if len(all) == 0 {
		return ""
	}
	if len(all) > maxPaneSIDHistory+2 {
		all = all[:maxPaneSIDHistory+2]
	}
	return strings.Join(all, ",")
}

func normalizeAliasList(primary string, aliases []string) []string {
	var out []string
	if primary != "" && convoUUID.MatchString(primary) {
		out = append(out, strings.ToLower(primary))
	}
	for _, a := range aliases {
		a = strings.ToLower(strings.TrimSpace(a))
		if convoUUID.MatchString(a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) > maxPaneSIDHistory+2 {
		out = out[:maxPaneSIDHistory+2]
	}
	return out
}

func newCmdProber(scan func(context.Context) (map[string][]bgCmd, bool, error)) *cmdProber {
	var both cmdScanFunc
	if scan != nil {
		both = func(ctx context.Context, _ []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
			c, whole, err := scan(ctx)
			return c, nil, nil, whole, err
		}
	}
	return newCmdSubProber(both)
}

// newCmdSubProber: one whose look tells the subagents at work as well, and,
// of the sessions at work (working: those it is given), which commands are
// in the background.
func newCmdSubProber(scan cmdScanFunc) *cmdProber {
	return &cmdProber{
		ended:          map[string]cmdPane{},
		working:        map[string]cmdPane{},
		bgIDs:          map[string]map[string]bool{},
		wake:           make(chan struct{}, 1),
		scan:           scan,
		every:          cmdEvery,
		idleEvery:      cmdIdleViewerEvery,
		soonBy:         cmdSoon,
		kept:           cmdKept,
		idleKept:       cmdIdleViewerKept,
		viewerStale:    cmdViewerStale,
		viewerDebounce: cmdViewerDebounce,
		retryDelay:     cmdRetryDelay,
	}
}

func (p *cmdProber) getClockLocked() cmdClock {
	if p.clock != nil {
		return p.clock
	}
	return realCmdClock{}
}

func (p *cmdProber) nowLocked() time.Time {
	return p.getClockLocked().Now()
}

func (p *cmdProber) viewerState() (aware, active bool) {
	p.mu.Lock()
	host := p.host
	fn := p.hasViewer
	p.mu.Unlock()
	if host != nil {
		return host.viewerState()
	}
	if fn == nil {
		return false, true
	}
	return true, fn()
}

func (p *cmdProber) effectiveActiveKeptLocked() time.Duration {
	if p.kept > 0 {
		return p.kept
	}
	return cmdKept
}

func (p *cmdProber) effectiveIdleKeptLocked() time.Duration {
	k := p.effectiveActiveKeptLocked()
	idle := p.idleKept
	if idle <= 0 {
		idle = cmdIdleViewerKept
	}
	return max(k, idle)
}

func (p *cmdProber) effectiveKeptLocked(viewerAware, viewerActive bool) time.Duration {
	k := p.effectiveActiveKeptLocked()
	if !viewerAware {
		return k
	}
	if !viewerActive {
		idle := p.effectiveIdleKeptLocked()
		if idle > p.atKept {
			p.atKept = idle
		}
		return idle
	}
	if p.atKept > k {
		return p.atKept
	}
	return k
}

func (p *cmdProber) signalWakeUnlocked(wakeFn func()) {
	if wakeFn != nil {
		wakeFn()
		return
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// onViewerActive wakes a viewer-aware standalone prober (or its shared host
// runner) when a viewer becomes active so a stale host is refreshed within
// viewerDebounce. Standalone probers without hasViewer ignore this call.
func (p *cmdProber) onViewerActive() {
	p.mu.Lock()
	host := p.host
	if host != nil {
		p.mu.Unlock()
		host.onViewerActive()
		return
	}
	if p.hasViewer == nil {
		p.mu.Unlock()
		return
	}
	now := p.nowLocked()
	stale := p.viewerStale
	if stale <= 0 {
		stale = cmdViewerStale
	}
	debounce := p.viewerDebounce
	if debounce <= 0 {
		debounce = cmdViewerDebounce
	}
	p.sched.noteViewerActive(now, stale, debounce)
	wakeFn := p.wakeFn
	p.mu.Unlock()
	p.signalWakeUnlocked(wakeFn)
}

func (p *cmdProber) drainPoke() {
	for {
		p.mu.Lock()
		if !p.pokePending || p.poke == nil {
			p.pokeRunning = false
			p.mu.Unlock()
			return
		}
		p.pokePending = false
		fn := p.poke
		p.mu.Unlock()
		fn()
	}
}

func (p *cmdProber) setPoke(f func()) {
	p.mu.Lock()
	p.poke = f
	p.mu.Unlock()
}

func (p *cmdProber) setSocket(socket string) {
	p.mu.Lock()
	p.socket = socket
	p.mu.Unlock()
}

func (p *cmdProber) setOnScanFound(fn func(map[string][]bgCmd)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.onScanFound = fn
	p.mu.Unlock()
}

// consider: pane's agent is in status, of agent session session.
func (p *cmdProber) consider(pane, agent, status, session string) {
	p.considerProc(pane, agent, status, session, nil, 0, 0)
}

// considerProc records pane's agent status together with its current session,
// same-process session aliases, and located (pid, start) so background tasks,
// Monitors, and subagents stay attached across /branch and /clear.
func (p *cmdProber) considerProc(pane, agent, status, session string, aliases []string, pid, start int64) {
	p.mu.Lock()
	now := p.nowLocked()
	ended := status == herdr.StatusDone || status == herdr.StatusIdle
	lowAgent := strings.ToLower(agent)
	working := status == herdr.StatusWorking || status == "busy"
	if working && (strings.Contains(lowAgent, "claude") || strings.Contains(lowAgent, "agy") || strings.Contains(lowAgent, "antigravity")) && convoUUID.MatchString(session) {
		delete(p.ended, pane)
		delete(p.checking, pane)
		session = strings.ToLower(session)
		normAliases := normalizeAliasList(session, aliases)
		if was, ok := p.working[pane]; ok {
			sameProc := pid > 0 && start > 0 && was.pid == pid && was.start == start
			sameSess := was.session == session && (pid == 0 || was.pid == 0 || sameProc)
			if sameProc || sameSess {
				changed := was.session != session || !slices.Equal(was.aliases, normAliases) || (pid > 0 && (was.pid != pid || was.start != start))
				was.session = session
				if sameProc {
					// Preserve any previously known aliases of this same process.
					was.aliases = normalizeAliasList(session, append(was.aliases, normAliases...))
				} else {
					was.aliases = normAliases
				}
				if pid > 0 && start > 0 {
					was.pid, was.start = pid, start
				}
				was.told = now
				p.working[pane] = was
				if changed {
					p.soon = now.Add(p.soonBy)
					wakeFn := p.wakeFn
					p.mu.Unlock()
					p.signalWakeUnlocked(wakeFn)
					return
				}
				p.mu.Unlock()
				return
			}
		}
		p.working[pane] = cmdPane{session: session, aliases: normAliases, pid: pid, start: start, from: now, told: now}
		p.soon = now.Add(p.soonBy)
		wakeFn := p.wakeFn
		p.mu.Unlock()
		p.signalWakeUnlocked(wakeFn)
		return
	}
	delete(p.working, pane)
	if a := strings.ToLower(agent); !ended || !(strings.Contains(a, "claude") || strings.Contains(a, "codex") || strings.Contains(a, "agy") || strings.Contains(a, "antigravity")) || !convoUUID.MatchString(session) {
		delete(p.ended, pane)
		delete(p.checking, pane)
		p.mu.Unlock()
		return
	}
	session = strings.ToLower(session)
	normAliases := normalizeAliasList(session, aliases)
	if was, ok := p.ended[pane]; ok {
		sameProc := pid > 0 && start > 0 && was.pid == pid && was.start == start
		sameSess := was.session == session && (pid == 0 || was.pid == 0 || sameProc)
		if sameProc || sameSess {
			changed := was.session != session || !slices.Equal(was.aliases, normAliases) || (pid > 0 && (was.pid != pid || was.start != start))
			was.session = session
			if sameProc {
				was.aliases = normalizeAliasList(session, append(was.aliases, normAliases...))
			} else {
				was.aliases = normAliases
			}
			if pid > 0 && start > 0 {
				was.pid, was.start = pid, start
			}
			was.told = now
			p.ended[pane] = was
			if changed {
				p.soon = now.Add(p.soonBy)
				wakeFn := p.wakeFn
				p.mu.Unlock()
				p.signalWakeUnlocked(wakeFn)
				return
			}
			p.mu.Unlock()
			return
		}
	}
	p.ended[pane] = cmdPane{session: session, aliases: normAliases, pid: pid, start: start, from: now, told: now}
	p.soon = now.Add(p.soonBy)
	wakeFn := p.wakeFn
	p.mu.Unlock()
	p.signalWakeUnlocked(wakeFn)
}

// prunePanes removes any tracked working/ended panes not present in live so
// vanished or exited tmux panes are not scanned indefinitely.
func (p *cmdProber) prunePanes(live map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pane := range p.working {
		if !live[pane] {
			delete(p.working, pane)
		}
	}
	for pane := range p.ended {
		if !live[pane] {
			delete(p.ended, pane)
			delete(p.checking, pane)
		}
	}
}

// nudge asks the prober to scan soon (within soonBy) when a conversation read
// notices background work starting or ending, instead of waiting up to every
// (1 minute) while the agent stays working.
func (p *cmdProber) nudge() {
	p.mu.Lock()
	if len(p.working) == 0 && len(p.ended) == 0 && len(p.read) == 0 {
		p.mu.Unlock()
		return
	}
	soon := p.nowLocked().Add(p.soonBy)
	if p.soon.IsZero() || soon.Before(p.soon) {
		p.soon = soon
	}
	wakeFn := p.wakeFn
	p.mu.Unlock()
	p.signalWakeUnlocked(wakeFn)
}

// readAt: a chat page read session's conversation (a Codex thread), at rest
// or not as its log says (idle), leaving running what mark says (its
// commands' ids): what it left running is looked for while it is, as of
// when it came to rest so — another mark (a turn read whole between two
// reads, that set more going: review r2a-2) is a rest anew.
func (p *cmdProber) readAt(session string, idle bool, mark string) {
	p.mu.Lock()
	if !idle || !convoUUID.MatchString(session) {
		delete(p.read, session)
		p.mu.Unlock()
		return
	}
	now := p.nowLocked()
	if p.read == nil {
		p.read = map[string]cmdPane{}
	}
	if was, ok := p.read[session]; ok && was.mark == mark {
		was.told = now
		p.read[session] = was
		p.mu.Unlock()
		return
	}
	p.read[session] = cmdPane{session: session, mark: mark, from: now, told: now}
	p.soon = now.Add(p.soonBy)
	wakeFn := p.wakeFn
	p.mu.Unlock()
	p.signalWakeUnlocked(wakeFn)
}

// readSeen: what the last look found session left running, where that
// look tells it for sure: whole (none cut short, on a host whose processes
// can be read), recent, begun after its conversation came to rest as read.
func (p *cmdProber) readSeen(session string) ([]bgCmd, bool) {
	live, ok, _ := p.readSeenDetail(session)
	return live, ok
}

// readSeenDetail behaves like readSeen and additionally reports treeBudgetCut
// when any scanned command subtree hit the per-tree 64-PID / 16-depth cap.
func (p *cmdProber) readSeenDetail(session string) ([]bgCmd, bool, bool) {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.read[session]
	if !ok || p.at.IsZero() || p.budgetTruncated || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) || p.at.Before(e.from) {
		return nil, false, false
	}
	return p.cmds[session], true, p.treeBudgetCut
}

// endedSubagents returns host-confirmed terminated/stale native subagents
// (subagent UUID → confirmation unix seconds) for session from the most recent
// whole scan while it is within the retention window.
func (p *cmdProber) endedSubagents(session string) map[string]int64 {
	session = strings.ToLower(strings.TrimSpace(session))
	if session == "" {
		return nil
	}
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return nil
	}
	src := p.endedSubs[session]
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int64, len(src))
	for id, at := range src {
		out[id] = at
	}
	return out
}

// readForget: a conversation no page has read for this long is no longer
// looked for.
const readForget = cmdKept

// hasFreshScan reports whether the prober currently holds a fresh, complete
// (non-error, non-truncated) scan snapshot within its retention window.
func (p *cmdProber) hasFreshScan() bool {
	if p == nil {
		return false
	}
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.budgetTruncated {
		return false
	}
	return p.nowLocked().Sub(p.at) <= p.effectiveKeptLocked(viewerAware, viewerActive)
}

// decorate tells each agent done, idle, or at work its background commands and
// background subagents (including recognized agent CLIs running inside
// background commands), while what was found is recent.
func (p *cmdProber) decorate(sum *herdrSummary) {
	if sum == nil {
		return
	}
	p.decorateWorkspaces(sum.Workspaces)
}

// decorateWorkspaces decorates a slice of workspaces (shared by herdrSummary
// and tmuxSummary) with background commands, native subagents, and CLI
// subagents while the last host scan is still fresh.
func (p *cmdProber) decorateWorkspaces(workspaces []herdrWorkspace) {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.nowLocked()
	proberActive := p.scan != nil || (p.host != nil && p.wakeFn != nil)
	fresh := !p.at.IsZero() && now.Sub(p.at) <= p.effectiveKeptLocked(viewerAware, viewerActive)
	if !fresh && !proberActive {
		return
	}
	livePanes := map[string]bool{}
	for i := range workspaces {
		for j := range workspaces[i].Agents {
			if pid := workspaces[i].Agents[j].PaneID; pid != "" {
				livePanes[pid] = true
			}
		}
	}
	for i := range workspaces {
		for j := range workspaces[i].Agents {
			a := &workspaces[i].Agents[j]
			if a.Exited {
				continue
			}
			if fresh {
				activeCmds := filterLivePaneBgCLIs(p.activeCmdsLocked(a.PaneID, a.Session), a.PaneID, p.socket, livePanes)
				plain, cliSubs := splitBgCmds(activeCmds)
				if len(plain) > 0 {
					a.BgCmds, a.BgCmdList = len(plain), plain[:min(len(plain), maxCmdsShown)]
					if len(plain) > maxCmdsShown {
						a.BgCmdTasks = bgCmdTaskIDs(plain)
					}
				}
				var allNativeSubs []bgAgent
				var nativeSubs []bgAgent
				if e, ok := p.paneEntryLocked(a.PaneID, a.Session); ok {
					allNativeSubs = p.subsForPaneLocked(e, p.subs, p.cmds)
					nativeSubs = subsShown(allNativeSubs, a.Status, a.Bg, a.BgN)
				}
				// Antigravity native subagents run in-process inside the parent agy
				// process (not tracked by Claude's bgProber), so keep the parent's
				// background-working state active while any native subagent is alive.
				if isAgyAgent(a.Agent) && len(nativeSubs) > 0 && (a.Status == herdr.StatusDone || a.Status == herdr.StatusIdle) && a.Bg == "" {
					a.Bg = bgRunning
					a.BgN = len(allNativeSubs)
					var since int64
					for _, ns := range allNativeSubs {
						if ns.Since > 0 && (since == 0 || ns.Since < since) {
							since = ns.Since
						}
					}
					if since == 0 {
						since = p.at.UnixMilli()
					}
					a.BgSince = since
				}
				if len(nativeSubs) > 0 || len(cliSubs) > 0 {
					if len(cliSubs) > maxCmdsShown {
						cliSubs = cliSubs[:maxCmdsShown]
					}
					merged := make([]bgAgent, 0, len(nativeSubs)+len(cliSubs))
					merged = append(merged, nativeSubs...)
					merged = append(merged, cliSubs...)
					a.BgAgentList = merged
				}
			}
			// On the first frame after an AGY pane transitions working -> done/idle,
			// p.at is still before e.from so activeCmdsLocked returns nil until the
			// scheduled post-end cmdProber scan finishes. Hold a.Bg = bgChecking
			// within a bounded 15s window while the prober loop is active (or while
			// active working-turn commands/subagents were already seen for e) so
			// Inbox does not prematurely emit a Pending card before the post-end
			// scan reports BgCmds/nativeSubs.
			if isAgyAgent(a.Agent) && (a.Status == herdr.StatusDone || a.Status == herdr.StatusIdle) && a.Bg == "" && a.BgCmds == 0 && len(a.BgAgentList) == 0 {
				if e, ok := p.ended[a.PaneID]; ok && e.matchesSession(a.Session) && (p.at.IsZero() || p.at.Before(e.from)) && now.Sub(e.from) < 15*time.Second {
					hasPriorWorkingBg := fresh && (len(p.cmdsForPaneInLocked(e, p.cmds)) > 0 || len(p.subsForPaneLocked(e, p.subs, p.cmds)) > 0)
					if proberActive || hasPriorWorkingBg {
						a.Bg = bgChecking
						if p.checking == nil {
							p.checking = map[string]bool{}
						}
						p.checking[a.PaneID] = true
					}
				}
			}
		}
	}
}

// filterLivePaneBgCLIs removes CLI entries that already live in their own
// distinct herdr pane on the same herdr server socket in the current summary so
// they are shown as nested herdr panes via lineageTracker rather than
// duplicated as background CLI rows.
func filterLivePaneBgCLIs(cmds []bgCmd, parentPane, socket string, livePanes map[string]bool) []bgCmd {
	if len(cmds) == 0 || len(livePanes) == 0 || socket == "" {
		return cmds
	}
	var out []bgCmd
	for _, c := range cmds {
		if len(c.clis) == 0 {
			out = append(out, c)
			continue
		}
		var kept []bgCLI
		for _, cli := range c.clis {
			if cli.HerdrPane != "" && cli.HerdrSocket == socket && cli.HerdrPane != parentPane && livePanes[cli.HerdrPane] {
				continue
			}
			kept = append(kept, cli)
		}
		if len(kept) == 0 && strings.HasPrefix(c.Task, "env-") {
			continue
		}
		c.clis = kept
		out = append(out, c)
	}
	return out
}

// envPaneLinks returns child-pane -> parent-session links discovered from
// detached/env-inherited agent CLIs running inside herdr panes on socket.
func (p *cmdProber) envPaneLinks(socket string) []envPaneLink {
	if socket == "" {
		return nil
	}
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return nil
	}
	seen := map[envPaneLink]bool{}
	var out []envPaneLink
	for parentSess, list := range p.cmds {
		for _, c := range list {
			for _, cli := range c.clis {
				if cli.HerdrPane == "" || cli.HerdrSocket != socket || !herdrPaneID.MatchString(cli.HerdrPane) {
					continue
				}
				link := envPaneLink{ChildPane: cli.HerdrPane, ParentSession: parentSess}
				if !seen[link] {
					seen[link] = true
					out = append(out, link)
				}
			}
		}
	}
	return out
}

func comparePIDStr(a, b string) int {
	na, erra := strconv.ParseInt(a, 10, 64)
	nb, errb := strconv.ParseInt(b, 10, 64)
	switch {
	case erra == nil && errb == nil:
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
		return strings.Compare(a, b)
	case erra == nil:
		return -1
	case errb == nil:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func preferBgCmd(candidate, current bgCmd) bool {
	if candidate.Since != current.Since {
		return candidate.Since > current.Since
	}
	return strings.Compare(candidate.sessionKey, current.sessionKey) < 0
}

func (p *cmdProber) cmdsForPaneInLocked(e cmdPane, allCmds map[string][]bgCmd) []bgCmd {
	if len(allCmds) == 0 {
		return nil
	}
	var out []bgCmd
	addCmd := func(c bgCmd) {
		if idx := slices.IndexFunc(out, func(o bgCmd) bool { return o.Task == c.Task }); idx >= 0 {
			prev := out[idx]
			winner, loser := prev, c
			if preferBgCmd(c, prev) {
				winner, loser = c, prev
				if len(winner.clis) > 0 {
					winner.clis = append([]bgCLI(nil), winner.clis...)
				}
			}
			if winner.Desc == "" && loser.Desc != "" {
				winner.Desc = loser.Desc
			}
			for _, cli := range loser.clis {
				if !slices.Contains(winner.clis, cli) {
					winner.clis = append(winner.clis, cli)
				}
			}
			out[idx] = winner
			return
		}
		if len(c.clis) > 0 {
			c.clis = append([]bgCLI(nil), c.clis...)
		}
		out = append(out, c)
	}
	hasProc := e.pid > 0 && e.start > 0
	var allCmdKeys []string
	if hasProc {
		allCmdKeys = sortedMapKeys(allCmds)
		for _, sk := range allCmdKeys {
			for _, c := range allCmds[sk] {
				if c.ownerPID == e.pid && c.ownerStart == e.start {
					addCmd(c)
				}
			}
		}
	}
	allSess := e.allSessions()
	for _, sid := range allSess {
		for _, c := range allCmds[sid] {
			if hasProc && c.ownerPID > 0 && c.ownerStart > 0 && (c.ownerPID != e.pid || c.ownerStart != e.start) {
				continue
			}
			addCmd(c)
		}
	}
	if !hasProc && len(allSess) > 0 {
		allCmdKeys = sortedMapKeys(allCmds)
		for _, sk := range allCmdKeys {
			for _, c := range allCmds[sk] {
				if c.ownerSID != "" && slices.Contains(allSess, strings.ToLower(c.ownerSID)) {
					addCmd(c)
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b bgCmd) int {
		if a.Since != b.Since {
			if a.Since < b.Since {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.Task, b.Task); c != 0 {
			return c
		}
		return strings.Compare(a.sessionKey, b.sessionKey)
	})
	return out
}

func (p *cmdProber) subsForPaneLocked(e cmdPane, allSubs map[string][]bgAgent, allCmds map[string][]bgCmd) []bgAgent {
	if len(allSubs) == 0 {
		return nil
	}
	sids := e.allSessions()
	// Also include task-dir session keys of commands directly owned by this
	// process so subagents in the startup session dir stay visible even after
	// a gateway restart before locate observed the startup SID.
	if e.pid > 0 && e.start > 0 {
		var extraSIDs []string
		for sk, list := range allCmds {
			if !convoUUID.MatchString(sk) || slices.Contains(sids, sk) {
				continue
			}
			for _, c := range list {
				if c.quiet || isSyntheticBgTask(c.Task) {
					continue
				}
				if c.ownerPID == e.pid && c.ownerStart == e.start {
					extraSIDs = append(extraSIDs, sk)
					break
				}
			}
		}
		slices.Sort(extraSIDs)
		sids = append(sids, extraSIDs...)
	}
	var out []bgAgent
	for _, sid := range sids {
		for _, a := range allSubs[sid] {
			if !slices.ContainsFunc(out, func(o bgAgent) bool { return o.ID == a.ID }) {
				out = append(out, a)
			}
		}
	}
	// Preserve each session's remote scan order on same-second ties (do not
	// reorder by ID, which could evict a newer subagent under subsShown).
	slices.SortStableFunc(out, func(a, b bgAgent) int {
		if a.Since == b.Since {
			return 0
		}
		if b.Since < a.Since {
			return -1
		}
		return 1
	})
	return out
}

func (p *cmdProber) isBgCmdLocked(e cmdPane, c bgCmd) bool {
	if c.quiet {
		return true
	}
	for _, sid := range e.allSessions() {
		if p.bgIDs[sid][c.Task] {
			return true
		}
	}
	if c.sessionKey != "" && p.bgIDs[c.sessionKey][c.Task] {
		return true
	}
	if c.ownerSID != "" && p.bgIDs[strings.ToLower(c.ownerSID)][c.Task] {
		return true
	}
	return false
}

func (p *cmdProber) activeCmdsLocked(pane, session string) []bgCmd {
	if c := p.ofLocked(pane, session); len(c) > 0 {
		return c
	}
	// (At work: those it set going in the background only — not what it runs in front now.)
	if e, ok := p.working[pane]; ok && e.matchesSession(session) && !p.at.Before(e.from) {
		var quiet []bgCmd
		for _, c := range p.cmdsForPaneInLocked(e, p.cmds) {
			if p.isBgCmdLocked(e, c) {
				quiet = append(quiet, c)
			}
		}
		return quiet
	}
	return nil
}

// runningTaskCounts returns the number of explicitly-marked background commands
// (quiet or bgIDs) and recognized background CLI subagents currently recorded
// for pane/session while the scan is within TTL. It intentionally does not call
// ofLocked (which depends on ended.from scan freshness), because tmux turn
// transitions do not always advance ended.from and could otherwise miscount a
// finished foreground command as a running background task.
func (p *cmdProber) runningTaskCounts(pane, session string) (cmds, cliSubs int) {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return 0, 0
	}
	e, ok := p.paneEntryLocked(pane, session)
	if !ok {
		if session == "" {
			return 0, 0
		}
		e = cmdPane{session: strings.ToLower(session)}
	}
	var explicitBg []bgCmd
	var cliOnly []bgCmd
	for _, c := range p.cmdsForPaneInLocked(e, p.cmds) {
		if p.isBgCmdLocked(e, c) {
			explicitBg = append(explicitBg, c)
		} else if len(c.clis) > 0 {
			cliOnly = append(cliOnly, c)
		}
	}
	plain, cli := splitBgCmds(explicitBg)
	if len(cliOnly) > 0 {
		if _, extraCli := splitBgCmds(cliOnly); len(extraCli) > 0 {
			seen := make(map[string]bool, len(cli))
			for _, a := range cli {
				seen[a.Agent+"\x00"+a.ID] = true
			}
			for _, a := range extraCli {
				if k := a.Agent + "\x00" + a.ID; !seen[k] {
					seen[k] = true
					cli = append(cli, a)
				}
			}
		}
	}
	return len(plain), len(cli)
}

// cliAgentsOf returns recognized background CLI subagents currently active for
// pane/session (used by apiConversation to upgrade running commands).
func (p *cmdProber) cliAgentsOf(pane, session string) []bgAgent {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return nil
	}
	_, cliSubs := splitBgCmds(p.activeCmdsLocked(pane, session))
	return cliSubs
}

// nativeSubsOf returns fresh live native subagents currently active for
// pane/session, filtering out any ID confirmed ended in p.endedSubs.
func (p *cmdProber) nativeSubsOf(pane, session string) []bgAgent {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return nil
	}
	e, ok := p.paneEntryLocked(pane, session)
	if !ok {
		if session == "" {
			return nil
		}
		e = cmdPane{session: strings.ToLower(strings.TrimSpace(session))}
	}
	raw := p.subsForPaneLocked(e, p.subs, p.cmds)
	if len(raw) == 0 {
		return nil
	}
	var ended map[string]int64
	for _, sid := range e.allSessions() {
		if m := p.endedSubs[sid]; len(m) > 0 {
			if ended == nil {
				ended = make(map[string]int64, len(m))
			}
			for id, at := range m {
				ended[strings.ToLower(id)] = at
			}
		}
	}
	if len(ended) == 0 {
		return raw
	}
	out := make([]bgAgent, 0, len(raw))
	for _, ns := range raw {
		if _, isEnded := ended[strings.ToLower(ns.ID)]; isEnded {
			continue
		}
		out = append(out, ns)
	}
	return out
}

// cliLog returns the host-verified log path for a background CLI subagent
// discovered in a recent scan on this session's host.
func (p *cmdProber) cliLog(agent, sid string) (string, bool) {
	agent = strings.ToLower(strings.TrimSpace(agent))
	sid = strings.ToLower(strings.TrimSpace(sid))
	if agent == "" || !convoUUID.MatchString(sid) {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := agent + "\x00" + sid
	if e, ok := p.cliLogs[key]; ok && p.nowLocked().Sub(e.seenAt) <= cliLogKeep && bgCLILogValid(agent, e.log, sid) {
		return e.log, true
	}
	// Fallback to live p.cmds (also convenient for unit tests seeding p.cmds).
	for _, list := range p.cmds {
		for _, c := range list {
			for _, cli := range c.clis {
				if cli.Agent == agent && cli.Session == sid && bgCLILogValid(agent, cli.Log, sid) {
					return cli.Log, true
				}
			}
		}
	}
	return "", false
}

func (p *cmdProber) recordCLILogsLocked(found map[string][]bgCmd, now time.Time) {
	if p.cliLogs == nil {
		p.cliLogs = map[string]bgCLILogEntry{}
	}
	for k, e := range p.cliLogs {
		if now.Sub(e.seenAt) > cliLogKeep {
			delete(p.cliLogs, k)
		}
	}
	for _, list := range found {
		for _, c := range list {
			for _, cli := range c.clis {
				if !bgCLILogValid(cli.Agent, cli.Log, cli.Session) {
					continue
				}
				p.cliLogs[cli.Agent+"\x00"+cli.Session] = bgCLILogEntry{log: cli.Log, seenAt: now}
			}
		}
	}
	for len(p.cliLogs) > cliLogsMax {
		var oldestKey string
		var oldestAt time.Time
		for k, e := range p.cliLogs {
			if oldestKey == "" || e.seenAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.seenAt
			}
		}
		delete(p.cliLogs, oldestKey)
	}
}

// of: the commands pane's agent (of session; "" any) left running, while
// what was found is recent; nil where none or not known.
func (p *cmdProber) of(pane, session string) []bgCmd {
	viewerAware, viewerActive := p.viewerState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || p.nowLocked().Sub(p.at) > p.effectiveKeptLocked(viewerAware, viewerActive) {
		return nil
	}
	return p.ofLocked(pane, session)
}

func (p *cmdProber) paneEntryLocked(pane, session string) (cmdPane, bool) {
	e, ok := p.working[pane]
	if !ok {
		e, ok = p.ended[pane]
	}
	if !ok || !e.matchesSession(session) {
		return cmdPane{}, false
	}
	return e, true
}

func (p *cmdProber) ofLocked(pane, session string) []bgCmd {
	e, ok := p.ended[pane]
	if !ok || !e.matchesSession(session) || p.at.Before(e.from) {
		return nil // (a look begun before its turn was over: what it ran in front then, maybe)
	}
	return p.cmdsForPaneInLocked(e, p.cmds)
}

func (p *cmdProber) prepareScanLocked(began time.Time) (due bool, working, standing []string) {
	if p.forget > 0 {
		for pane, e := range p.ended {
			if began.Sub(e.told) > p.forget {
				delete(p.ended, pane)
			}
		}
		for pane, e := range p.working {
			if began.Sub(e.told) > p.forget {
				delete(p.working, pane)
			}
		}
	}
	for sid, e := range p.read {
		if began.Sub(e.told) > readForget {
			delete(p.read, sid)
		}
	}
	due = len(p.ended) > 0 || len(p.read) > 0 || len(p.working) > 0
	for _, e := range p.working {
		g := e.watchedGroup()
		if g != "" && !slices.Contains(working, g) {
			working = append(working, g)
		}
	}
	for _, e := range p.ended {
		g := e.watchedGroup()
		if g != "" && !slices.Contains(standing, g) && !slices.Contains(working, g) {
			standing = append(standing, g)
		}
	}
	for _, e := range p.read {
		g := e.watchedGroup()
		if g != "" && !slices.Contains(standing, g) && !slices.Contains(working, g) {
			standing = append(standing, g)
		}
	}
	if !p.soon.After(began) {
		p.soon = time.Time{} // (else it is due still: one coming to done or idle since the last)
	}
	return due, working, standing
}

func mergeWatchedSessions(working, standing []string) []string {
	if len(working) == 0 && len(standing) == 0 {
		return nil
	}
	out := make([]string, 0, len(working)+len(standing))
	seenW := make(map[string]struct{}, len(working))
	seenPrimaryW := make(map[string]struct{}, len(working))
	for _, g := range working {
		if _, dup := seenW[g]; dup {
			continue
		}
		seenW[g] = struct{}{}
		for _, part := range strings.Split(g, ",") {
			if part != "" {
				seenPrimaryW[part] = struct{}{}
			}
		}
		out = append(out, "w:"+g)
	}
	seenS := make(map[string]struct{}, len(standing))
	for _, g := range standing {
		prim, _, _ := strings.Cut(g, ",")
		if _, inW := seenPrimaryW[prim]; inW {
			continue
		}
		if _, dup := seenS[g]; dup {
			continue
		}
		seenS[g] = struct{}{}
		out = append(out, "s:"+g)
	}
	return out
}

func mergeBgCmdMaps(dst, src map[string][]bgCmd) {
	for sid, list := range src {
		cur := dst[sid]
		if len(cur) == 0 {
			copied := make([]bgCmd, len(list))
			for i, c := range list {
				if len(c.clis) > 0 {
					c.clis = append([]bgCLI(nil), c.clis...)
				}
				copied[i] = c
			}
			dst[sid] = copied
			continue
		}
		for _, c := range list {
			if idx := slices.IndexFunc(cur, func(o bgCmd) bool { return o.Task == c.Task }); idx >= 0 {
				if cur[idx].Desc == "" && c.Desc != "" {
					cur[idx].Desc = c.Desc
				}
				for _, cli := range c.clis {
					if !slices.Contains(cur[idx].clis, cli) {
						cur[idx].clis = append(cur[idx].clis, cli)
					}
				}
			} else {
				if len(c.clis) > 0 {
					c.clis = append([]bgCLI(nil), c.clis...)
				}
				cur = append(cur, c)
			}
		}
		dst[sid] = cur
	}
}

// runBatchedCmdScan runs scan over watched in batches of at most
// maxWatchedScanned so merging multiple sessions on one host never silently
// drops watched sessions past the script's argument cap. Each individual call
// is capped at min(cmdScanCallTimeout, remaining round budget), and all batches
// share roundCtx / roundDeadline. Any batch error or incomplete batch fails the
// entire round so partial results never wipe state.
func runBatchedCmdScan(roundCtx context.Context, clk cmdClock, roundDeadline time.Time, scan cmdScanFunc, watched []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
	if clk == nil {
		clk = realCmdClock{}
	}
	runOne := func(batch []string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
		if err := roundCtx.Err(); err != nil {
			return nil, nil, nil, false, err
		}
		rem := roundDeadline.Sub(clk.Now())
		if rem <= 0 {
			return nil, nil, nil, false, context.DeadlineExceeded
		}
		sctx, cancel := withCmdTimeout(roundCtx, clk, min(cmdScanCallTimeout, rem))
		defer cancel()
		return scan(sctx, batch)
	}
	if len(watched) <= maxWatchedScanned {
		return runOne(watched)
	}
	mergedCmds := map[string][]bgCmd{}
	mergedSubs := map[string][]bgAgent{}
	mergedIDs := map[string]map[string]bool{}
	for start := 0; start < len(watched); start += maxWatchedScanned {
		end := min(start+maxWatchedScanned, len(watched))
		c, subs, ids, whole, err := runOne(watched[start:end])
		if err != nil {
			return nil, nil, nil, false, err
		}
		if !whole {
			return nil, nil, nil, false, nil
		}
		mergeBgCmdMaps(mergedCmds, c)
		for sid, list := range subs {
			mergedSubs[sid] = append([]bgAgent(nil), list...)
		}
		for sid, set := range ids {
			if mergedIDs[sid] == nil {
				mergedIDs[sid] = map[string]bool{}
			}
			for tid, ok := range set {
				if ok {
					mergedIDs[sid][tid] = true
				}
			}
		}
	}
	return mergedCmds, mergedSubs, mergedIDs, true, nil
}

func (p *cmdProber) applyScanResult(began time.Time, found map[string][]bgCmd, subs map[string][]bgAgent, ids map[string]map[string]bool, whole bool, err error, viewerAware, viewerActive bool) {
	// Backfill verified task-directory aliases onto every prober receiving a
	// complete shared host scan (not only the session whose SSH connection ran
	// the scan) BEFORE locking p.mu so considerProc refreshes pane aliases cleanly.
	if err == nil && whole && len(found) > 0 {
		p.mu.Lock()
		onFound := p.onScanFound
		p.mu.Unlock()
		if onFound != nil {
			onFound(found)
		}
	}
	p.mu.Lock()
	// (What this look found, in place of the last's: one ended, or of a session no longer at
	// work, goes with it — review of 11-25.)
	// On output-budget overflow (ErrOutputTooLarge or script budget marker),
	// keep the last known lists intact instead of wiping the whole host's
	// background tasks; they still age out naturally after p.kept if
	// overflow persists.
	var changed bool
	if errors.Is(err, sshx.ErrOutputTooLarge) || errors.Is(err, errScanBudget) {
		changed = false
		p.budgetTruncated = true
		if viewerAware && !viewerActive {
			if idle := p.effectiveIdleKeptLocked(); idle > p.atKept {
				p.atKept = idle
			}
		}
	} else {
		if ids == nil {
			ids = map[string]map[string]bool{}
		}
		changed = !sameIDs(p.bgIDs, ids)
		p.bgIDs = ids
		if err != nil || !whole {
			// (Not known, or not all of it: nothing told, rather than what was.)
			changed = changed || !p.at.IsZero()
			p.at, p.cmds, p.subs, p.endedSubs, p.atKept, p.budgetTruncated, p.treeBudgetCut = time.Time{}, nil, nil, nil, 0, false, false
		} else {
			p.budgetTruncated = false
			anyTreeCut := false
			for _, list := range found {
				for _, c := range list {
					if c.TreeCut {
						anyTreeCut = true
						break
					}
				}
				if anyTreeCut {
					break
				}
			}
			p.treeBudgetCut = anyTreeCut
			liveSubs, endedSubs := splitLiveAndEndedSubs(subs)
			changed = changed || p.at.IsZero() || !sameCmds(p.cmds, found) || !sameSubs(p.subs, liveSubs)
			// (Or the same, but now told of a pane it was not before: one
			// come to done or idle after the last look began.)
			for pane, e := range p.ended {
				if (p.at.IsZero() || p.at.Before(e.from)) && !began.Before(e.from) {
					if len(p.cmdsForPaneInLocked(e, found)) > 0 || len(p.subsForPaneLocked(e, liveSubs, found)) > 0 || p.checking[pane] {
						changed = true
					}
					delete(p.checking, pane)
				}
			}
			for _, e := range p.working {
				if p.at.Before(e.from) && !began.Before(e.from) && (len(p.cmdsForPaneInLocked(e, found)) > 0 || len(p.subsForPaneLocked(e, liveSubs, found)) > 0) {
					changed = true
				}
			}
			p.at, p.cmds, p.subs, p.endedSubs = began, found, liveSubs, endedSubs // (as of when the look began)
			if viewerAware {
				if viewerActive {
					p.atKept = p.effectiveActiveKeptLocked()
				} else {
					p.atKept = p.effectiveIdleKeptLocked()
				}
			}
			p.recordCLILogsLocked(found, began)
		}
	}
	startPoke := false
	if changed && p.poke != nil {
		p.pokePending = true
		if !p.pokeRunning {
			p.pokeRunning = true
			startPoke = true
		}
	}
	p.mu.Unlock()
	if startPoke {
		go p.drainPoke()
	}
}

// run looks when due, until ctx ends.
func (p *cmdProber) run(ctx context.Context) {
	p.mu.Lock()
	clk := p.getClockLocked()
	p.mu.Unlock()
	timer := clk.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		viewerAware, viewerActive := p.viewerState()
		p.mu.Lock()
		now := p.nowLocked()
		hasTargets := len(p.ended) > 0 || len(p.read) > 0 || len(p.working) > 0
		if viewerAware && !viewerActive {
			if idle := p.effectiveIdleKeptLocked(); idle > p.atKept {
				p.atKept = idle
			}
		}
		wait := p.sched.nextWait(now, hasTargets, viewerAware, viewerActive, p.every, p.idleEvery, p.soon)
		p.mu.Unlock()
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
			continue
		case <-timer.C():
		}
		viewerAwareNow, viewerNow := p.viewerState()
		p.mu.Lock()
		began := p.nowLocked()
		if !p.sched.retryAt.IsZero() && !p.sched.retryAt.After(began) && viewerAwareNow && !viewerNow {
			p.sched.retryAt = time.Time{}
			hasTargetsNow := len(p.ended) > 0 || len(p.read) > 0 || len(p.working) > 0
			if p.sched.nextWait(began, hasTargetsNow, viewerAwareNow, viewerNow, p.every, p.idleEvery, p.soon) > 0 {
				p.mu.Unlock()
				continue
			}
		}
		due, w, st := p.prepareScanLocked(began)
		scan := p.scan
		retryDelay := p.retryDelay
		var wasRetry bool
		if due && scan != nil {
			wasRetry = p.sched.markBegan(began)
		}
		p.mu.Unlock()
		if !due || scan == nil {
			continue
		}
		watched := mergeWatchedSessions(w, st)
		roundDeadline := clk.Now().Add(cmdScanRoundTimeout)
		roundCtx, roundCancel := withCmdTimeout(ctx, clk, cmdScanRoundTimeout)
		found, subs, ids, whole, err := runBatchedCmdScan(roundCtx, clk, roundDeadline, scan, watched)
		roundCancel()
		if ctx.Err() != nil {
			return
		}
		viewerAwareAfter, viewerAfter := p.viewerState()
		p.mu.Lock()
		p.sched.noteResult(p.nowLocked(), err, wasRetry, viewerAwareAfter && viewerAfter, retryDelay)
		p.mu.Unlock()
		p.applyScanResult(began, found, subs, ids, whole, err, viewerAwareAfter, viewerAfter)
	}
}

// Host-level shared herdr background-command scanner -------------------------

type cmdHostKey struct {
	ownerID    int64
	hostID     int64
	hostConfig string
}

type cmdHostMember struct {
	prober    *cmdProber
	scan      cmdScanFunc
	isVisible func() bool
	detached  chan struct{}
	once      sync.Once
}

func (m *cmdHostMember) markDetached() {
	m.once.Do(func() { close(m.detached) })
}

func (m *cmdHostMember) isDetached() bool {
	select {
	case <-m.detached:
		return true
	default:
		return false
	}
}

type cmdHostRunner struct {
	hub    *cmdHostHub
	key    cmdHostKey
	clock  cmdClock
	cancel context.CancelFunc
	wake   chan struct{}

	mu      sync.Mutex
	closed  bool
	members []*cmdHostMember
	sched   cmdScanSchedule
}

type cmdHostHub struct {
	mu     sync.Mutex
	closed bool
	hosts  map[cmdHostKey]*cmdHostRunner
	clock  cmdClock
	viewer func(ownerID, hostID int64) bool
	wg     sync.WaitGroup
}

func (h *cmdHostHub) setViewer(fn func(ownerID, hostID int64) bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.viewer = fn
	h.mu.Unlock()
}

func (h *cmdHostHub) setClockForTest(clk cmdClock) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.clock = clk
	h.mu.Unlock()
}

func (h *cmdHostHub) getClockLocked() cmdClock {
	if h.clock != nil {
		return h.clock
	}
	return realCmdClock{}
}

func (h *cmdHostHub) checkHostViewer(ownerID, hostID int64) (aware, active bool) {
	if h == nil {
		return false, true
	}
	h.mu.Lock()
	fn := h.viewer
	h.mu.Unlock()
	if fn == nil {
		return false, true
	}
	return true, fn(ownerID, hostID)
}

// attach registers prober under key so all herdr sessions of the same
// (owner, host, hostConfig) share a single SSH scan loop. Returning detach
// removes prober immediately (idempotent); cancelling ctx also detaches it.
func (h *cmdHostHub) attach(ctx context.Context, key cmdHostKey, p *cmdProber, scan cmdScanFunc, isVisible func() bool) func() {
	if h == nil || p == nil {
		return func() {}
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return func() {}
	}
	if h.hosts == nil {
		h.hosts = map[cmdHostKey]*cmdHostRunner{}
	}
	r := h.hosts[key]
	startLoop := false
	var loopCtx context.Context
	if r == nil {
		var cancel context.CancelFunc
		loopCtx, cancel = context.WithCancel(context.Background())
		r = &cmdHostRunner{
			hub:    h,
			key:    key,
			clock:  h.getClockLocked(),
			cancel: cancel,
			wake:   make(chan struct{}, 1),
		}
		h.hosts[key] = r
		startLoop = true
		h.wg.Add(1)
	}
	m := &cmdHostMember{
		prober:    p,
		scan:      scan,
		isVisible: isVisible,
		detached:  make(chan struct{}),
	}
	r.mu.Lock()
	r.members = append(r.members, m)
	p.mu.Lock()
	p.clock = r.clock
	p.wakeFn = r.signalWake
	p.host = r
	p.mu.Unlock()
	r.mu.Unlock()
	if ctx != nil {
		h.wg.Add(1)
	}
	h.mu.Unlock()

	if startLoop {
		go func() {
			defer h.wg.Done()
			r.run(loopCtx)
		}()
	} else {
		r.signalWake()
	}

	detach := func() {
		h.detach(key, r, m)
	}
	if ctx != nil {
		go func() {
			defer h.wg.Done()
			select {
			case <-ctx.Done():
				detach()
			case <-m.detached:
			}
		}()
	}
	return detach
}

func (h *cmdHostHub) detach(key cmdHostKey, r *cmdHostRunner, m *cmdHostMember) {
	if h == nil || r == nil || m == nil {
		return
	}
	h.mu.Lock()
	r.mu.Lock()
	idx := slices.Index(r.members, m)
	if idx >= 0 {
		r.members = slices.Delete(r.members, idx, idx+1)
	}
	empty := len(r.members) == 0
	var cancel context.CancelFunc
	if empty && h.hosts[key] == r {
		delete(h.hosts, key)
		r.closed = true
		cancel = r.cancel
	}
	r.mu.Unlock()
	h.mu.Unlock()
	m.markDetached()
	if cancel != nil {
		cancel()
	}
}

func (h *cmdHostHub) onViewerActive(ownerID, hostID int64) {
	if h == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	h.mu.Lock()
	var targets []*cmdHostRunner
	for k, r := range h.hosts {
		if k.ownerID == ownerID && k.hostID == hostID {
			targets = append(targets, r)
		}
	}
	h.mu.Unlock()
	for _, r := range targets {
		r.onViewerActive()
	}
}

// close cancels every host runner, clears memberships, and waits until all
// runner and context-watcher goroutines have exited so no further scan results
// are distributed after close returns.
func (h *cmdHostHub) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	runners := make([]*cmdHostRunner, 0, len(h.hosts))
	for _, r := range h.hosts {
		runners = append(runners, r)
	}
	clear(h.hosts)
	h.mu.Unlock()
	for _, r := range runners {
		r.mu.Lock()
		r.closed = true
		ms := append([]*cmdHostMember(nil), r.members...)
		r.members = nil
		cancel := r.cancel
		r.mu.Unlock()
		for _, m := range ms {
			m.markDetached()
		}
		if cancel != nil {
			cancel()
		}
	}
	h.wg.Wait()
}

func (r *cmdHostRunner) isClosed() bool {
	r.mu.Lock()
	c := r.closed
	r.mu.Unlock()
	return c
}

func (r *cmdHostRunner) signalWake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *cmdHostRunner) viewerState() (aware, active bool) {
	hubAware, hubActive := r.hub.checkHostViewer(r.key.ownerID, r.key.hostID)
	r.mu.Lock()
	visFns := make([]func() bool, 0, len(r.members))
	for _, m := range r.members {
		if m.isVisible != nil {
			visFns = append(visFns, m.isVisible)
		}
	}
	r.mu.Unlock()
	aware = hubAware || len(visFns) > 0
	if !aware {
		return false, true
	}
	if hubAware && hubActive {
		return true, true
	}
	for _, fn := range visFns {
		if fn() {
			return true, true
		}
	}
	return true, false
}

func (r *cmdHostRunner) onViewerActive() {
	aware, _ := r.viewerState()
	if !aware {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	now := r.clock.Now()
	stale, debounce := cmdViewerStale, cmdViewerDebounce
	for _, m := range r.members {
		m.prober.mu.Lock()
		if m.prober.viewerStale > 0 && m.prober.viewerStale < stale {
			stale = m.prober.viewerStale
		}
		if m.prober.viewerDebounce > 0 && m.prober.viewerDebounce < debounce {
			debounce = m.prober.viewerDebounce
		}
		m.prober.mu.Unlock()
	}
	r.sched.noteViewerActive(now, stale, debounce)
	r.mu.Unlock()
	r.signalWake()
}

func (r *cmdHostRunner) collectScheduleLocked(viewerAware, viewerActive bool) (hasTargets bool, soon time.Time, every, idleEvery time.Duration) {
	every = cmdEvery
	idleEvery = cmdIdleViewerEvery
	firstEvery, firstIdle := true, true
	for _, m := range r.members {
		p := m.prober
		p.mu.Lock()
		if len(p.ended) > 0 || len(p.read) > 0 || len(p.working) > 0 {
			hasTargets = true
		}
		if !p.soon.IsZero() && (soon.IsZero() || p.soon.Before(soon)) {
			soon = p.soon
		}
		if p.every > 0 && (firstEvery || p.every < every) {
			every = p.every
			firstEvery = false
		}
		if p.idleEvery > 0 && (firstIdle || p.idleEvery < idleEvery) {
			idleEvery = p.idleEvery
			firstIdle = false
		}
		if viewerAware && !viewerActive {
			if idle := p.effectiveIdleKeptLocked(); idle > p.atKept {
				p.atKept = idle
			}
		}
		p.mu.Unlock()
	}
	return hasTargets, soon, every, idleEvery
}

func (r *cmdHostRunner) run(ctx context.Context) {
	timer := r.clock.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		viewerAware, viewerActive := r.viewerState()
		r.mu.Lock()
		if r.closed || ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		now := r.clock.Now()
		hasTargets, soon, every, idleEvery := r.collectScheduleLocked(viewerAware, viewerActive)
		wait := r.sched.nextWait(now, hasTargets, viewerAware, viewerActive, every, idleEvery, soon)
		r.mu.Unlock()

		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			continue
		case <-timer.C():
		}

		viewerAwareNow, viewerNow := r.viewerState()
		r.mu.Lock()
		if r.closed || ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		began := r.clock.Now()
		if !r.sched.retryAt.IsZero() && !r.sched.retryAt.After(began) && viewerAwareNow && !viewerNow {
			r.sched.retryAt = time.Time{}
			hasTargetsNow, soonNow, everyNow, idleEveryNow := r.collectScheduleLocked(viewerAwareNow, viewerNow)
			if r.sched.nextWait(began, hasTargetsNow, viewerAwareNow, viewerNow, everyNow, idleEveryNow, soonNow) > 0 {
				r.mu.Unlock()
				continue
			}
		}
		due := false
		var working, standing []string
		candidates := make([]*cmdHostMember, 0, len(r.members))
		retryDelay := cmdRetryDelay
		for _, m := range r.members {
			if m.scan != nil && !m.isDetached() {
				candidates = append(candidates, m)
			}
			p := m.prober
			p.mu.Lock()
			mDue, mw, ms := p.prepareScanLocked(began)
			if mDue {
				due = true
			}
			working = append(working, mw...)
			standing = append(standing, ms...)
			if p.retryDelay > 0 && p.retryDelay < retryDelay {
				retryDelay = p.retryDelay
			}
			p.mu.Unlock()
		}
		var wasRetry bool
		if due && len(candidates) > 0 {
			wasRetry = r.sched.markBegan(began)
		}
		r.mu.Unlock()

		if !due || len(candidates) == 0 {
			continue
		}
		watched := mergeWatchedSessions(working, standing)
		roundDeadline := r.clock.Now().Add(cmdScanRoundTimeout)
		roundCtx, roundCancel := withCmdTimeout(ctx, r.clock, cmdScanRoundTimeout)
		var (
			found      map[string][]bgCmd
			subs       map[string][]bgAgent
			ids        map[string]map[string]bool
			whole      bool
			err        error
			usedMember *cmdHostMember
			ranAny     bool
		)
		for _, cand := range candidates {
			if ctx.Err() != nil || r.isClosed() {
				roundCancel()
				return
			}
			if roundCtx.Err() != nil || !roundDeadline.After(r.clock.Now()) {
				if err == nil {
					err = context.DeadlineExceeded
				}
				break
			}
			if cand.isDetached() {
				continue
			}
			ranAny = true
			usedMember = cand
			found, subs, ids, whole, err = runBatchedCmdScan(roundCtx, r.clock, roundDeadline, cand.scan, watched)
			if err == nil {
				break
			}
			if (errors.Is(err, sshx.ErrOutputTooLarge) || errors.Is(err, errScanBudget)) && !cand.isDetached() {
				break
			}
			if roundCtx.Err() != nil || !roundDeadline.After(r.clock.Now()) {
				break
			}
		}
		roundCancel()
		if ctx.Err() != nil || r.isClosed() {
			return
		}
		if !ranAny {
			r.mu.Lock()
			if !r.closed && len(r.members) > 0 {
				r.sched.rescanNow = true
			}
			r.mu.Unlock()
			continue
		}
		if err != nil && usedMember != nil && usedMember.isDetached() {
			// Error came from a session that detached mid-scan; drop it and
			// rescan immediately on a remaining healthy member instead of
			// wiping sibling sessions' state.
			r.mu.Lock()
			if !r.closed && len(r.members) > 0 {
				r.sched.rescanNow = true
			}
			r.mu.Unlock()
			continue
		}

		viewerAwareAfter, viewerAfter := r.viewerState()
		r.mu.Lock()
		if r.closed || ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		r.sched.noteResult(r.clock.Now(), err, wasRetry, viewerAwareAfter && viewerAfter, retryDelay)
		targets := make([]*cmdHostMember, 0, len(r.members))
		for _, m := range r.members {
			if !m.isDetached() {
				targets = append(targets, m)
			}
		}
		r.mu.Unlock()
		for _, m := range targets {
			if m.isDetached() || r.isClosed() {
				continue
			}
			m.prober.applyScanResult(began, found, subs, ids, whole, err, viewerAwareAfter, viewerAfter)
		}
	}
}

func sameIDs(a, b map[string]map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if len(v) != len(b[k]) {
			return false
		}
		for id := range v {
			if !b[k][id] {
				return false
			}
		}
	}
	return true
}

func sameBgCmd(a, b bgCmd) bool {
	return a.Task == b.Task && a.Title == b.Title && a.Since == b.Since && a.Out == b.Out && a.Desc == b.Desc && a.AgentHint == b.AgentHint && a.quiet == b.quiet && a.matchCmd == b.matchCmd && a.matchCut == b.matchCut && a.ownerPID == b.ownerPID && a.ownerStart == b.ownerStart && a.ownerSID == b.ownerSID && a.sessionKey == b.sessionKey && slices.Equal(a.clis, b.clis)
}

func sameCmds(a, b map[string][]bgCmd) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.EqualFunc(v, b[k], sameBgCmd) {
			return false
		}
	}
	return true
}

// cmdScanCommand prints the commands Claude Code processes of the SSH
// account run in the background: a line "cmd<TAB><pid><TAB><start
// ticks><TAB><where its output goes, or "monitor:<session>"><TAB><its
// arguments from eval on>"
// each, "clock<TAB><boot time><TAB><ticks a second>", and "more" where it
// stopped short of the rest. The Claude Code
// processes: named claude, or node running Claude Code's program; their
// children only are looked at (as the kernel lists each thread's, else by
// pgrep -P one at a time: a pgrep of BusyBox takes no list, nor, in older
// ones, -u: whose each is, is looked at here). Not this script itself,
// which names Claude Code's program too (its children, its subshells, run
// as Claude Code's shell would: "&& eval '" … "pwd -P >| "). Fixed script.
const agyBgFdsSh = `
agy_bg_fds() {
  agy_fds "$1"
  [ -n "$agylog" ] && return 0
  agysid= agylog= agybase=
  _ab_nl=$(printf '\nx'); _ab_nl=${_ab_nl%x}
  for _ab_fd in "$1"/fd/*; do
    _ab_l=$(readlink "$_ab_fd" 2>/dev/null) || continue
    case $_ab_l in *"$_ab_nl"*) continue;; esac
    _ab_p=$_ab_l
    _ab_cand=
    case $_ab_p in
    */conversations/????????-????-????-????-????????????.db) _ab_p=${_ab_p%.db};;
    */conversations/????????-????-????-????-????????????.db-wal) _ab_p=${_ab_p%.db-wal};;
    */conversations/????????-????-????-????-????????????.db-shm) _ab_p=${_ab_p%.db-shm};;
    */brain/????????-????-????-????-????????????/.system_generated/logs/transcript_full.jsonl)
      _ab_cand=$_ab_p
      _ab_p=${_ab_p%/.system_generated/logs/transcript_full.jsonl};;
    *) continue;;
    esac
    _ab_id=${_ab_p##*/}
    case $_ab_id in *[!0-9a-fA-F-]*) continue;; esac
    _ab_id=$(printf '%s' "$_ab_id" | tr 'A-F' 'a-f')
    if [ -z "$_ab_cand" ]; then
      _ab_base=${_ab_l%/conversations/*}
      _ab_cand="$_ab_base/brain/$_ab_id/.system_generated/logs/transcript_full.jsonl"
    fi
    if [ -f "$_ab_cand" ]; then
      if [ -z "$agylog" ] || [ "$_ab_cand" -nt "$agylog" ]; then
        agysid=$_ab_id
        agylog=$_ab_cand
      fi
    fi
  done
}
`

func cmdScanCommand(watched ...string) string {
	return cmdScanCommandWithBudgets(cmdScanTotalBudget, cliScanBudget, watched...)
}

func cmdScanCommandWithBudget(budget int, watched ...string) string {
	return cmdScanCommandWithBudgets(cmdScanTotalBudget, budget, watched...)
}

// cmdScanCommandWithBudgets builds the host scan script with a unified total
// byte budget (totalBudget <= cmdScanMax) and priority emission order:
//  1. clock + plain cmd / anc / bgid / desc lines (highest priority)
//  2. sub lines (truncating/omitting subagent description first if tight)
//  3. cli lines (lowest priority, capped at min(cliBudget, remaining) and cliScanMaxLines)
func cmdScanCommandWithBudgets(totalBudget, cliBudget int, watched ...string) string {
	if totalBudget < 0 {
		totalBudget = 0
	}
	if cliBudget < 0 {
		cliBudget = 0
	}
	script := claudeConfigDirsSh + `LC_ALL=C
_cldirs_loaded=0
_ensure_cldirs() {
  if [ "$_cldirs_loaded" = 0 ]; then claude_cfg_dirs; _cldirs_loaded=1; fi
}
# _sole_claude_log <sid>: sets _best to the sole matching log across $cldirs
# and _lfound to the match count (0, 1, or 2 for ambiguous). Never guesses by
# mtime, and returns empty when config dir enumeration was incomplete.
_sole_claude_log() {
  _best= _lfound=0
  _ensure_cldirs
  [ "$cldirs_incomplete" = 0 ] || return 0
  while IFS= read -r _cd; do
    [ -n "$_cd" ] || continue
    for _f in "$_cd"/projects/*/"$1".jsonl; do
      [ -f "$_f" ] || continue
      _lfound=$((_lfound + 1))
      if [ "$_lfound" -eq 1 ]; then
        _best=$_f
      else
        _best=
        break
      fi
    done
    [ "$_lfound" -le 1 ] || break
  done <<CORRAL_CLDIRS
$cldirs
CORRAL_CLDIRS
}
_sc_rem=` + strconv.Itoa(totalBudget) + `
_sc_bcut=0
_sc_mark_budget() {
  [ "$_sc_bcut" = 1 ] || { _sc_bcut=1; printf 'budget\n'; }
}
_sc_emit() {
  _sc_l=$((${#1} + 1))
  if [ "$_sc_l" -le "$_sc_rem" ]; then
    printf '%s\n' "$1"
    _sc_rem=$((_sc_rem - _sc_l))
    return 0
  fi
  return 1
}
_sc_find_sub() {
  if find "$1" -maxdepth 0 -printf '' >/dev/null 2>&1; then
    find "$1" -maxdepth 1 -name 'agent-*.jsonl' -mmin -360 -printf '%T@\t%p\n' 2>/dev/null |
      sort -rn | cut -f2-
  else
    # Fallback without GNU find -printf (e.g. BusyBox): cannot sort by mtime, so
    # report incomplete once candidates exceed subsScanned (16) to keep old state.
    find "$1" -maxdepth 1 -name 'agent-*.jsonl' -mmin -360 2>/dev/null |
      awk -v maxn=` + strconv.Itoa(subsScanned) + ` 'NR > maxn { print "UNSORTED_CAP"; exit } { print }'
  fi
}
btime=$(sed -n 's/^btime \([0-9]*\)$/\1/p' /proc/stat 2>/dev/null); hz=$(getconf CLK_TCK 2>/dev/null)
_sc_emit "$(printf 'clock\t%s\t%s' "$btime" "$hz")" || true
` + codexFdsSh + agyFdsSh + agyBgFdsSh + `
codex_bg_fds() {
  cxid= cxlog=
  codex_fds "$1"
  if [ -n "$cxlog" ] && [ -f "$cxlog" ]; then
    codex_log_sid "$cxlog"
    [ -n "$cxid" ] && return 0
    cxlog=
  fi
  if [ -n "$cxpend" ]; then
    for _xb_f in "$cxhome"/sessions/*/*/*/rollout-*-"$cxpend".jsonl; do
      [ -f "$_xb_f" ] || continue
      codex_log_sid "$_xb_f"
      if [ -n "$cxid" ]; then cxlog=$_xb_f; return 0; fi
    done
  fi
  cxid= cxlog=
}
claude_bg_fds() {
  ccsid= cclog=
  _cb_p=$1
  _cb_env=$(tr '\0\n' '\n\001' <"/proc/$_cb_p/environ" 2>/dev/null)
  if printf '%s\n' "$_cb_env" | grep -qx 'CORRAL_SIDE_COPY=1'; then return 0; fi
  _cb_cfg=$(printf '%s\n' "$_cb_env" | sed -n 's/^CLAUDE_CONFIG_DIR=//p' | head -n 1)
  [ -n "$_cb_cfg" ] || _cb_cfg=$HOME/.claude
  _cb_cfg=${_cb_cfg%/}
  _cb_sf="$_cb_cfg/sessions/$_cb_p.json"
  if [ -f "$_cb_sf" ]; then
    ccsid=$(head -c 65536 "$_cb_sf" 2>/dev/null | tr -d '\n' | grep -oE '"sessionId"[ ]*:[ ]*"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"' | head -n 1 | cut -d'"' -f4 | tr 'A-F' 'a-f')
  fi
  if [ -z "$ccsid" ]; then
    _cb_nl=$(printf '\nx'); _cb_nl=${_cb_nl%x}
    for _cb_fd in "/proc/$_cb_p"/fd/*; do
      _cb_l=$(readlink "$_cb_fd" 2>/dev/null) || continue
      case $_cb_l in
      *"$_cb_nl"*|*/subagents/*) continue;;
      "$_cb_cfg"/projects/*/????????-????-????-????-????????????.jsonl)
        _cb_id=${_cb_l##*/}; _cb_id=${_cb_id%.jsonl}
        case $_cb_id in *[!0-9a-fA-F-]*) continue;; esac
        ccsid=$(printf '%s' "$_cb_id" | tr 'A-F' 'a-f')
        cclog=$_cb_l
        break;;
      esac
    done
  fi
  if [ -z "$ccsid" ]; then
    ccsid=$(tr '\0' '\001' <"/proc/$_cb_p/cmdline" 2>/dev/null | awk 'BEGIN { RS = "\001" }
      NR == 1 { next }
      /^--no-session-persistence$/ { nopersist = 1; next }
      want { val = $0; want = 0; next }
      /^(--session-id|--resume|-r)$/ { want = 1; next }
      /^--session-id=/ { val = substr($0, 14); next }
      /^--resume=/ { val = substr($0, 10); next }
      END { if (!nopersist && val ~ /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/) print tolower(val) }')
  fi
  if [ -n "$ccsid" ] && [ -z "$cclog" ]; then
    for _cb_f in "$_cb_cfg"/projects/*/"$ccsid".jsonl; do
      [ -f "$_cb_f" ] || continue
      cclog=$_cb_f
      break
    done
  fi
  if [ -z "$cclog" ] || [ ! -f "$cclog" ]; then ccsid= cclog=; fi
}
_bt_budget=` + strconv.Itoa(cliBudget) + `
_bt_emitted=0
_bt_tree_cut=0
_bt_tab=$(printf '\t')
_bt_nl=$(printf '\nx'); _bt_nl=${_bt_nl%x}
_bt_all_vis=" "
_bt_classify_proc() {
  _bt_cp=$1
  _bt_comm=$(head -c 64 "/proc/$_bt_cp/comm" 2>/dev/null | tr -d '\r\n\t')
  _bt_exe=$(readlink "/proc/$_bt_cp/exe" 2>/dev/null | tr -d '\r\n\t')
  _bt_eclean=${_bt_exe% (deleted)}
  _bt_eb=${_bt_eclean##*/}
  _bt_argv=
  _bt_kind=
  case $_bt_eb in
  agy|antigravity|antigravity-cli) _bt_kind=agy;;
  codex) _bt_kind=codex;;
  claude) _bt_kind=claude;;
  node|nodejs|bun|deno)
    _bt_argv=$(tr '\0\n\t' '\001  ' <"/proc/$_bt_cp/cmdline" 2>/dev/null | head -c 512)
    case $_bt_argv in
    *claude*) _bt_kind=claude;;
    *codex*) _bt_kind=codex;;
    *antigravity*|*agy*) _bt_kind=agy;;
    esac;;
  *)
    case $_bt_eclean in
    */claude/versions/*) _bt_kind=claude;;
    */antigravity-cli/*) _bt_kind=agy;;
    *)
      case $_bt_comm in
      agy) _bt_kind=agy;;
      codex) _bt_kind=codex;;
      claude) _bt_kind=claude;;
      esac;;
    esac;;
  esac
  if [ -n "$_bt_kind" ] && [ -z "$_bt_argv" ]; then
    _bt_argv=$(tr '\0\n\t' '\001  ' <"/proc/$_bt_cp/cmdline" 2>/dev/null | head -c 512)
  fi
}
scan_cmd_tree() {
  [ "$_sc_bcut" = 0 ] || return 0
  _bt_root=$1
  _bt_q=" $_bt_root "
  _bt_vis=" "
  _bt_cnt=0
  _bt_depth=0
  _bt_cur_cut=0
  while [ -n "$_bt_q" ] && [ "$_bt_cnt" -lt 64 ] && [ "$_bt_depth" -lt 16 ] && [ "$_sc_bcut" = 0 ]; do
    _bt_depth=$((_bt_depth + 1))
    _bt_next=
    for _bt_p in $_bt_q; do
      [ "$_sc_bcut" = 0 ] || break
      case $_bt_vis in *" $_bt_p "*) continue;; esac
      if [ "$_bt_cnt" -ge 64 ]; then
        _bt_cur_cut=1
        _bt_tree_cut=1
        break
      fi
      _bt_vis="$_bt_vis$_bt_p "
      case $_bt_all_vis in *" $_bt_p "*) ;; *) _bt_all_vis="$_bt_all_vis$_bt_p ";; esac
      _bt_cnt=$((_bt_cnt + 1))
      [ -O "/proc/$_bt_p" ] || continue
      _bt_classify_proc "$_bt_p"
      _bt_found=0
      if [ -n "$_bt_kind" ]; then
        _bt_sid= _bt_log=
        case $_bt_kind in
        agy) agy_bg_fds "/proc/$_bt_p"; _bt_sid=$agysid _bt_log=$agylog;;
        codex) codex_bg_fds "/proc/$_bt_p"; _bt_sid=$cxid _bt_log=$cxlog;;
        claude) claude_bg_fds "$_bt_p"; _bt_sid=$ccsid _bt_log=$cclog;;
        esac
        # Never rewrite tabs/newlines in log paths (would alias onto a different file); drop them instead.
        case $_bt_log in *"$_bt_tab"*|*"$_bt_nl"*) _bt_sid= _bt_log=;; esac
        if [ -n "$_bt_sid" ] && [ -n "$_bt_log" ]; then
          _bt_line=$(printf 'cli\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$_bt_root" "$_bt_p" "$_bt_comm" "$_bt_eclean" "$_bt_sid" "$_bt_log" "$_bt_argv")
          _bt_len=$((${#_bt_line} + 1))
          if [ "$_bt_emitted" -lt ` + strconv.Itoa(cliScanMaxLines) + ` ] && [ "$_bt_len" -le "$_bt_budget" ] && _sc_emit "$_bt_line"; then
            _bt_budget=$((_bt_budget - _bt_len))
            _bt_emitted=$((_bt_emitted + 1))
          else
            _bt_budget=0
            _sc_mark_budget
          fi
          _bt_found=1
        fi
      fi
      [ "$_bt_found" = 1 ] && continue
      _bt_ch=$(cat /proc/"$_bt_p"/task/*/children 2>/dev/null || pgrep -P "$_bt_p" 2>/dev/null)
      for _bt_c in $_bt_ch; do
        case $_bt_c in ''|*[!0-9]*) continue;; esac
        case $_bt_vis in *" $_bt_c "*) continue;; esac
        _bt_next="$_bt_next $_bt_c"
      done
    done
    _bt_q=$_bt_next
  done
  if [ "$_sc_bcut" = 0 ] && [ -n "$_bt_q" ]; then
    _bt_cur_cut=1
    _bt_tree_cut=1
  fi
  if [ "$_bt_cur_cut" = 1 ] && [ "$_sc_bcut" = 0 ]; then
    _sc_emit "$(printf 'tree_budget\t%s' "$_bt_root")" || _sc_mark_budget
  fi
}
scan_detached_clis() {
  [ "$_sc_bcut" = 0 ] && [ "$_bt_budget" -gt 0 ] && [ "$_bt_emitted" -lt ` + strconv.Itoa(cliScanMaxLines) + ` ] || return 0
  for _dp_d in /proc/[0-9]*; do
    [ "$_sc_bcut" = 0 ] && [ "$_bt_budget" -gt 0 ] && [ "$_bt_emitted" -lt ` + strconv.Itoa(cliScanMaxLines) + ` ] || break
    [ -O "$_dp_d" ] || continue
    _dp=${_dp_d#/proc/}
    [ "$_dp" = "$$" ] && continue
    case $_bt_all_vis in *" $_dp "*) continue;; esac
    _bt_classify_proc "$_dp"
    [ -n "$_bt_kind" ] || continue
    _dp_env=$(tr '\0\n' '\n\001' <"$_dp_d/environ" 2>/dev/null) || continue
    if printf '%s\n' "$_dp_env" | grep -qx 'CORRAL_SIDE_COPY=1'; then continue; fi
    _dp_psrc=
    _dp_ps=$(printf '%s\n' "$_dp_env" | sed -n 's/^CLAUDE_CODE_SESSION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
    if [ -n "$_dp_ps" ]; then
      _dp_psrc="claude:$_dp_ps"
    elif printf '%s\n' "$_dp_env" | grep -q '^CODEX_TOOL_CALL_ID=.'; then
      _dp_ps=$(printf '%s\n' "$_dp_env" | sed -n 's/^CODEX_THREAD_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
      [ -n "$_dp_ps" ] && _dp_psrc="codex:$_dp_ps"
    elif printf '%s\n' "$_dp_env" | grep -qx 'ANTIGRAVITY_AGENT=1'; then
      _dp_ps=$(printf '%s\n' "$_dp_env" | sed -n 's/^ANTIGRAVITY_CONVERSATION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
      [ -n "$_dp_ps" ] || _dp_ps=$(printf '%s\n' "$_dp_env" | sed -n 's/^ANTIGRAVITY_TRAJECTORY_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
      [ -n "$_dp_ps" ] || _dp_ps=$(printf '%s\n' "$_dp_env" | sed -n 's/^ANTIGRAVITY_ROOT_CONVERSATION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
      [ -n "$_dp_ps" ] && _dp_psrc="agy:$_dp_ps"
    fi
    [ -n "$_dp_psrc" ] || continue
    _bt_sid= _bt_log=
    case $_bt_kind in
    agy) agy_bg_fds "$_dp_d"; _bt_sid=$agysid _bt_log=$agylog;;
    codex) codex_bg_fds "$_dp_d"; _bt_sid=$cxid _bt_log=$cxlog;;
    claude) claude_bg_fds "$_dp"; _bt_sid=$ccsid _bt_log=$cclog;;
    esac
    case $_bt_log in *"$_bt_tab"*|*"$_bt_nl"*) _bt_sid= _bt_log=;; esac
    [ -n "$_bt_sid" ] && [ -n "$_bt_log" ] || continue
    _dp_st=$(sed 's/^.*) //' "$_dp_d/stat" 2>/dev/null | cut -d' ' -f20)
    case $_dp_st in ''|*[!0-9]*) continue;; esac
    _dp_hp=$(printf '%s\n' "$_dp_env" | sed -n 's/^HERDR_PANE_ID=//p' | head -n 1 | tr '\t\r\n' '   ')
    _dp_hs=$(printf '%s\n' "$_dp_env" | sed -n 's/^HERDR_SOCKET_PATH=//p' | head -n 1 | tr '\t\r\n' '   ')
    _bt_line=$(printf 'envcli\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$_dp" "$_dp_st" "$_dp_psrc" "$_bt_comm" "$_bt_eclean" "$_bt_sid" "$_bt_log" "$_dp_hp" "$_dp_hs" "$_bt_argv")
    _bt_len=$((${#_bt_line} + 1))
    if [ "$_bt_emitted" -lt ` + strconv.Itoa(cliScanMaxLines) + ` ] && [ "$_bt_len" -le "$_bt_budget" ] && _sc_emit "$_bt_line"; then
      _bt_budget=$((_bt_budget - _bt_len))
      _bt_emitted=$((_bt_emitted + 1))
    else
      _bt_budget=0
      _sc_mark_budget
      break
    fi
  done
}
# Priority 1: plain background commands (cmd / anc / owner / cown / bgid / desc).
seen=
pairs=
_sc_cmd_pids=
_ow_emitted=" "
_ow_sids=" "
_ow_sts=" "
_ow_pairs=" "
_sc_emit_owner() {
  _ow_p=$1
  [ -n "$_ow_p" ] || return 0
  case $_ow_emitted in *" $_ow_p "*) return 0;; esac
  _ow_emitted="$_ow_emitted$_ow_p "
  [ -O "/proc/$_ow_p" ] || return 0
  _ow_st=$(sed 's/^.*) //' "/proc/$_ow_p/stat" 2>/dev/null | cut -d' ' -f20)
  case $_ow_st in ''|*[!0-9]*) return 0;; esac
  _ow_sts="$_ow_sts$_ow_p:$_ow_st "
  _ow_env=$(tr '\0\n' '\n\001' <"/proc/$_ow_p/environ" 2>/dev/null)
  _ow_cfg=$(printf '%s\n' "$_ow_env" | sed -n 's/^CLAUDE_CONFIG_DIR=//p' | head -n 1)
  [ -n "$_ow_cfg" ] || _ow_cfg=$HOME/.claude
  _ow_cfg=${_ow_cfg%/}
  _ow_sid=
  _ow_sf="$_ow_cfg/sessions/$_ow_p.json"
  if [ -f "$_ow_sf" ]; then
    _ow_raw=$(head -c 65536 "$_ow_sf" 2>/dev/null | tr -d '\n')
    _ow_ps=$(printf '%s' "$_ow_raw" | grep -oE '"procStart"[ ]*:[ ]*"?[0-9]+"?' | head -n 1 | grep -oE '[0-9]+')
    if [ "$_ow_ps" = "$_ow_st" ]; then
      _ow_sid=$(printf '%s' "$_ow_raw" | grep -oE '"sessionId"[ ]*:[ ]*"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"' | head -n 1 | cut -d'"' -f4 | tr 'A-F' 'a-f')
    fi
  fi
  _ow_hp=$(printf '%s\n' "$_ow_env" | sed -n 's/^HERDR_PANE_ID=//p' | head -n 1 | tr '\t\r\n' '   ')
  _ow_hs=$(printf '%s\n' "$_ow_env" | sed -n 's/^HERDR_SOCKET_PATH=//p' | head -n 1 | tr '\t\r\n' '   ')
  _sc_emit "$(printf 'owner\t%s\t%s\t%s\t%s\t%s' "$_ow_p" "$_ow_st" "$_ow_sid" "$_ow_hp" "$_ow_hs")" || true
  if [ -n "$_ow_sid" ]; then
    _ow_sids="$_ow_sids$_ow_p:$_ow_sid "
  fi
}
_sc_owner_sid() {
  _os_out=
  _os_key=" $1:"
  case $_ow_sids in
  *"$_os_key"*)
    _os_rest=${_ow_sids#*"$_os_key"}
    _os_out=${_os_rest%% *} ;;
  esac
}
_sc_owner_st() {
  _ost_out=
  _ost_key=" $1:"
  case $_ow_sts in
  *"$_ost_key"*)
    _ost_rest=${_ow_sts#*"$_ost_key"}
    _ost_out=${_ost_rest%% *} ;;
  esac
}
if command -v pgrep >/dev/null 2>&1; then
  claudes=$( { pgrep -x claude; pgrep -f '[c]laude-code/cli'; pgrep -x codex; pgrep -x agy; } 2>/dev/null | sort -u | grep -vx "$$")
  kpairs=$(for c in $claudes; do
    [ -O "/proc/$c" ] || continue
    # (Read twice: a child ending while the list is read may leave others out of that reading.)
    for _ck in $( { cat /proc/"$c"/task/*/children && cat /proc/"$c"/task/*/children; } 2>/dev/null || pgrep -P "$c" 2>/dev/null ); do
      case $_ck in ''|*[!0-9]*) continue;; esac
      printf '%s:%s\n' "$_ck" "$c"
    done
  done | awk -F: '!seen[$1]++')
else
  claudes=" $(for d in /proc/[0-9]*; do
    [ -O "$d" ] || continue
    case "$(head -c 16 "$d/comm" 2>/dev/null) $(tr '\0' ' ' <"$d/cmdline" 2>/dev/null)" in claude\ *|codex\ *|agy\ *|*claude-code"/cli"*) printf '%s ' "${d#/proc/}";; esac
  done)"
  kpairs=$(for d in /proc/[0-9]*; do
    _pp=$(sed 's/^.*) //' "$d/stat" 2>/dev/null | cut -d' ' -f2)
    case $claudes in *" $_pp "*) printf '%s:%s\n' "${d#/proc/}" "$_pp";; esac
  done)
fi
n=0
for kp in $kpairs; do
  k=${kp%%:*}
  _kown=${kp#*:}
  [ "$_kown" != "$kp" ] || _kown=
  l=$(readlink "/proc/$k/fd/1" 2>/dev/null) || continue
  _is_claude_cmd=0
  _agy_tlog=
  case $l in
  */tasks/*.output|*/tasks/*.output" (deleted)") _is_claude_cmd=1;;
  *)
    case $(tr '\0\n' '  ' <"/proc/$k/cmdline" 2>/dev/null) in
    *"&& eval '"*"pwd -P >| "*)
      s=$(tr '\n\0' ' \n' <"/proc/$k/environ" 2>/dev/null | sed -n 's/^CLAUDE_CODE_SESSION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
      if [ -z "$s" ] && [ -n "$_kown" ]; then
        _m_stat=$(sed 's/^.*) //' "/proc/$k/stat" 2>/dev/null)
        _m_ppid=$(printf '%s' "$_m_stat" | cut -d' ' -f2)
        _m_st=$(printf '%s' "$_m_stat" | cut -d' ' -f20)
        if [ "$_m_ppid" = "$_kown" ]; then
          _sc_emit_owner "$_kown"
          _sc_owner_st "$_kown"
          _m_ppid2=$(sed 's/^.*) //' "/proc/$k/stat" 2>/dev/null | cut -d' ' -f2)
          _m_owst2=$(sed 's/^.*) //' "/proc/$_kown/stat" 2>/dev/null | cut -d' ' -f20)
          case $_ost_out:$_m_st:$_m_owst2 in
          ''|:*|*::*|*:|*[!0-9:]*) ;;
          *)
            if [ "$_m_ppid2" = "$_kown" ] && [ "$_m_owst2" = "$_ost_out" ] && [ "$_ost_out" -le "$_m_st" ]; then
              _sc_owner_sid "$_kown"
              s=$_os_out
            fi ;;
          esac
        fi
      fi
      [ -n "$s" ] || continue
      l="monitor:$s"
      _is_claude_cmd=1;;
    *)
      # (A command a Codex or Antigravity CLI runs in the background.)
      e=$(tr '\n\0' ' \n' <"/proc/$k/environ" 2>/dev/null)
      if printf '%s\n' "$e" | grep -q '^CODEX_TOOL_CALL_ID=.'; then
        s=$(printf '%s\n' "$e" | sed -n 's/^CODEX_THREAD_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
        [ -n "$s" ] || continue
        l="codex:$s"
      elif printf '%s\n' "$e" | grep -q '^ANTIGRAVITY_AGENT=1$'; then
        s=$(printf '%s\n' "$e" | sed -n 's/^ANTIGRAVITY_CONVERSATION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
        [ -n "$s" ] || s=$(printf '%s\n' "$e" | sed -n 's/^ANTIGRAVITY_TRAJECTORY_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
        [ -n "$s" ] || s=$(printf '%s\n' "$e" | sed -n 's/^ANTIGRAVITY_ROOT_CONVERSATION_ID=\([0-9a-fA-F-]*\)$/\1/p' | head -n 1)
        [ -n "$s" ] || continue
        for _afd in "/proc/$k"/fd/*; do
          _afl=$(readlink "$_afd" 2>/dev/null) || continue
          case $_afl in
          *"$_bt_tab"*|*"$_bt_nl"*) continue;;
          */.system_generated/tasks/*)
            _afn=${_afd##*/}
            _af_ok=0
            case $_afn in
            1|2) _af_ok=1;;
            *)
              _af_fl=
              if [ -r "/proc/$k/fdinfo/$_afn" ]; then
                while IFS="${_bt_tab} " read -r _afk _afv _; do
                  if [ "$_afk" = "flags:" ]; then _af_fl=$_afv; break; fi
                done <"/proc/$k/fdinfo/$_afn"
              fi
              case $_af_fl in
              *[123567]) _af_ok=1;;
              esac;;
            esac
            [ "$_af_ok" = 1 ] || continue
            case $_afl in
            */.system_generated/tasks/*.log) _agy_tlog=$_afl; break;;
            *) [ -z "$_agy_tlog" ] && _agy_tlog=$_afl;;
            esac;;
          esac
        done
        if [ -z "$_agy_tlog" ]; then
          _l0=$(readlink "/proc/$k/fd/0" 2>/dev/null)
          case $_l0:$l in
          pipe:*:pipe:*|pipe:*:socket:*|socket:*:pipe:*|socket:*:socket:*) continue;;
          esac
          case $_l0:$l in
          /dev/pts/*:*|*:/dev/pts/*) ;;
          *)
            _agy_cmd=$(tr '\0\n' '  ' <"/proc/$k/cmdline" 2>/dev/null)
            case $_agy_cmd in
            *@playwright/mcp*|*playwright-mcp*|*mcp-server*|*mcp_server*|*mcp-remote*|*modelcontextprotocol/server*) continue;;
            esac;;
          esac
        fi
        l="agy:$s"
      else
        continue
      fi;;
    esac;;
  esac
  [ "$n" -lt 256 ] || { echo more; break; }
  n=$((n + 1))
  _k_stat=$(sed 's/^.*) //' "/proc/$k/stat" 2>/dev/null)
  _k_ppid=$(printf '%s' "$_k_stat" | cut -d' ' -f2)
  st=$(printf '%s' "$_k_stat" | cut -d' ' -f20)
  case $l in
  codex:*|agy:*) t=$(tr '\0\n\t' '   ' <"/proc/$k/cmdline" 2>/dev/null | sed 's/^[^ ]*sh -l\{0,1\}c //' | head -c ` + strconv.Itoa(maxBgCmdMatchBytes+1) + `);; # (a shell's command; else the program itself, run as it is; +1 byte detects >4 KiB cut)
  monitor:*) t=$(tr '\0\n\t' '   ' <"/proc/$k/cmdline" 2>/dev/null | awk -v "m=&& eval '" '` + cmdEvalAwk + `' | head -c ` + strconv.Itoa(maxBgCmdMatchBytes+1) + `);;
  *) t=$(tr '\0\n\t' '   ' <"/proc/$k/cmdline" 2>/dev/null | awk -v "m=&& eval '" '` + cmdEvalAwk + `' | head -c 400);;
  esac
  if [ "$_is_claude_cmd" = 1 ] && [ -n "$_kown" ]; then
    if [ "$_k_ppid" != "$_kown" ]; then
      _kown=
    else
      _sc_emit_owner "$_kown"
      _sc_owner_st "$_kown"
      _k_ppid2=$(sed 's/^.*) //' "/proc/$k/stat" 2>/dev/null | cut -d' ' -f2)
      _ow_st2=$(sed 's/^.*) //' "/proc/$_kown/stat" 2>/dev/null | cut -d' ' -f20)
      case $_ost_out:$st:$_ow_st2 in
      ''|:*|*::*|*:|*[!0-9:]*) _kown= ;;
      *)
        if [ "$_k_ppid2" != "$_kown" ] || [ "$_ow_st2" != "$_ost_out" ] || [ "$_ost_out" -gt "$st" ]; then
          _kown=
        fi ;;
      esac
    fi
  fi
  _sc_line=$(printf 'cmd\t%s\t%s\t%s\t%s' "$k" "$st" "$(printf '%s' "$l" | tr '\t\n' '  ')" "$t")
  if ! _sc_emit "$_sc_line"; then
    _sc_mark_budget
    break
  fi
  if [ "$_is_claude_cmd" = 1 ] && [ -n "$_kown" ]; then
    _sc_emit "$(printf 'cown\t%s\t%s' "$k" "$_kown")" || true
  fi
  if [ -n "$_agy_tlog" ]; then
    _sc_emit "$(printf 'atask\t%s\t%s' "$k" "$_agy_tlog")" || true
  fi
  _sc_cmd_pids="$_sc_cmd_pids $k"
  case $l in
  */tasks/*.output*)
    x=${l##*/tasks/}; seen="$seen ${x%%.output*}"; y=${l%/tasks/*}
    _ps_s=${y##*/}
    case $_ps_s in *[A-F]*) _ps_s=$(printf '%s' "$_ps_s" | tr 'A-F' 'a-f');; esac
    pairs="$pairs $_ps_s/${x%%.output*}/$_kown"
    if [ -n "$_kown" ]; then
      case $_ow_pairs in *" $_kown:$_ps_s "*) ;; *) _ow_pairs="$_ow_pairs$_kown:$_ps_s ";; esac
    fi ;;
  esac
  case $l in
  codex:*)
    # (Its parents, a few up: a command in Codex's sandbox is told by
    # the sandbox's process it runs under.)
    a=$k; anc=
    for _ in 1 2 3 4 5; do
      a=$(sed 's/^.*) //' "/proc/$a/stat" 2>/dev/null | cut -d' ' -f2)
      case $a in ""|0|1|*[!0-9]*) break;; esac
      anc="$anc,$a"
    done
    _sc_emit "$(printf 'anc\t%s\t%s' "$k" "${anc#,}")" || true;;
  esac
done
# (Of a session at work, which of the commands found running its log says it set going in the
# background — only watched groups matching $pairs (by session alias or owning Claude PID's
# current sessionId); reads current log first then merges alias/task-dir logs of the same
# process; tail 256 KiB first, falling back to full log if any active task is missing.)
for a in "$@"; do
  case $a in w:*) ;; *) continue;; esac
  [ -n "$pairs" ] || break
  _sc_g=${a#w:}
  _sc_prim=${_sc_g%%,*}
  _sc_grp=" $(printf '%s' "$_sc_g" | tr ',' ' ') "
  _sc_need=
  _sc_extra=
  for _sc_p in $pairs; do
    _sc_ps=${_sc_p%%/*}
    _sc_rest=${_sc_p#*/}
    _sc_pid=${_sc_rest%%/*}
    _sc_po=${_sc_rest#*/}
    [ "$_sc_po" != "$_sc_rest" ] || _sc_po=
    _sc_match=0
    case $_sc_grp in *" $_sc_ps "*) _sc_match=1;; esac
    if [ "$_sc_match" = 0 ] && [ -n "$_sc_po" ]; then
      _sc_owner_sid "$_sc_po"
      if [ -n "$_os_out" ]; then
        case $_sc_grp in *" $_os_out "*) _sc_match=1;; esac
      fi
    fi
    [ "$_sc_match" = 1 ] || continue
    case $_sc_pid in *[!A-Za-z0-9_-]*|"") continue;; esac
    case " $_sc_need " in *" $_sc_pid "*) ;; *) _sc_need="$_sc_need $_sc_pid";; esac
    case $_sc_grp in *" $_sc_ps "*) ;; *)
      case " $_sc_extra " in *" $_sc_ps "*) ;; *) _sc_extra="$_sc_extra $_sc_ps";; esac ;;
    esac
  done
  [ -n "$_sc_need" ] || continue
  _sc_rem_need="$_sc_need"
  _sc_done_logs=" "
  for _sc_ls in $_sc_grp $_sc_extra; do
    [ -n "$_sc_rem_need" ] || break
    case $_sc_done_logs in *" $_sc_ls "*) continue;; esac
    _sc_done_logs="$_sc_done_logs$_sc_ls "
    _sole_claude_log "$_sc_ls"
    f=$_best
    [ -f "$f" ] || continue
    _sc_ids=$(tail -c 262144 "$f" 2>/dev/null | grep -o '"backgroundTaskId":"[A-Za-z0-9_-]*"' | sed 's/^"backgroundTaskId":"//; s/"$//' | sort -u)
    _sc_miss=0
    for _sc_nid in $_sc_rem_need; do
      case "$_bt_nl$_sc_ids$_bt_nl" in *"$_bt_nl$_sc_nid$_bt_nl"*) ;; *) _sc_miss=1; break;; esac
    done
    if [ "$_sc_miss" = 1 ]; then
      _sc_ids=$(grep -o '"backgroundTaskId":"[A-Za-z0-9_-]*"' "$f" | sed 's/^"backgroundTaskId":"//; s/"$//' | sort -u)
    fi
    _sc_next_need=
    for _sc_nid in $_sc_rem_need; do
      case "$_bt_nl$_sc_ids$_bt_nl" in
      *"$_bt_nl$_sc_nid$_bt_nl"*)
        _sc_emit "$(printf 'bgid\t%s\t%s' "$_sc_prim" "$_sc_nid")" || true ;;
      *)
        _sc_next_need="$_sc_next_need $_sc_nid" ;;
      esac
    done
    _sc_rem_need=$_sc_next_need
  done
done
# (Of each command a Claude Code's task file tells, what the agent said it does — its call's
# "description", as the agent's own page shows it: searches the owning process's current log
# first, then the task-dir session log and any watched aliases of the same group. At most 16.)
i=0; told=
for p in $pairs; do
  [ "$i" -lt 16 ] || break
  s=${p%%/*}; _pr=${p#*/}; id=${_pr%%/*}; _po=${_pr#*/}
  [ "$_po" != "$_pr" ] || _po=
  _pk="$s/$id"
  case " $told " in *" $_pk "*) continue;; esac
  told="$told $_pk"
  case $s in *[!0-9a-fA-F-]*|"") continue;; esac
  case $id in *[!A-Za-z0-9_-]*|"") continue;; esac
  _sc_cands=
  if [ -n "$_po" ]; then
    _sc_owner_sid "$_po"
    [ -n "$_os_out" ] && _sc_cands="$_os_out"
  fi
  case " $_sc_cands " in *" $s "*) ;; *) _sc_cands="$_sc_cands $s";; esac
  for a in "$@"; do
    _ag=" $(printf '%s' "${a#?:}" | tr ',' ' ') "
    _ag_hit=0
    case $_ag in *" $s "*) _ag_hit=1;; esac
    if [ "$_ag_hit" = 0 ] && [ -n "$_os_out" ]; then
      case $_ag in *" $_os_out "*) _ag_hit=1;; esac
    fi
    if [ "$_ag_hit" = 1 ]; then
      for _as in $_ag; do
        case " $_sc_cands " in *" $_as "*) ;; *) _sc_cands="$_sc_cands $_as";; esac
      done
    fi
  done
  _found_desc=0
  _did_any_log=0
  for _cs in $_sc_cands; do
    _sole_claude_log "$_cs"
    f=$_best
    [ -f "$f" ] || continue
    _did_any_log=1
    tu=$(grep -m 1 -F "\"backgroundTaskId\":\"$id\"" "$f" | grep -o '"tool_use_id":"[A-Za-z0-9_-]*"' | head -n 1 | cut -d'"' -f4)
    [ -n "$tu" ] || continue
    w=$(grep -m 1 -F "\"id\":\"$tu\"" "$f" | sed "s/^.*\"id\":\"$tu\"//; s/\"id\":\".*//; s/\"type\":\"tool_use\".*//" | grep -oE '"description":"([^"\\]|\\.)*"' | head -n 1 | head -c 600)
    if [ -n "$w" ]; then
      _sc_emit "$(printf 'desc\t%s\t%s\t{%s}' "$s" "$id" "$w")" || true
      _found_desc=1
      break
    fi
  done
  [ "$_did_any_log" = 1 ] && i=$((i + 1))
done
# Priority 2: native background subagents — bounded newest-first streaming
# (never buffer find output in a shell variable; drop description before
# marking budget cut; mark budget cut if any required sub/cli line is dropped
# or any candidate cap is hit), scanning every session dir in each watched
# group plus any task-dir SID discovered via process ownership, followed in
# the same consumer shell by Priority 3 (CLI lines) so _sc_rem and _sc_bcut
# carry over.
{
  _sc_sub_seen=" "
  _sc_sub_sids=
  _sc_sub_n=0
  for a in "$@"; do
    _sg=" $(printf '%s' "${a#?:}" | tr ',' ' ') "
    _slist=$_sg
    for _ow_entry in $_ow_sids; do
      _oe_p=${_ow_entry%%:*}
      _oe_s=${_ow_entry#*:}
      case $_sg in *" $_oe_s "*)
        for _op_entry in $_ow_pairs; do
          case $_op_entry in "$_oe_p":*)
            _op_s=${_op_entry#*:}
            case " $_slist " in *" $_op_s "*) ;; *) _slist="$_slist $_op_s";; esac ;;
          esac
        done ;;
      esac
    done
    for s in $_slist; do
      case $_sc_sub_seen in *" $s "*) continue;; esac
      _sc_sub_seen="$_sc_sub_seen$s "
      _sc_sub_sids="$_sc_sub_sids $s"
      _sc_sub_n=$((_sc_sub_n + 1))
    done
  done
  _sc_per_n=` + strconv.Itoa(subCandPerSession) + `
  _sc_per_b=` + strconv.Itoa(subCandBytesPerSession) + `
  _sc_batch_cap=0
  if [ "$_sc_sub_n" -gt 1 ]; then
    if [ $((_sc_sub_n * _sc_per_n)) -gt ` + strconv.Itoa(subCandTotalMax) + ` ]; then
      _sc_per_n=$((` + strconv.Itoa(subCandTotalMax) + ` / _sc_sub_n))
      [ "$_sc_per_n" -ge 1 ] || _sc_per_n=1
      _sc_batch_cap=1
    fi
    if [ $((_sc_sub_n * _sc_per_b)) -gt ` + strconv.Itoa(subCandTotalBytes) + ` ]; then
      _sc_per_b=$((` + strconv.Itoa(subCandTotalBytes) + ` / _sc_sub_n))
      [ "$_sc_per_b" -ge 512 ] || _sc_per_b=512
      _sc_batch_cap=1
    fi
  fi
  for s in $_sc_sub_sids; do
    _sole_claude_log "$s"
    [ "$_lfound" -eq 1 ] || continue
    for d in "${_best%.jsonl}/subagents"; do
      [ -d "$d" ] || continue
      _sc_find_sub "$d" |
        awk -v s="$s" -v maxn="$_sc_per_n" -v maxb="$_sc_per_b" '{
          if ($0 == "UNSORTED_CAP") {
            print "CAP\t"
            exit
          }
          b += length($0) + 1
          if (NR > maxn || b > maxb) {
            exit
          }
          print s "\t" $0
        }'
      break
    done
  done
  if [ -n "$_sc_sub_sids" ] && command -v python3 >/dev/null 2>&1; then
    python3 -I - $_sc_sub_sids <<'CORRAL_AGY_SUBS' 2>/dev/null || true
import errno, json, os, re, stat, sys, time
from datetime import datetime

uuid_re = re.compile(r'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')
sub_id_re = re.compile(r'(?:conversation[_\s]?id\s*[:=]\s*"?|["\s(])([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:$|[^0-9a-f/_-])', re.I)
msg_sender_re = re.compile(r'^\[Message\]\s+[^\n]*?\bsender=([^\s]+)', re.M)
lock_re = re.compile(r'^(.*)/presence/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.lock$')
bg_start_re = re.compile(r'^Tool is running as a background task with task id:\s*(\S+)', re.M)
bg_desc_re = re.compile(r'^Task Description:[ \t]*([^\r\n]+)', re.M)
dur_token_re = re.compile(r'(\d+)\s*(h(?:ours?|rs?)?|m(?:in(?:ute)?s?)?|s(?:ec(?:ond)?s?)?)', re.I)
bg_done_re = re.compile(r'Task (?:id )?"([^"]+)" (?:finished with result:|cancelled|canceled|killed|stopped|terminated|failed|timed out)', re.I)
bg_done_prefix_re = re.compile(r'^Task (?:id )?"([^"]+)"\s+[^\n]+', re.I)
bg_cancel_re = re.compile(r'Task (?:id )?"([^"]+)" (?:cancelled|canceled|killed|stopped|terminated)', re.I)
task_not_running_re = re.compile(r'Task (?:id )?"([^"]+)" is not running', re.I)
global_stop_re = re.compile(r'^\[Notice\]\s+All your (subagents and )?background tasks have been stopped\b', re.I)
timer_expired_re = re.compile(r'^Scheduled timer of\b[^\n]*\bhas expired\.?', re.I)
cron_triggered_re = re.compile(r'^Cron schedule triggered \(iteration (\d+)\)\.?', re.I)
cron_done_re = re.compile(r'^Cron schedule (?:completed|cancelled|canceled) after\b', re.I)
invalid_tool_re = re.compile(r'(?:Incorrect argument format for tool|Invalid arguments? for tool|Failed to parse arguments? for tool|Error (?:executing|calling) tool)\s+["\']?([A-Za-z0-9_.-]+)["\']?', re.I)

def lstat_kind(p):
    try:
        st = os.lstat(p)
        m = st.st_mode
        if stat.S_ISLNK(m):
            return 'lnk', None
        if stat.S_ISDIR(m):
            return 'dir', st
        if stat.S_ISREG(m):
            return 'reg', st
        return 'other', None
    except OSError as e:
        if e.errno in (errno.ENOENT, errno.ENOTDIR):
            return 'miss', None
        return 'err', None

def lstat_dir(p):
    return lstat_kind(p)[0] == 'dir'

def safe_agy_log(base, sid):
    brain = os.path.join(base, 'brain')
    sdir = os.path.join(brain, sid)
    sysd = os.path.join(sdir, '.system_generated')
    logd = os.path.join(sysd, 'logs')
    for d in (brain, sdir, sysd, logd):
        k, _ = lstat_kind(d)
        if k == 'lnk' or k == 'other':
            return None, None, 'lnk'
        if k == 'err':
            return None, None, 'err'
        if k != 'dir':
            return None, None, 'miss'
    saw_err = False
    for name in ('transcript_full.jsonl', 'transcript.jsonl'):
        lf = os.path.join(logd, name)
        k, st = lstat_kind(lf)
        if k == 'lnk' or k == 'other':
            return None, None, 'lnk'
        if k == 'reg':
            return lf, st, 'ok'
        if k == 'err':
            saw_err = True
    return None, None, ('err' if saw_err else 'miss')

def unquote_arg(v):
    if not isinstance(v, str):
        return ''
    if len(v) >= 2 and v[0] == '"' and v[-1] == '"':
        try:
            u = json.loads(v)
            if isinstance(u, str):
                return u
        except Exception:
            pass
    return v

def arg_str(args, *keys):
    if not isinstance(args, dict):
        return ''
    for k in keys:
        u = unquote_arg(args.get(k))
        if u:
            return u
    return ''

def arg_list(args, *keys):
    if not isinstance(args, dict):
        return []
    for k in keys:
        v = args.get(k)
        if isinstance(v, list):
            return [unquote_arg(x).strip().lower() for x in v if isinstance(x, str)]
        if isinstance(v, str) and v.strip():
            s = v.strip()
            for cand in (s, unquote_arg(s).strip()):
                try:
                    arr = json.loads(cand)
                    if isinstance(arr, list):
                        return [unquote_arg(x).strip().lower() for x in arr if isinstance(x, str)]
                except Exception:
                    pass
    return []

def arg_bool(args, *keys):
    if not isinstance(args, dict):
        return False
    for k in keys:
        v = args.get(k)
        if isinstance(v, bool):
            return v
        if isinstance(v, str):
            u = unquote_arg(v).strip().lower()
            if u == 'true':
                return True
            if u == 'false':
                return False
    return False

def arg_int(args, *keys):
    if not isinstance(args, dict):
        return 0
    for k in keys:
        v = args.get(k)
        if isinstance(v, bool):
            continue
        if isinstance(v, (int, float)) and v > 0:
            return int(v)
        if isinstance(v, str):
            u = unquote_arg(v).strip()
            try:
                n = int(float(u))
                if n > 0:
                    return n
            except Exception:
                pass
    return 0

def sender_matches(a, b):
    la, lb = (a or '').strip().lower(), (b or '').strip().lower()
    if not la or not lb:
        return False
    if la == lb:
        return True
    if '/' not in la and lb.endswith('/' + la):
        return True
    if '/' not in lb and la.endswith('/' + lb):
        return True
    return False

def generic_failed(r, content):
    st_u = (r.get('status') or '').strip().upper()
    if st_u in ('ERROR', 'REJECTED', 'DENIED'):
        return True
    if (r.get('error') or '').strip():
        return True
    if st_u != 'DONE':
        low = (content or '').lower()
        if 'permission denied' in low or 'rejected by' in low or 'denied by' in low:
            return True
    return False

def error_named_tool(r, content):
    st_u = (r.get('status') or '').strip().upper()
    err_s = (r.get('error') or '').strip()
    if st_u != 'ERROR' and not err_s:
        return ''
    for s in (err_s, content or ''):
        m = invalid_tool_re.search(s)
        if m and m.group(1):
            return m.group(1)
    return ''

def pop_pending_item(pending, r, content, name_fn):
    if not pending:
        return None
    if len(pending) > 1:
        named = error_named_tool(r, content)
        if named and name_fn(pending[0]) != named:
            for i in range(1, len(pending)):
                if name_fn(pending[i]) == named:
                    return pending.pop(i)
    return pending.pop(0)

def find_standalone_open_tag(raw, tag):
    off = 0
    tlen = len(tag)
    while True:
        pos = raw.find(tag, off)
        if pos < 0:
            return -1
        line_start = raw.rfind('\n', 0, pos) + 1
        if not raw[line_start:pos].strip(' \t\r'):
            return pos
        off = pos + tlen

def extract_sys_msg(raw):
    if not isinstance(raw, str):
        return ''
    open_tag = '<SYSTEM_MESSAGE>'
    close_tag = '</SYSTEM_MESSAGE>'
    start = find_standalone_open_tag(raw, open_tag)
    if start >= 0:
        open_end = start + len(open_tag)
        end = raw.rfind(close_tag, open_end)
        if end >= 0:
            return raw[open_end:end].strip()
        return raw[open_end:].strip()
    end = raw.rfind(close_tag)
    if end >= 0:
        start = raw.find(open_tag, 0, end)
        if start >= 0:
            return raw[start + len(open_tag):end].strip()
    return ''

def parse_sys_envelope(inner):
    if not inner:
        return '', '', False
    m = msg_sender_re.search(inner)
    if not m:
        return '', '', False
    sender = m.group(1).strip()
    start = m.start()
    nl = inner.find('\n', start)
    hdr = inner[start:nl] if nl >= 0 else inner[start:]
    ci = hdr.find('content=')
    body = inner[start + ci + 8:].strip() if ci >= 0 else ''
    return sender, body, True

def match_global_stop(r, content):
    sys_inner = extract_sys_msg(content)
    sender, body, has_env = parse_sys_envelope(sys_inner)
    if has_env:
        if sender.lower() != 'system':
            return None
        return global_stop_re.match(body.strip())
    if (r.get('source') or '').strip().upper() == 'SYSTEM':
        src = sys_inner.strip()
        if not src and r.get('type') == 'SYSTEM_MESSAGE' and '<SYSTEM_MESSAGE>' not in (content or ''):
            src = (content or '').strip()
        return global_stop_re.match(src)
    return None

def read_undelivered_messages(base, sid):
    brain = os.path.join(base, 'brain')
    sdir = os.path.join(brain, sid)
    sysd = os.path.join(sdir, '.system_generated')
    msgd = os.path.join(sysd, 'messages')
    undd = os.path.join(msgd, 'undelivered')
    for d in (brain, sdir, sysd, msgd, undd):
        if lstat_kind(d)[0] != 'dir':
            return []
    out = []
    try:
        names = sorted(os.listdir(undd))
    except OSError:
        return []
    count = 0
    for name in names:
        if not name.endswith('.json'):
            continue
        count += 1
        if count > 128:
            break
        fp = os.path.join(undd, name)
        k, st = lstat_kind(fp)
        if k != 'reg' or st is None or st.st_size > 65536:
            continue
        try:
            with open(fp, 'rb') as f:
                data = json.loads(f.read(65536).decode('utf-8', 'replace'))
        except Exception:
            continue
        items = data if isinstance(data, list) else ([data] if isinstance(data, dict) else [])
        for obj in items:
            if not isinstance(obj, dict):
                continue
            sender = ''
            for sk in ('sender', 'sender_id', 'senderId', 'from', 'source_id', 'sourceId'):
                v = obj.get(sk)
                if isinstance(v, str) and v.strip():
                    sender = v.strip()
                    break
            body = ''
            for bk in ('content', 'body', 'message', 'text'):
                v = obj.get(bk)
                if isinstance(v, str) and v.strip():
                    body = v.strip()
                    break
            if not sender and body:
                env_s, env_b, has_env = parse_sys_envelope(extract_sys_msg(body) or body)
                if has_env:
                    sender = env_s
                    body = env_b
            if sender or body:
                out.append((sender, body))
    return out

def parse_ts_sec(s, fallback):
    if isinstance(s, str) and s:
        try:
            return int(datetime.fromisoformat(s.replace('Z', '+00:00')).timestamp())
        except Exception:
            pass
    return int(fallback)

def parse_sched_desc(desc):
    s = (desc or '').strip()
    if not s:
        return False, False, 0
    low = s.lower()
    if low.startswith('cron:'):
        return True, True, 0
    if low.startswith('timer:'):
        rest = s[6:].strip()
        ci = rest.find(',')
        if ci >= 0:
            rest = rest[:ci]
        pi = rest.lower().find('prompt:')
        if pi >= 0:
            rest = rest[:pi]
        total = 0
        for m in dur_token_re.finditer(rest):
            n = int(m.group(1))
            u = m.group(2)[:1].lower()
            if u == 'h':
                total += n * 3600
            elif u == 'm':
                total += n * 60
            elif u == 's':
                total += n
        if total > 0:
            return True, False, total
        return False, False, 0
    return False, False, 0

def is_bg_still_running(body):
    return (body or '').strip().lower().startswith('background command is still running after ')

def read_tail_lines(path, limit):
    try:
        sz = os.path.getsize(path)
        truncated = sz > limit
        with open(path, 'rb') as f:
            if truncated:
                f.seek(sz - limit)
                f.readline()
            return f.read().splitlines(), truncated
    except OSError:
        return [], False

def read_initial_sys_sender(log_path):
    if not log_path:
        return ''
    try:
        with open(log_path, 'rb') as f:
            seen = 0
            rem = 65536
            while seen < 3 and rem > 0:
                line = f.readline(rem)
                if not line:
                    break
                rem -= len(line)
                if not line.strip():
                    continue
                seen += 1
                try:
                    r = json.loads(line)
                except Exception:
                    if not line.endswith(b'\n'):
                        txt = line.decode('utf-8', 'replace')
                        ci = txt.find('"content":')
                        frag = txt[ci + 10:] if ci >= 0 else txt
                        unesc = frag.replace('\\r\\n', '\n').replace('\\n', '\n')
                        u_pos = unesc.find('<USER_REQUEST>')
                        s_pos = unesc.find('<SYSTEM_MESSAGE>')
                        if u_pos >= 0 and (s_pos < 0 or u_pos < s_pos):
                            return ''
                        if s_pos >= 0 or '"SYSTEM_MESSAGE"' in txt[:ci if ci >= 0 else len(txt)]:
                            inner = extract_sys_msg(unesc) or unesc
                            sender, _, has_env = parse_sys_envelope(inner)
                            if has_env and '/' not in sender:
                                tok = sender.strip().lower()
                                if uuid_re.match(tok):
                                    return tok
                    return ''
                if not isinstance(r, dict):
                    continue
                rt = r.get('type') or ''
                content = r.get('content') or ''
                if rt == 'USER_INPUT':
                    u_pos = find_standalone_open_tag(content, '<USER_REQUEST>')
                    s_pos = find_standalone_open_tag(content, '<SYSTEM_MESSAGE>')
                    if u_pos >= 0 and (s_pos < 0 or u_pos < s_pos):
                        return ''
                    if '<SYSTEM_MESSAGE>' in content:
                        inner = extract_sys_msg(content)
                        sender, _, has_env = parse_sys_envelope(inner)
                        if has_env and '/' not in sender:
                            tok = sender.strip().lower()
                            if uuid_re.match(tok):
                                return tok
                    return ''
                if rt == 'SYSTEM_MESSAGE':
                    if not content.strip():
                        continue
                    inner = extract_sys_msg(content) or content
                    sender, _, has_env = parse_sys_envelope(inner)
                    if has_env and '/' not in sender:
                        tok = sender.strip().lower()
                        if uuid_re.match(tok):
                            return tok
                    return ''
                if rt in ('PLANNER_RESPONSE', 'GENERIC', 'ERROR_MESSAGE'):
                    return ''
    except OSError:
        return ''
    return ''

def child_is_stale_or_done(base, sub_id, path, st, now):
    age = now - st.st_mtime
    if age > ` + strconv.Itoa(int(subScanGone/time.Second)) + `:
        return True
    lines, truncated = read_tail_lines(path, 262144)
    pend_tools = []
    bg_ids = set()
    sched_meta = {}
    cron_iters = {}
    last_row_ts = 0
    last_type = ''
    last_has_tc = False
    last_err = False

    def discard_bg(tid):
        if not tid:
            return
        for bid in list(bg_ids):
            if sender_matches(tid, bid):
                bg_ids.discard(bid)
        for sk in list(sched_meta.keys()):
            if sender_matches(tid, sk):
                sched_meta.pop(sk, None)
                cron_iters.pop(sk, None)

    def cancel_timers(sender_val):
        s_low = (sender_val or '').strip().lower()
        for sk, (is_cron, tcond, _max_it, _st_ts, _dur_s) in list(sched_meta.items()):
            if is_cron:
                continue
            cond = (tcond or '').strip().lower()
            if cond == 'any':
                if not s_low or not sender_matches(sk, s_low):
                    discard_bg(sk)
            elif cond and cond != 'never' and s_low and sender_matches(cond, s_low):
                discard_bg(sk)

    def apply_env_notice(sender, body):
        cancel_timers(sender)
        s_clean = (sender or '').strip()
        if s_clean and '/' not in s_clean and uuid_re.match(s_clean.lower()):
            discard_bg(s_clean)
            return
        if s_clean.lower() == 'system' and global_stop_re.match(body.strip()):
            bg_ids.clear()
            sched_meta.clear()
            cron_iters.clear()
            return
        if body:
            if timer_expired_re.match(body):
                discard_bg(sender)
                return
            cm = cron_triggered_re.match(body)
            if cm:
                it = int(cm.group(1))
                for sk, (_ic, _tc, max_it, _st_ts, _dur_s) in list(sched_meta.items()):
                    if sender_matches(sk, sender):
                        if it > cron_iters.get(sk, 0):
                            cron_iters[sk] = it
                        if max_it > 0 and it >= max_it:
                            discard_bg(sk)
                return
            if cron_done_re.match(body):
                discard_bg(sender)
                return
            matched_sk = None
            for sk in list(sched_meta.keys()):
                if sender_matches(sk, sender):
                    matched_sk = sk
                    break
            if matched_sk is not None:
                if bg_done_prefix_re.match(body.strip()):
                    discard_bg(matched_sk)
                    return
                if is_bg_still_running(body):
                    return
                is_cron, _tc, max_it, _st_ts, _dur_s = sched_meta[matched_sk]
                if not is_cron:
                    discard_bg(matched_sk)
                    return
                it = cron_iters.get(matched_sk, 0) + 1
                cron_iters[matched_sk] = it
                if max_it > 0 and it >= max_it:
                    discard_bg(matched_sk)
                return
            if '/task-' in sender or any(sender_matches(sender, bid) for bid in bg_ids):
                pm = bg_done_prefix_re.match(body.strip())
                if pm:
                    discard_bg(pm.group(1).strip() or sender)
                else:
                    for did in bg_done_re.findall(body):
                        discard_bg(did)
                return
        for did in bg_done_re.findall(body):
            discard_bg(did)

    def handle_child_sys(row_obj, raw_content):
        if (row_obj.get('source') or '') == 'SYSTEM_SDK' and not (raw_content or '').strip():
            return
        sys_inner = extract_sys_msg(raw_content)
        sender, body, has_env = parse_sys_envelope(sys_inner)
        if not has_env and sys_inner:
            first_l = sys_inner.splitlines()[0].strip() if sys_inner.splitlines() else ''
            if first_l.startswith('Reminder:'):
                return
        if sys_inner:
            cancel_timers(sender)
        if has_env:
            s_clean = (sender or '').strip()
            if s_clean and '/' not in s_clean and uuid_re.match(s_clean.lower()):
                discard_bg(s_clean)
                return
        if match_global_stop(row_obj, raw_content):
            bg_ids.clear()
            sched_meta.clear()
            cron_iters.clear()
            return
        if has_env and body:
            apply_env_notice(sender, body)
            return
        if not has_env:
            for did in bg_done_re.findall(raw_content):
                discard_bg(did)

    for raw in lines:
        if not raw.strip():
            continue
        try:
            r = json.loads(raw)
        except Exception:
            continue
        rt = r.get('type') or ''
        content = r.get('content') or ''
        row_ts = parse_ts_sec(r.get('created_at'), 0)
        if row_ts > last_row_ts:
            last_row_ts = row_ts
        if rt == 'USER_INPUT':
            if '<USER_REQUEST>' not in content and '<SYSTEM_MESSAGE>' in content:
                handle_child_sys(r, content)
                continue
            cancel_timers('')
            pend_tools = []
            last_type = rt
            last_err = False
        elif rt == 'PLANNER_RESPONSE':
            tcs = r.get('tool_calls') or []
            pend_tools = []
            for tc in tcs:
                tname = (tc.get('name') or '') if isinstance(tc, dict) else ''
                args = tc.get('args') if isinstance(tc, dict) and isinstance(tc.get('args'), dict) else {}
                mt_act = ''
                kill_tid = ''
                is_daemon = False
                is_cron = False
                tcond = ''
                max_it = 0
                dur_sec = 0
                if tname == 'manage_task':
                    mt_act = arg_str(args, 'Action', 'action').strip().lower()
                    if mt_act in ('kill', 'cancel', 'stop'):
                        kill_tid = arg_str(args, 'TaskId', 'task_id').strip()
                elif tname == 'run_command':
                    is_daemon = arg_bool(args, 'IsDaemon', 'is_daemon')
                elif tname == 'schedule':
                    is_daemon = arg_bool(args, 'IsDaemon', 'is_daemon')
                    is_cron = bool(arg_str(args, 'CronExpression', 'cron_expression').strip())
                    tcond = arg_str(args, 'TimerCondition', 'timer_condition').strip()
                    max_it = arg_int(args, 'MaxIterations', 'max_iterations')
                    if not is_cron:
                        dur_sec = arg_int(args, 'DurationSeconds', 'duration_seconds')
                pend_tools.append((tname, mt_act, kill_tid, is_daemon, is_cron, tcond, max_it, dur_sec))
            last_type = rt
            last_has_tc = bool(tcs)
            last_err = (r.get('status') == 'ERROR') or bool((r.get('error') or '').strip())
        elif rt == 'GENERIC':
            item = pop_pending_item(pend_tools, r, content, lambda x: x[0])
            tname, mt_act, kill_tid, is_daemon, is_cron, tcond, max_it, dur_sec = item if item else ('', '', '', False, False, '', 0, 0)
            failed = generic_failed(r, content)
            st_up = (r.get('status') or '').strip().upper()
            if not failed:
                dm = bg_desc_re.search(content)
                desc = dm.group(1).strip() if dm else ''
                d_sched, d_cron, d_dur = parse_sched_desc(desc)
                if tname == 'schedule' or (item is None and d_sched and st_up == 'RUNNING'):
                    if (not is_daemon and st_up == 'RUNNING'
                            and 'Timer cancelled early:' not in content
                            and 'Scheduled timer' not in content):
                        m = bg_start_re.search(content)
                        if m:
                            tid = m.group(1).strip()
                            eff_cron = (is_cron or d_cron) if tname == 'schedule' else d_cron
                            eff_dur = dur_sec if dur_sec > 0 else d_dur
                            bg_ids.add(tid)
                            sched_meta[tid] = (eff_cron, tcond, max_it, row_ts, eff_dur)
                elif not is_daemon and (st_up == 'RUNNING' or 'Tool is running as a background task with task id:' in content):
                    m = bg_start_re.search(content)
                    if m:
                        bg_ids.add(m.group(1).strip())
                    elif st_up == 'RUNNING':
                        bg_ids.add('run-%s' % r.get('step_index', 0))
                for cid in bg_cancel_re.findall(content):
                    discard_bg(cid)
                if tname == 'manage_task':
                    if mt_act == 'list' and 'No background tasks are currently running.' in content:
                        bg_ids.clear()
                        sched_meta.clear()
                        cron_iters.clear()
                    elif kill_tid:
                        discard_bg(kill_tid)
            elif tname == 'manage_task' and kill_tid:
                not_run = task_not_running_re.findall(content)
                if not_run:
                    discard_bg(kill_tid)
                    for nr in not_run:
                        discard_bg(nr)
            last_type = rt
        elif rt == 'SYSTEM_MESSAGE':
            handle_child_sys(r, content)
        elif rt == 'ERROR_MESSAGE':
            pend_tools = []
            last_type = rt
            last_err = True
    # Also apply undelivered completion/cancellation notices queued for this child
    # before its main loop wakes to consume them.
    for usender, ubody in read_undelivered_messages(base, sub_id):
        apply_env_notice(usender, ubody)
    # Expire overdue one-shot timers so lost receipts never pin a finished child alive.
    ref_ts = max(last_row_ts, now)
    for sk, (is_cron, _tc, _max_it, started_ts, dur_sec) in list(sched_meta.items()):
        if not is_cron and dur_sec > 0 and started_ts > 0 and ref_ts >= started_ts + dur_sec + 120:
            discard_bg(sk)
    if last_err and age > 30:
        return True
    if not truncated and last_type == 'PLANNER_RESPONSE' and not last_has_tc and len(pend_tools) == 0 and len(bg_ids) == 0 and age > 90:
        return True
    return False

watched = []
for a in sys.argv[1:]:
    al = a.strip().lower()
    if uuid_re.match(al) and al not in watched:
        watched.append(al)

bases = []
def add_base(b):
    if b and '\n' not in b and '\t' not in b and b not in bases and lstat_dir(os.path.join(b, 'brain')):
        bases.append(b)

uid = os.geteuid()
try:
    for name in os.listdir('/proc'):
        if not name.isdigit():
            continue
        pdir = '/proc/' + name
        try:
            if os.stat(pdir).st_uid != uid:
                continue
            comm = open(pdir + '/comm', 'rb').read().decode('utf-8', 'replace').strip()
            if comm not in ('agy', 'antigravity'):
                continue
            for fd in os.listdir(pdir + '/fd'):
                try:
                    target = os.readlink(pdir + '/fd/' + fd)
                except OSError:
                    continue
                m = lock_re.match(target)
                if m:
                    add_base(m.group(1))
                    break
        except OSError:
            continue
except OSError:
    pass

home = os.environ.get('HOME', '')
if home:
    add_base(os.path.join(home, '.gemini', 'antigravity-cli'))

now = time.time()
for sid in watched:
    p_base = p_log = None
    for b in bases:
        lf, st, state = safe_agy_log(b, sid)
        if state == 'ok' and lf is not None:
            p_base, p_log = b, lf
            break
    if p_log is None:
        continue
    own_parent_sid = read_initial_sys_sender(p_log)
    recip_parent_cache = {}
    lines, _ = read_tail_lines(p_log, 524288)
    pending = []
    known = {}
    from_invoke = set()
    cand_order = {}
    ended_in_parent = set()
    for raw in lines:
        if not raw.strip():
            continue
        try:
            r = json.loads(raw)
        except Exception:
            continue
        rt = r.get('type') or ''
        content = r.get('content') or ''
        if rt == 'USER_INPUT':
            if '<USER_REQUEST>' not in content and '<SYSTEM_MESSAGE>' in content:
                inner = extract_sys_msg(content)
                sender, _, has_env = parse_sys_envelope(inner)
                if has_env and '/' not in sender:
                    tok = sender.lower()
                    if uuid_re.match(tok):
                        if tok != own_parent_sid:
                            cand_order.pop(tok, None)
                            ended_in_parent.add(tok)
                        continue
                gm = match_global_stop(r, content)
                if gm and gm.group(1):
                    for aid in list(cand_order.keys()):
                        ended_in_parent.add(aid)
                    cand_order.clear()
                continue
            pending = []
        elif rt == 'PLANNER_RESPONSE':
            tcs = r.get('tool_calls') or []
            pending = list(tcs) if tcs else []
        elif rt == 'GENERIC':
            tc = pop_pending_item(pending, r, content, lambda x: (x.get('name') or '') if isinstance(x, dict) else '')
            if not tc:
                continue
            if generic_failed(r, content):
                continue
            tname = tc.get('name') or ''
            args = tc.get('args') if isinstance(tc.get('args'), dict) else {}
            if tname == 'invoke_subagent':
                m = sub_id_re.search(content)
                if m:
                    sub_id = m.group(1).lower()
                    if uuid_re.match(sub_id) and sub_id != sid:
                        role = arg_str(args, 'Role', 'role', 'TypeName', 'type_name', 'description', 'Description')
                        if role:
                            known[sub_id] = role
                        from_invoke.add(sub_id)
                        cand_order.pop(sub_id, None)
                        cand_order[sub_id] = (parse_ts_sec(r.get('created_at'), now), known.get(sub_id, role))
                        ended_in_parent.discard(sub_id)
            elif tname == 'send_message':
                recip = arg_str(args, 'Recipient', 'to').strip().lower()
                if not uuid_re.match(recip) or recip == sid or (own_parent_sid and recip == own_parent_sid):
                    continue
                if recip not in from_invoke:
                    if recip not in recip_parent_cache:
                        rlf, _, rstate = safe_agy_log(p_base, recip)
                        recip_parent_cache[recip] = read_initial_sys_sender(rlf) if (rstate == 'ok' and rlf is not None) else ''
                    if recip_parent_cache[recip] != sid:
                        continue
                cand_order.pop(recip, None)
                cand_order[recip] = (parse_ts_sec(r.get('created_at'), now), known.get(recip, ''))
                ended_in_parent.discard(recip)
            elif tname == 'manage_subagents':
                act = arg_str(args, 'Action', 'action').strip().lower()
                if act == 'kill':
                    kids = arg_list(args, 'ConversationIds', 'conversation_ids')
                    single = arg_str(args, 'ConversationId', 'conversation_id').strip().lower()
                    if single:
                        kids.append(single)
                    for kid in kids:
                        if uuid_re.match(kid):
                            cand_order.pop(kid, None)
                            ended_in_parent.add(kid)
                elif act == 'kill_all':
                    for aid in list(cand_order.keys()):
                        ended_in_parent.add(aid)
                    cand_order.clear()
        elif rt == 'SYSTEM_MESSAGE':
            inner = extract_sys_msg(content)
            sender, _, has_env = parse_sys_envelope(inner)
            if has_env and '/' not in sender:
                tok = sender.lower()
                if uuid_re.match(tok):
                    if tok != own_parent_sid:
                        cand_order.pop(tok, None)
                        ended_in_parent.add(tok)
                    continue
            gm = match_global_stop(r, content)
            if gm and gm.group(1):
                for aid in list(cand_order.keys()):
                    ended_in_parent.add(aid)
                cand_order.clear()
    # Scan parent's undelivered/*.json notifications so subagent completions
    # are reflected immediately before the parent turn wakes to consume them.
    for usender, ubody in read_undelivered_messages(p_base, sid):
        if usender and '/' not in usender:
            tok = usender.strip().lower()
            if uuid_re.match(tok):
                if tok in cand_order or tok in known or tok in from_invoke:
                    cand_order.pop(tok, None)
                    ended_in_parent.add(tok)
                continue
        if usender.lower() == 'system':
            gm = global_stop_re.match(ubody.strip())
            if gm and gm.group(1):
                for aid in list(cand_order.keys()):
                    ended_in_parent.add(aid)
                cand_order.clear()
    now_sec = int(now)
    for esub in sorted(ended_in_parent):
        sys.stdout.write('AGY_END\t%s\t%s\t%d\n' % (sid, esub, now_sec))
    ordered = list(reversed(list(cand_order.items())))[:32]
    emitted = 0
    for sub_id, (ts_sec, role) in ordered:
        clf, cst, state = safe_agy_log(p_base, sub_id)
        if state in ('lnk', 'err'):
            continue
        if state == 'miss' or clf is None or cst is None:
            if sub_id in from_invoke and now - ts_sec > 30:
                sys.stdout.write('AGY_END\t%s\t%s\t%d\n' % (sid, sub_id, now_sec))
            continue
        if child_is_stale_or_done(p_base, sub_id, clf, cst, now):
            sys.stdout.write('AGY_END\t%s\t%s\t%d\n' % (sid, sub_id, now_sec))
            continue
        if emitted >= ` + strconv.Itoa(subsScanned) + `:
            continue
        desc = (role or '')[:200]
        payload = json.dumps({'description': desc}, ensure_ascii=False, separators=(',', ':'))
        sys.stdout.write('AGY\t%s\t%s\t%d\t%s\n' % (sid, sub_id, ts_sec, payload))
        emitted += 1
CORRAL_AGY_SUBS
  fi
} | {
  _sc_cur_s=
  _sc_cur_i=0
  _sc_tot_c=0
  _sc_tot_b=0
  while IFS="$_bt_tab" read -r s j; do
    if [ "$_sc_bcut" = 1 ]; then break; fi
    if [ "$s" = CAP ]; then _sc_mark_budget; break; fi
    if [ "$s" = AGY_END ]; then
      _sc_line=$(printf 'asub_end\t%s' "$j")
      if ! _sc_emit "$_sc_line"; then
        _sc_mark_budget
        break
      fi
      continue
    fi
    if [ "$s" = AGY ]; then
      _sc_line=$(printf 'asub\t%s' "$j")
      if ! _sc_emit "$_sc_line"; then
        _ag_head=${j%"$_bt_tab"*}
        _sc_line=$(printf 'asub\t%s\t{}' "$_ag_head")
        if ! _sc_emit "$_sc_line"; then
          _sc_mark_budget
          break
        fi
      fi
      continue
    fi
    [ -n "$j" ] || continue
    _sc_tot_c=$((_sc_tot_c + 1))
    _sc_tot_b=$((_sc_tot_b + ${#j} + 1))
    if [ "$_sc_tot_c" -gt ` + strconv.Itoa(subCandTotalMax) + ` ] || [ "$_sc_tot_b" -gt ` + strconv.Itoa(subCandTotalBytes) + ` ]; then
      # Per-session/batch truncation at total cap: keep already-scanned commands
      # (including Codex/agy) and subagents intact without marking budget cut.
      break
    fi
    if [ "$s" != "$_sc_cur_s" ]; then _sc_cur_s=$s; _sc_cur_i=0; fi
    [ "$_sc_cur_i" -lt ` + strconv.Itoa(subsScanned) + ` ] || continue
    m=${j%.jsonl}.meta.json
    [ -f "$m" ] || continue
    meta=$(head -c 8192 "$m" 2>/dev/null | tr '\n\t' '  ')
    case $meta in *'"requestShape":"background"'*) ;; *) continue;; esac
    case $meta in *'"finished":true'*) continue;; esac
    _sc_cur_i=$((_sc_cur_i + 1))
    id=${j##*/agent-}; id=${id%.jsonl}
    t=$(stat -c %Y "$m" 2>/dev/null || date -r "$m" +%s 2>/dev/null)
    v=$(head -c 65536 "$j" 2>/dev/null | grep -o '"version":"[0-9.]*"' | head -n 1 | cut -d'"' -f4)
    w=$(printf '%s' "$meta" | grep -oE '"description":"([^"\\]|\\.)*"' | head -n 1 | head -c 600)
    _sc_line=$(printf 'sub\t%s\t%s\t%s\t%s\t{%s}' "$s" "$id" "$t" "$v" "$w")
    if ! _sc_emit "$_sc_line"; then
      # Omitting description text alone still counts as complete; only mark
      # budget cut if even the description-less sub line cannot be emitted.
      _sc_line=$(printf 'sub\t%s\t%s\t%s\t%s\t{}' "$s" "$id" "$t" "$v")
      if ! _sc_emit "$_sc_line"; then
        _sc_mark_budget
        break
      fi
    fi
  done
  exec <&-
  # Priority 3 (lowest): CLI subagent discovery lines within min(cliBudget, _sc_rem).
  # Each top-level background tree gets an independent 64-PID / 16-depth budget
  # so an oversized earlier tree never starves later sibling sub-trees.
  if [ "$_bt_budget" -gt "$_sc_rem" ]; then _bt_budget=$_sc_rem; fi
  for _sc_k in $_sc_cmd_pids; do
    [ "$_sc_bcut" = 0 ] || break
    scan_cmd_tree "$_sc_k"
  done
  scan_detached_clis
}
exit 0`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral"
	n := 0
	for _, a := range watched {
		if n >= maxWatchedScanned {
			break
		}
		if clean, ok := cleanWatchedArg(a); ok {
			cmd += " " + sshx.QuoteShell(clean)
			n++
		}
	}
	return cmd
}

func cleanWatchedArg(a string) (string, bool) {
	if !strings.HasPrefix(a, "w:") && !strings.HasPrefix(a, "s:") {
		return "", false
	}
	prefix := a[:2]
	var parts []string
	for _, part := range strings.Split(a[2:], ",") {
		if !convoUUID.MatchString(part) {
			return "", false
		}
		low := strings.ToLower(part)
		if !slices.Contains(parts, low) {
			parts = append(parts, low)
			if len(parts) >= maxPaneSIDHistory+2 {
				break
			}
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return prefix + strings.Join(parts, ","), true
}

// subsScanned: of a session, how many subagents out its look tells at most;
// maxWatchedScanned: how many sessions a look is given.
const (
	subsScanned       = 16
	maxWatchedScanned = 48
)

// parseBgIDs reads the "bgid" lines of what cmdScanCommand printed: of each
// agent session at work, the tasks its log says it set going in the
// background.
func parseBgIDs(out string) map[string]map[string]bool {
	got := map[string]map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || f[0] != "bgid" || !convoUUID.MatchString(f[1]) || !cmdTaskID.MatchString(f[2]) {
			continue
		}
		s := strings.ToLower(f[1])
		if got[s] == nil {
			got[s] = map[string]bool{}
		}
		got[s][f[2]] = true
	}
	return got
}

var cmdTaskID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// cmdEvalAwk: what follows the first "&& eval '" of a line (Claude Code's
// shell runs the command so, after setting itself up; the command may hold
// another).
const cmdEvalAwk = `{ i = index($0, m); if (i) print substr($0, i + length(m)) }`

// cmdCodex: what a Codex's command's line says in place of where its output
// goes: the thread it was run for.
var cmdCodex = regexp.MustCompile(`^codex:([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

// cmdAgy: what an Antigravity CLI command's line says in place of where its
// output goes: the conversation UUID it was run for.
var cmdAgy = regexp.MustCompile(`^agy:([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

// codexSandboxWrapper: a Codex's process that holds a command in its
// sandbox (Linux: codex-linux-sandbox, and bwrap under it; macOS:
// sandbox-exec), the command their child, found as well — 0.167.2,
// sandbox workspace-write, 11-15.
// "outer" for what Codex runs a command in (codex-linux-sandbox,
// sandbox-exec), "inner" for what that runs it in (bwrap), "" for neither.
func codexSandboxWrapper(cmdline string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(cmdline), " ")
	switch first[strings.LastIndex(first, "/")+1:] {
	case "codex-linux-sandbox", "sandbox-exec":
		return "outer"
	case "bwrap":
		return "inner"
	}
	return ""
}

// cmdMonitor: what a Monitor's line says in place of where its output goes.
var cmdMonitor = regexp.MustCompile(`^monitor:([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)

var cmdPID = regexp.MustCompile(`^[0-9]{1,10}$`)

var cmdOutput = regexp.MustCompile(`/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})/tasks/([A-Za-z0-9_-]{1,64})\.output( \(deleted\))?$`)

// parseCmdScan reads what cmdScanCommand printed: each session's commands,
// one per task (the earliest begun of its processes), in the order begun;
// whole false where the scan was cut short (not all of them are there), or
// the host's processes could not be read at all (no /proc: no boot time).
func parseCmdScan(out string) (cmds map[string][]bgCmd, whole bool) {
	cmds, whole, _ = parseCmdScanDetail(out)
	return cmds, whole
}

// parseCmdScanDetail additionally reports budgetCut when the script stopped
// emitting plain commands due to hitting its unified output byte budget
// ("budget" marker), so cmdProber.run can retain previous lists instead of
// clearing them.
func parseCmdScanDetail(out string) (cmds map[string][]bgCmd, whole bool, budgetCut bool) {
	cmds, whole, budgetCut, _ = parseCmdScanFull(out)
	return cmds, whole, budgetCut
}

// parseCmdScanOutput parses raw cmdScanCommand output for production scan
// callbacks (herdr.go and convo_tmux_cmds.go). Only a host-wide global output
// budget overflow ("budget") returns errScanBudget; localized per-tree 64-PID
// truncation ("tree_budget") keeps all discovered sibling bgCmds/bgCLIs intact
// and propagates bgCmd.TreeCut into cmdProber so agyRunGone skips absence-based
// reaping without discarding the host scan.
func parseCmdScanOutput(out string) (map[string][]bgCmd, map[string][]bgAgent, map[string]map[string]bool, bool, error) {
	got, whole, budgetCut, _ := parseCmdScanFull(out)
	if budgetCut {
		return nil, nil, nil, false, errScanBudget
	}
	return got, parseBgSubScan(out), parseBgIDs(out), whole, nil
}

// parseCmdScanFull separates host-wide budget overflow (budgetCut) from
// localized per-tree 64-PID / 16-depth truncation (treeBudgetCut).
func parseCmdScanFull(out string) (cmds map[string][]bgCmd, whole bool, budgetCut bool, treeBudgetCut bool) {
	whole = true
	var btime, hz int64
	type found struct {
		pid     string
		session string
		cmd     bgCmd
		start   int64
	}
	type rawCLI struct {
		cmdPID  string
		procPID string
		comm    string
		exe     string
		sid     string
		log     string
		argv    string
	}
	type rawEnvCLI struct {
		procPID     string
		start       int64
		parentSess  string
		comm        string
		exe         string
		sid         string
		log         string
		herdrPane   string
		herdrSocket string
		argv        string
	}
	type ownerInfo struct {
		pid   int64
		start int64
		sid   string
	}
	var all, wrappers []found
	var rawCLIs []rawCLI
	var rawEnvCLIs []rawEnvCLI
	anc := map[string][]string{} // (a Codex's command's process → its parents, nearest first)
	desc := map[string]string{}  // (session + " " + task → what the agent said it does)
	agyTaskLogs := map[string]string{}
	owners := map[string]ownerInfo{}
	cmdOwner := map[string]string{}
	treeCutPIDs := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.SplitN(line, "\t", 5)
		switch {
		case line == "more":
			whole = false
		case line == "budget":
			whole = false
			budgetCut = true
		case line == "tree_budget":
			treeBudgetCut = true
		case strings.HasPrefix(line, "tree_budget\t"):
			treeBudgetCut = true
			if tf := strings.SplitN(line, "\t", 3); len(tf) >= 2 && cmdPID.MatchString(tf[1]) {
				treeCutPIDs[tf[1]] = true
			}
		case strings.HasPrefix(line, "owner\t"):
			of := strings.SplitN(line, "\t", 6)
			if len(of) >= 4 && cmdPID.MatchString(of[1]) {
				opid, perr := strconv.ParseInt(of[1], 10, 64)
				ost, serr := strconv.ParseInt(of[2], 10, 64)
				if perr == nil && serr == nil && opid > 0 && ost > 0 {
					osid := strings.ToLower(strings.TrimSpace(of[3]))
					if !convoUUID.MatchString(osid) {
						osid = ""
					}
					owners[of[1]] = ownerInfo{pid: opid, start: ost, sid: osid}
				}
			}
		case len(f) == 3 && f[0] == "cown" && cmdPID.MatchString(f[1]) && cmdPID.MatchString(f[2]):
			cmdOwner[f[1]] = f[2]
		case len(f) == 3 && f[0] == "atask" && cmdPID.MatchString(f[1]):
			if clean, ok := cleanRemotePath(strings.TrimSpace(f[2])); ok && strings.Contains(clean, "/.system_generated/tasks/") {
				agyTaskLogs[f[1]] = clean
			}
		case len(f) == 3 && f[0] == "anc" && cmdPID.MatchString(f[1]):
			for _, a := range strings.Split(f[2], ",") {
				if cmdPID.MatchString(a) {
					anc[f[1]] = append(anc[f[1]], a)
				}
			}
		case len(f) == 4 && f[0] == "desc" && convoUUID.MatchString(f[1]) && cmdTaskID.MatchString(f[2]):
			var d struct {
				Description string `json:"description"`
			}
			if json.Unmarshal([]byte(f[3]), &d) == nil {
				if w := cmdTitle(d.Description); w != "" {
					desc[strings.ToLower(f[1])+" "+f[2]] = w
				}
			}
		case len(f) == 3 && f[0] == "clock":
			btime, _ = strconv.ParseInt(f[1], 10, 64)
			hz, _ = strconv.ParseInt(f[2], 10, 64)
		case strings.HasPrefix(line, "cli\t"):
			cf := strings.SplitN(line, "\t", 8)
			if len(cf) == 8 && cmdPID.MatchString(cf[1]) && cmdPID.MatchString(cf[2]) {
				rawCLIs = append(rawCLIs, rawCLI{
					cmdPID:  cf[1],
					procPID: cf[2],
					comm:    cf[3],
					exe:     cf[4],
					sid:     strings.ToLower(strings.TrimSpace(cf[5])),
					log:     strings.TrimSpace(cf[6]),
					argv:    cf[7],
				})
			}
		case strings.HasPrefix(line, "envcli\t"):
			ef := strings.SplitN(line, "\t", 11)
			if len(ef) == 11 && cmdPID.MatchString(ef[1]) {
				start, err := strconv.ParseInt(ef[2], 10, 64)
				if err != nil || start < 0 {
					continue
				}
				pkind, psess, ok := strings.Cut(ef[3], ":")
				if !ok || (pkind != "claude" && pkind != "codex" && pkind != "agy") || !convoUUID.MatchString(psess) {
					continue
				}
				hp := strings.TrimSpace(ef[8])
				if hp != "" && !herdrPaneID.MatchString(hp) {
					hp = ""
				}
				hs := strings.TrimSpace(ef[9])
				if hs != "" {
					if clean, ok := cleanRemotePath(hs); ok {
						hs = clean
					} else {
						hs = ""
					}
				}
				rawEnvCLIs = append(rawEnvCLIs, rawEnvCLI{
					procPID:     ef[1],
					start:       start,
					parentSess:  strings.ToLower(psess),
					comm:        ef[4],
					exe:         ef[5],
					sid:         strings.ToLower(strings.TrimSpace(ef[6])),
					log:         strings.TrimSpace(ef[7]),
					herdrPane:   hp,
					herdrSocket: hs,
					argv:        ef[10],
				})
			}
		case len(f) == 5 && f[0] == "cmd":
			start, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil || start < 0 {
				continue
			}
			var session, task, out string
			if m := cmdOutput.FindStringSubmatch(f[3]); m != nil {
				session, task = m[1], m[2]
				if m[3] == "" && strings.HasPrefix(f[3], "/") {
					out = f[3] // (deleted: nothing there to read)
				}
			} else if m := cmdMonitor.FindStringSubmatch(f[3]); m != nil && cmdPID.MatchString(f[1]) {
				session, task = m[1], "monitor-"+f[1] // (its task's name is not told: its process's, for one)
			} else if m := cmdCodex.FindStringSubmatch(f[3]); m != nil && cmdPID.MatchString(f[1]) {
				switch codexSandboxWrapper(f[4]) {
				case "outer":
					wrappers = append(wrappers, found{pid: f[1], session: strings.ToLower(m[1]), cmd: bgCmd{Task: "codex-" + f[1]}, start: start})
					continue // (see below)
				case "inner":
					continue // (bwrap, under codex-linux-sandbox: that one stands for it)
				}
				session, task = m[1], "codex-"+f[1]
			} else if m := cmdAgy.FindStringSubmatch(f[3]); m != nil && cmdPID.MatchString(f[1]) {
				session, task = m[1], "agy-"+f[1]
			} else {
				continue
			}
			mCmd, mCut := cmdMatchText(f[4])
			all = append(all, found{pid: f[1], session: strings.ToLower(session), cmd: bgCmd{Task: task, Title: cmdTitle(f[4]), Out: out, AgentHint: detectBgCmdAgentHint(f[4]), quiet: strings.HasPrefix(task, "monitor-"), matchCmd: mCmd, matchCut: mCut}, start: start})
		}
	}
	if btime <= 0 {
		whole = false // (no /proc: no process of any agent found, which is not none running)
	}
	// (A Codex's sandbox around a command — codex-linux-sandbox, bwrap —:
	// the command itself is found too where what runs it under the sandbox
	// is a Codex as well (0.167.2 on Linux, 11-15): then one command, not
	// two. Where none of its thread is found under it, the wrapper stands
	// for one, its command not told (cut short among its arguments): a
	// command running all the same — review r2a-9.)
	// (Its own command: one of its thread whose parents it is among —
	// not one begun after it by its time alone: review r2b-1.)
	under := map[string]bool{}
	for _, c := range all {
		pid := strings.TrimPrefix(c.cmd.Task, "codex-")
		for _, a := range anc[pid] {
			under[c.session+" "+a] = true
		}
	}
	for _, w := range wrappers {
		if !under[w.session+" "+strings.TrimPrefix(w.cmd.Task, "codex-")] {
			all = append(all, w)
		}
	}
	// Index verified CLI subagents by the background command PID that spawned them.
	clisByPID := map[string][]bgCLI{}
	for _, rc := range rawCLIs {
		agent := identifyBgCLI(rc.comm, rc.exe, rc.argv)
		if agent == "" || !bgCLILogValid(agent, rc.log, rc.sid) {
			continue
		}
		cli := bgCLI{Agent: agent, Session: rc.sid, Log: rc.log}
		if !slices.Contains(clisByPID[rc.cmdPID], cli) {
			clisByPID[rc.cmdPID] = append(clisByPID[rc.cmdPID], cli)
		}
	}
	slices.SortStableFunc(all, func(a, b found) int {
		if a.start != b.start {
			return int(min(max(a.start-b.start, -1), 1))
		}
		if c := strings.Compare(a.session, b.session); c != 0 {
			return c
		}
		if c := strings.Compare(a.cmd.Task, b.cmd.Task); c != 0 {
			return c
		}
		return comparePIDStr(a.pid, b.pid)
	})
	got := map[string][]bgCmd{}
	seenSessionCLI := map[string]bool{}
	for _, c := range all {
		var ow ownerInfo
		if ownPIDStr, ok := cmdOwner[c.pid]; ok {
			ow = owners[ownPIDStr]
		}
		var attached []bgCLI
		for _, cli := range clisByPID[c.pid] {
			if strings.EqualFold(cli.Session, c.session) || (ow.sid != "" && strings.EqualFold(cli.Session, ow.sid)) {
				continue // never alias the parent session onto itself
			}
			attached = append(attached, cli)
			seenSessionCLI[c.session+"\x00"+cli.Agent+"\x00"+cli.Session] = true
			if ow.sid != "" {
				seenSessionCLI[ow.sid+"\x00"+cli.Agent+"\x00"+cli.Session] = true
			}
		}
		if idx := slices.IndexFunc(got[c.session], func(o bgCmd) bool { return o.Task == c.cmd.Task }); idx >= 0 {
			// Merge any CLI subagents discovered on sibling/child processes of the same task.
			if got[c.session][idx].ownerPID == 0 && ow.pid > 0 {
				got[c.session][idx].ownerPID = ow.pid
				got[c.session][idx].ownerStart = ow.start
				got[c.session][idx].ownerSID = ow.sid
			}
			if treeCutPIDs[c.pid] {
				got[c.session][idx].TreeCut = true
			}
			for _, cli := range attached {
				if !slices.Contains(got[c.session][idx].clis, cli) {
					got[c.session][idx].clis = append(got[c.session][idx].clis, cli)
				}
			}
			continue // (a process of a task already told: its shell's child)
		}
		if c.cmd.Out == "" && strings.HasPrefix(c.cmd.Task, "agy-") {
			if logPath := agyTaskLogs[c.pid]; logPath != "" {
				c.cmd.Out = logPath
			}
		}
		if treeCutPIDs[c.pid] {
			c.cmd.TreeCut = true
		}
		if btime > 0 && hz > 0 && hz <= 100000 && c.start < (1<<62)/1000 {
			c.cmd.Since = btime*1000 + c.start*1000/hz
		}
		c.cmd.Desc = desc[c.session+" "+c.cmd.Task]
		c.cmd.clis = attached
		c.cmd.ownerPID = ow.pid
		c.cmd.ownerStart = ow.start
		c.cmd.ownerSID = ow.sid
		c.cmd.sessionKey = c.session
		got[c.session] = append(got[c.session], c.cmd)
	}
	// Attach detached / reparented / redirected CLI subagents identified via
	// inherited parent session environment variables, skipping any (parent, agent, sid)
	// already covered by a direct background command tree.
	slices.SortStableFunc(rawEnvCLIs, func(a, b rawEnvCLI) int {
		if a.start != b.start {
			return int(min(max(a.start-b.start, -1), 1))
		}
		if c := strings.Compare(a.parentSess, b.parentSess); c != 0 {
			return c
		}
		if c := strings.Compare(a.sid, b.sid); c != 0 {
			return c
		}
		return comparePIDStr(a.procPID, b.procPID)
	})
	for _, rc := range rawEnvCLIs {
		agent := identifyBgCLI(rc.comm, rc.exe, rc.argv)
		if agent == "" || !bgCLILogValid(agent, rc.log, rc.sid) {
			continue
		}
		if strings.EqualFold(rc.sid, rc.parentSess) {
			continue // never alias the parent session onto itself
		}
		ck := rc.parentSess + "\x00" + agent + "\x00" + rc.sid
		if seenSessionCLI[ck] {
			continue
		}
		seenSessionCLI[ck] = true
		humanCmd := strings.TrimSpace(strings.ReplaceAll(rc.argv, "\x01", " "))
		mCmd, mCut := cmdMatchText(humanCmd)
		bc := bgCmd{
			Task:     "env-" + rc.procPID,
			Title:    cmdTitle(humanCmd),
			quiet:    true,
			matchCmd: mCmd,
			matchCut: mCut,
			clis: []bgCLI{{
				Agent:       agent,
				Session:     rc.sid,
				Log:         rc.log,
				HerdrPane:   rc.herdrPane,
				HerdrSocket: rc.herdrSocket,
			}},
		}
		if btime > 0 && hz > 0 && hz <= 100000 && rc.start < (1<<62)/1000 {
			bc.Since = btime*1000 + rc.start*1000/hz
		}
		got[rc.parentSess] = append(got[rc.parentSess], bc)
	}
	if treeBudgetCut && len(treeCutPIDs) == 0 {
		for sess, list := range got {
			for i := range list {
				list[i].TreeCut = true
			}
			got[sess] = list
		}
	}
	return got, whole, budgetCut, treeBudgetCut
}

// identifyBgCLI strictly identifies whether a process inside a background
// command tree is a known agent CLI ("agy", "claude", "codex") running an
// agent session. Returns "" for non-agent binaries (even if their arguments
// mention "claude", e.g. `grep claude` or `cat claude.md`), utility
// subcommands (help/login/mcp/app-server), or ephemeral/no-persistence runs.
func identifyBgCLI(comm, exe, argvRaw string) string {
	comm = strings.TrimSpace(comm)
	exe = strings.TrimSuffix(strings.TrimSpace(exe), " (deleted)")
	exeBase := ""
	if exe != "" {
		exeBase = path.Base(exe)
	}
	var argv []string
	if argvRaw != "" {
		argv = strings.Split(argvRaw, "\x01")
		for len(argv) > 0 && argv[len(argv)-1] == "" {
			argv = argv[:len(argv)-1]
		}
	}
	argv0Base := ""
	if len(argv) > 0 && argv[0] != "" {
		argv0Base = path.Base(argv[0])
	}

	kind := ""
	argStart := 1
	switch exeBase {
	case "agy", "antigravity", "antigravity-cli":
		kind = "agy"
	case "claude":
		kind = "claude"
	case "codex":
		kind = "codex"
	case "node", "nodejs", "bun", "deno":
		script, nextIdx := nodeScriptArg(argv)
		if script == "" {
			return ""
		}
		argStart = nextIdx
		sb := path.Base(script)
		switch {
		case strings.Contains(script, "claude-code/cli") || sb == "claude":
			kind = "claude"
		case strings.Contains(script, "@openai/codex/bin/codex") || sb == "codex":
			kind = "codex"
		case strings.Contains(script, "antigravity-cli/") || sb == "agy":
			kind = "agy"
		default:
			return ""
		}
	case "sh", "dash", "bash", "zsh":
		// A #!/bin/sh wrapper executable named agy/claude/codex sets comm to the
		// script's basename and argv to [sh, /path/to/<name>, ...]. Never match `-c`.
		script, nextIdx := shellScriptArg(argv)
		if script == "" {
			return ""
		}
		sb := path.Base(script)
		if (sb == "agy" || sb == "claude" || sb == "codex") && comm == sb {
			kind = sb
			argStart = nextIdx
		} else {
			return ""
		}
	default:
		if strings.Contains(exe, "/claude/versions/") {
			kind = "claude"
		} else if strings.Contains(exe, "/antigravity-cli/") {
			kind = "agy"
		} else if exe == "" {
			// Fallback only when /proc/<pid>/exe was unavailable: require comm AND argv[0] to agree.
			switch comm {
			case "agy", "claude", "codex":
				if argv0Base == "" || argv0Base == comm {
					kind = comm
				}
			}
		}
	}
	if kind == "" {
		return ""
	}
	args := []string{}
	if argStart < len(argv) {
		args = argv[argStart:]
	}
	if !bgCLIArgsEligible(kind, args) {
		return ""
	}
	return kind
}

// shellScriptArg returns the script path executed directly by a POSIX shell
// (e.g. `#!/bin/sh` wrapper `/usr/local/bin/agy`) and the index of the first
// argument passed to that script. Returns ("", 0) for `-c` command strings or
// when no script file is executed.
func shellScriptArg(argv []string) (string, int) {
	if len(argv) < 2 {
		return "", 0
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			if i+1 < len(argv) {
				return argv[i+1], i + 2
			}
			return "", 0
		}
		if a == "-c" || a == "-s" {
			return "", 0
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			if strings.ContainsAny(a[1:], "cs") {
				return "", 0
			}
			continue
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		return a, i + 1
	}
	return "", 0
}

// nodeScriptArg returns the script path executed by node/bun/deno and the
// index of the first argument passed to that script. Returns ("", 0) for
// inline eval (-e/-p, including attached forms like --eval=code and -ecode)
// or when no script path is present.
func nodeScriptArg(argv []string) (string, int) {
	if len(argv) < 2 {
		return "", 0
	}
	skipNext := false
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if skipNext {
			skipNext = false
			continue
		}
		if a == "--" {
			if i+1 < len(argv) {
				return argv[i+1], i + 2
			}
			return "", 0
		}
		if a == "-e" || a == "--eval" || strings.HasPrefix(a, "--eval=") ||
			a == "-p" || a == "--print" || strings.HasPrefix(a, "--print=") ||
			a == "-c" || a == "--check" ||
			(len(a) > 2 && a[0] == '-' && a[1] != '-' && (a[1] == 'e' || a[1] == 'p')) {
			return "", 0
		}
		switch a {
		case "-r", "--require", "--import", "--loader", "--experimental-loader",
			"-C", "--conditions", "--env-file", "--max-old-space-size",
			"--inspect", "--inspect-brk", "--title", "--redirect-warnings",
			"--diagnostic-dir", "--heapsnapshot-signal", "--input-type",
			"--stack-trace-limit", "--test-name-pattern":
			skipNext = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a, i + 1
	}
	return "", 0
}

// bgCLIArgsEligible rejects --help/--version, ephemeral/no-persistence flags,
// and utility subcommands (mcp, login, app-server, etc.) while allowing print/
// exec/interactive agent runs.
func bgCLIArgsEligible(kind string, args []string) bool {
	inPromptMode := false
	firstSub := ""
	skipVal := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if skipVal {
			skipVal = false
			continue
		}
		switch a {
		case "-h", "--help", "--version", "-V":
			return false
		}
		switch kind {
		case "claude":
			switch {
			case a == "-v" || a == "--no-session-persistence":
				return false
			case a == "-p" || a == "--print" || strings.HasPrefix(a, "--print="):
				inPromptMode = true
				continue
			case a == "--model" || a == "--output-format" || a == "--input-format" ||
				a == "--resume" || a == "-r" || a == "--session-id" || a == "--add-dir" ||
				a == "--allowedTools" || a == "--disallowedTools" || a == "--permission-mode" ||
				a == "--append-system-prompt" || a == "--system-prompt" || a == "--max-turns" ||
				a == "--mcp-config" || a == "--settings" || a == "--agent" || a == "--effort" ||
				a == "--fallback-model" || a == "--json-schema":
				skipVal = true
				continue
			}
		case "agy":
			switch {
			case a == "-p" || a == "--print" || a == "--prompt" || strings.HasPrefix(a, "--print=") || strings.HasPrefix(a, "--prompt="):
				inPromptMode = true
				continue
			case a == "-i" || a == "--prompt-interactive" || a == "--add-dir" || a == "--agent" ||
				a == "--conversation" || a == "--effort" || a == "--input-format" || a == "--json-schema" ||
				a == "--log-file" || a == "--mode" || a == "--model" || a == "--output-format" ||
				a == "--print-timeout" || a == "--project" || a == "--settings":
				skipVal = true
				continue
			}
		case "codex":
			switch {
			case a == "--ephemeral":
				return false
			case a == "-c" || a == "--config" || a == "-m" || a == "--model" ||
				a == "-p" || a == "--profile" || a == "-C" || a == "--cd" ||
				a == "-s" || a == "--sandbox" || a == "-a" || a == "--ask-for-approval" ||
				a == "-i" || a == "--image" || a == "-o" || a == "--output-last-message" ||
				a == "--output-schema" || a == "--add-dir" || a == "--color" || a == "--local-provider":
				skipVal = true
				continue
			}
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if firstSub == "" && !inPromptMode {
			firstSub = a
		}
	}
	switch kind {
	case "agy":
		switch firstSub {
		case "acp", "agent", "agents", "changelog", "help", "install", "mcp", "mic-serve", "models", "plugin", "plugins", "remote-control", "update":
			return false
		}
	case "claude":
		switch firstSub {
		case "mcp", "config", "doctor", "install", "update", "migrate-installer", "setup-token", "auth", "login", "logout", "plugin":
			return false
		}
	case "codex":
		switch firstSub {
		case "app-server", "mcp", "mcp-server", "login", "logout", "completion", "sandbox", "debug", "features", "apply", "a", "help", "cloud":
			return false
		}
	}
	return true
}

// bgCLILogValid verifies that log is a clean absolute path matching the
// expected per-session JSONL layout for agent ("agy", "claude", "codex") and
// session UUID sid.
func bgCLILogValid(agent, log, sid string) bool {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if !convoUUID.MatchString(sid) || sid == convoNoSession || strings.ContainsAny(log, "\t\r\n") {
		return false
	}
	l, ok := cleanRemotePath(log)
	if !ok {
		return false
	}
	switch agent {
	case "agy":
		return strings.HasSuffix(l, "/brain/"+sid+"/.system_generated/logs/transcript_full.jsonl")
	case "codex":
		return strings.Contains(l, "/sessions/") && strings.EqualFold(convoSessionOf(l), sid)
	case "claude":
		return strings.Contains(l, "/projects/") && !strings.Contains(l, "/subagents/") && strings.HasSuffix(strings.ToLower(l), "/"+sid+".jsonl")
	default:
		return false
	}
}

// splitBgCmds partitions background commands into plain commands (no resolved
// agent CLI, or synthetic task whose command exceeded maxBgCmdMatchBytes so it
// cannot be safely matched without risking duplicate plain+CLI display) and
// promoted CLI subagents (one per resolved CLI session).
func splitBgCmds(cmds []bgCmd) (plain []bgCmd, cliAgents []bgAgent) {
	seen := map[string]bool{}
	for _, c := range cmds {
		if len(c.clis) == 0 || (isSyntheticBgTask(c.Task) && (c.matchCut || (c.matchCmd == "" && c.Title == ""))) {
			plain = append(plain, c)
			continue
		}
		what := c.Desc
		if what == "" {
			what = c.Title
		}
		for _, cli := range c.clis {
			k := cli.Agent + "\x00" + cli.Session
			if seen[k] {
				continue
			}
			seen[k] = true
			cliAgents = append(cliAgents, bgAgent{
				ID:       cli.Session,
				What:     what,
				Since:    c.Since,
				Agent:    cli.Agent,
				Task:     c.Task,
				Cmd:      c.Title,
				log:      cli.Log,
				matchCmd: c.matchCmd,
				matchCut: c.matchCut,
			})
		}
	}
	return plain, cliAgents
}

func bgCmdTaskIDs(cmds []bgCmd) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		if c.Task != "" {
			out = append(out, c.Task)
		}
	}
	return out
}

func isSyntheticBgTask(task string) bool {
	return strings.HasPrefix(task, "codex-") || strings.HasPrefix(task, "agy-") || strings.HasPrefix(task, "monitor-") || strings.HasPrefix(task, "env-")
}

func normBgCmdText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func exactBgCmdMatch(r convo.Running, grp []bgAgent) bool {
	if grp[0].matchCut || r.CmdCut {
		return false
	}
	cmdText := normBgCmdText(grp[0].matchCmd)
	if cmdText == "" {
		cmdText = normBgCmdText(grp[0].Cmd)
	}
	if cmdText == "" || len(cmdText) > maxBgCmdMatchBytes {
		return false
	}
	// Require the log-side full command (r.Cmd); never fall back to the 300-byte
	// truncated display summary r.What.
	rText := normBgCmdText(r.Cmd)
	if rText == "" || len(rText) > maxBgCmdMatchBytes {
		return false
	}
	return rText == cmdText
}

// upgradeRunningWithCLIs upgrades any log-tracked background command in running
// whose task ID (or, for Codex/agy/Monitor synthetic host tasks, whose exact
// normalized command text uniquely matches 1-to-1) matches a host-discovered
// background CLI subagent into a kind="agent" entry carrying the CLI kind,
// session ID, and host background task ID.
func upgradeRunningWithCLIs(running []convo.Running, cliAgents []bgAgent) []convo.Running {
	out, _ := reconcileRunningWithCLIs(running, cliAgents)
	return out
}

// reconcileRunningWithCLIs upgrades matching running commands to CLI subagents
// AND filters cliAgents to avoid emitting unmatched synthetic CLI entries
// alongside unupgraded opaque/truncated or ambiguous plain commands (e.g.
// Codex code-mode multi-command calls where log-side Cmd is empty and CmdCut
// is true).
func reconcileRunningWithCLIs(running []convo.Running, cliAgents []bgAgent) ([]convo.Running, []bgAgent) {
	if len(cliAgents) == 0 {
		return running, nil
	}
	if len(running) == 0 {
		return running, cliAgents
	}
	byTask := map[string][]bgAgent{}
	var synthOrder []string
	synthByTask := map[string][]bgAgent{}
	for _, a := range cliAgents {
		if a.Agent == "" || a.Task == "" {
			continue
		}
		byTask[a.Task] = append(byTask[a.Task], a)
		if isSyntheticBgTask(a.Task) {
			if _, ok := synthByTask[a.Task]; !ok {
				synthOrder = append(synthOrder, a.Task)
			}
			synthByTask[a.Task] = append(synthByTask[a.Task], a)
		}
	}
	if len(byTask) == 0 {
		return running, cliAgents
	}

	// Pre-compute 1-to-1 exact-text matches for synthetic host tasks so we never
	// upgrade on substring containment or ambiguous multi-candidate matches.
	matchedByIdx := map[int][]bgAgent{}
	matchedTasks := map[string]bool{}
	runCands := map[int][]string{}
	synthCands := map[string][]int{}
	for i, r := range running {
		if r.Kind != "cmd" {
			continue
		}
		if grp := byTask[r.ID]; len(grp) > 0 {
			matchedByIdx[i] = grp
			matchedTasks[r.ID] = true
			continue
		}
		if len(synthOrder) == 0 {
			continue
		}
		for _, task := range synthOrder {
			if exactBgCmdMatch(r, synthByTask[task]) {
				runCands[i] = append(runCands[i], task)
				synthCands[task] = append(synthCands[task], i)
			}
		}
	}
	for i, tasks := range runCands {
		if len(tasks) == 1 && len(synthCands[tasks[0]]) == 1 {
			matchedByIdx[i] = synthByTask[tasks[0]]
			matchedTasks[tasks[0]] = true
		}
	}

	hasOpaqueCmd := false
	out := make([]convo.Running, 0, len(running))
	for i, r := range running {
		if r.Kind != "cmd" {
			out = append(out, r)
			continue
		}
		matched := matchedByIdx[i]
		if len(matched) == 0 {
			if r.CmdCut || normBgCmdText(r.Cmd) == "" {
				hasOpaqueCmd = true
			}
			out = append(out, r)
			continue
		}
		for _, a := range matched {
			what := r.What
			if what == "" {
				what = a.What
			}
			if what == "" {
				what = r.Cmd
			}
			ts := r.Time
			if ts == "" && a.Since > 0 {
				ts = time.UnixMilli(a.Since).UTC().Format(time.RFC3339)
			}
			taskID := a.Task
			if taskID == "" {
				taskID = r.ID
			}
			out = append(out, convo.Running{
				ID:    a.ID,
				What:  what,
				Kind:  "agent",
				Time:  ts,
				Cmd:   r.Cmd,
				Out:   r.Out,
				Agent: a.Agent,
				Task:  taskID,
			})
		}
	}

	var keptCLIs []bgAgent
	for _, a := range cliAgents {
		if isSyntheticBgTask(a.Task) && !matchedTasks[a.Task] && (hasOpaqueCmd || len(synthCands[a.Task]) > 0) {
			continue
		}
		keptCLIs = append(keptCLIs, a)
	}
	return out, keptCLIs
}

func cleanBgCmdText(s string) string {
	if i := strings.LastIndex(s, "' < /dev/null"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, `'"'"'`, "'")
	s = strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
	return s
}

// detectBgCmdAgentHint inspects a plain background command line and returns
// "agy" strictly as a display-only icon hint when the command explicitly
// invokes the agy/antigravity binary in an eligible run mode (never creating a
// session binding or clickable subagent entry).
func detectBgCmdAgentHint(raw string) string {
	s := strings.TrimSpace(cleanBgCmdText(raw))
	if s == "" {
		return ""
	}
	// Strip up to 4 chained prefix segments (e.g. `cd /repo && env FOO=1 agy -p ...`)
	// and shell `-c '...'` wrappers to reach the executed command tokens.
	for depth := 0; depth < 4; depth++ {
		if idx := strings.Index(s, "&&"); idx >= 0 {
			left := strings.TrimSpace(s[:idx])
			right := strings.TrimSpace(s[idx+2:])
			if detectBgCmdAgentHintSingle(left) == "agy" {
				return "agy"
			}
			s = right
			continue
		}
		break
	}
	return detectBgCmdAgentHintSingle(s)
}

func detectBgCmdAgentHintSingle(s string) string {
	toks := splitShellWordsLite(s)
	for len(toks) > 0 {
		// Skip leading VAR=val assignments.
		if eq := strings.IndexByte(toks[0], '='); eq > 0 && isEnvIdent(toks[0][:eq]) {
			toks = toks[1:]
			continue
		}
		base := path.Base(toks[0])
		switch base {
		case "env":
			toks = toks[1:]
			for len(toks) > 0 {
				if toks[0] == "-u" || toks[0] == "--unset" || toks[0] == "-C" || toks[0] == "--chdir" {
					if len(toks) >= 2 {
						toks = toks[2:]
					} else {
						return ""
					}
					continue
				}
				if strings.HasPrefix(toks[0], "-") {
					toks = toks[1:]
					continue
				}
				if eq := strings.IndexByte(toks[0], '='); eq > 0 && isEnvIdent(toks[0][:eq]) {
					toks = toks[1:]
					continue
				}
				break
			}
			continue
		case "nohup", "setsid":
			toks = toks[1:]
			continue
		case "nice":
			toks = toks[1:]
			if len(toks) >= 2 && toks[0] == "-n" {
				toks = toks[2:]
			} else if len(toks) > 0 && strings.HasPrefix(toks[0], "-") {
				toks = toks[1:]
			}
			continue
		case "timeout":
			toks = toks[1:]
			for len(toks) > 0 && strings.HasPrefix(toks[0], "-") {
				if toks[0] == "-s" || toks[0] == "-k" || toks[0] == "--signal" || toks[0] == "--kill-after" {
					if len(toks) >= 2 {
						toks = toks[2:]
					} else {
						return ""
					}
					continue
				}
				toks = toks[1:]
			}
			// Skip duration token.
			if len(toks) > 0 {
				toks = toks[1:]
			}
			continue
		case "sh", "bash", "dash", "zsh":
			// Unwrap `sh -c '<inner>'` / `bash -lc '<inner>'`.
			cIdx := -1
			for i := 1; i < len(toks); i++ {
				a := toks[i]
				if a == "-c" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'c')) {
					cIdx = i
					break
				}
				if !strings.HasPrefix(a, "-") {
					break
				}
			}
			if cIdx > 0 && cIdx+1 < len(toks) {
				inner := toks[cIdx+1]
				if inner != "" && inner != s {
					return detectBgCmdAgentHint(inner)
				}
			}
			return ""
		case "agy", "antigravity", "antigravity-cli":
			if bgCLIArgsEligible("agy", toks[1:]) {
				return "agy"
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

func isEnvIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
				return false
			}
		} else if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func splitShellWordsLite(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inTok := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			inTok = true
			continue
		}
		if c == ' ' || c == '\t' {
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			i++
			cur.WriteByte(s[i])
			inTok = true
			continue
		}
		cur.WriteByte(c)
		inTok = true
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}

// cmdMatchText returns the cleaned full command for exact synthetic task
// matching, or ("", true) when the command exceeds maxBgCmdMatchBytes so
// truncated commands never participate in upgrade matching.
func cmdMatchText(s string) (string, bool) {
	if len(s) > maxBgCmdMatchBytes {
		return "", true
	}
	cleaned := cleanBgCmdText(s)
	if len(cleaned) > maxBgCmdMatchBytes {
		return "", true
	}
	return cleaned, false
}

// cmdTitle: what a command runs, from its shell's arguments from eval on
// ("'<command>' < /dev/null && pwd -P >| …" as Claude Code words it; of
// a long one, its start), on one line; "" when it cannot be told.
func cmdTitle(s string) string {
	return truncate(cleanBgCmdText(redactPermLaunchTokens(s)), 80)
}

// cmdSession: what pane's agent's commands left running are found by — a
// Claude Code's session (sid); a Codex's thread, only where the short look
// tells it for sure (codexPaneLooks.threadOf): a thread told wrong would
// show another conversation's commands as this one's.
func (s *Server) cmdSession(sess *term.Session, pane, agent, title, sid string) string {
	if !isCodexAgent(agent) {
		return sid
	}
	thread, stale := s.codexPanes.threadOf(sess.ID, pane, title)
	if stale {
		// (Looked again, not waited for: what it finds is for the next
		// summary. One at a time a session; the look's own cache shares it.)
		if socket := s.herdrSocks.get(sess.ID); socket != "" && !threadLookTaken(&s.codexThreadLooks, sess.ID) {
			go func() {
				defer s.codexThreadLooks.Delete(sess.ID)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, _ = s.codexPanes.since(ctx, sess, socket, time.Now().Add(-codexThreadFresh))
			}()
		}
	}
	return thread
}

// threadLookTaken: a look for cmdSession is under way for this session
// (else it is now taken: the caller begins it, and lets it go when done).
func threadLookTaken(m *sync.Map, sessID string) bool {
	_, taken := m.LoadOrStore(sessID, true)
	return taken
}
