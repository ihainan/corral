package convo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Agy reads Antigravity CLI's full session transcript
// (~/.gemini/antigravity-cli/brain/<uuid>/.system_generated/logs/transcript_full.jsonl),
// one JSON object per line appended in step_index order:
//   - USER_INPUT: what the person wrote (inside <USER_REQUEST>…</USER_REQUEST>,
//     with <ADDITIONAL_METADATA> stripped) plus attached media paths.
//   - PLANNER_RESPONSE: the model's thinking, markdown text, and tool_calls,
//     along with model id and token usage.
//   - GENERIC: tool results, paired in FIFO order with the tool_calls of the
//     preceding PLANNER_RESPONSE (or held as orphans for Prepend). Background
//     tasks have status "RUNNING" with a task id and log path.
//   - SYSTEM_MESSAGE: background task completion notifications and system
//     wakeups.
//   - CHECKPOINT: context compaction summary written by agy.
type Agy struct {
	entries    []*Entry
	seq        int
	rev        int
	title      string
	headTitled bool // true when title came from an explicit SetTitle (head/summary)
	meta       Meta
	working    bool
	known      bool
	trimmed    bool
	Skipped    int

	// pending: tool calls awaiting their GENERIC result rows, in call order.
	pending []agyPending
	// reconciledPending holds tool calls closed optimistically by
	// ReconcileScreenStopped so a late-arriving GENERIC row for the same turn
	// can still pair, populate real tool output/side effects, and retract a
	// synthetic interrupt note if the tool actually succeeded.
	reconciledPending  []agyPending
	reconciledIntEntry *Entry
	// orphans: leading GENERIC rows read before their PLANNER_RESPONSE (when
	// reading from the tail of a long log), paired in Prepend.
	orphans []agyRow
	// sawRealTurn records whether this chunk has started a real turn
	// (human USER_INPUT, PLANNER_RESPONSE, or ERROR_MESSAGE) so Prepend knows
	// whether unmatched trailing o.pending tool calls are still live across
	// interleaved <SYSTEM_MESSAGE> wakeups.
	sawRealTurn bool
	// sawWakeup records whether this chunk observed a waking <SYSTEM_MESSAGE>
	// (subagent reply, timer/cron trigger, task completion, or system notice)
	// so Prepend does not overwrite busy status with an older swarm_wait idle.
	sawWakeup bool

	// running: background tasks (run_command with status RUNNING), active
	// non-daemon schedule timers/crons, and native subagents (invoke_subagent /
	// send_message) until a SYSTEM_MESSAGE or manage_task/manage_subagents
	// reports them finished.
	running              map[string]Running
	runOrder             []string
	ranOut               map[string]bool
	since                int64
	latestUnix           int64
	nowFn                func() time.Time
	scheduled            map[string]agyScheduled
	endedSched           map[string]bool
	daemonIDs            map[string]bool
	cmdStart             map[string]agySubEvent
	cmdsStoppedAt        agySubEvent
	cmdsStoppedStat      string
	cronMaxIterSeen      map[string]int
	unmatchedSenderCount map[string]int
	endedCmds            map[string]EndedCmd
	endedOrder           []string
	endedStubs           map[string]EndedCmd
	sawAnyTrigger        bool
	seenSenders          map[string]bool

	// tasks tracks the latest checklist set by update_steps (TodoWrite), and
	// confirmedTasks tracks the last non-failed checklist so multiple failed
	// update_steps calls in the same batch roll back cleanly to the last good
	// state instead of a failed sibling.
	tasks             []Task
	hasTasks          bool
	confirmedTasks    []Task
	hasConfirmedTasks bool

	// sawContext records whether c has already observed a valid context update
	// or compaction checkpoint so Prepend does not backfill stale context.
	sawContext bool

	// Native subagent tracking across invoke_subagent, send_message,
	// manage_subagents, SYSTEM_MESSAGE wakeups, and Prepend chunk merges.
	subRoles  map[string]string
	subOrder  []string
	knownSub  map[string]bool
	subStart  map[string]agySubEvent
	subEnd    map[string]agySubEvent
	subSent   map[string]agySubStart
	killAllAt agySubEvent

	// maxStep tracks the highest step_index seen so far (JSONL or DB errors),
	// and seenDBErrs deduplicates step_type = 17 rows merged from conversations/<sid>.db.
	maxStep    int
	seenDBErrs map[int]bool
}

type agyScheduled struct {
	id            string
	isCron        bool
	isDaemon      bool
	timerCond     string
	maxIterations int
	durationSec   int
	startedUnix   int64
	fromOrphan    bool
	what          string
}

type agySubEvent struct {
	step int
	at   string
	set  bool
}

type agySubStart struct {
	ev        agySubEvent
	detail    string
	detailCut bool
}

// AgySubagent describes a native Antigravity subagent dispatched via invoke_subagent.
type AgySubagent struct {
	ID          string
	Title       string
	Time        string
	StartedUnix int64
	Alive       bool
}

type agyPending struct {
	entry         *Entry
	tool          *Tool
	rawName       string
	isDaemon      bool
	isSchedule    bool
	isCron        bool
	timerCond     string
	maxIterations int
	durationSec   int
	cmdCwd        string
	manageTaskAct string
	manageTaskID  string
	subTarget     string
	subKillAction string
	subKillIDs    []string
	updatedTasks  bool
	stepTasks     []Task
}

type agyRow struct {
	StepIndex       int           `json:"step_index"`
	Source          string        `json:"source"`
	Type            string        `json:"type"`
	Status          string        `json:"status"`
	CreatedAt       string        `json:"created_at"`
	Model           string        `json:"model"`
	InputTokens     int64         `json:"input_tokens"`
	CacheReadTokens int64         `json:"cache_read_tokens"`
	OutputTokens    int64         `json:"output_tokens"`
	Thinking        string        `json:"thinking"`
	Content         string        `json:"content"`
	Error           string        `json:"error"`
	ToolCalls       []agyToolCall `json:"tool_calls"`
	Media           []agyMedia    `json:"media"`
}

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type agyMedia struct {
	MimeType   string `json:"mime_type"`
	URI        string `json:"uri"`
	Data       string `json:"data"`
	InlineData string `json:"inline_data"`
}

const (
	maxAgyPending = 64
	maxAgyOrphans = 64
)

func NewAgy() *Agy { return &Agy{} }

func (c *Agy) Rev() int      { return c.rev }
func (c *Agy) Title() string { return c.title }
func (c *Agy) SetTitle(t string) {
	if s := strings.TrimSpace(clip(clean(firstLineOf(t)), maxTitle)); s != "" {
		if c.title == "" || !c.headTitled {
			c.title = s
			c.headTitled = true
		}
	}
}
func (c *Agy) Meta() Meta    { return c.meta }
func (c *Agy) Trimmed() bool { return c.trimmed }

func (c *Agy) Tasks() []Task {
	if len(c.tasks) == 0 {
		return nil
	}
	out := make([]Task, len(c.tasks))
	copy(out, c.tasks)
	return out
}

func (c *Agy) Queued() []Queued { return nil }

func (c *Agy) nowUnix() int64 {
	if c.nowFn != nil {
		return c.nowFn().Unix()
	}
	return time.Now().Unix()
}

func (c *Agy) Running() []Running {
	var nowUnix int64
	if c.since > 0 {
		nowUnix = c.nowUnix()
	}
	var out []Running
	for _, id := range c.runOrder {
		r, ok := c.running[id]
		if !ok || !c.ofNow(r.Time) {
			continue
		}
		if s, isSched := c.scheduled[id]; isSched {
			if agyTimerPastDeadline(s, c.latestUnix, 90) || (nowUnix > 0 && agyTimerPastDeadline(s, nowUnix, 120)) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// EndedCmds returns finished background commands observed in the Antigravity
// transcript (in chronological completion order, excluding timers/subagents
// and any command currently running).
func (c *Agy) EndedCmds() []EndedCmd {
	if len(c.endedOrder) == 0 {
		return nil
	}
	out := make([]EndedCmd, 0, len(c.endedOrder))
	for _, id := range c.endedOrder {
		if _, live := c.running[id]; live {
			continue
		}
		ec, ok := c.endedCmds[id]
		if !ok {
			continue
		}
		ts := ec.Time
		if ts == "" {
			ts = ec.EndedAt
		}
		if !c.ofNow(ts) {
			continue
		}
		out = append(out, ec)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Subagents returns all native subagents dispatched via invoke_subagent in
// launch order (oldest first).
func (c *Agy) Subagents() []AgySubagent {
	if len(c.subOrder) == 0 {
		return nil
	}
	out := make([]AgySubagent, 0, len(c.subOrder))
	for _, id := range c.subOrder {
		r, alive := c.running[id]
		ts := ""
		if ev, ok := c.subStart[id]; ok && ev.at != "" {
			ts = ev.at
		} else if alive {
			ts = r.Time
		}
		var startedUnix int64
		if ts != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil && parsed.Unix() > 0 {
				startedUnix = parsed.Unix()
			}
		}
		out = append(out, AgySubagent{
			ID:          id,
			Title:       firstNonEmpty(c.subRoles[id], r.What),
			Time:        ts,
			StartedUnix: startedUnix,
			Alive:       alive,
		})
	}
	return out
}

func (c *Agy) QueueSince(started int64) { c.since = started }

func (c *Agy) ofNow(ts string) bool {
	if c.since <= 0 {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && at.UnixMilli() >= c.since
}

// Status is "busy" while a turn is in progress, "idle" after a final answer
// without pending tool calls, "" before any row has been read.
func (c *Agy) Status() string {
	switch {
	case !c.known:
		return ""
	case c.working:
		return "busy"
	}
	return "idle"
}

// MaxStep returns the highest step_index observed so far in the transcript.
func (c *Agy) MaxStep() int { return c.maxStep }

func (c *Agy) clearReconciled() {
	c.reconciledPending = nil
	c.reconciledIntEntry = nil
}

// ReconcileScreenStopped reconciles an Antigravity CLI turn that stopped on
// screen (e.g. Esc pressed mid-turn or mid-tool-call, returning agy to its idle
// PromptModel box without writing a GENERIC or ERROR_MESSAGE row to
// transcript_full.jsonl). Returns true iff parser state changed.
func (c *Agy) ReconcileScreenStopped(interrupted bool, at time.Time) bool {
	if !c.known || (!c.working && len(c.pending) == 0) {
		return false
	}
	c.working = false
	if len(c.pending) > 0 {
		if c.hasPendingTaskUpdate() {
			c.tasks = append([]Task(nil), c.confirmedTasks...)
			c.hasTasks = c.hasConfirmedTasks
		}
		c.rev++
		c.reconciledPending = append(c.reconciledPending[:0], c.pending...)
		for _, p := range c.pending {
			if p.tool != nil {
				p.tool.Done = true
				p.tool.Rejected = interrupted
			}
			if p.entry != nil {
				p.entry.Rev = c.rev
			}
		}
		c.pending = nil
	} else {
		c.rev++
	}
	if !interrupted {
		c.reconciledIntEntry = nil
	} else {
		already := false
		for i := len(c.entries) - 1; i >= 0; i-- {
			e := c.entries[i]
			if e.Gone {
				continue
			}
			if e.Role == RoleNote {
				for _, pt := range e.Parts {
					if pt.Kind == KindText && pt.Text == "[Request interrupted by user]" {
						already = true
						break
					}
				}
			}
			break
		}
		if !already {
			ts := ""
			if !at.IsZero() {
				ts = at.UTC().Format(time.RFC3339Nano)
			}
			intEnt := &Entry{
				ID:    fmt.Sprintf("step-%d-int", c.maxStep),
				Role:  RoleNote,
				Time:  clip(ts, 64),
				Parts: []Part{{Kind: KindText, Text: "[Request interrupted by user]"}},
			}
			c.appendEntry(intEnt)
			c.reconciledIntEntry = intEnt
			c.trim()
		}
	}
	return true
}

func (c *Agy) First() int {
	if len(c.entries) == 0 {
		return 0
	}
	return c.entries[0].Seq
}

func (c *Agy) Since(rev int) []Entry { return since(c.entries, rev) }

func (c *Agy) LastAssistantReply() (AssistantReply, bool) { return lastAssistantReply(c.entries) }

func (c *Agy) Feed(lines []byte) {
	c.rev++
	for len(lines) > 0 {
		i := bytes.IndexByte(lines, '\n')
		if i < 0 {
			break
		}
		c.line(lines[:i])
		lines = lines[i+1:]
	}
	c.trim()
}

func (c *Agy) line(raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return
	}
	var r agyRow
	if json.Unmarshal(raw, &r) != nil || r.Type == "" {
		c.Skipped++
		return
	}
	if r.StepIndex > c.maxStep {
		c.maxStep = r.StepIndex
	}
	switch r.Type {
	case "USER_INPUT":
		c.userInput(r)
	case "PLANNER_RESPONSE":
		c.plannerResponse(r)
	case "GENERIC":
		c.generic(r)
	case "SYSTEM_MESSAGE":
		c.systemMessage(r)
	case "CHECKPOINT":
		c.checkpoint(r)
	case "ERROR_MESSAGE":
		c.errorMessage(r)
	default:
		c.Skipped++
	}
	if ts := agyParseRFC3339Unix(r.CreatedAt); ts > c.latestUnix {
		c.latestUnix = ts
		c.expireOverdueTimers(c.latestUnix, 90)
	}
}

func (c *Agy) appendEntry(e *Entry) {
	c.seq++
	e.Seq = c.seq
	e.Rev = c.rev
	c.entries = append(c.entries, e)
}

func (c *Agy) trim() {
	if len(c.entries) <= maxEntries {
		return
	}
	drop := len(c.entries) - maxEntries
	c.entries = c.entries[drop:]
	c.trimmed = true
}

func (c *Agy) emitContextSummary(r agyRow, cs string) {
	c.appendEntry(&Entry{
		ID:   fmt.Sprintf("step-%d-ev", r.StepIndex),
		Role: RoleNote,
		Time: clip(r.CreatedAt, 64),
		Parts: []Part{{Kind: KindEvent, Event: &Event{
			Kind:    EventCompact,
			Trigger: "auto",
		}}},
	})
	if txt := strings.TrimSpace(cs); txt != "" {
		t, truncated := cut(clean(txt), maxText)
		c.appendEntry(&Entry{
			ID:    fmt.Sprintf("step-%d-sum", r.StepIndex),
			Role:  RoleSummary,
			Time:  clip(r.CreatedAt, 64),
			Parts: []Part{{Kind: KindText, Text: t, Truncated: truncated}},
		})
	}
}

func (c *Agy) userInput(r agyRow) {
	hasReq := strings.Contains(r.Content, "<USER_REQUEST>")
	if !hasReq {
		// Rule 2: No <USER_REQUEST>. Handle <CONTEXT_SUMMARY> as compaction
		// summary (never a RoleUser chat bubble or title), and route any
		// <SYSTEM_MESSAGE> (even after <CONTEXT_SUMMARY> or metadata) to
		// systemMessage without clearing c.pending!
		if strings.Contains(r.Content, "<CONTEXT_SUMMARY>") {
			if cs := agyExtractTag(r.Content, "CONTEXT_SUMMARY"); cs != "" {
				c.emitContextSummary(r, cs)
			}
			if strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				c.systemMessage(r)
			}
			return
		}
		if strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
			c.systemMessage(r)
			return
		}
		text := agyExtractUserText(r.Content)
		parts := agyUserMediaParts(r.StepIndex, r.Media, text)
		if len(parts) == 0 {
			return
		}
		c.cancelTimersOnAny("")
		c.commitPendingTasks()
		c.pending = nil
		c.clearReconciled()
		c.sawRealTurn = true
		c.working, c.known = true, true
		if text != "" && c.title == "" {
			if cleaned := CleanPromptTitle(text); cleaned != "" {
				c.title = clip(clean(cleaned), maxTitle)
			}
		}
		c.appendEntry(&Entry{
			ID:    fmt.Sprintf("step-%d", r.StepIndex),
			Role:  RoleUser,
			Time:  clip(r.CreatedAt, 64),
			Parts: parts,
		})
		return
	}

	// Rule 1: <USER_REQUEST> is present. If <CONTEXT_SUMMARY> precedes
	// <USER_REQUEST> in the same row, emit compaction summary first and filter
	// out historical media retained exclusively from <CONTEXT_SUMMARY>.
	reqIdx := strings.Index(r.Content, "<USER_REQUEST>")
	var csBlock, postSummary string
	if csIdx := strings.Index(r.Content, "<CONTEXT_SUMMARY>"); csIdx >= 0 && csIdx < reqIdx {
		csBlock = r.Content[csIdx:reqIdx]
		postSummary = r.Content[reqIdx:]
		if cs := agyExtractTag(r.Content[:reqIdx], "CONTEXT_SUMMARY"); cs != "" {
			c.emitContextSummary(r, cs)
		}
	}

	// A new human user message cancels "any" timers and starts a new turn;
	// stale unmatched tool calls from an interrupted turn should not pair.
	c.cancelTimersOnAny("")
	c.commitPendingTasks()
	c.pending = nil
	c.clearReconciled()
	c.sawRealTurn = true
	c.working, c.known = true, true

	// Extract strictly from <USER_REQUEST>...</USER_REQUEST> without stripping
	// any literal XML tags the user quoted inside their message.
	text := agyExtractUserRequest(r.Content)
	mediaForTurn := r.Media
	if csBlock != "" && len(r.Media) > 0 {
		filtered := make([]agyMedia, 0, len(r.Media))
		for _, m := range r.Media {
			uri := strings.TrimSpace(m.URI)
			rawPath := strings.TrimPrefix(uri, "file://")
			cleanPath := agyMediaPath(uri)
			inSummary := (uri != "" && strings.Contains(csBlock, uri)) ||
				(rawPath != "" && strings.Contains(csBlock, rawPath)) ||
				(cleanPath != "" && strings.Contains(csBlock, cleanPath))
			inPost := (uri != "" && strings.Contains(postSummary, uri)) ||
				(rawPath != "" && strings.Contains(postSummary, rawPath)) ||
				(cleanPath != "" && strings.Contains(postSummary, cleanPath))
			if inSummary && !inPost {
				continue
			}
			filtered = append(filtered, m)
		}
		mediaForTurn = filtered
	}
	parts := agyUserMediaParts(r.StepIndex, mediaForTurn, text)
	if text != "" && c.title == "" {
		if cleaned := CleanPromptTitle("<USER_REQUEST>\n" + text + "\n</USER_REQUEST>"); cleaned != "" {
			c.title = clip(clean(cleaned), maxTitle)
		}
	}
	if len(parts) == 0 {
		return
	}
	c.appendEntry(&Entry{
		ID:    fmt.Sprintf("step-%d", r.StepIndex),
		Role:  RoleUser,
		Time:  clip(r.CreatedAt, 64),
		Parts: parts,
	})
}

func agyUserMediaParts(stepIndex int, media []agyMedia, text string) []Part {
	var parts []Part
	if text != "" {
		t, truncated := cut(clean(text), maxText)
		parts = append(parts, Part{Kind: KindText, Text: t, Truncated: truncated})
	}
	inlineIdx := 0
	for _, m := range media {
		if len(parts) >= maxParts {
			break
		}
		if !strings.HasPrefix(strings.ToLower(m.MimeType), "image/") {
			continue
		}
		p := agyMediaPath(m.URI)
		if p == "" {
			if stepIndex >= 0 && inlineIdx < maxImageRow {
				parts = append(parts, Part{
					Kind: KindImage,
					From: fmt.Sprintf("step-%d.%d", stepIndex, inlineIdx),
				})
			}
			inlineIdx++
			continue
		}
		parts = append(parts, Part{Kind: KindImage, Path: clip(p, maxImagePath)})
	}
	return parts
}

func (c *Agy) plannerResponse(r agyRow) {
	c.clearReconciled()
	c.sawRealTurn = true
	if r.Model != "" {
		c.meta.Model = clip(r.Model, maxMeta)
		c.meta.Effort = agyEffortOfModel(r.Model)
		if w := agyModelWindow(r.Model); w > 0 {
			c.meta.Window = w
			c.meta.WindowBy = "model"
		} else {
			c.meta.Window = 0
			c.meta.WindowBy = ""
		}
	}
	statusUp := strings.ToUpper(strings.TrimSpace(r.Status))
	if statusUp != "ERROR" && statusUp != "CANCELED" && statusUp != "CANCELLED" && strings.TrimSpace(r.Error) == "" {
		if ctx := r.InputTokens + r.CacheReadTokens; ctx > 0 {
			c.meta.Context = ctx
			c.sawContext = true
		}
	}
	if r.OutputTokens > 0 {
		c.meta.Answer = &Answer{Out: r.OutputTokens}
	}

	var parts []Part
	if th := strings.TrimSpace(r.Thinking); th != "" {
		t, truncated := cut(clean(th), maxText)
		parts = append(parts, Part{Kind: KindThinking, Text: t, Truncated: truncated})
	}
	if txt := strings.TrimSpace(r.Content); txt != "" {
		t, truncated := cut(clean(txt), maxText)
		parts = append(parts, Part{Kind: KindText, Text: t, Truncated: truncated})
	}

	e := &Entry{
		ID:   fmt.Sprintf("step-%d", r.StepIndex),
		Role: RoleAssistant,
		Time: clip(r.CreatedAt, 64),
	}

	// Replace pending queue with this planner response's tool calls (if any).
	if len(r.ToolCalls) > 0 {
		c.commitPendingTasks()
		c.pending = nil
		for idx, tc := range r.ToolCalls {
			if len(parts) >= maxParts {
				break
			}
			t, pend := c.buildToolPending(fmt.Sprintf("step-%d-%d", r.StepIndex, idx), tc, e)
			parts = append(parts, Part{Kind: KindTool, Tool: t})
			if len(c.pending) < maxAgyPending {
				c.pending = append(c.pending, pend)
			}
		}
		c.working, c.known = true, true
	} else {
		c.working, c.known = false, true
	}

	if r.Error != "" || statusUp == "ERROR" {
		msg := strings.TrimSpace(r.Error)
		if msg == "" {
			msg = "error"
		}
		var atUnix int64
		if ts, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil {
			atUnix = ts.Unix()
		}
		if tr := agyClassifyTrouble(msg, "", "", "", 0, atUnix, 0); tr != nil {
			parts = append(parts, Part{Kind: KindTrouble, Trouble: tr})
		}
	}

	if len(parts) == 0 {
		return
	}
	e.Parts = parts
	c.appendEntry(e)
}

func (c *Agy) generic(r agyRow) {
	body := agyStripTimestamps(r.Content)
	if len(c.pending) == 0 && len(c.reconciledPending) > 0 {
		p, rest := agyPopPending(c.reconciledPending, r, body)
		c.reconciledPending = rest
		if p.tool != nil {
			p.tool.Rejected = false
		}
		c.applyGeneric(p, r)
		if !isAgyRejectedResult(r.Status, r.Error, body) && c.reconciledIntEntry != nil && !c.reconciledIntEntry.Gone {
			c.reconciledIntEntry.Gone = true
			c.reconciledIntEntry.Rev = c.rev
			c.reconciledIntEntry = nil
		}
		return
	}
	if len(c.pending) == 0 {
		// Tail-sliced mid-turn GENERIC chunk: mark status known/busy instead of
		// unknown ONLY before any real turn (USER_INPUT / PLANNER_RESPONSE /
		// ERROR_MESSAGE) was observed; once sawRealTurn is true, an unmatched
		// GENERIC after pending was cleared must not flip working back to true
		// or pollute Prepend orphans.
		if !c.sawRealTurn {
			c.working, c.known = true, true
		}
		rejected := isAgyRejectedResult(r.Status, r.Error, body)
		failed := r.Status == "ERROR" || rejected || strings.TrimSpace(r.Error) != ""
		if !failed {
			for _, id := range agyParseBgCancel(body) {
				c.endRunWithStatus(id, "stopped", nil, r.CreatedAt)
			}
			if strings.EqualFold(strings.TrimSpace(r.Status), "RUNNING") &&
				!strings.Contains(body, "Timer cancelled early:") &&
				!strings.Contains(body, "Scheduled timer") {
				if id, desc, logPath := agyParseBgStart(body); id != "" {
					if descSched, descCron, descDur := agyParseScheduleDesc(desc); descSched {
						c.recordScheduled(agyScheduled{
							id:          id,
							isCron:      descCron,
							durationSec: descDur,
							startedUnix: agyParseRFC3339Unix(r.CreatedAt),
							fromOrphan:  true,
							what:        desc,
						})
						c.recordCmdStart(id, r.StepIndex, r.CreatedAt)
						c.setGoing(id, "cmd", desc, "", false, "", logPath, r.CreatedAt)
					}
				}
			}
		}
		// Read from the tail of a long log: keep for Prepend to pair.
		if !c.sawRealTurn && len(c.orphans) < maxAgyOrphans {
			c.orphans = append(c.orphans, r)
		}
		return
	}
	p, rest := agyPopPending(c.pending, r, body)
	c.pending = rest
	c.applyGeneric(p, r)
}

var agyInvalidToolArgRe = regexp.MustCompile(`(?i)(?:Incorrect argument format for tool|Invalid arguments? for tool|Failed to parse arguments? for tool|Error (?:executing|calling) tool)\s+["']?([A-Za-z0-9_.-]+)["']?`)

func agyErrorNamedTool(r agyRow, body string) string {
	stUp := strings.ToUpper(strings.TrimSpace(r.Status))
	if stUp != "ERROR" && strings.TrimSpace(r.Error) == "" {
		return ""
	}
	for _, s := range []string{r.Error, body} {
		if m := agyInvalidToolArgRe.FindStringSubmatch(s); m != nil && m[1] != "" {
			return m[1]
		}
	}
	return ""
}

func agyPopPending(pending []agyPending, r agyRow, body string) (agyPending, []agyPending) {
	if len(pending) > 1 {
		if named := agyErrorNamedTool(r, body); named != "" && pending[0].rawName != named {
			for i := 1; i < len(pending); i++ {
				if pending[i].rawName == named {
					p := pending[i]
					rest := make([]agyPending, 0, len(pending)-1)
					rest = append(rest, pending[:i]...)
					rest = append(rest, pending[i+1:]...)
					return p, rest
				}
			}
		}
	}
	return pending[0], pending[1:]
}

func (c *Agy) applyGeneric(p agyPending, r agyRow) {
	e, t := p.entry, p.tool
	body := agyStripTimestamps(r.Content)

	rejected := isAgyRejectedResult(r.Status, r.Error, body)
	failed := r.Status == "ERROR" || rejected || strings.TrimSpace(r.Error) != ""

	// Reconcile optimistic update_steps checklist update once its GENERIC
	// result arrives: successful updates advance confirmedTasks; failed ones
	// restore confirmedTasks (or the latest still-pending update_steps in the
	// same batch) so sequential failed calls never leave a failed sibling.
	if p.updatedTasks {
		if !failed {
			c.confirmedTasks = append([]Task(nil), p.stepTasks...)
			c.hasConfirmedTasks = true
		}
		var latestPending *agyPending
		for i := len(c.pending) - 1; i >= 0; i-- {
			if c.pending[i].updatedTasks {
				latestPending = &c.pending[i]
				break
			}
		}
		if latestPending != nil {
			c.tasks = append([]Task(nil), latestPending.stepTasks...)
			c.hasTasks = true
		} else {
			c.tasks = append([]Task(nil), c.confirmedTasks...)
			c.hasTasks = c.hasConfirmedTasks
		}
	}

	// swarm_wait completion ends the turn when no other tools remain pending.
	if p.rawName == "swarm_wait" && strings.EqualFold(strings.TrimSpace(r.Status), "DONE") && len(c.pending) == 0 {
		c.working, c.known = false, true
	}

	// Background task / schedule registration.
	if !failed && !rejected {
		statusRunning := strings.EqualFold(strings.TrimSpace(r.Status), "RUNNING")
		id, desc, logPath := "", "", ""
		descCron, descDur := false, 0
		if statusRunning || strings.Contains(body, "Tool is running as a background task with task id:") {
			id, desc, logPath = agyParseBgStart(body)
			if p.isSchedule {
				_, descCron, descDur = agyParseScheduleDesc(desc)
			}
		}
		if p.isSchedule {
			// In-place rewritten schedule GENERIC rows (status != RUNNING or
			// already containing completion/cancellation text) must NOT be
			// added to c.running.
			if statusRunning &&
				!strings.Contains(body, "Timer cancelled early:") &&
				!strings.Contains(body, "Scheduled timer") &&
				id != "" {
				isCron := p.isCron || descCron
				durSec := p.durationSec
				if durSec == 0 {
					durSec = descDur
				}
				what := firstNonEmpty(desc, firstNonEmpty(t.Title, t.Detail))
				c.recordScheduled(agyScheduled{
					id:            id,
					isCron:        isCron,
					isDaemon:      p.isDaemon,
					timerCond:     p.timerCond,
					maxIterations: p.maxIterations,
					durationSec:   durSec,
					startedUnix:   agyParseRFC3339Unix(r.CreatedAt),
					what:          what,
				})
				c.recordCmdStart(id, r.StepIndex, r.CreatedAt)
				if p.isDaemon {
					c.recordDaemon(id)
				} else {
					c.setGoing(id, "cmd", what, t.Detail, t.detailCut, "", logPath, r.CreatedAt)
				}
			}
		} else if id != "" {
			if p.isDaemon {
				c.recordDaemon(id)
			} else {
				what := desc
				if what == "" {
					what = firstNonEmpty(t.Title, t.Detail)
				}
				c.recordCmdStart(id, r.StepIndex, r.CreatedAt)
				c.setGoing(id, "cmd", what, t.Detail, t.detailCut, p.cmdCwd, logPath, r.CreatedAt)
			}
		}
	}

	// Background task reconciliation via manage_task.
	endedInGeneric := map[string]bool{}
	endOnce := func(id, status string, code *int) {
		if id == "" || endedInGeneric[id] {
			return
		}
		endedInGeneric[id] = true
		c.endRunWithStatus(id, status, code, r.CreatedAt)
	}
	if p.rawName == "manage_task" {
		notRunningIDs := agyParseTaskNotRunning(body)
		switch p.manageTaskAct {
		case "kill", "cancel", "stop":
			if (!failed && !rejected) || len(notRunningIDs) > 0 {
				endOnce(p.manageTaskID, "stopped", nil)
				for _, id := range notRunningIDs {
					endOnce(id, "stopped", nil)
				}
			}
		case "list":
			if !failed && !rejected && strings.Contains(body, "No background tasks are currently running.") {
				c.markCmdsStopped(agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true}, "done")
				c.endAllCmdRuns("done", r.CreatedAt)
				c.scheduled = nil
			}
		case "status":
			if p.manageTaskID != "" && ((!failed && !rejected) || len(notRunningIDs) > 0) {
				if st, code, done := agyParseManageTaskStatus(body); done {
					endOnce(p.manageTaskID, st, code)
				}
			}
		}
	}
	// Background task cancelled/killed text in any successful generic result.
	if !failed && !rejected {
		for _, id := range agyParseBgCancel(body) {
			endOnce(id, "stopped", nil)
		}
	}

	// Structured answers for ask_question (mapped to AskUserQuestion).
	if t.Name == "AskUserQuestion" && len(t.Asks) > 0 {
		if ans := agyParseAnswers(body, len(t.Asks)); len(ans) > 0 {
			t.Answers = ans
		}
	}

	// Count image media returned (e.g. read_file on a PNG/JPEG).
	imgCount := 0
	for _, m := range r.Media {
		if strings.HasPrefix(strings.ToLower(m.MimeType), "image/") {
			imgCount++
		}
	}
	if imgCount > 0 {
		t.Images = imgCount
	}

	// Subagent conversationId returned by invoke_subagent (mapped to Agent).
	if t.Name == "Agent" {
		if subID := agyParseSubagentID(body); isAgyUUID(subID) {
			if t.AgentID == "" {
				t.AgentID = subID
			}
			if !failed && !rejected {
				what := firstNonEmpty(t.Title, subID)
				c.recordSubagent(subID, t.Title)
				c.startSubagent(subID, what, t.Detail, t.detailCut, r.CreatedAt, r.StepIndex)
			}
		}
	}

	// Multi-turn subagent continuation via send_message.
	if t.Name == "SendMessage" && !failed && !rejected && isAgyUUID(p.subTarget) {
		ev := agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true}
		if c.knownSub[p.subTarget] {
			what := firstNonEmpty(c.subRoles[p.subTarget], p.subTarget)
			c.startSubagent(p.subTarget, what, t.Detail, t.detailCut, r.CreatedAt, r.StepIndex)
		} else {
			c.recordPendingSend(p.subTarget, agySubStart{ev: ev, detail: t.Detail, detailCut: t.detailCut})
		}
	}

	// Subagent termination via manage_subagents ("kill" / "kill_all").
	if p.rawName == "manage_subagents" && !failed && !rejected {
		ev := agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true}
		switch p.subKillAction {
		case "kill":
			for _, subID := range p.subKillIDs {
				if isAgyUUID(subID) {
					c.endSubagent(subID, ev)
				}
			}
		case "kill_all":
			c.killAllSubagents(ev)
		}
	}

	// Structured roster/title parsing for Antigravity `swarm` tool results.
	if p.rawName == "swarm" && t.Swarm != nil && !failed && !rejected {
		if members, swarmTitle := agyParseSwarmResult(body); len(members) > 0 || swarmTitle != "" {
			if len(members) > 0 {
				t.Swarm.Members = members
			}
			if swarmTitle != "" && t.Swarm.Title == "" {
				t.Swarm.Title = clip(clean(firstLineOf(swarmTitle)), maxTitle)
			}
		}
	}

	resText := body
	if failed && strings.TrimSpace(r.Error) != "" {
		if resText == "" {
			resText = strings.TrimSpace(r.Error)
		} else {
			resText = strings.TrimSpace(r.Error) + "\n" + resText
		}
	}

	t.Done = true
	t.Error = failed
	t.Rejected = rejected
	cleaned := clean(resText)
	t.setResult(cleaned)
	t.ResultLines = lineCount(cleaned)
	e.Rev = c.rev
}

var (
	agyGlobalStopRe    = regexp.MustCompile(`(?i)^\[Notice\]\s+All your (subagents and )?background tasks have been stopped\b`)
	agyTimerExpiredRe  = regexp.MustCompile(`(?i)^Scheduled timer of\b[^\n]*\bhas expired\.?`)
	agyCronTriggeredRe = regexp.MustCompile(`(?i)^Cron schedule triggered \(iteration (\d+)\)\.?`)
	agyCronDoneRe      = regexp.MustCompile(`(?i)^Cron schedule (?:completed|cancelled|canceled) after\b`)
)

func (c *Agy) systemMessage(r agyRow) {
	// UI-only SYSTEM_SDK cards with empty content are not wakeup turns.
	if r.Source == "SYSTEM_SDK" && strings.TrimSpace(r.Content) == "" {
		return
	}
	raw := r.Content
	inner := agyExtractTag(raw, "SYSTEM_MESSAGE")
	sender, body, hasEnv := agyParseSystemEnvelope(inner)

	// Skip internal harness Reminder injections without waking or cancelling timers.
	if !hasEnv && inner != "" {
		if line := firstLineOf(inner); strings.HasPrefix(line, "Reminder:") {
			return
		}
	}

	// Cancel schedule timers whose TimerCondition is satisfied by this message.
	if inner != "" {
		c.cancelTimersOnAny(sender)
		if sender != "" {
			c.cancelTimersForSender(sender)
		}
	}

	// 1. Subagent wakeup messages (`[Message] ... sender=<36-char-uuid>`,
	// without `/`) BEFORE background command regex matching so a subagent reply
	// quoting "Task id ... finished / Command exited with code 0" still ends
	// the subagent cleanly instead of being misclassified as a shell task.
	if inner != "" {
		if subID := agyParseSubagentMessage(inner); subID != "" {
			c.working, c.known, c.sawWakeup = true, true, true
			what := ""
			if cur, ok := c.running[subID]; ok {
				what = cur.What
			}
			what = firstNonEmpty(what, firstNonEmpty(c.subRoles[subID], subID))
			c.endSubagent(subID, agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true})
			ev := &Event{
				Kind:   EventTask,
				Task:   "agent",
				TaskID: clip(subID, maxID),
				Status: "completed",
				Text:   clip(clean(what), maxTitle),
			}
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: ev}},
			})
			return
		}
	}

	// 2. Global restart stop notice: ONLY when the [Message] envelope sender
	// is explicitly "system" (matching agy's system notice sender), OR there is
	// no envelope and r.Source == "SYSTEM" with trimmed body starting with
	// "[Notice] All your ...". Never match quoted text inside subagent/task
	// content.
	noticeSrc := ""
	if hasEnv {
		if strings.EqualFold(strings.TrimSpace(sender), "system") {
			noticeSrc = strings.TrimSpace(body)
		}
	} else if strings.EqualFold(strings.TrimSpace(r.Source), "SYSTEM") {
		noticeSrc = strings.TrimSpace(inner)
		if noticeSrc == "" && r.Type == "SYSTEM_MESSAGE" && !strings.Contains(raw, "<SYSTEM_MESSAGE>") {
			noticeSrc = strings.TrimSpace(raw)
		}
	}
	if noticeSrc != "" {
		if m := agyGlobalStopRe.FindStringSubmatch(noticeSrc); m != nil {
			stopEv := agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true}
			c.markCmdsStopped(stopEv, "stopped")
			c.endAllCmdRuns("stopped", r.CreatedAt)
			c.scheduled = nil
			if m[1] != "" {
				c.killAllSubagents(stopEv)
			}
			c.known = true
			t, _ := cut(clean(firstLineOf(noticeSrc)), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
			})
			return
		}
	}

	// 3. Scheduled timer / cron notifications.
	if hasEnv && body != "" {
		if agyTimerExpiredRe.MatchString(body) {
			c.endTimer(sender)
			c.working, c.known, c.sawWakeup = true, true, true
			t, cutOff := cut(clean(body), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventScheduled, Text: t, Cut: cutOff}}},
			})
			return
		}
		if cm := agyCronTriggeredRe.FindStringSubmatch(body); cm != nil {
			iter, _ := strconv.Atoi(cm[1])
			c.recordCronIter(sender, iter)
			if sched, ok := c.lookupScheduled(sender); ok && sched.maxIterations > 0 && iter >= sched.maxIterations {
				c.endTimer(sender)
			}
			c.working, c.known, c.sawWakeup = true, true, true
			t, cutOff := cut(clean(body), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventScheduled, Loop: true, Text: t, Cut: cutOff}}},
			})
			return
		}
		if agyCronDoneRe.MatchString(body) {
			c.endTimer(sender)
			c.working, c.known, c.sawWakeup = true, true, true
			t, _ := cut(clean(firstLineOf(body)), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
			})
			return
		}
		if fullID, sched, ok := c.resolveScheduledID(sender); ok {
			if id, _, _, _ := agyParseBgDonePrefixed(body, sender); id != "" {
				c.endTimer(fullID)
				c.working, c.known, c.sawWakeup = true, true, true
				t, _ := cut(clean(firstLineOf(body)), maxNotice)
				c.appendEntry(&Entry{
					ID:    fmt.Sprintf("step-%d", r.StepIndex),
					Role:  RoleNote,
					Time:  clip(r.CreatedAt, 64),
					Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
				})
				return
			}
			if isAgyBgStillRunning(body) {
				c.working, c.known, c.sawWakeup = true, true, true
				t, _ := cut(clean(firstLineOf(body)), maxNotice)
				c.appendEntry(&Entry{
					ID:    fmt.Sprintf("step-%d", r.StepIndex),
					Role:  RoleNote,
					Time:  clip(r.CreatedAt, 64),
					Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
				})
				return
			}
			if !sched.isCron {
				c.endTimer(fullID)
				c.working, c.known, c.sawWakeup = true, true, true
				t, cutOff := cut(clean(body), maxNotice)
				c.appendEntry(&Entry{
					ID:    fmt.Sprintf("step-%d", r.StepIndex),
					Role:  RoleNote,
					Time:  clip(r.CreatedAt, 64),
					Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventScheduled, Loop: false, Text: t, Cut: cutOff}}},
				})
				return
			}
			iter := c.maxCronIterFor(fullID) + 1
			c.recordCronIter(fullID, iter)
			if sched.maxIterations > 0 && iter >= sched.maxIterations {
				c.endTimer(fullID)
			}
			c.working, c.known, c.sawWakeup = true, true, true
			t, cutOff := cut(clean(body), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventScheduled, Loop: true, Text: t, Cut: cutOff}}},
			})
			return
		}
	}

	// 4. Enveloped background task notifications (`sender` has `/task-` or
	// matches a tracked running task). Only messages starting with `Task id "`
	// (or `Task "`) terminate the task; timeout notices like
	// `"Background command is still running after Ns:"` keep it running.
	if hasEnv && (strings.Contains(sender, "/task-") || c.hasRunningTask(sender)) {
		if id, status, code, summary := agyParseBgDonePrefixed(body, sender); id != "" {
			c.working, c.known, c.sawWakeup = true, true, true
			what := ""
			if cur, ok := c.lookupRunning(id); ok {
				what = cur.What
			}
			c.endRunWithStatus(id, status, code, r.CreatedAt)
			ev := &Event{
				Kind:   EventTask,
				Task:   "cmd",
				TaskID: clip(id, maxID),
				Status: status,
				Code:   code,
				Text:   clip(clean(firstNonEmpty(what, firstNonEmpty(summary, id))), maxTitle),
			}
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: ev}},
			})
			return
		}
		if body != "" && !isAgyBgStillRunning(body) {
			c.recordUnmatchedSender(sender)
		}
		// Keep task running; emit concise EventNotice without [Message] header.
		if body != "" {
			c.working, c.known, c.sawWakeup = true, true, true
			t, _ := cut(clean(firstLineOf(body)), maxNotice)
			c.appendEntry(&Entry{
				ID:    fmt.Sprintf("step-%d", r.StepIndex),
				Role:  RoleNote,
				Time:  clip(r.CreatedAt, 64),
				Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
			})
		}
		return
	}

	// 5. Fallback non-enveloped background task completion notification.
	if id, status, code, summary := agyParseBgDone(raw); id != "" {
		c.working, c.known, c.sawWakeup = true, true, true
		what := ""
		if cur, ok := c.lookupRunning(id); ok {
			what = cur.What
		}
		c.endRunWithStatus(id, status, code, r.CreatedAt)
		ev := &Event{
			Kind:   EventTask,
			Task:   "cmd",
			TaskID: clip(id, maxID),
			Status: status,
			Code:   code,
			Text:   clip(clean(firstNonEmpty(what, firstNonEmpty(summary, id))), maxTitle),
		}
		c.appendEntry(&Entry{
			ID:    fmt.Sprintf("step-%d", r.StepIndex),
			Role:  RoleNote,
			Time:  clip(r.CreatedAt, 64),
			Parts: []Part{{Kind: KindEvent, Event: ev}},
		})
		return
	}

	// 6. Other system wakeups/notices: strip [Message] header when enveloped.
	if inner == "" {
		return
	}
	if hasEnv && sender != "" && body != "" && !isAgyBgStillRunning(body) {
		c.recordUnmatchedSender(sender)
	}
	msgText := inner
	if hasEnv && body != "" {
		msgText = body
	}
	line := firstLineOf(msgText)
	if line == "" || strings.HasPrefix(line, "Reminder:") {
		return
	}
	c.working, c.known, c.sawWakeup = true, true, true
	t, _ := cut(clean(line), maxNotice)
	c.appendEntry(&Entry{
		ID:    fmt.Sprintf("step-%d", r.StepIndex),
		Role:  RoleNote,
		Time:  clip(r.CreatedAt, 64),
		Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventNotice, Level: "notice", Text: t}}},
	})
}

func (c *Agy) checkpoint(r agyRow) {
	pre := r.InputTokens + r.CacheReadTokens
	// Do NOT overwrite c.meta.Context with pre-compaction tokens; clear
	// c.meta.Context so the post-compaction PLANNER_RESPONSE reports the live
	// context size and Prepend does not backfill stale pre-compaction counts.
	c.meta.Context = 0
	c.sawContext = true
	c.appendEntry(&Entry{
		ID:   fmt.Sprintf("step-%d-ev", r.StepIndex),
		Role: RoleNote,
		Time: clip(r.CreatedAt, 64),
		Parts: []Part{{Kind: KindEvent, Event: &Event{
			Kind:    EventCompact,
			Trigger: "auto",
			Pre:     pre,
		}}},
	})
	if txt := strings.TrimSpace(r.Content); txt != "" {
		t, truncated := cut(clean(txt), maxText)
		c.appendEntry(&Entry{
			ID:    fmt.Sprintf("step-%d", r.StepIndex),
			Role:  RoleSummary,
			Time:  clip(r.CreatedAt, 64),
			Parts: []Part{{Kind: KindText, Text: t, Truncated: truncated}},
		})
	}
}

func (c *Agy) errorMessage(r agyRow) {
	c.commitPendingTasks()
	c.pending = nil
	c.clearReconciled()
	c.sawRealTurn = true
	c.working, c.known = false, true
	msg := firstNonEmpty(strings.TrimSpace(r.Error), strings.TrimSpace(r.Content))
	if msg == "" {
		msg = "error"
	}
	var atUnix int64
	if ts, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil {
		atUnix = ts.Unix()
	}
	tr := agyClassifyTrouble(msg, "", "", "", 0, atUnix, 0)
	if tr == nil {
		return
	}
	c.appendEntry(&Entry{
		ID:    fmt.Sprintf("step-%d", r.StepIndex),
		Role:  RoleNote,
		Time:  clip(r.CreatedAt, 64),
		Parts: []Part{{Kind: KindTrouble, Trouble: tr}},
	})
}

func (c *Agy) setGoing(id, kind, what, cmd string, cmdCut bool, cwd, outPath, at string) {
	if id == "" || c.isRanOut(id) {
		c.clearRanOut(id)
		return
	}
	if _, there := c.running[id]; there || len(c.running) >= maxRunning {
		return
	}
	if c.running == nil {
		c.running = map[string]Running{}
	}
	keptCmd, cutCmd := cut(clean(cmd), maxDetail)
	c.running[id] = Running{
		ID:     clip(id, maxID),
		What:   clip(clean(firstLineOf(what)), maxTitle),
		Kind:   kind,
		Time:   clip(at, 64),
		Cmd:    keptCmd,
		CmdCut: cmdCut || cutCmd,
		Cwd:    clip(clean(cwd), maxImagePath),
		Out:    clip(outPath, maxImagePath),
	}
	c.runOrder = append(c.runOrder, id)
}

func (c *Agy) isRanOut(id string) bool {
	if c.ranOut[id] {
		return true
	}
	if i := strings.LastIndexByte(id, '/'); i >= 0 && i+1 < len(id) {
		if c.ranOut[id[i+1:]] {
			return true
		}
	}
	return false
}

func (c *Agy) clearRanOut(id string) {
	delete(c.ranOut, id)
	if i := strings.LastIndexByte(id, '/'); i >= 0 && i+1 < len(id) {
		delete(c.ranOut, id[i+1:])
	}
}

func (c *Agy) resolveRunningID(id string) (string, Running, bool) {
	if id == "" {
		return "", Running{}, false
	}
	if r, ok := c.running[id]; ok {
		return id, r, true
	}
	if !strings.Contains(id, "/") {
		suf := "/" + id
		for _, k := range c.runOrder {
			if strings.HasSuffix(k, suf) {
				if r, ok := c.running[k]; ok {
					return k, r, true
				}
			}
		}
	}
	return "", Running{}, false
}

func (c *Agy) lookupRunning(id string) (Running, bool) {
	_, r, ok := c.resolveRunningID(id)
	return r, ok
}

func (c *Agy) hasRunningTask(id string) bool {
	_, r, ok := c.resolveRunningID(id)
	return ok && r.Kind == "cmd"
}

func agyParseRFC3339Unix(ts string) int64 {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return 0
	}
	if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil && parsed.Unix() > 0 {
		return parsed.Unix()
	}
	return 0
}

func agyTimerPastDeadline(s agyScheduled, refUnix int64, graceSec int64) bool {
	if s.isCron || s.durationSec <= 0 || s.startedUnix <= 0 || refUnix <= 0 {
		return false
	}
	return refUnix >= s.startedUnix+int64(s.durationSec)+graceSec
}

var agyDurTokenRe = regexp.MustCompile(`(?i)(\d+)\s*(h(?:ours?|rs?)?|m(?:in(?:ute)?s?)?|s(?:ec(?:ond)?s?)?)`)

func agyParseScheduleDesc(desc string) (isSchedule bool, isCron bool, durationSec int) {
	s := strings.TrimSpace(desc)
	if s == "" {
		return false, false, 0
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "cron:") {
		return true, true, 0
	}
	if strings.HasPrefix(low, "timer:") {
		rest := strings.TrimSpace(s[len("timer:"):])
		if ci := strings.IndexByte(rest, ','); ci >= 0 {
			rest = rest[:ci]
		}
		if pi := strings.Index(strings.ToLower(rest), "prompt:"); pi >= 0 {
			rest = rest[:pi]
		}
		total := 0
		for _, m := range agyDurTokenRe.FindAllStringSubmatch(rest, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil || n <= 0 {
				continue
			}
			switch strings.ToLower(m[2][:1]) {
			case "h":
				total += n * 3600
			case "m":
				total += n * 60
			case "s":
				total += n
			}
		}
		if total > 0 {
			return true, false, total
		}
		return false, false, 0
	}
	return false, false, 0
}

func (c *Agy) expireOverdueTimers(refUnix int64, graceSec int64) {
	if refUnix <= 0 || len(c.scheduled) == 0 {
		return
	}
	var toEnd []string
	for id, s := range c.scheduled {
		if agyTimerPastDeadline(s, refUnix, graceSec) {
			toEnd = append(toEnd, id)
		}
	}
	for _, id := range toEnd {
		c.endTimer(id)
	}
}

func (c *Agy) recordScheduled(s agyScheduled) {
	if s.id == "" {
		return
	}
	if c.scheduled == nil {
		c.scheduled = map[string]agyScheduled{}
	}
	c.scheduled[s.id] = s
}

func (c *Agy) resolveScheduledID(id string) (string, agyScheduled, bool) {
	if id == "" || len(c.scheduled) == 0 {
		return "", agyScheduled{}, false
	}
	if s, ok := c.scheduled[id]; ok {
		return id, s, true
	}
	for k, s := range c.scheduled {
		if agySenderMatches(id, k) {
			return k, s, true
		}
	}
	return "", agyScheduled{}, false
}

func (c *Agy) isScheduledID(id string) bool {
	_, _, ok := c.resolveScheduledID(id)
	return ok
}

func (c *Agy) lookupScheduled(id string) (agyScheduled, bool) {
	_, s, ok := c.resolveScheduledID(id)
	return s, ok
}

func (c *Agy) markEndedSched(id string) {
	if id == "" {
		return
	}
	if c.endedSched == nil {
		c.endedSched = map[string]bool{}
	}
	c.endedSched[id] = true
}

func (c *Agy) isEndedSched(id string) bool {
	if id == "" || len(c.endedSched) == 0 {
		return false
	}
	if c.endedSched[id] {
		return true
	}
	for eid := range c.endedSched {
		if agySenderMatches(id, eid) {
			return true
		}
	}
	return false
}

func (c *Agy) endTimer(id string) {
	if id == "" {
		return
	}
	if fullID, _, ok := c.resolveScheduledID(id); ok {
		delete(c.scheduled, fullID)
		c.markEndedSched(fullID)
		c.endRun(fullID)
		return
	}
	c.markEndedSched(id)
	c.endRun(id)
}

func (c *Agy) cancelTimersOnAny(excludeSender string) {
	c.sawAnyTrigger = true
	if len(c.scheduled) == 0 {
		return
	}
	var toEnd []string
	for id, s := range c.scheduled {
		if s.isCron || !strings.EqualFold(s.timerCond, "any") {
			continue
		}
		if excludeSender != "" && agySenderMatches(id, excludeSender) {
			continue
		}
		toEnd = append(toEnd, id)
	}
	for _, id := range toEnd {
		delete(c.scheduled, id)
		c.markEndedSched(id)
		c.endRun(id)
	}
}

func (c *Agy) cancelTimersForSender(sender string) {
	if sender == "" {
		return
	}
	if c.seenSenders == nil {
		c.seenSenders = map[string]bool{}
	}
	c.seenSenders[strings.ToLower(sender)] = true
	if len(c.scheduled) == 0 {
		return
	}
	var toEnd []string
	for id, s := range c.scheduled {
		if s.isCron {
			continue
		}
		cond := strings.TrimSpace(s.timerCond)
		if cond == "" || strings.EqualFold(cond, "never") || strings.EqualFold(cond, "any") {
			continue
		}
		if agySenderMatches(cond, sender) {
			toEnd = append(toEnd, id)
		}
	}
	for _, id := range toEnd {
		delete(c.scheduled, id)
		c.markEndedSched(id)
		c.endRun(id)
	}
}

func agySenderMatches(a, b string) bool {
	la, lb := strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if la == "" || lb == "" {
		return false
	}
	if la == lb {
		return true
	}
	if !strings.Contains(la, "/") && strings.HasSuffix(lb, "/"+la) {
		return true
	}
	if !strings.Contains(lb, "/") && strings.HasSuffix(la, "/"+lb) {
		return true
	}
	return false
}

func (c *Agy) commitPendingTasks() {
	if c.hasTasks {
		c.confirmedTasks = append([]Task(nil), c.tasks...)
		c.hasConfirmedTasks = true
	}
}

func (c *Agy) hasPendingTaskUpdate() bool {
	for _, p := range c.pending {
		if p.updatedTasks {
			return true
		}
	}
	return false
}

func (c *Agy) recordDaemon(id string) {
	if id == "" {
		return
	}
	if c.daemonIDs == nil {
		c.daemonIDs = map[string]bool{}
	}
	c.daemonIDs[id] = true
}

func (c *Agy) isDaemonID(id string) bool {
	if id == "" || len(c.daemonIDs) == 0 {
		return false
	}
	if c.daemonIDs[id] {
		return true
	}
	for did := range c.daemonIDs {
		if agySenderMatches(id, did) {
			return true
		}
	}
	return false
}

func (c *Agy) recordCmdStart(id string, step int, at string) {
	if id == "" {
		return
	}
	ev := agySubEvent{step: step, at: clip(at, 64), set: true}
	if c.cmdStart == nil {
		c.cmdStart = map[string]agySubEvent{}
	}
	if prev, ok := c.cmdStart[id]; !ok || agyEventAfter(ev, prev) {
		c.cmdStart[id] = ev
	}
}

func (c *Agy) markCmdsStopped(ev agySubEvent, status string) {
	ev.at = clip(ev.at, 64)
	if !c.cmdsStoppedAt.set || agyEventAfter(ev, c.cmdsStoppedAt) {
		c.cmdsStoppedAt = ev
		if status != "" {
			c.cmdsStoppedStat = status
		}
	}
}

func isAgyBgStillRunning(body string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(body)), "background command is still running after ")
}

func (c *Agy) recordUnmatchedSender(sender string) {
	key := strings.ToLower(strings.TrimSpace(sender))
	if key == "" {
		return
	}
	if c.unmatchedSenderCount == nil {
		c.unmatchedSenderCount = map[string]int{}
	}
	c.unmatchedSenderCount[key]++
}

func (c *Agy) consumeUnmatchedSenderCount(id string) int {
	if id == "" || len(c.unmatchedSenderCount) == 0 {
		return 0
	}
	total := 0
	for k, n := range c.unmatchedSenderCount {
		if agySenderMatches(id, k) {
			total += n
			delete(c.unmatchedSenderCount, k)
		}
	}
	return total
}

func (c *Agy) removeRunningOnly(id string) {
	if fullID, _, ok := c.resolveRunningID(id); ok {
		delete(c.running, fullID)
		for i, x := range c.runOrder {
			if x == fullID {
				c.runOrder = append(c.runOrder[:i:i], c.runOrder[i+1:]...)
				break
			}
		}
	}
}

func (c *Agy) recordCronIter(id string, iter int) {
	if id == "" || iter <= 0 {
		return
	}
	if c.cronMaxIterSeen == nil {
		c.cronMaxIterSeen = map[string]int{}
	}
	if iter > c.cronMaxIterSeen[id] {
		c.cronMaxIterSeen[id] = iter
	}
}

func (c *Agy) maxCronIterFor(id string) int {
	if id == "" || len(c.cronMaxIterSeen) == 0 {
		return 0
	}
	best := c.cronMaxIterSeen[id]
	for k, v := range c.cronMaxIterSeen {
		if v > best && agySenderMatches(id, k) {
			best = v
		}
	}
	return best
}

// agyMergeEndedCmd merges an incoming EndedCmd (inc) into an existing entry
// (cur), allowing an authoritative transcript status/exit-code to overwrite a
// speculative host-reaped "done" status recorded by EndedOnHost.
func agyMergeEndedCmd(cur, inc EndedCmd) EndedCmd {
	if cur.hostReaped && !inc.hostReaped {
		if inc.Status != "" {
			cur.Status = inc.Status
			cur.hostReaped = false
		}
		if inc.Code != nil {
			cur.Code = cloneIntPtr(inc.Code)
			cur.hostReaped = false
		}
		if inc.EndedAt != "" {
			cur.EndedAt = inc.EndedAt
		}
	} else if !cur.hostReaped && !inc.hostReaped {
		if cur.Status == "done" && cur.Code == nil && inc.Code != nil && *inc.Code != 0 {
			cur.Code = cloneIntPtr(inc.Code)
			if inc.Status != "" {
				cur.Status = inc.Status
			} else {
				cur.Status = "failed"
			}
		} else if cur.Status == "done" && cur.Code == nil && (inc.Status == "failed" || inc.Status == "stopped") {
			cur.Status = inc.Status
			if inc.Code != nil {
				cur.Code = cloneIntPtr(inc.Code)
			}
		}
		if cur.EndedAt == "" && inc.EndedAt != "" {
			cur.EndedAt = inc.EndedAt
		}
	}
	merged := mergeEndedCmd(cur, inc)
	merged.hostReaped = cur.hostReaped && (inc.hostReaped || (inc.Status == "" && inc.Code == nil))
	return merged
}

func (c *Agy) findEndedCmdID(id string) (string, bool) {
	if id == "" || len(c.endedCmds) == 0 {
		return "", false
	}
	if _, ok := c.endedCmds[id]; ok {
		return id, true
	}
	for _, existingID := range c.endedOrder {
		if agySenderMatches(id, existingID) {
			if _, ok := c.endedCmds[existingID]; ok {
				return existingID, true
			}
		}
	}
	return "", false
}

func (c *Agy) recordEndedStub(ec EndedCmd) {
	if ec.ID == "" {
		return
	}
	if c.endedStubs == nil {
		c.endedStubs = map[string]EndedCmd{}
	}
	if cur, ok := c.endedStubs[ec.ID]; ok {
		c.endedStubs[ec.ID] = agyMergeEndedCmd(cur, ec)
		return
	}
	for k, cur := range c.endedStubs {
		if agySenderMatches(ec.ID, k) {
			if strings.Contains(ec.ID, "/") && !strings.Contains(k, "/") {
				delete(c.endedStubs, k)
				cur.ID = ec.ID
				c.endedStubs[ec.ID] = agyMergeEndedCmd(ec, cur)
			} else {
				c.endedStubs[k] = agyMergeEndedCmd(cur, ec)
			}
			return
		}
	}
	for len(c.endedStubs) >= maxRunning {
		for k := range c.endedStubs {
			delete(c.endedStubs, k)
			break
		}
	}
	c.endedStubs[ec.ID] = ec
}

func (c *Agy) popEndedStub(id string) (EndedCmd, bool) {
	if id == "" || len(c.endedStubs) == 0 {
		return EndedCmd{}, false
	}
	if ec, ok := c.endedStubs[id]; ok {
		delete(c.endedStubs, id)
		return ec, true
	}
	for k, ec := range c.endedStubs {
		if agySenderMatches(id, k) {
			delete(c.endedStubs, k)
			return ec, true
		}
	}
	return EndedCmd{}, false
}

func (c *Agy) trimEndedCmds() {
	for len(c.endedOrder) > maxRunning {
		drop := c.endedOrder[0]
		c.endedOrder = c.endedOrder[1:]
		delete(c.endedCmds, drop)
	}
}

func (c *Agy) recordEndedCmd(ec EndedCmd) {
	if ec.ID == "" {
		return
	}
	if c.endedCmds == nil {
		c.endedCmds = map[string]EndedCmd{}
	}
	if cur, exists := c.endedCmds[ec.ID]; exists {
		c.endedCmds[ec.ID] = agyMergeEndedCmd(cur, ec)
		return
	}
	// Deduplicate short task IDs (e.g. "task-3") against an already-recorded
	// full ID ("<conv>/task-3"), and promote a prior short stub if full ID arrives.
	if !strings.Contains(ec.ID, "/") {
		suf := "/" + ec.ID
		for _, existingID := range c.endedOrder {
			if strings.HasSuffix(existingID, suf) {
				if cur, ok := c.endedCmds[existingID]; ok {
					c.endedCmds[existingID] = agyMergeEndedCmd(cur, ec)
					return
				}
			}
		}
	} else if i := strings.LastIndexByte(ec.ID, '/'); i >= 0 && i+1 < len(ec.ID) {
		short := ec.ID[i+1:]
		if cur, ok := c.endedCmds[short]; ok {
			delete(c.endedCmds, short)
			cur.ID = ec.ID
			if cur.What == short {
				cur.What = ""
			}
			c.endedCmds[ec.ID] = agyMergeEndedCmd(ec, cur)
			for idx, eid := range c.endedOrder {
				if eid == short {
					c.endedOrder[idx] = ec.ID
					break
				}
			}
			return
		}
	}
	c.endedCmds[ec.ID] = ec
	c.endedOrder = append(c.endedOrder, ec.ID)
	c.trimEndedCmds()
}

func (c *Agy) endAllCmdRuns(status, endedAt string) {
	var ids []string
	for _, id := range c.runOrder {
		if r, ok := c.running[id]; ok && r.Kind == "cmd" {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		c.endRunWithStatus(id, status, nil, endedAt)
	}
}

func (c *Agy) endRunWithStatus(id, status string, code *int, endedAt string) {
	if id == "" {
		return
	}
	if c.isDaemonID(id) {
		c.endRun(id)
		return
	}
	isTimer := c.isScheduledID(id)
	if fullID, r, ok := c.resolveRunningID(id); ok {
		if c.isScheduledID(fullID) {
			isTimer = true
			delete(c.scheduled, fullID)
			c.markEndedSched(fullID)
		}
		c.endRun(fullID)
		if r.Kind == "cmd" && !isTimer {
			c.recordEndedCmd(EndedCmd{
				ID:      r.ID,
				What:    r.What,
				Time:    r.Time,
				EndedAt: clip(endedAt, 64),
				Status:  status,
				Code:    cloneIntPtr(code),
				Cmd:     r.Cmd,
				CmdCut:  r.CmdCut,
				Cwd:     r.Cwd,
				Out:     r.Out,
			})
		}
		return
	}
	if fullSched, _, ok := c.resolveScheduledID(id); ok {
		delete(c.scheduled, fullSched)
		c.markEndedSched(fullSched)
		c.endRun(fullSched)
		return
	}
	c.endRun(id)
	if isTimer || isAgyUUID(strings.ToLower(id)) {
		return
	}
	// If this command was already recorded in endedCmds (for example,
	// speculatively reaped by EndedOnHost before the transcript's completion
	// row arrived), upgrade it with the authoritative status/exit code.
	if existingID, ok := c.findEndedCmdID(id); ok {
		c.endedCmds[existingID] = agyMergeEndedCmd(c.endedCmds[existingID], EndedCmd{
			ID:      existingID,
			EndedAt: clip(endedAt, 64),
			Status:  status,
			Code:    cloneIntPtr(code),
		})
		return
	}
	// Unknown task ID (start not seen in this chunk): stash internally as a
	// stub for cross-chunk Prepend enrichment rather than emitting an empty
	// synthetic EndedCmd row.
	c.recordEndedStub(EndedCmd{
		ID:      clip(id, maxID),
		EndedAt: clip(endedAt, 64),
		Status:  status,
		Code:    cloneIntPtr(code),
	})
}

func (c *Agy) endRun(id string) {
	if id == "" {
		return
	}
	if fullID, _, ok := c.resolveRunningID(id); ok {
		delete(c.running, fullID)
		delete(c.scheduled, fullID)
		for i, x := range c.runOrder {
			if x == fullID {
				c.runOrder = append(c.runOrder[:i:i], c.runOrder[i+1:]...)
				break
			}
		}
		return
	}
	if c.ranOut == nil {
		c.ranOut = map[string]bool{}
	}
	for len(c.ranOut) >= maxRunning && !c.ranOut[id] {
		for k := range c.ranOut {
			delete(c.ranOut, k)
			break
		}
	}
	c.ranOut[id] = true
}

func (c *Agy) recordSubagent(id, role string) {
	if !isAgyUUID(id) {
		return
	}
	if c.knownSub == nil {
		c.knownSub = map[string]bool{}
	}
	if !c.knownSub[id] {
		c.knownSub[id] = true
		c.subOrder = append(c.subOrder, id)
	}
	if r := clip(clean(firstLineOf(role)), maxTitle); r != "" {
		if c.subRoles == nil {
			c.subRoles = map[string]string{}
		}
		c.subRoles[id] = r
	}
}

func (c *Agy) recordPendingSend(id string, s agySubStart) {
	if !isAgyUUID(id) {
		return
	}
	if c.subSent == nil {
		c.subSent = map[string]agySubStart{}
	}
	if prev, ok := c.subSent[id]; !ok || agyEventAfter(s.ev, prev.ev) {
		c.subSent[id] = s
	}
}

func (c *Agy) startSubagent(id, what, detail string, detailCut bool, at string, step int) {
	if !isAgyUUID(id) {
		return
	}
	delete(c.ranOut, id)
	ev := agySubEvent{step: step, at: clip(at, 64), set: true}
	if c.subStart == nil {
		c.subStart = map[string]agySubEvent{}
	}
	if prev, ok := c.subStart[id]; !ok || agyEventAfter(ev, prev) {
		c.subStart[id] = ev
	}
	if cur, there := c.running[id]; there {
		keptCmd, cutCmd := cut(clean(detail), maxDetail)
		cur.What = clip(clean(firstLineOf(firstNonEmpty(what, cur.What))), maxTitle)
		cur.Kind = "agent"
		cur.Time = clip(at, 64)
		cur.Cmd = keptCmd
		cur.CmdCut = detailCut || cutCmd
		c.running[id] = cur
		return
	}
	c.setGoing(id, "agent", what, detail, detailCut, "", "", at)
}

// ReconcileSubagentEnded clears a native subagent from Running() when a host
// scan positively confirms the child transcript is terminated, errored, or
// stale at endedUnix (host unix seconds). A small launch grace window (5s)
// protects freshly dispatched or send_message-reactivated subagents from being
// reaped before their child transcript is created/updated, and a subsequent
// send_message at a higher step/timestamp still re-activates the subagent.
func (c *Agy) ReconcileSubagentEnded(subID string, endedUnix int64) bool {
	subID = strings.ToLower(strings.TrimSpace(subID))
	if !isAgyUUID(subID) || endedUnix <= 0 {
		return false
	}
	r, ok := c.running[subID]
	if !ok || r.Kind != "agent" {
		return false
	}
	startAt := c.subStart[subID].at
	if startAt == "" {
		startAt = r.Time
	}
	if startAt != "" {
		if ts, err := time.Parse(time.RFC3339Nano, startAt); err == nil {
			if endedUnix < ts.Unix()+5 {
				return false
			}
		}
	}
	endTS := time.Unix(endedUnix, 0).UTC().Format(time.RFC3339)
	c.endSubagent(subID, agySubEvent{
		step: c.subStart[subID].step,
		at:   endTS,
		set:  true,
	})
	return true
}

func (c *Agy) endSubagent(id string, ev agySubEvent) {
	if !isAgyUUID(id) {
		return
	}
	ev.at = clip(ev.at, 64)
	if c.subEnd == nil {
		c.subEnd = map[string]agySubEvent{}
	}
	if prev, ok := c.subEnd[id]; !ok || agyEventAfter(ev, prev) {
		c.subEnd[id] = ev
	}
	if sent, ok := c.subSent[id]; ok && !agyEventAfter(sent.ev, ev) {
		delete(c.subSent, id)
	}
	c.endRun(id)
}

func (c *Agy) killAllSubagents(ev agySubEvent) {
	ev.at = clip(ev.at, 64)
	if !c.killAllAt.set || agyEventAfter(ev, c.killAllAt) {
		c.killAllAt = ev
	}
	for id, sent := range c.subSent {
		if !agyEventAfter(sent.ev, ev) {
			delete(c.subSent, id)
		}
	}
	var ids []string
	for _, id := range c.runOrder {
		if r, ok := c.running[id]; ok && r.Kind == "agent" {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		c.endSubagent(id, ev)
	}
}

func agyEventAfter(a, b agySubEvent) bool {
	if !a.set {
		return false
	}
	if !b.set {
		return true
	}
	if a.step != b.step && (a.step > 0 || b.step > 0) {
		return a.step > b.step
	}
	ta, erra := time.Parse(time.RFC3339Nano, a.at)
	tb, errb := time.Parse(time.RFC3339Nano, b.at)
	if erra == nil && errb == nil && !ta.Equal(tb) {
		return ta.After(tb)
	}
	return a.at > b.at
}

func agyMaxEvent(a, b agySubEvent) agySubEvent {
	if agyEventAfter(a, b) {
		return a
	}
	if b.set {
		return b
	}
	return a
}

// Prepend puts o, a part of the log read on its own from before what c read,
// before c's entries. Leading orphan GENERIC rows in c pair with trailing
// pending tool calls in o.
func (c *Agy) Prepend(other Parser) {
	o, ok := other.(*Agy)
	if !ok {
		return
	}
	// Pair c's leading orphan GENERIC rows with o's trailing pending tool calls.
	cHadTurnOrWakeup := c.sawRealTurn || c.sawWakeup
	pairedAny := false
	for len(c.orphans) > 0 && len(o.pending) > 0 {
		r := c.orphans[0]
		c.orphans = c.orphans[1:]
		body := agyStripTimestamps(r.Content)
		p, rest := agyPopPending(o.pending, r, body)
		o.pending = rest
		o.applyGeneric(p, r)
		pairedAny = true
	}
	// If c has not started a newer real turn yet (even if an interleaved
	// <SYSTEM_MESSAGE> wakeup arrived between parallel GENERIC results), carry
	// o's remaining unmatched pending tool calls forward so subsequent
	// incremental GENERIC rows pair with them cleanly.
	if !c.sawRealTurn && len(o.pending) > 0 {
		c.pending = append(append([]agyPending(nil), o.pending...), c.pending...)
		if len(c.pending) > maxAgyPending {
			c.pending = c.pending[:maxAgyPending]
		}
	}
	// When c's only state came from orphan GENERIC row(s) that now paired with
	// o's trailing tool call (e.g. swarm_wait DONE setting o.working = false),
	// reflect o.working instead of staying stuck busy.
	if pairedAny && !cHadTurnOrWakeup && o.known && len(c.orphans) == 0 {
		c.working, c.known = o.working, true
	}
	c.sawRealTurn = c.sawRealTurn || o.sawRealTurn
	c.sawWakeup = c.sawWakeup || o.sawWakeup
	// Keep o's own leading orphans for an even older chunk.
	if len(o.orphans) > 0 {
		c.orphans = append(append([]agyRow(nil), o.orphans...), c.orphans...)
		if len(c.orphans) > maxAgyOrphans {
			c.orphans = c.orphans[:maxAgyOrphans]
		}
	}

	// Merge known native subagents and role titles (older order first; newer
	// non-empty role overrides older).
	if len(o.knownSub) > 0 {
		if c.knownSub == nil {
			c.knownSub = map[string]bool{}
		}
		var mergedOrder []string
		seenSub := map[string]bool{}
		for _, id := range o.subOrder {
			if !seenSub[id] {
				seenSub[id] = true
				mergedOrder = append(mergedOrder, id)
			}
			c.knownSub[id] = true
		}
		for _, id := range c.subOrder {
			if !seenSub[id] {
				seenSub[id] = true
				mergedOrder = append(mergedOrder, id)
			}
		}
		c.subOrder = mergedOrder
	}
	if len(o.subRoles) > 0 {
		if c.subRoles == nil {
			c.subRoles = map[string]string{}
		}
		for id, role := range o.subRoles {
			if c.subRoles[id] == "" && role != "" {
				c.subRoles[id] = role
			}
		}
		// Backfill EventTask completion notices and SendMessage/TaskStop tool
		// titles in c that fell back to raw UUID.
		var backfilled []*Entry
		for _, e := range c.entries {
			changed := false
			for i := range e.Parts {
				if ev := e.Parts[i].Event; ev != nil && ev.Kind == EventTask && ev.Task == "agent" {
					if role := c.subRoles[ev.Text]; role != "" {
						ev.Text = clip(clean(role), maxTitle)
						changed = true
					}
				}
				if tl := e.Parts[i].Tool; tl != nil && tl.Name == "SendMessage" && isAgyUUID(strings.ToLower(tl.Title)) {
					if role := c.subRoles[strings.ToLower(tl.Title)]; role != "" {
						tl.Title = clip(clean(role), maxTitle)
						changed = true
					}
				}
			}
			if changed {
				backfilled = append(backfilled, e)
			}
		}
		if len(backfilled) > 0 {
			c.rev++
			for _, e := range backfilled {
				e.Rev = c.rev
			}
		}
	}

	// Reconcile native subagent lifecycle across chunk boundaries using
	// step_index / timestamp ordering so a newer send_message reactivation is
	// never dropped and an already-completed/killed subagent is never resurrected.
	c.killAllAt = agyMaxEvent(c.killAllAt, o.killAllAt)
	if len(o.subSent) > 0 {
		if c.subSent == nil {
			c.subSent = map[string]agySubStart{}
		}
		for id, s := range o.subSent {
			if prev, exists := c.subSent[id]; !exists || agyEventAfter(s.ev, prev.ev) {
				c.subSent[id] = s
			}
		}
	}
	promotedRuns := map[string]Running{}
	for id, s := range c.subSent {
		if !c.knownSub[id] {
			continue
		}
		delete(c.subSent, id)
		if c.subStart == nil {
			c.subStart = map[string]agySubEvent{}
		}
		if prev, exists := c.subStart[id]; !exists || agyEventAfter(s.ev, prev) {
			c.subStart[id] = s.ev
			keptCmd, cutCmd := cut(clean(s.detail), maxDetail)
			promotedRuns[id] = Running{
				ID:     clip(id, maxID),
				What:   clip(clean(firstLineOf(firstNonEmpty(c.subRoles[id], id))), maxTitle),
				Kind:   "agent",
				Time:   clip(s.ev.at, 64),
				Cmd:    keptCmd,
				CmdCut: s.detailCut || cutCmd,
			}
		}
	}
	for id, ev := range o.subStart {
		if c.subStart == nil {
			c.subStart = map[string]agySubEvent{}
		}
		if prev, exists := c.subStart[id]; !exists || agyEventAfter(ev, prev) {
			c.subStart[id] = ev
		}
	}
	for id, ev := range o.subEnd {
		if c.subEnd == nil {
			c.subEnd = map[string]agySubEvent{}
		}
		if prev, exists := c.subEnd[id]; !exists || agyEventAfter(ev, prev) {
			c.subEnd[id] = ev
		}
	}

	// Merge latest observed transcript timestamp so overdue timers across
	// chunks expire deterministically.
	if o.latestUnix > c.latestUnix {
		c.latestUnix = o.latestUnix
	}

	// Merge daemon task IDs from o so late daemon notifications in c never
	// appear in EndedCmds(), and orphan-registered daemon schedules in c are
	// removed from c.running without deleting live isDaemon cron schedules.
	if len(o.daemonIDs) > 0 {
		if c.daemonIDs == nil {
			c.daemonIDs = map[string]bool{}
		}
		for id := range o.daemonIDs {
			c.daemonIDs[id] = true
			c.popEndedStub(id)
			if existingID, ok := c.findEndedCmdID(id); ok {
				delete(c.endedCmds, existingID)
			}
			c.removeRunningOnly(id)
		}
	}

	// Snapshot c's own command-stop watermark before merging o's so older
	// commands/timers from o that started at or before a global stop or empty
	// manage_task(list) in c are never resurrected.
	cStopped := c.cmdsStoppedAt
	cStoppedStat := c.cmdsStoppedStat
	cmdStartInO := func(id string, fallbackTime string) agySubEvent {
		if ev, ok := o.cmdStart[id]; ok && ev.set {
			return ev
		}
		if fallbackTime != "" {
			return agySubEvent{at: fallbackTime, set: true}
		}
		return agySubEvent{}
	}

	// Merge scheduled timers/crons from o, cancelling any older timer whose
	// firing message or condition was observed in c, any one-shot timer past
	// deadline relative to c.latestUnix, any cron that reached MaxIterations
	// across o+c, or any timer stopped by cStopped. Live isDaemon cron schedules
	// are kept in c.scheduled (never put into c.running) so future wakeups still
	// classify as EventScheduled.
	if len(o.scheduled) > 0 {
		if c.scheduled == nil {
			c.scheduled = map[string]agyScheduled{}
		}
		for id, s := range o.scheduled {
			cur, exists := c.scheduled[id]
			if exists && !cur.fromOrphan {
				continue
			}
			unmatchedInC := c.consumeUnmatchedSenderCount(id)
			if !exists && (c.isRanOut(id) || c.isEndedSched(id)) {
				if c.ranOut == nil {
					c.ranOut = map[string]bool{}
				}
				c.ranOut[id] = true
				continue
			}
			isDaemonSched := s.isDaemon || c.isDaemonID(id)
			cancelled := false
			if !cancelled && cStopped.set {
				var fb string
				if r, ok := o.running[id]; ok {
					fb = r.Time
				}
				startEv := cmdStartInO(id, fb)
				if !startEv.set || !agyEventAfter(startEv, cStopped) {
					cancelled = true
				}
			}
			if s.isCron {
				cKnown := c.maxCronIterFor(id)
				oIter := o.maxCronIterFor(id)
				totalIter := max(cKnown, oIter) + unmatchedInC
				if totalIter > 0 {
					c.recordCronIter(id, totalIter)
				}
				if !cancelled && s.maxIterations > 0 && totalIter >= s.maxIterations {
					cancelled = true
				}
			} else if !cancelled {
				if unmatchedInC > 0 {
					cancelled = true
				}
				if !cancelled && agyTimerPastDeadline(s, c.latestUnix, 90) {
					cancelled = true
				}
				if !cancelled {
					cond := strings.TrimSpace(s.timerCond)
					if strings.EqualFold(cond, "any") && c.sawAnyTrigger {
						cancelled = true
					} else if cond != "" && !strings.EqualFold(cond, "never") && !strings.EqualFold(cond, "any") {
						for seen := range c.seenSenders {
							if agySenderMatches(cond, seen) {
								cancelled = true
								break
							}
						}
					}
				}
			}
			if cancelled {
				if exists {
					delete(c.scheduled, id)
					c.endRun(id)
				}
				c.markEndedSched(id)
				if c.ranOut == nil {
					c.ranOut = map[string]bool{}
				}
				c.ranOut[id] = true
				continue
			}
			if isDaemonSched {
				s.isDaemon = true
				c.removeRunningOnly(id)
			}
			// Idempotently install or upgrade orphan-derived metadata without
			// duplicating runOrder (o.running merge skips already-running IDs).
			c.scheduled[id] = s
			if exists && !isDaemonSched {
				if r, ok := c.running[id]; ok {
					if s.what != "" && (r.What == "" || cur.fromOrphan) {
						r.What = clip(clean(firstLineOf(s.what)), maxTitle)
					}
					if or, okO := o.running[id]; okO && r.Cmd == "" && or.Cmd != "" {
						r.Cmd = or.Cmd
						r.CmdCut = or.CmdCut
					}
					c.running[id] = r
				}
			}
		}
	}
	if len(o.unmatchedSenderCount) > 0 {
		if c.unmatchedSenderCount == nil {
			c.unmatchedSenderCount = map[string]int{}
		}
		for k, n := range o.unmatchedSenderCount {
			if n > 0 {
				c.unmatchedSenderCount[k] += n
			}
		}
	}
	if len(o.endedSched) > 0 {
		for id := range o.endedSched {
			c.markEndedSched(id)
		}
	}
	c.expireOverdueTimers(c.latestUnix, 90)

	// Merge background commands ("cmd") using the existing ranOut / running rule,
	// skipping native subagent UUIDs handled by the ordered lifecycle merge below.
	isManagedSub := func(id string) bool {
		if !isAgyUUID(id) {
			return false
		}
		if c.knownSub[id] || c.subStart[id].set || c.subEnd[id].set || o.subStart[id].set || o.subEnd[id].set {
			return true
		}
		if r, ok := c.running[id]; ok && r.Kind == "agent" {
			return true
		}
		if r, ok := o.running[id]; ok && r.Kind == "agent" {
			return true
		}
		return false
	}
	for id := range o.ranOut {
		if isManagedSub(id) {
			continue
		}
		if _, there := o.running[id]; !there {
			c.endRun(id)
		}
	}
	var before []string
	for _, id := range o.runOrder {
		r, there := o.running[id]
		if !there || isManagedSub(id) {
			continue
		}
		_, isTimer := o.scheduled[id]
		if !isTimer {
			isTimer = c.isScheduledID(id)
		}
		isDaemon := c.isDaemonID(id)
		if c.isRanOut(id) {
			if isTimer || isDaemon {
				// Timers/daemons ended in c must not remain as EndedCmds.
				c.popEndedStub(id)
				if existingID, ok := c.findEndedCmdID(id); ok {
					delete(c.endedCmds, existingID)
				}
			} else {
				// Enrich ended stub or existing EndedCmd in c with full start
				// metadata from o.running.
				earlier := EndedCmd{
					ID:     r.ID,
					What:   r.What,
					Time:   r.Time,
					Cmd:    r.Cmd,
					CmdCut: r.CmdCut,
					Cwd:    r.Cwd,
					Out:    r.Out,
				}
				if stub, hasStub := c.popEndedStub(id); hasStub {
					stub.ID = r.ID
					c.recordEndedCmd(agyMergeEndedCmd(stub, earlier))
				} else if existingID, ok := c.findEndedCmdID(id); ok {
					cur := c.endedCmds[existingID]
					if existingID != id {
						delete(c.endedCmds, existingID)
						cur.ID = r.ID
						if cur.What == existingID {
							cur.What = ""
						}
						c.endedCmds[id] = agyMergeEndedCmd(cur, earlier)
						for idx, eid := range c.endedOrder {
							if eid == existingID {
								c.endedOrder[idx] = id
								break
							}
						}
					} else {
						c.endedCmds[id] = agyMergeEndedCmd(cur, earlier)
					}
				}
			}
			c.clearRanOut(id)
			continue
		}
		if cStopped.set {
			startEv := cmdStartInO(id, r.Time)
			if !startEv.set || !agyEventAfter(startEv, cStopped) {
				if !isTimer && !isDaemon && r.Kind == "cmd" {
					c.recordEndedCmd(EndedCmd{
						ID:      r.ID,
						What:    r.What,
						Time:    r.Time,
						EndedAt: clip(cStopped.at, 64),
						Status:  firstNonEmpty(cStoppedStat, "stopped"),
						Cmd:     r.Cmd,
						CmdCut:  r.CmdCut,
						Cwd:     r.Cwd,
						Out:     r.Out,
					})
				}
				continue
			}
		}
		if isDaemon {
			continue
		}
		if _, already := c.running[id]; already || len(c.running) >= maxRunning {
			continue
		}
		if c.running == nil {
			c.running = map[string]Running{}
		}
		c.running[id] = r
		before = append(before, id)
	}

	// Merge ended background commands (older before newer, deduplicated).
	if len(o.endedOrder) > 0 {
		var earlier []string
		for _, id := range o.endedOrder {
			ec, ok := o.endedCmds[id]
			if !ok {
				continue
			}
			if c.isDaemonID(id) || c.isScheduledID(id) {
				continue
			}
			if _, live := c.running[id]; live {
				continue
			}
			if stub, hasStub := c.popEndedStub(id); hasStub {
				ec = agyMergeEndedCmd(ec, stub)
			}
			if existingID, exists := c.findEndedCmdID(id); exists {
				c.endedCmds[existingID] = agyMergeEndedCmd(c.endedCmds[existingID], ec)
				continue
			}
			if c.endedCmds == nil {
				c.endedCmds = map[string]EndedCmd{}
			}
			c.endedCmds[id] = ec
			earlier = append(earlier, id)
		}
		if len(earlier) > 0 {
			c.endedOrder = append(earlier, c.endedOrder...)
			c.trimEndedCmds()
		}
	}
	// Preserve any unresolved stubs from o for an even older chunk.
	for id, ec := range o.endedStubs {
		if c.isDaemonID(id) || c.isScheduledID(id) {
			continue
		}
		if _, live := c.running[id]; live {
			continue
		}
		if _, exists := c.findEndedCmdID(id); exists {
			continue
		}
		c.recordEndedStub(ec)
	}
	// Merge command stop watermark, command start timestamps, and observed cron
	// iterations so subsequent Prepend calls see the combined history.
	if o.cmdsStoppedAt.set && (!c.cmdsStoppedAt.set || agyEventAfter(o.cmdsStoppedAt, c.cmdsStoppedAt)) {
		c.cmdsStoppedAt = o.cmdsStoppedAt
		c.cmdsStoppedStat = o.cmdsStoppedStat
	}
	if len(o.cmdStart) > 0 {
		if c.cmdStart == nil {
			c.cmdStart = map[string]agySubEvent{}
		}
		for id, ev := range o.cmdStart {
			if prev, exists := c.cmdStart[id]; !exists || agyEventAfter(ev, prev) {
				c.cmdStart[id] = ev
			}
		}
	}
	if len(o.cronMaxIterSeen) > 0 {
		for id, iter := range o.cronMaxIterSeen {
			c.recordCronIter(id, iter)
		}
	}
	// Prune any orphaned timer/daemon IDs from endedOrder.
	if len(c.endedOrder) > 0 {
		kept := c.endedOrder[:0]
		for _, id := range c.endedOrder {
			if _, ok := c.endedCmds[id]; ok {
				kept = append(kept, id)
			}
		}
		c.endedOrder = kept
	}

	// Apply reconciled native subagent active/inactive states.
	subIDs := make([]string, 0, len(c.subStart))
	seenSubID := map[string]bool{}
	for _, id := range o.subOrder {
		if c.subStart[id].set && !seenSubID[id] {
			seenSubID[id] = true
			subIDs = append(subIDs, id)
		}
	}
	for _, id := range c.subOrder {
		if c.subStart[id].set && !seenSubID[id] {
			seenSubID[id] = true
			subIDs = append(subIDs, id)
		}
	}
	for id := range c.subStart {
		if !seenSubID[id] {
			seenSubID[id] = true
			subIDs = append(subIDs, id)
		}
	}
	for _, id := range subIDs {
		startEv := c.subStart[id]
		endEv := agyMaxEvent(c.subEnd[id], c.killAllAt)
		active := startEv.set && (!endEv.set || agyEventAfter(startEv, endEv))
		if !active {
			if _, there := c.running[id]; there {
				delete(c.running, id)
				for i, x := range c.runOrder {
					if x == id {
						c.runOrder = append(c.runOrder[:i:i], c.runOrder[i+1:]...)
						break
					}
				}
			}
			if c.ranOut == nil {
				c.ranOut = map[string]bool{}
			}
			c.ranOut[id] = true
			continue
		}
		delete(c.ranOut, id)
		if cur, already := c.running[id]; already {
			if role := c.subRoles[id]; role != "" && (cur.What == "" || cur.What == id) {
				cur.What = clip(clean(firstLineOf(role)), maxTitle)
				c.running[id] = cur
			}
			continue
		}
		if len(c.running) >= maxRunning {
			continue
		}
		var cand Running
		var haveCand bool
		if pr, ok := promotedRuns[id]; ok {
			cand, haveCand = pr, true
		} else if or, ok := o.running[id]; ok {
			cand, haveCand = or, true
		} else {
			cand = Running{
				ID:   clip(id, maxID),
				What: clip(clean(firstLineOf(firstNonEmpty(c.subRoles[id], id))), maxTitle),
				Kind: "agent",
				Time: clip(startEv.at, 64),
			}
			haveCand = true
		}
		if haveCand {
			if role := c.subRoles[id]; role != "" && (cand.What == "" || cand.What == id) {
				cand.What = clip(clean(firstLineOf(role)), maxTitle)
			}
			if c.running == nil {
				c.running = map[string]Running{}
			}
			c.running[id] = cand
			if _, fromPromoted := promotedRuns[id]; fromPromoted {
				c.runOrder = append(c.runOrder, id)
			} else {
				before = append(before, id)
			}
		}
	}
	if len(before) > 0 {
		c.runOrder = append(before, c.runOrder...)
	}
	if (!c.headTitled || c.title == "") && o.title != "" {
		c.title = o.title
		if o.headTitled {
			c.headTitled = true
		}
	}
	if !c.hasTasks && o.hasTasks {
		c.tasks = append([]Task(nil), o.tasks...)
		c.hasTasks = true
	}
	if !c.hasConfirmedTasks && o.hasConfirmedTasks {
		c.confirmedTasks = append([]Task(nil), o.confirmedTasks...)
		c.hasConfirmedTasks = true
	} else if !c.hasConfirmedTasks && o.hasTasks {
		c.confirmedTasks = append([]Task(nil), o.tasks...)
		c.hasConfirmedTasks = true
	} else if !c.hasConfirmedTasks && c.hasTasks && !c.hasPendingTaskUpdate() {
		c.confirmedTasks = append([]Task(nil), c.tasks...)
		c.hasConfirmedTasks = true
	}
	if c.meta.Model == "" && o.meta.Model != "" {
		c.meta.Model = o.meta.Model
		if c.meta.Effort == "" {
			c.meta.Effort = o.meta.Effort
		}
		if c.meta.Window == 0 && o.meta.Window > 0 {
			c.meta.Window, c.meta.WindowBy = o.meta.Window, o.meta.WindowBy
		}
	}
	if !c.sawContext && c.meta.Context == 0 && o.meta.Context > 0 {
		c.meta.Context = o.meta.Context
		c.sawContext = o.sawContext
	}
	if c.meta.Answer == nil {
		c.meta.Answer = o.meta.Answer
	}
	if o.maxStep > c.maxStep {
		c.maxStep = o.maxStep
	}
	if !c.known && o.known {
		c.known, c.working = true, o.working
	}
	if len(o.entries) == 0 {
		return
	}
	room := maxEntries - len(c.entries)
	if room <= 0 {
		c.trimmed = true
		return
	}
	take := o.entries
	if len(take) > room {
		take = take[len(take)-room:]
		c.trimmed = true
	}
	c.rev++
	base := c.First()
	if base == 0 {
		base = len(take) + 1
	}
	for i, e := range take {
		e.Seq = base - len(take) + i
		e.Rev = c.rev
	}
	c.entries = append(append(make([]*Entry, 0, len(take)+len(c.entries)), take...), c.entries...)
}

// agyTools maps Antigravity CLI tool names to Corral's canonical tool names.
var agyTools = map[string]string{
	"run_command":                "Bash",
	"read_file":                  "Read",
	"view_file":                  "Read",
	"write_file":                 "Write",
	"write_to_file":              "Write",
	"edit_file":                  "Edit",
	"replace_file_content":       "Edit",
	"multi_replace_file_content": "MultiEdit",
	"grep_search":                "Grep",
	"code_search":                "Grep",
	"grep":                       "Grep",
	"find_by_name":               "Glob",
	"glob":                       "Glob",
	"list_dir":                   "LS",
	"list_directory":             "LS",
	"search_web":                 "WebSearch",
	"read_url_content":           "WebFetch",
	"web_fetch":                  "WebFetch",
	"fetch_url":                  "WebFetch",
	"ask_question":               "AskUserQuestion",
	"invoke_subagent":            "Agent",
	"send_message":               "SendMessage",
	"schedule":                   "CronCreate",
	"update_steps":               "TodoWrite",
	"list_resources":             "ListMcpResources",
	"read_resource":              "ReadMcpResource",
}

func agyUnquoteArg(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var u string
		if json.Unmarshal([]byte(s), &u) == nil {
			return u
		}
	}
	return s
}

func agyArgString(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok {
			if u := agyUnquoteArg(v); u != "" {
				return u
			}
		}
	}
	return ""
}

func agyBoolArg(args map[string]any, keys ...string) bool {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case bool:
			return v
		case string:
			u := strings.ToLower(strings.TrimSpace(agyUnquoteArg(v)))
			if u == "true" {
				return true
			}
			if u == "false" {
				return false
			}
		}
	}
	return false
}

func agyUnmarshalUseNumber(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("unexpected trailing JSON token")
		}
		return err
	}
	return nil
}

func agyParseJSONSlice(args map[string]any, keys ...string) ([]any, bool) {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case []any:
			return v, true
		case string:
			s := strings.TrimSpace(v)
			if s == "" {
				continue
			}
			var arr []any
			if agyUnmarshalUseNumber([]byte(s), &arr) == nil {
				return arr, true
			}
			u := strings.TrimSpace(agyUnquoteArg(s))
			if u != "" && u != s && agyUnmarshalUseNumber([]byte(u), &arr) == nil {
				return arr, true
			}
		}
	}
	return nil, false
}

func agyParseJSONObject(args map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case map[string]any:
			return v
		case string:
			s := strings.TrimSpace(v)
			if s == "" {
				continue
			}
			var obj map[string]any
			if agyUnmarshalUseNumber([]byte(s), &obj) == nil && obj != nil {
				return obj
			}
			u := strings.TrimSpace(agyUnquoteArg(s))
			if u != "" && u != s && agyUnmarshalUseNumber([]byte(u), &obj) == nil && obj != nil {
				return obj
			}
		}
	}
	return nil
}

func agySanitizeMCPPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func agyFormatMCPArgs(args map[string]any) string {
	raw, ok := args["Arguments"]
	if !ok {
		raw, ok = args["arguments"]
	}
	if !ok || raw == nil {
		return ""
	}
	if obj := agyParseJSONObject(args, "Arguments", "arguments"); obj != nil {
		if len(obj) == 0 {
			return ""
		}
		if b, err := json.Marshal(obj); err == nil {
			return string(b)
		}
	}
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(agyUnquoteArg(s))
	}
	if b, err := json.Marshal(raw); err == nil {
		return string(b)
	}
	return ""
}

func agyParseSteps(args map[string]any) (tasks []Task, detail string, title string, present bool) {
	rawSteps, ok := agyParseJSONSlice(args, "steps", "Steps")
	if !ok {
		return nil, "", "", false
	}
	tasks = make([]Task, 0, min(len(rawSteps), maxTasks))
	var lines []string
	doneCount := 0
	activeTitle := ""
	for _, item := range rawSteps {
		if len(tasks) >= maxTasks {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		stepTitle := strings.TrimSpace(agyArgString(m, "title", "Title", "subject", "Subject"))
		if stepTitle == "" {
			continue
		}
		stRaw := strings.ToLower(strings.TrimSpace(agyArgString(m, "status", "Status")))
		var mark, taskStatus string
		switch stRaw {
		case "done", "completed":
			mark = "[x]"
			taskStatus = "completed"
			doneCount++
		case "in_progress":
			mark = "[~]"
			taskStatus = "in_progress"
			if activeTitle == "" {
				activeTitle = stepTitle
			}
		case "skipped":
			mark = "[-]"
			taskStatus = "completed"
			doneCount++
		case "failed":
			mark = "[!]"
			taskStatus = "pending"
		default:
			mark = "[ ]"
			taskStatus = "pending"
		}
		cleanTitle := clip(clean(firstLineOf(stepTitle)), maxTitle)
		tasks = append(tasks, Task{Subject: cleanTitle, Status: taskStatus})
		lines = append(lines, mark+" "+cleanTitle)
	}
	detail = strings.Join(lines, "\n")
	if len(tasks) > 0 {
		title = fmt.Sprintf("%d/%d done", doneCount, len(tasks))
		if activeTitle != "" {
			title = fmt.Sprintf("%s · %s", title, clip(clean(firstLineOf(activeTitle)), maxTitle))
		}
		title = clip(title, maxTitle)
	}
	return tasks, detail, title, true
}

func agyApplyArtifactMetadata(t *Tool, args map[string]any) {
	am := agyParseJSONObject(args, "ArtifactMetadata", "artifact_metadata")
	if am == nil {
		return
	}
	if sum := agyArgString(am, "Summary", "summary"); sum != "" {
		t.ArtifactSummary, _ = cut(clean(sum), maxDetail)
		if t.Title == "" {
			t.Title = clip(clean(firstLineOf(t.ArtifactSummary)), maxTitle)
		}
	}
	t.ArtifactFeedback = agyBoolArg(am, "RequestFeedback", "request_feedback")
	t.ArtifactUser = agyBoolArg(am, "UserFacing", "user_facing")
}

func agyArgStringSlice(args map[string]any, keys ...string) []string {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok {
					if u := strings.TrimSpace(agyUnquoteArg(s)); u != "" {
						out = append(out, u)
					}
				}
			}
			return out
		case string:
			s := strings.TrimSpace(v)
			if s == "" {
				continue
			}
			var arr []string
			if json.Unmarshal([]byte(s), &arr) == nil {
				out := make([]string, 0, len(arr))
				for _, item := range arr {
					if u := strings.TrimSpace(agyUnquoteArg(item)); u != "" {
						out = append(out, u)
					}
				}
				return out
			}
			u := strings.TrimSpace(agyUnquoteArg(s))
			if u != "" && u != s && json.Unmarshal([]byte(u), &arr) == nil {
				out := make([]string, 0, len(arr))
				for _, item := range arr {
					if x := strings.TrimSpace(agyUnquoteArg(item)); x != "" {
						out = append(out, x)
					}
				}
				return out
			}
		}
	}
	return nil
}

func (c *Agy) buildToolPending(id string, tc agyToolCall, entry *Entry) (*Tool, agyPending) {
	name := agyTools[tc.Name]
	if name == "" {
		name = clip(tc.Name, 128)
	}
	t := &Tool{ID: clip(id, maxID), Name: name}
	pend := agyPending{entry: entry, tool: t, rawName: tc.Name}

	var args map[string]any
	if len(tc.Args) > 0 {
		_ = json.Unmarshal(tc.Args, &args)
	}
	str := func(keys ...string) string {
		return agyArgString(args, keys...)
	}
	d := func(s string) string { s, _ = cut(clean(s), maxDetail); return s }

	switch name {
	case "Bash":
		t.Title = d(str("toolSummary", "description"))
		t.Detail, t.detailCut = cut(clean(str("CommandLine", "command")), maxDetail)
		pend.isDaemon = agyBoolArg(args, "IsDaemon", "is_daemon")
		pend.cmdCwd = strings.TrimSpace(str("Cwd", "cwd", "WorkingDirectory", "working_directory"))
	case "Read":
		t.Detail = d(str("Path", "AbsolutePath", "file_path", "path"))
	case "Write":
		t.Detail = d(str("Path", "TargetFile", "file_path", "path"))
		content := str("Content", "CodeContent", "content")
		t.New = d(content)
		if content != "" {
			t.Add = lineCount(content)
		}
		agyApplyArtifactMetadata(t, args)
		if agyBoolArg(args, "Append", "append") {
			if t.Title == "" {
				t.Title = "append"
			} else if !strings.HasPrefix(strings.ToLower(t.Title), "append") {
				t.Title = clip("append: "+t.Title, maxTitle)
			}
		}
	case "Edit":
		t.Detail = d(str("Path", "TargetFile", "file_path", "path"))
		agyApplyArtifactMetadata(t, args)
		if editsRaw, ok := agyParseJSONSlice(args, "Edits", "edits"); ok && len(editsRaw) > 0 {
			var chunks []agyEditChunk
			for _, ed := range editsRaw {
				if m, ok := ed.(map[string]any); ok {
					o := agyArgString(m, "Target", "target")
					n := agyArgString(m, "Replacement", "replacement")
					chunks = append(chunks, agyEditChunk{old: o, new: n, startLine: agyIntArg(m, "StartLine", "start_line")})
				}
			}
			t.Patch, t.Add, t.Del, t.PatchCut = agyEditHunks(chunks)
			if t.Add == 0 && t.Del == 0 && len(chunks) > 0 {
				t.Same = true
			}
		} else {
			oldStr := str("Target", "TargetContent", "old_string")
			newStr := str("Replacement", "ReplacementContent", "new_string")
			if oldStr != "" || newStr != "" {
				if oldStr == newStr {
					t.Old = d(oldStr)
					t.New = d(newStr)
					t.Same = true
				} else {
					startLine := agyIntArg(args, "StartLine", "start_line")
					t.Patch, t.Add, t.Del, t.PatchCut = agyEditHunks([]agyEditChunk{{old: oldStr, new: newStr, startLine: startLine}})
				}
			}
		}
	case "MultiEdit":
		t.Detail = d(str("Path", "TargetFile", "file_path", "path"))
		if chunksRaw, ok := agyParseJSONSlice(args, "ReplacementChunks", "replacement_chunks"); ok {
			var chunks []agyEditChunk
			for _, ch := range chunksRaw {
				if m, ok := ch.(map[string]any); ok {
					o := agyArgString(m, "TargetContent", "target_content")
					n := agyArgString(m, "ReplacementContent", "replacement_content")
					chunks = append(chunks, agyEditChunk{old: o, new: n, startLine: agyIntArg(m, "StartLine", "start_line")})
				}
			}
			t.Patch, t.Add, t.Del, t.PatchCut = agyEditHunks(chunks)
			if t.Add == 0 && t.Del == 0 && len(chunks) > 0 {
				t.Same = true
			}
		}
	case "Grep":
		q := str("Query", "pattern", "query")
		if p := str("SearchPath", "path"); p != "" {
			q += "  " + p
		}
		t.Detail = d(q)
	case "Glob":
		q := str("Pattern", "pattern")
		if p := str("SearchDirectory", "path"); p != "" {
			q += "  " + p
		}
		t.Detail = d(q)
	case "LS":
		t.Detail = d(str("DirectoryPath", "path"))
	case "WebSearch":
		q := str("query", "Query")
		if dom := strings.TrimSpace(str("domain", "Domain")); dom != "" {
			q = strings.TrimSpace(q + " site:" + dom)
		}
		t.Detail = d(q)
	case "WebFetch":
		t.Detail = d(str("Url", "url"))
	case "ListMcpResources":
		t.Detail = d(str("ServerName", "server_name"))
	case "ReadMcpResource":
		t.Detail = d(strings.TrimSpace(str("ServerName", "server_name") + " " + str("Uri", "uri")))
	case "Agent":
		t.Title = d(firstNonEmpty(str("Role", "role"), firstNonEmpty(str("TypeName", "type_name"), str("description", "Description"))))
		t.Detail, t.detailCut = cut(clean(str("Prompt", "prompt")), maxDetail)
	case "SendMessage":
		recip := strings.TrimSpace(str("Recipient", "to"))
		low := strings.ToLower(recip)
		if isAgyUUID(low) {
			pend.subTarget = low
			if role := c.subRoles[low]; role != "" {
				t.Title = clip(clean(role), maxTitle)
			} else {
				t.Title = d(recip)
			}
		} else {
			t.Title = d(recip)
		}
		t.Detail, t.detailCut = cut(clean(str("Message", "message", "content")), maxDetail)
	case "CronCreate":
		pend.isSchedule = true
		pend.isDaemon = agyBoolArg(args, "IsDaemon", "is_daemon")
		pend.timerCond = strings.TrimSpace(str("TimerCondition", "timer_condition"))
		pend.maxIterations = agyIntArg(args, "MaxIterations", "max_iterations")
		when := strings.TrimSpace(str("CronExpression", "cron_expression"))
		if when != "" {
			pend.isCron = true
		} else if sec := agyIntArg(args, "DurationSeconds", "duration_seconds"); sec > 0 {
			pend.durationSec = sec
			when = fmt.Sprintf("%ds", sec)
		}
		t.Detail = d(strings.TrimSpace(when + " " + str("Prompt", "prompt")))
	case "AskUserQuestion":
		t.Asks = agyParseAsks(args)
		if len(t.Asks) > 0 {
			t.Title = clip(clean(firstLineOf(t.Asks[0].Question)), maxTitle)
		}
	case "TodoWrite":
		if parsed, detail, title, ok := agyParseSteps(args); ok {
			t.Title = title
			t.Detail = d(detail)
			pend.updatedTasks = true
			pend.stepTasks = append([]Task(nil), parsed...)
			c.tasks = parsed
			c.hasTasks = true
		}
	default:
		switch tc.Name {
		case "call_mcp_tool":
			srv := agySanitizeMCPPart(str("ServerName", "server_name"))
			tn := agySanitizeMCPPart(str("ToolName", "tool_name"))
			if srv != "" && tn != "" {
				t.Name = clip("mcp__"+srv+"__"+tn, 128)
			}
			t.Detail = d(agyFormatMCPArgs(args))
		case "manage_task":
			act := strings.ToLower(strings.TrimSpace(str("Action", "action")))
			tid := strings.TrimSpace(str("TaskId", "task_id"))
			inp := str("Input", "input")
			pend.manageTaskAct = act
			pend.manageTaskID = tid
			switch act {
			case "kill", "cancel", "stop":
				t.Name = "TaskStop"
				t.Detail = d(tid)
			case "list":
				t.Name = "TaskList"
			case "status":
				t.Name = "TaskGet"
				t.Detail = d(tid)
			case "send_input":
				t.Name = "SendMessage"
				t.Title = d(tid)
				t.Detail = d(firstNonEmpty(inp, tid))
			default:
				t.Detail = d(strings.TrimSpace(act + " " + tid))
			}
		case "manage_subagents":
			act := strings.ToLower(strings.TrimSpace(str("Action", "action")))
			rawIDs := agyArgStringSlice(args, "ConversationIds", "conversation_ids")
			if single := strings.TrimSpace(str("ConversationId", "conversation_id")); single != "" {
				rawIDs = append(rawIDs, single)
			}
			seen := map[string]bool{}
			var ids []string
			var labels []string
			for _, rawID := range rawIDs {
				if low := strings.ToLower(strings.TrimSpace(rawID)); isAgyUUID(low) && !seen[low] {
					seen[low] = true
					ids = append(ids, low)
					labels = append(labels, firstNonEmpty(c.subRoles[low], low))
				}
			}
			pend.subKillAction = act
			pend.subKillIDs = ids
			if act == "kill" || act == "kill_all" {
				t.Name = "TaskStop"
			}
			if len(labels) == 1 && c.subRoles[ids[0]] != "" {
				t.Title = clip(clean(labels[0]), maxTitle)
			}
			t.Detail = d(strings.TrimSpace(act + " " + strings.Join(labels, ", ")))
		case "swarm":
			act := strings.ToLower(strings.TrimSpace(str("action", "Action")))
			swName := clip(clean(strings.TrimSpace(str("name", "Name"))), maxMeta)
			swTitle := clip(clean(firstLineOf(str("title", "Title"))), maxTitle)
			swModel := clip(clean(strings.TrimSpace(str("model", "Model"))), maxMeta)
			swWorkspace := clip(clean(strings.TrimSpace(str("workspace", "Workspace"))), 32)
			swFork := clip(clean(strings.TrimSpace(str("fork", "Fork"))), maxMeta)
			swCount := agyIntArg(args, "n", "N")
			rawTasks := agyArgStringSlice(args, "tasks", "Tasks")
			var swTasks []string
			if len(rawTasks) > 0 {
				limit := min(len(rawTasks), 12)
				swTasks = make([]string, 0, limit)
				for _, item := range rawTasks[:limit] {
					if ct := clip(clean(item), 160); ct != "" {
						swTasks = append(swTasks, ct)
					}
				}
			}
			if swCount == 0 && len(swTasks) > 0 {
				swCount = len(swTasks)
			}
			swBrief := clip(clean(str("brief", "Brief")), 600)
			swAll := agyBoolArg(args, "all", "All")
			if act != "" || swName != "" || swTitle != "" || swModel != "" || swBrief != "" || len(swTasks) > 0 {
				t.Swarm = &SwarmInfo{
					Action:    act,
					Name:      swName,
					Title:     swTitle,
					Model:     swModel,
					Workspace: swWorkspace,
					Fork:      swFork,
					Count:     swCount,
					Tasks:     swTasks,
					Brief:     swBrief,
					All:       swAll,
				}
			}
			switch act {
			case "add":
				lbl := swName
				if swCount > 1 {
					if lbl != "" {
						lbl = fmt.Sprintf("%s ×%d", lbl, swCount)
					} else {
						lbl = fmt.Sprintf("×%d", swCount)
					}
				}
				t.Detail = d(strings.TrimSpace("add " + lbl))
			case "title":
				if swTitle != "" {
					t.Detail = d("title: " + swTitle)
				} else {
					t.Detail = "title"
				}
			case "model":
				target := swName
				if target == "" && swAll {
					target = "all"
				}
				switch {
				case target != "" && swModel != "":
					t.Detail = d(fmt.Sprintf("model %s → %s", target, swModel))
				case swModel != "":
					t.Detail = d("model → " + swModel)
				default:
					t.Detail = d(strings.TrimSpace("model " + target))
				}
			case "kill":
				t.Detail = d(strings.TrimSpace("kill " + swName))
			case "status":
				t.Detail = "status"
			case "models":
				if swAll {
					t.Detail = "models (all)"
				} else {
					t.Detail = "models"
				}
			default:
				t.Detail = d(strings.TrimSpace(act + " " + swName + " " + swTitle))
			}
		case "run_workflow":
			t.Detail = d(firstNonEmpty(str("Description", "description"), firstNonEmpty(str("ScriptPath", "script_path"), firstLineOf(str("Script", "script")))))
		default:
			t.Detail = d(str("Description", "description", "Prompt", "prompt", "Path", "path", "Query", "query", "Action", "action", "Name", "name"))
		}
	}
	return t, pend
}

type agyEditChunk struct {
	old       string
	new       string
	startLine int // 1-based original file line when supplied by the tool args; 0 when unknown
}

func agyIntArg(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case json.Number:
			if n, err := v.Int64(); err == nil && n > 0 {
				return int(n)
			}
			if f, err := v.Float64(); err == nil && f > 0 {
				return int(f)
			}
		case float64:
			if v > 0 {
				return int(v)
			}
		case int:
			if v > 0 {
				return v
			}
		case string:
			u := strings.TrimSpace(agyUnquoteArg(v))
			if n, err := strconv.Atoi(u); err == nil && n > 0 {
				return n
			}
			if f, err := strconv.ParseFloat(u, 64); err == nil && f > 0 {
				return int(f)
			}
		}
	}
	return 0
}

// agyEditHunks turns one or more replacement chunks into unified diff Hunks
// whose added/removed line counts match replaced(old, new) exactly, keeping
// unchanged prefix/suffix context lines as neutral context (' ') and
// separating distinct chunks into separate Hunks without synthetic separators.
// When StartLine is present (> 0), OldStart/NewStart are populated accurately;
// when unknown (0), they remain 0 so the UI omits line numbers instead of
// rendering synthetic 0s.
func agyEditHunks(chunks []agyEditChunk) (hunks []Hunk, add, del int, short bool) {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	// Sort numbered chunks by original file StartLine ascending before
	// accumulating NewStart line offsets so out-of-order submissions (e.g. line
	// 30 before line 10) compute accurate shifted NewStart line numbers and emit
	// hunks in top-to-bottom file order. Unnumbered chunks (startLine == 0)
	// retain their original order.
	ordered := make([]agyEditChunk, len(chunks))
	copy(ordered, chunks)
	hasNumbered := false
	for _, ch := range ordered {
		if ch.startLine > 0 {
			hasNumbered = true
			break
		}
	}
	if hasNumbered {
		sort.SliceStable(ordered, func(i, j int) bool {
			ai, aj := ordered[i].startLine, ordered[j].startLine
			if ai <= 0 && aj <= 0 {
				return false
			}
			if ai <= 0 {
				return false
			}
			if aj <= 0 {
				return true
			}
			return ai < aj
		})
	}
	size := 0
	delta := 0
	for _, ch := range ordered {
		o, n := ch.old, ch.new
		if o == n {
			continue
		}
		a, b := split(o), split(n)
		pre := 0
		for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
			pre++
		}
		suf := 0
		for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
			suf++
		}
		midA := a[pre : len(a)-suf]
		midB := b[pre : len(b)-suf]
		del += len(midA)
		add += len(midB)

		// Keep up to 3 lines of leading/trailing context as neutral (' ') lines.
		preStart := 0
		if pre > 3 {
			preStart = pre - 3
		}
		h := Hunk{}
		if ch.startLine > 0 {
			h.OldStart = ch.startLine + preStart
			ns := ch.startLine + delta + preStart
			if ns < 1 {
				ns = 1
			}
			h.NewStart = ns
		}
		delta += len(midB) - len(midA)
		push := func(prefix byte, line string) {
			l, c := cut(string(prefix)+clean(line), maxPatchLine)
			if size+len(l) > maxPatch {
				short = true
				return
			}
			size += len(l)
			h.Lines = append(h.Lines, l)
			short = short || c
		}
		for _, l := range a[preStart:pre] {
			push(' ', l)
		}
		for _, l := range midA {
			push('-', l)
		}
		for _, l := range midB {
			push('+', l)
		}
		sufEnd := suf
		if sufEnd > 3 {
			sufEnd = 3
		}
		for _, l := range a[len(a)-suf : len(a)-suf+sufEnd] {
			push(' ', l)
		}
		if len(h.Lines) > 0 {
			hunks = append(hunks, h)
		}
	}
	return hunks, add, del, short
}

func isAgyRejectedResult(status, errText, body string) bool {
	st := strings.ToUpper(strings.TrimSpace(status))
	switch st {
	case "REJECTED", "DENIED":
		return true
	}
	// Never scan body of successful tool results (e.g. status "DONE" reading a
	// file that happens to contain "not approved"). Only inspect structured
	// error text, or body when status is explicitly ERROR with no error text.
	errTrim := strings.TrimSpace(errText)
	if st != "ERROR" && errTrim == "" {
		return false
	}
	var candidates []string
	if errTrim != "" {
		candidates = append(candidates, errTrim)
	} else if st == "ERROR" {
		candidates = append(candidates, body)
	}
	for _, s := range candidates {
		low := strings.ToLower(strings.TrimSpace(s))
		if low == "" {
			continue
		}
		if strings.Contains(low, "rejected by user") ||
			strings.Contains(low, "rejected by the user") ||
			strings.Contains(low, "user rejected") ||
			strings.Contains(low, "user denied") ||
			strings.Contains(low, "denied by user") ||
			strings.Contains(low, "denied by the user") ||
			strings.Contains(low, "permission denied") ||
			strings.Contains(low, "user declined") ||
			strings.Contains(low, "not approved") {
			return true
		}
	}
	return false
}

func agyParseAsks(args map[string]any) []Ask {
	qs, ok := agyParseJSONSlice(args, "questions", "Questions")
	if !ok || len(qs) == 0 {
		return nil
	}
	var out []Ask
	for _, item := range qs {
		if len(out) >= maxAsks {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		qText := strings.TrimSpace(agyArgString(m, "question", "Question"))
		if qText == "" {
			continue
		}
		qClean, qCut := cut(clean(qText), maxAskText)
		hdr := clip(clean(agyArgString(m, "header", "Header")), maxTitle)
		multi := agyBoolArg(m, "is_multi_select", "multiSelect", "multi")
		var opts []AskOption
		optCut := false
		if rawOpts, ok := agyParseJSONSlice(m, "options", "Options"); ok {
			for _, ro := range rawOpts {
				if len(opts) >= maxOptions {
					optCut = true
					break
				}
				switch v := ro.(type) {
				case string:
					l, c := cut(clean(agyUnquoteArg(v)), maxAskText)
					optCut = optCut || c
					opts = append(opts, AskOption{Label: l})
				case map[string]any:
					lbl := agyArgString(v, "label", "text", "id")
					desc := agyArgString(v, "description", "desc")
					l, c1 := cut(clean(lbl), maxAskText)
					ds, c2 := cut(clean(desc), maxAskText)
					optCut = optCut || c1 || c2
					opts = append(opts, AskOption{Label: l, Description: ds})
				}
			}
		}
		out = append(out, Ask{
			Header:   hdr,
			Question: qClean,
			Multi:    multi,
			Options:  opts,
			Cut:      qCut || optCut,
		})
	}
	return out
}

func agyExtractUserRequest(s string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	i := strings.Index(s, openTag)
	if i < 0 {
		return ""
	}
	rest := s[i+len(openTag):]
	if j := strings.LastIndex(rest, closeTag); j >= 0 {
		return strings.TrimSpace(rest[:j])
	}
	return strings.TrimSpace(rest)
}

var agySysPreambleRe = regexp.MustCompile(`(?m)^The following is a <SYSTEM_MESSAGE>[^\n]*\n?`)

// agyExtractUserText unwraps <USER_REQUEST>…</USER_REQUEST> and, when
// <USER_REQUEST> is absent, strips system/compaction/metadata envelopes.
func agyExtractUserText(s string) string {
	if strings.Contains(s, "<USER_REQUEST>") {
		return agyExtractUserRequest(s)
	}
	s = agySysPreambleRe.ReplaceAllString(s, "")
	s = agyStripBlock(s, "CONTEXT_SUMMARY")
	s = agyStripBlock(s, "SYSTEM_MESSAGE")
	s = agyStripBlock(s, "EPHEMERAL_MESSAGE")
	s = agyStripBlock(s, "ADDITIONAL_METADATA")
	s = agyStripBlock(s, "USER_SETTINGS_CHANGE")
	return strings.TrimSpace(s)
}

// agyStandaloneOpenTag returns the byte index of the first openTag that begins
// a line (at index 0 or preceded only by spaces/tabs since the previous '\n'),
// skipping inline prose mentions such as "The following is a <SYSTEM_MESSAGE> ...".
func agyStandaloneOpenTag(s, openTag string) int {
	off := 0
	for {
		idx := strings.Index(s[off:], openTag)
		if idx < 0 {
			return -1
		}
		pos := off + idx
		lineStart := strings.LastIndexByte(s[:pos], '\n') + 1
		if strings.Trim(s[lineStart:pos], " \t\r") == "" {
			return pos
		}
		off = pos + len(openTag)
	}
}

func agyExtractTag(s, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	if tag == "SYSTEM_MESSAGE" {
		if i := agyStandaloneOpenTag(s, openTag); i >= 0 {
			openEnd := i + len(openTag)
			if j := strings.LastIndex(s[openEnd:], closeTag); j >= 0 {
				return strings.TrimSpace(s[openEnd : openEnd+j])
			}
			return strings.TrimSpace(s[openEnd:])
		}
		if j := strings.LastIndex(s, closeTag); j >= 0 {
			if i := strings.Index(s[:j], openTag); i >= 0 {
				return strings.TrimSpace(s[i+len(openTag) : j])
			}
		}
		return ""
	}
	if j := strings.Index(s, closeTag); j >= 0 {
		// Use the last openTag before closeTag so an inline mention in a
		// preamble is skipped in favor of the actual tagged block.
		if i := strings.LastIndex(s[:j], openTag); i >= 0 {
			return strings.TrimSpace(s[i+len(openTag) : j])
		}
	}
	i := strings.Index(s, openTag)
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(s[i+len(openTag):])
}

func agyStripBlock(s, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	for {
		i := strings.Index(s, openTag)
		if i < 0 {
			return s
		}
		j := strings.Index(s[i+len(openTag):], closeTag)
		if j < 0 {
			return strings.TrimSpace(s[:i])
		}
		s = s[:i] + s[i+len(openTag)+j+len(closeTag):]
	}
}

func agyMediaPath(uri string) string {
	uri = strings.TrimSpace(uri)
	if strings.HasPrefix(uri, "file://") {
		raw := strings.TrimPrefix(uri, "file://")
		if unesc, err := url.PathUnescape(raw); err == nil {
			return unesc
		}
		return raw
	}
	return uri
}

func agyEffortOfModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasSuffix(m, "-extra") {
		return "xhigh"
	}
	if strings.HasSuffix(m, "-none") {
		return "none"
	}
	for _, suf := range []string{"-xhigh", "-high", "-medium", "-low", "-max"} {
		if strings.HasSuffix(m, suf) {
			return suf[1:]
		}
	}
	return ""
}

func agyModelWindow(model string) int64 {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "gemini-"):
		return 1_000_000
	case strings.HasPrefix(m, "claude-opus-5"), strings.HasPrefix(m, "claude-sonnet-5"):
		return 1_000_000
	case strings.HasPrefix(m, "claude-") && (strings.Contains(m, "[1m]") || strings.Contains(m, "-1m") || strings.HasSuffix(m, "1m")):
		return 1_000_000
	case strings.HasPrefix(m, "claude-"):
		return 200_000
	case strings.HasPrefix(m, "gpt-oss-"):
		return 128_000
	}
	return 0
}

var (
	agyUUIDRe        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	agySubagentIDRe  = regexp.MustCompile(`(?i)(?:conversation[_\s]?id\s*[:=]\s*"?|["\s(])([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:$|[^0-9a-fA-F/_-])`)
	agySubagentMsgRe = regexp.MustCompile(`(?m)^\[Message\]\s+[^\n]*?\bsender=([^\s]+)`)
)

func isAgyUUID(s string) bool {
	return len(s) == 36 && agyUUIDRe.MatchString(s)
}

func agyParseSubagentID(body string) string {
	m := agySubagentIDRe.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	low := strings.ToLower(m[1])
	if !isAgyUUID(low) {
		return ""
	}
	return low
}

// agyParseSubagentMessage extracts the lowercase subagent UUID from a
// `<SYSTEM_MESSAGE>` `[Message] ... sender=<uuid> ...` wakeup, rejecting
// task IDs containing "/" (e.g. `<conv>/task-123`) and non-UUID senders.
func agyParseSubagentMessage(inner string) string {
	m := agySubagentMsgRe.FindStringSubmatch(inner)
	if m == nil {
		return ""
	}
	tok := strings.TrimSpace(m[1])
	if strings.Contains(tok, "/") {
		return ""
	}
	low := strings.ToLower(tok)
	if !isAgyUUID(low) {
		return ""
	}
	return low
}

// agyStripTimestamps drops leading "Created At: ..." and "Completed At: ..."
// metadata lines that agy prepends to GENERIC tool results.
func agyStripTimestamps(s string) string {
	for {
		trimmed := strings.TrimLeft(s, "\r\n")
		if strings.HasPrefix(trimmed, "Created At:") || strings.HasPrefix(trimmed, "Completed At:") {
			if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
				s = trimmed[nl+1:]
				continue
			}
			return ""
		}
		return strings.TrimSpace(trimmed)
	}
}

var (
	agyBgIDRe   = regexp.MustCompile(`(?m)^Tool is running as a background task with task id:\s*(\S+)`)
	agyBgDescRe = regexp.MustCompile(`(?m)^Task Description:[ \t]*([^\r\n]+)`)
	agyBgLogRe  = regexp.MustCompile(`(?m)^Task logs are available at:\s*(\S+)`)
)

func agyParseBgStart(body string) (id, desc, logPath string) {
	if m := agyBgIDRe.FindStringSubmatch(body); m != nil {
		id = strings.TrimSpace(m[1])
	}
	if m := agyBgDescRe.FindStringSubmatch(body); m != nil {
		desc = strings.TrimSpace(m[1])
	}
	if m := agyBgLogRe.FindStringSubmatch(body); m != nil {
		logPath = agyMediaPath(m[1])
	}
	return id, desc, logPath
}

// agyParseSystemEnvelope parses `[Message] timestamp=... sender=<tok> priority=... content=<body...>`
// from the inner text of a <SYSTEM_MESSAGE>.
func agyParseSystemEnvelope(inner string) (sender, body string, ok bool) {
	if inner == "" {
		return "", "", false
	}
	loc := agySubagentMsgRe.FindStringSubmatchIndex(inner)
	if loc == nil {
		return "", "", false
	}
	sender = strings.TrimSpace(inner[loc[2]:loc[3]])
	lineEnd := strings.IndexByte(inner[loc[0]:], '\n')
	var headerLine string
	if lineEnd >= 0 {
		headerLine = inner[loc[0] : loc[0]+lineEnd]
	} else {
		headerLine = inner[loc[0]:]
	}
	if ci := strings.Index(headerLine, "content="); ci >= 0 {
		body = strings.TrimSpace(inner[loc[0]+ci+len("content="):])
	}
	return sender, body, true
}

var (
	agyBgDoneRe         = regexp.MustCompile(`(?i)Task (?:id )?"([^"]+)" (?:finished with result:|cancelled|canceled|killed|stopped|terminated|failed|timed out)`)
	agyBgDonePrefixRe   = regexp.MustCompile(`(?i)^Task (?:id )?"([^"]+)"\s+([^\n]+)`)
	agyBgCancelRe       = regexp.MustCompile(`(?i)Task (?:id )?"([^"]+)" (?:cancelled|canceled|killed|stopped|terminated)`)
	agyTaskNotRunningRe = regexp.MustCompile(`(?i)Task (?:id )?"([^"]+)" is not running`)
	agyManageTaskStatRe = regexp.MustCompile(`(?i)\bStatus:\s*(DONE|COMPLETED|FAILED|ERROR|CANCELLED|CANCELED|KILLED|STOPPED|TERMINATED|TIMED[_\s]?OUT)\b`)
	agyExitRe           = regexp.MustCompile(`Command exited with code (-?\d+)`)
)

func agyParseBgCancel(body string) []string {
	matches := agyBgCancelRe.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if m[1] != "" {
			out = append(out, m[1])
		}
	}
	return out
}

func agyParseTaskNotRunning(body string) []string {
	matches := agyTaskNotRunningRe.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if m[1] != "" {
			out = append(out, m[1])
		}
	}
	return out
}

func agyParseManageTaskStatus(body string) (status string, code *int, done bool) {
	if strings.Contains(strings.ToLower(body), "is not running") {
		return "done", nil, true
	}
	m := agyManageTaskStatRe.FindStringSubmatch(body)
	if m == nil {
		return "", nil, false
	}
	stUp := strings.ToUpper(m[1])
	status = "done"
	switch {
	case strings.Contains(stUp, "CANCEL"), strings.Contains(stUp, "KILL"), strings.Contains(stUp, "STOP"), strings.Contains(stUp, "TERMINAT"):
		status = "stopped"
	case strings.Contains(stUp, "FAIL"), strings.Contains(stUp, "ERROR"), strings.Contains(stUp, "TIMED"):
		status = "failed"
	}
	if em := agyExitRe.FindStringSubmatch(body); em != nil {
		if n, err := strconv.Atoi(em[1]); err == nil {
			code = &n
			if n != 0 && status == "done" {
				status = "failed"
			}
		}
	}
	return status, code, true
}

func agyClassifyBgStatus(verb, full string) (status string, code *int) {
	status = "done"
	lower := strings.ToLower(verb)
	switch {
	case strings.Contains(lower, "cancel"), strings.Contains(lower, "kill"), strings.Contains(lower, "stop"), strings.Contains(lower, "terminat"):
		status = "stopped"
	case strings.Contains(lower, "fail"), strings.Contains(lower, "timed out"), strings.Contains(lower, "timeout"), strings.Contains(lower, "error"):
		status = "failed"
	}
	if em := agyExitRe.FindStringSubmatch(full); em != nil {
		if n, err := strconv.Atoi(em[1]); err == nil {
			code = &n
			if n != 0 && status == "done" {
				status = "failed"
			}
		}
	}
	return status, code
}

func agyParseBgDonePrefixed(body, fallbackSender string) (id, status string, code *int, summary string) {
	m := agyBgDonePrefixRe.FindStringSubmatch(strings.TrimSpace(body))
	if m == nil {
		return "", "", nil, ""
	}
	id = strings.TrimSpace(m[1])
	if id == "" {
		id = fallbackSender
	}
	status, code = agyClassifyBgStatus(m[2], body)
	return id, status, code, ""
}

func agyParseBgDone(raw string) (id, status string, code *int, summary string) {
	m := agyBgDoneRe.FindStringSubmatch(raw)
	if m == nil {
		return "", "", nil, ""
	}
	id = m[1]
	status, code = agyClassifyBgStatus(m[0], raw)
	return id, status, code, ""
}

var agyAnswerHdrRe = regexp.MustCompile(`(?m)^A(\d+):[ \t]*`)

func agyParseAnswers(body string, count int) []string {
	matches := agyAnswerHdrRe.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return nil
	}
	ans := make([]string, count)
	found := false
	for i, m := range matches {
		idx, err := strconv.Atoi(body[m[2]:m[3]])
		if err != nil || idx < 1 || idx > count {
			continue
		}
		valStart := m[1]
		valEnd := len(body)
		if i+1 < len(matches) {
			valEnd = matches[i+1][0]
		}
		ans[idx-1] = clip(clean(strings.TrimSpace(body[valStart:valEnd])), maxAskText)
		found = true
	}
	if !found {
		return nil
	}
	return ans
}

const (
	maxAgySwarmMembers = 32
	maxAgySwarmBody    = 65536
)

var (
	agySwarmWorkerRe = regexp.MustCompile(`^(?:coordinator|[a-z0-9][a-z0-9_-]{0,31})$`)
	agySwarmTitleRe  = regexp.MustCompile(`(?i)^(?:swarm\s+)?title\s*:\s*(.+)$`)
	agySwarmKVNameRe = regexp.MustCompile(`(?i)\bname\s*=\s*["']?([a-z0-9][a-z0-9_-]{0,31})["']?`)
	agySwarmKVModRe  = regexp.MustCompile(`(?i)\bmodel\s*=\s*(?:"([^"]+)"|'([^']+)'|([^\s,;]+))`)
	agySwarmKVStatRe = regexp.MustCompile(`(?i)\b(?:state|status)\s*=\s*["']?(waiting|working|stopped|killed)["']?\b`)
	agySwarmLineRe   = regexp.MustCompile(`^(?:[-*•]\s+|\d+\.\s+)?` + "`?" + `([a-z0-9][a-z0-9_-]{0,31})` + "`?" + `(?:\s*(?:\(([^)]+)\)|\[([^\]]+)\]))?\s*[:\-–—]\s*(?i:(waiting|working|stopped|killed))\b(?:\s*(?:\(([^)]+)\)|\[([^\]]+)\]))?[ \t]*$`)
)

func agyNormSwarmState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "waiting":
		return "waiting"
	case "working":
		return "working"
	case "stopped":
		return "stopped"
	case "killed":
		return "killed"
	}
	return ""
}

func agyValidSwarmWorker(name string) bool {
	if !agySwarmWorkerRe.MatchString(name) {
		return false
	}
	switch name {
	case "name", "member", "members", "worker", "workers", "roster", "agent", "id", "model", "state", "status", "role":
		return false
	}
	return true
}

func agySwarmCleanCell(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "`*\"'")
	return strings.TrimSpace(s)
}

func agyParseSwarmJSON(raw string) ([]SwarmMember, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ""
	}
	tryParse := func(candidate string) ([]SwarmMember, string, bool) {
		var obj map[string]any
		if json.Unmarshal([]byte(candidate), &obj) == nil && obj != nil {
			title := strings.TrimSpace(agyArgString(obj, "title", "Title"))
			var items []any
			for _, key := range []string{"members", "workers", "roster", "Members", "Workers", "Roster"} {
				if arr, ok := obj[key].([]any); ok {
					items = arr
					break
				}
			}
			members := agySwarmMembersFromJSON(items)
			return members, title, len(members) > 0 || title != ""
		}
		var arr []any
		if json.Unmarshal([]byte(candidate), &arr) == nil && len(arr) > 0 {
			members := agySwarmMembersFromJSON(arr)
			return members, "", len(members) > 0
		}
		return nil, "", false
	}
	if members, title, ok := tryParse(trimmed); ok {
		return members, title
	}
	if i, j := strings.IndexByte(trimmed, '{'), strings.LastIndexByte(trimmed, '}'); i >= 0 && j > i {
		if members, title, ok := tryParse(trimmed[i : j+1]); ok {
			return members, title
		}
	}
	if i, j := strings.IndexByte(trimmed, '['), strings.LastIndexByte(trimmed, ']'); i >= 0 && j > i {
		if members, title, ok := tryParse(trimmed[i : j+1]); ok {
			return members, title
		}
	}
	return nil, ""
}

func agySwarmMembersFromJSON(items []any) []SwarmMember {
	if len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]SwarmMember, 0, min(len(items), maxAgySwarmMembers))
	for _, it := range items {
		if len(out) >= maxAgySwarmMembers {
			break
		}
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(agyArgString(m, "name", "Name", "id", "ID"))
		low := strings.ToLower(name)
		if !agyValidSwarmWorker(low) || seen[low] {
			continue
		}
		stRaw := agyArgString(m, "state", "State", "status", "Status")
		st := agyNormSwarmState(stRaw)
		if st == "" {
			continue
		}
		seen[low] = true
		model := clip(clean(strings.TrimSpace(agyArgString(m, "model", "Model"))), maxMeta)
		out = append(out, SwarmMember{
			Name:  clip(clean(low), maxMeta),
			Model: model,
			State: st,
		})
	}
	return out
}

func agyParseSwarmResult(body string) (members []SwarmMember, title string) {
	if len(body) > maxAgySwarmBody {
		body = body[:maxAgySwarmBody]
	}
	if m, t := agyParseSwarmJSON(body); len(m) > 0 || t != "" {
		return m, t
	}
	seen := map[string]bool{}
	add := func(name, model, state string) {
		if len(members) >= maxAgySwarmMembers {
			return
		}
		name = strings.TrimSpace(name)
		if !agyValidSwarmWorker(name) || seen[name] {
			return
		}
		st := agyNormSwarmState(state)
		if st == "" {
			return
		}
		seen[name] = true
		members = append(members, SwarmMember{
			Name:  clip(clean(name), maxMeta),
			Model: clip(clean(strings.TrimSpace(model)), maxMeta),
			State: st,
		})
	}
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if title == "" {
			if tm := agySwarmTitleRe.FindStringSubmatch(line); tm != nil {
				title = clip(clean(strings.TrimSpace(tm[1])), maxTitle)
				continue
			}
		}
		// 1. Key=value line: name=reviewer-1 model=pro state=waiting
		if sm := agySwarmKVStatRe.FindStringSubmatch(line); sm != nil {
			if nm := agySwarmKVNameRe.FindStringSubmatch(line); nm != nil {
				mod := ""
				if mm := agySwarmKVModRe.FindStringSubmatch(line); mm != nil {
					mod = firstNonEmpty(mm[1], firstNonEmpty(mm[2], mm[3]))
				}
				add(strings.ToLower(nm[1]), mod, sm[1])
				continue
			}
		}
		// 2. Markdown / pipe-delimited table row: reviewer-1 | gemini-4-neon | waiting
		if strings.Contains(line, "|") {
			rawCells := strings.Split(strings.Trim(line, "|"), "|")
			cells := make([]string, 0, len(rawCells))
			for _, rc := range rawCells {
				c := agySwarmCleanCell(rc)
				if c != "" {
					cells = append(cells, c)
				}
			}
			if len(cells) >= 2 && agyValidSwarmWorker(cells[0]) {
				stIdx := -1
				stVal := ""
				for idx := 1; idx < len(cells); idx++ {
					if ns := agyNormSwarmState(cells[idx]); ns != "" {
						stIdx = idx
						stVal = ns
						break
					}
				}
				if stIdx > 0 {
					mod := ""
					for idx := 1; idx < len(cells); idx++ {
						if idx == stIdx {
							continue
						}
						if strings.Trim(cells[idx], "-: ") == "" {
							continue
						}
						mod = cells[idx]
						break
					}
					add(cells[0], mod, stVal)
					continue
				}
			}
		}
		// 3. Bullet / colon line: - reviewer-1 (gemini-4-neon-high): working
		if lm := agySwarmLineRe.FindStringSubmatch(line); lm != nil {
			mod := firstNonEmpty(lm[2], firstNonEmpty(lm[3], firstNonEmpty(lm[5], lm[6])))
			add(lm[1], mod, lm[4])
		}
	}
	return members, title
}

// AgyPendingCandidate summarizes one pending tool call when a PLANNER_RESPONSE
// has multiple unresolved tool calls in flight.
type AgyPendingCandidate struct {
	ToolName      string `json:"tool_name"`
	Command       string `json:"command,omitempty"`
	CWD           string `json:"cwd,omitempty"`
	Description   string `json:"description,omitempty"`
	BypassSandbox bool   `json:"bypass_sandbox,omitempty"`
}

// AgyPendingApproval holds the single trustworthy pending tool call extracted
// from Antigravity CLI's transcript_full.jsonl for an A+ read-only approval
// card. Complete is true only when exactly one pending tool call remains in the
// latest PLANNER_RESPONSE and its tool name and full command/target payload are
// present and untruncated. When multiple calls are pending, Complete remains
// false and Candidates lists up to 8 pending calls in call order.
type AgyPendingApproval struct {
	Complete           bool
	ToolName           string
	Command            string
	CWD                string
	Description        string
	BypassSandbox      bool
	ToolInput          json.RawMessage
	ToolInputTruncated bool
	Candidates         []AgyPendingCandidate
	Asks               []Ask
}

const (
	maxAgyPendingCandidates   = 8
	maxAgyPendingCmd          = 65536
	maxAgyStructuredToolInput = 65536
)

func agyArgRawString(args map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		if v, ok := raw.(string); ok {
			return agyUnquoteArg(v), true
		}
	}
	return "", false
}

const maxSafeJSInt int64 = 9007199254740991 // 2^53 - 1

func agyIsUnsafeJSNumber(num json.Number) bool {
	s := strings.TrimSpace(string(num))
	if s == "" {
		return false
	}
	if !strings.ContainsAny(s, ".eE") {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return true
		}
		return n > maxSafeJSInt || n < -maxSafeJSInt
	}
	mantissa := s
	if idx := strings.IndexAny(mantissa, "eE"); idx >= 0 {
		mantissa = mantissa[:idx]
	}
	mantissa = strings.TrimPrefix(mantissa, "-")
	mantissa = strings.TrimPrefix(mantissa, "+")
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if hasDot {
		fracPart = strings.TrimRight(fracPart, "0")
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	return len(digits) > 15
}

func agyStringifyUnsafeJSNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if agyIsUnsafeJSNumber(x) {
			return string(x)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = agyStringifyUnsafeJSNumbers(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = agyStringifyUnsafeJSNumbers(val)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, item := range x {
			m := make(map[string]any, len(item))
			for k, val := range item {
				m[k] = agyStringifyUnsafeJSNumbers(val)
			}
			out[i] = m
		}
		return out
	default:
		return v
	}
}

func agyCanonicalArgsDigest(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var v any
	if agyUnmarshalUseNumber(trimmed, &v) == nil {
		if canon, err := json.Marshal(v); err == nil {
			sum := sha256.Sum256(canon)
			return hex.EncodeToString(sum[:])
		}
	}
	sum := sha256.Sum256(trimmed)
	return hex.EncodeToString(sum[:])
}

func agyNormalizeStructuredToolInput(tc agyToolCall, mappedToolName, cmd, cwd string) (toolInput json.RawMessage, truncated bool, bypassSandbox bool, description string) {
	var args map[string]any
	if len(tc.Args) == 0 || agyUnmarshalUseNumber(tc.Args, &args) != nil || args == nil {
		return nil, false, false, ""
	}
	str := func(keys ...string) string {
		return agyArgString(args, keys...)
	}
	bypassSandbox = agyBoolArg(args, "BypassSandbox", "bypass_sandbox")
	if desc := strings.TrimSpace(str("toolSummary", "ToolSummary", "Description", "description")); desc != "" {
		description = clip(clean(desc), 512)
	}

	const maxCompactFieldLen = 4096
	compact := map[string]any{}
	if description != "" {
		compact["description"] = description
	}
	if bypassSandbox {
		compact["bypass_sandbox"] = true
	}
	var compactPrimaryKey, compactPrimaryVal string

	var payload any
	switch {
	case tc.Name == "run_command" || mappedToolName == "Bash":
		command := firstNonEmpty(str("CommandLine", "command"), cmd)
		m := map[string]any{
			"command": command,
		}
		if len(command) > 0 && len(command) <= maxAgyPendingCmd {
			compactPrimaryKey, compactPrimaryVal = "command", command
		}
		if description != "" {
			m["description"] = description
		}
		c := strings.TrimSpace(str("Cwd", "cwd", "WorkingDirectory", "working_directory"))
		if c == "" {
			c = strings.TrimSpace(cwd)
		}
		if c != "" {
			m["cwd"] = c
			if len(c) <= maxCompactFieldLen {
				compact["cwd"] = c
			}
		}
		if bypassSandbox {
			m["bypass_sandbox"] = true
		}
		if agyBoolArg(args, "IsDaemon", "is_daemon", "run_in_background") {
			m["run_in_background"] = true
			compact["run_in_background"] = true
		}
		payload = m
	case tc.Name == "edit_file" || tc.Name == "replace_file_content" || tc.Name == "multi_replace_file_content":
		filePath := firstNonEmpty(str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path"), cmd)
		if len(filePath) > 0 && len(filePath) <= maxAgyPendingCmd {
			compactPrimaryKey, compactPrimaryVal = "file_path", filePath
		}
		editsRaw, hasEdits := agyParseJSONSlice(args, "Edits", "edits", "ReplacementChunks", "replacement_chunks")
		if hasEdits && len(editsRaw) > 0 {
			edits := make([]map[string]any, 0, len(editsRaw))
			for _, item := range editsRaw {
				em, ok := item.(map[string]any)
				if !ok {
					continue
				}
				oldStr, _ := agyArgRawString(em, "Target", "target", "TargetContent", "target_content", "old_string", "OldString")
				newStr, _ := agyArgRawString(em, "Replacement", "replacement", "ReplacementContent", "replacement_content", "new_string", "NewString")
				edits = append(edits, map[string]any{
					"old_string": oldStr,
					"new_string": newStr,
				})
			}
			payload = map[string]any{
				"file_path": filePath,
				"edits":     edits,
			}
		} else {
			m := map[string]any{
				"file_path": filePath,
			}
			if oldStr, ok := agyArgRawString(args, "Target", "target", "TargetContent", "target_content", "old_string", "OldString"); ok {
				m["old_string"] = oldStr
			}
			if newStr, ok := agyArgRawString(args, "Replacement", "replacement", "ReplacementContent", "replacement_content", "new_string", "NewString"); ok {
				m["new_string"] = newStr
			}
			payload = m
		}
	case tc.Name == "write_file" || tc.Name == "write_to_file":
		filePath := firstNonEmpty(str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path"), cmd)
		if len(filePath) > 0 && len(filePath) <= maxAgyPendingCmd {
			compactPrimaryKey, compactPrimaryVal = "file_path", filePath
		}
		m := map[string]any{
			"file_path": filePath,
		}
		if content, ok := agyArgRawString(args, "Content", "content", "CodeContent", "code_content"); ok {
			m["content"] = content
		}
		if agyBoolArg(args, "Append", "append") {
			m["edit_mode"] = "append"
			compact["edit_mode"] = "append"
		} else if agyBoolArg(args, "Overwrite", "overwrite") {
			m["edit_mode"] = "overwrite"
			compact["edit_mode"] = "overwrite"
		}
		payload = m
	case tc.Name == "call_mcp_tool":
		m := map[string]any{
			"_agy_mcp": true,
		}
		compact["_agy_mcp"] = true
		if srv := strings.TrimSpace(str("ServerName", "server_name")); srv != "" {
			m["server_name"] = srv
			if len(srv) <= maxCompactFieldLen {
				compact["server_name"] = srv
			}
		}
		if tn := strings.TrimSpace(str("ToolName", "tool_name")); tn != "" {
			m["tool_name"] = tn
			if len(tn) <= maxCompactFieldLen {
				compact["tool_name"] = tn
			}
		}
		if argObj := agyParseJSONObject(args, "Arguments", "arguments"); argObj != nil {
			m["arguments"] = argObj
		} else if rawArg, ok := args["Arguments"]; ok && rawArg != nil {
			m["arguments"] = rawArg
		} else if rawArg, ok := args["arguments"]; ok && rawArg != nil {
			m["arguments"] = rawArg
		} else {
			m["arguments"] = map[string]any{}
		}
		payload = m
	case tc.Name == "ask_question":
		payload = args
	default:
		payload = args
		if fp := strings.TrimSpace(str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path")); fp != "" && len(fp) <= maxAgyPendingCmd {
			compactPrimaryKey, compactPrimaryVal = "file_path", fp
		}
		if c := strings.TrimSpace(firstNonEmpty(str("Cwd", "cwd", "WorkingDirectory", "working_directory"), cwd)); c != "" && len(c) <= maxCompactFieldLen {
			compact["cwd"] = c
		}
		if srv := strings.TrimSpace(str("ServerName", "server_name")); srv != "" && len(srv) <= maxCompactFieldLen {
			compact["server_name"] = srv
		}
		if tn := strings.TrimSpace(str("ToolName", "tool_name")); tn != "" && len(tn) <= maxCompactFieldLen {
			compact["tool_name"] = tn
		}
		if cl := str("CommandLine", "command"); cl != "" && len(cl) <= maxAgyPendingCmd && compactPrimaryKey == "" {
			compactPrimaryKey, compactPrimaryVal = "command", cl
		}
	}

	marshaled, err := json.Marshal(agyStringifyUnsafeJSNumbers(payload))
	if err != nil || len(marshaled) == 0 {
		return nil, false, bypassSandbox, description
	}
	if len(marshaled) > maxAgyStructuredToolInput {
		if compactPrimaryKey != "" {
			withPrimary := make(map[string]any, len(compact)+1)
			for k, v := range compact {
				withPrimary[k] = v
			}
			withPrimary[compactPrimaryKey] = compactPrimaryVal
			if compactBytes, cerr := json.Marshal(agyStringifyUnsafeJSNumbers(withPrimary)); cerr == nil && len(compactBytes) > 0 && len(compactBytes) <= maxAgyStructuredToolInput {
				return json.RawMessage(compactBytes), true, bypassSandbox, description
			}
		}
		if len(compact) > 0 {
			if compactBytes, cerr := json.Marshal(agyStringifyUnsafeJSNumbers(compact)); cerr == nil && len(compactBytes) > 0 && len(compactBytes) <= maxAgyStructuredToolInput {
				return json.RawMessage(compactBytes), true, bypassSandbox, description
			}
		}
		return nil, true, bypassSandbox, description
	}
	return json.RawMessage(marshaled), false, bypassSandbox, description
}

func agyExtractPendingCall(tc agyToolCall) (toolName, cmd, cwd string, asks []Ask, complete bool) {
	var args map[string]any
	if len(tc.Args) == 0 || agyUnmarshalUseNumber(tc.Args, &args) != nil || args == nil {
		return "", "", "", nil, false
	}
	str := func(keys ...string) string {
		return agyArgString(args, keys...)
	}
	name := ""
	switch tc.Name {
	case "call_mcp_tool":
		srv := agySanitizeMCPPart(str("ServerName", "server_name"))
		tn := agySanitizeMCPPart(str("ToolName", "tool_name"))
		if srv != "" && tn != "" {
			name = "mcp__" + srv + "__" + tn
		} else {
			name = "call_mcp_tool"
		}
	case "manage_task":
		switch strings.ToLower(strings.TrimSpace(str("Action", "action"))) {
		case "kill", "cancel", "stop":
			name = "TaskStop"
		case "list":
			name = "TaskList"
		case "status":
			name = "TaskGet"
		case "send_input":
			name = "SendMessage"
		default:
			name = "manage_task"
		}
	case "manage_subagents":
		act := strings.ToLower(strings.TrimSpace(str("Action", "action")))
		if act == "kill" || act == "kill_all" {
			name = "TaskStop"
		} else {
			name = "manage_subagents"
		}
	default:
		name = agyTools[tc.Name]
		if name == "" {
			name = strings.TrimSpace(tc.Name)
		}
		if (tc.Name == "edit_file" || tc.Name == "replace_file_content") && name == "Edit" {
			if editsRaw, ok := agyParseJSONSlice(args, "Edits", "edits", "ReplacementChunks", "replacement_chunks"); ok && len(editsRaw) > 0 {
				name = "MultiEdit"
			}
		}
	}
	if name == "" {
		return "", "", "", nil, false
	}
	cwd = strings.TrimSpace(str("Cwd", "cwd", "WorkingDirectory", "working_directory", "DirectoryPath", "SearchDirectory", "SearchPath", "search_path", "Directory", "directory"))
	complete = true
	switch name {
	case "Bash":
		cmd = str("CommandLine", "command")
	case "Read", "Write", "Edit", "MultiEdit":
		cmd = str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path")
	case "LS":
		cmd = str("DirectoryPath", "Directory", "directory", "SearchDirectory", "SearchPath", "search_path", "Path", "path")
	case "Grep":
		cmd = str("Query", "pattern", "query")
		if sp := strings.TrimSpace(str("SearchPath", "search_path", "SearchDirectory", "DirectoryPath", "Directory", "directory", "Path", "path")); sp != "" {
			cwd = sp
		}
	case "Glob":
		cmd = str("Pattern", "pattern")
		if sp := strings.TrimSpace(str("SearchPath", "search_path", "SearchDirectory", "DirectoryPath", "Directory", "directory", "Path", "path")); sp != "" {
			cwd = sp
		}
	case "WebSearch":
		cmd = str("query", "Query")
		if dom := strings.TrimSpace(str("domain", "Domain")); dom != "" && cmd != "" {
			cmd = cmd + " site:" + dom
		}
	case "WebFetch":
		cmd = str("Url", "url", "URL", "Uri", "uri")
	case "AskUserQuestion":
		rawQs, rawOK := agyParseJSONSlice(args, "questions", "Questions")
		parsedAsks := agyParseAsks(args)
		if !rawOK || len(rawQs) == 0 || len(parsedAsks) == 0 {
			complete = false
		} else {
			if len(parsedAsks) != len(rawQs) {
				complete = false
			}
			for _, a := range parsedAsks {
				if a.Cut {
					complete = false
				}
			}
			if complete {
				asks = parsedAsks
			}
			if len(parsedAsks) == 1 {
				cmd = parsedAsks[0].Question
			} else {
				lines := make([]string, 0, len(parsedAsks))
				for i, a := range parsedAsks {
					lines = append(lines, fmt.Sprintf("%d. %s", i+1, a.Question))
				}
				cmd = strings.Join(lines, "\n")
			}
		}
	case "TodoWrite":
		if _, detail, title, ok := agyParseSteps(args); ok {
			cmd = firstNonEmpty(title, firstLineOf(detail))
		}
	case "ListMcpResources":
		cmd = str("ServerName", "server_name")
	case "ReadMcpResource":
		cmd = strings.TrimSpace(str("ServerName", "server_name") + " " + str("Uri", "uri"))
	case "Agent":
		prompt := strings.TrimSpace(str("Prompt", "prompt"))
		role := strings.TrimSpace(firstNonEmpty(str("Role", "role"), str("TypeName", "type_name")))
		if prompt == "" {
			// Role/TypeName alone hides delegated instructions; preview only.
			cmd = role
			complete = false
		} else if role != "" {
			cmd = role + ": " + prompt
		} else {
			cmd = prompt
		}
	case "run_workflow":
		scriptPath := strings.TrimSpace(str("ScriptPath", "script_path"))
		script := str("Script", "script")
		desc := strings.TrimSpace(str("Description", "description"))
		switch {
		case script != "":
			if desc != "" {
				cmd = desc + "\n" + script
			} else {
				cmd = script
			}
		case scriptPath != "":
			cmd = scriptPath
		default:
			// Description alone does not show the executed workflow payload.
			cmd = desc
			complete = false
		}
	case "SendMessage":
		cmd = strings.TrimSpace(str("Recipient", "to", "TaskId", "task_id") + " " + str("Message", "message", "Input", "input"))
	case "TaskStop", "TaskGet":
		cmd = str("TaskId", "task_id")
		if cmd == "" {
			ids := agyArgStringSlice(args, "ConversationIds", "conversation_ids")
			if single := strings.TrimSpace(str("ConversationId", "conversation_id")); single != "" {
				ids = append(ids, single)
			}
			cmd = firstNonEmpty(strings.Join(ids, ", "), str("Action", "action"))
		}
	case "TaskList":
		cmd = "list"
	case "CronCreate":
		when := strings.TrimSpace(str("CronExpression", "cron_expression"))
		if when == "" {
			if sec := agyIntArg(args, "DurationSeconds", "duration_seconds"); sec > 0 {
				when = fmt.Sprintf("%ds", sec)
			}
		}
		cmd = strings.TrimSpace(when + " " + str("Prompt", "prompt"))
	default:
		if strings.HasPrefix(name, "mcp__") {
			cmd = firstNonEmpty(agyFormatMCPArgs(args), name)
		} else {
			cmd = str("CommandLine", "command", "Path", "TargetFile", "file_path", "path", "Url", "url", "URL", "BrowserUrl", "browser_url", "WsUrl", "ws_url", "Endpoint", "endpoint", "Target", "target", "Prompt", "prompt", "Description", "description", "ScriptPath", "script_path")
			if cmd == "" {
				host := strings.TrimSpace(str("Host", "host"))
				port := strings.TrimSpace(str("Port", "port"))
				if port == "" {
					if p := agyIntArg(args, "Port", "port"); p > 0 {
						port = strconv.Itoa(p)
					}
				}
				switch {
				case host != "" && port != "":
					cmd = host + ":" + port
				case port != "":
					cmd = ":" + port
				case host != "":
					cmd = host
				}
			}
		}
	}
	cleaned := clean(cmd)
	if len(cleaned) > maxAgyPendingCmd {
		return clip(clean(name), 128), clip(cleaned, maxAgyPendingCmd), clip(clean(cwd), 4096), nil, false
	}
	ok := complete && strings.TrimSpace(cleaned) != ""
	if !ok {
		asks = nil
	}
	return clip(clean(name), 128), cleaned, clip(clean(cwd), 4096), asks, ok
}

// ExtractAgyPendingApproval inspects transcript_full.jsonl tail bytes and
// returns the sole pending tool call from the latest turn, if any. It never
// guesses or backfills from other calls when multiple calls are pending, when
// the JSONL is malformed/partial, or when the payload is empty. When multiple
// calls remain pending, Complete stays false and Candidates is populated in
// call order.
func ExtractAgyPendingApproval(raw []byte) AgyPendingApproval {
	lines := bytes.Split(raw, []byte("\n"))
	var pending []agyToolCall
	sawPlanner := false
	for i, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r agyRow
		if json.Unmarshal(line, &r) != nil || r.Type == "" {
			// Ignore a potentially sliced first line when reading from tail -c;
			// any malformed line after a PLANNER_RESPONSE invalidates trust.
			if i == 0 && !sawPlanner {
				continue
			}
			if sawPlanner {
				return AgyPendingApproval{}
			}
			continue
		}
		switch r.Type {
		case "USER_INPUT":
			// Interleaved <SYSTEM_MESSAGE> wakeups without <USER_REQUEST> must
			// not wipe pending tool calls.
			if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				continue
			}
			pending = nil
		case "ERROR_MESSAGE":
			pending = nil
		case "PLANNER_RESPONSE":
			sawPlanner = true
			if len(r.ToolCalls) > 0 {
				pending = append([]agyToolCall(nil), r.ToolCalls...)
			} else {
				pending = nil
			}
		case "GENERIC":
			if len(pending) > 1 {
				body := agyStripTimestamps(r.Content)
				if named := agyErrorNamedTool(r, body); named != "" && pending[0].Name != named {
					matched := false
					for idx := 1; idx < len(pending); idx++ {
						if pending[idx].Name == named {
							pending = append(pending[:idx], pending[idx+1:]...)
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			if len(pending) > 0 {
				pending = pending[1:]
			}
		}
	}
	if len(pending) == 0 {
		return AgyPendingApproval{}
	}
	if len(pending) > 1 {
		cands := make([]AgyPendingCandidate, 0, min(len(pending), maxAgyPendingCandidates))
		for _, tc := range pending {
			if len(cands) >= maxAgyPendingCandidates {
				break
			}
			tn, cmd, cwd, _, _ := agyExtractPendingCall(tc)
			if tn == "" {
				continue
			}
			_, _, bypassSandbox, desc := agyNormalizeStructuredToolInput(tc, tn, cmd, cwd)
			cands = append(cands, AgyPendingCandidate{
				ToolName:      tn,
				Command:       cmd,
				CWD:           cwd,
				Description:   desc,
				BypassSandbox: bypassSandbox,
			})
		}
		return AgyPendingApproval{
			Complete:   false,
			Candidates: cands,
		}
	}
	tn, cmd, cwd, asks, ok := agyExtractPendingCall(pending[0])
	if !ok {
		return AgyPendingApproval{}
	}
	toolInput, toolInputTruncated, bypassSandbox, desc := agyNormalizeStructuredToolInput(pending[0], tn, cmd, cwd)
	return AgyPendingApproval{
		Complete:           true,
		ToolName:           tn,
		Command:            cmd,
		CWD:                cwd,
		Description:        desc,
		BypassSandbox:      bypassSandbox,
		ToolInput:          toolInput,
		ToolInputTruncated: toolInputTruncated,
		Asks:               asks,
	}
}
