package convo

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"html"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Claude reads Claude Code's session log, ~/.claude/projects/<folder>/<session>.jsonl:
// one JSON object per line, appended as the session goes. The rows that
// matter:
//
//   - "user" rows with string content are what the person typed, unless
//     marked isMeta (text Claude Code adds for the model), or one of the
//     envelopes it writes for slash commands, shell escapes and background
//     tasks; with promptSource "system" Claude Code sent it on its own.
//     isCompactSummary marks the summary written when the session was
//     compacted.
//   - "user" rows with list content mostly carry tool results, which belong
//     to the tool call (by tool_use_id) in an earlier assistant row; text and
//     image blocks there are the person's (a message with a picture).
//   - "assistant" rows carry text, thinking and tool_use blocks, usually one
//     block a row.
//   - "attachment" rows of type queued_command are messages typed while the
//     agent worked, which it took in during its turn (since 2.1.291 these
//     are not written as user rows). "queue-operation" rows say what waits
//     meanwhile: enqueue (with the text); the rest say less than what went
//     (dequeue names nothing, and takes what Claude Code puts first, which
//     is not always what came first), so a message stops waiting when it is
//     seen arrive (a person's row with its text), when removed by its text,
//     or put back in the draft (popOne: the latest; popAll, clear).
//   - isSidechain rows are a subagent's own conversation: not shown.
//   - "ai-title" rows hold the title Claude Code gave the session (written
//     again and again), "custom-title" rows the one the person gave it.
//   - A tool result's row also has Claude Code's own account of the call
//     (toolUseResult): the edit it made, the task it created.
//   - What the session runs with (see Meta): the model and the context's
//     size from the latest assistant row, the permission mode from
//     "permission-mode" rows and the person's rows, the branch from any row.
//
// Everything else (file snapshots, API bookkeeping) is skipped.
// Feed it whole lines in order.
type Claude struct {
	sub          bool              // (a subagent's own log: its side-chain rows are its own)
	peers        map[string]string // other sessions that wrote to this one: address → display name only (for SendMessage)
	hasPeers     bool              // any EventPeer or queued item carries its own verified (PeerPID, PeerStart)
	entries      []*Entry
	tools        map[string]toolRef
	rev          int
	seq          int
	aiTitle      string
	myTitle      string     // (the person's, over Claude Code's)
	summaryTitle string     // (fallback from "summary" rows, below custom/ai title)
	firstPrompt  string     // (fallback from first substantive user prompt)
	tasks        []taskItem // the task list as it stands
	meta         Meta
	seenAuto     bool
	seenBypass   bool
	queue        []queuedItem // what waits to be taken in, oldest first
	// imaged: the person's latest messages with pictures, by row, while
	// their pictures may yet be told where they came from; attachedRows:
	// the rows of attachments between (see imageSources).
	imaged       map[string]*Entry
	imagedOrder  []string
	attachedRows map[string]string // uuid → the row it hangs on
	// sourcesWaiting: sources read whose message was not (in a part of the
	// log before the one read: told when that part is put before).
	sourcesWaiting []imageSourceRow
	// running: work set going and left to itself (a command in the
	// background, a subagent on its own), until it is told to have ended;
	// runOrder keeps them as they were set going.
	running    map[string]Running
	endedCmds  map[string]EndedCmd // finished background commands (metadata only) kept from the log
	endedOrder []string
	pendingEnd map[string]pendingEnd    // terminal task_status/TaskStop/untyped notices awaiting start row to classify cmd vs agent
	bgOut      map[string]bgOutputEntry // latest log-captured output per background task ID
	resultAt   string                   // the time of the row whose results are being read
	resultCwd  string                   // the cwd of the row whose results are being read
	lastCwd    string                   // latest cwd observed in the conversation log
	runOrder   []string
	// ranOut: told to have ended before what set it going was read (the
	// log read from its middle, or a notice that came first), with the
	// line it was told on (ranBefore: in a part of the log before this one).
	ranOut map[string]int
	// sentFor: what each subagent was sent off for (by its id), so that one
	// set going again (SendMessage resumes it) says it, not its id.
	sentFor map[string]string
	// resumed: the subagents set going again here (SendMessage): whatever
	// a part of the log before this one says of them is of a run before,
	// over by then — it neither ends this run nor sets that one going.
	resumed map[string]bool
	// lines: the lines read so far, by which ranOut and a call are ordered.
	lines int
	// wrote: the files the agent itself wrote, a shell command's counted.
	// Claude Code says a file changed whenever its modification time did,
	// which is mostly the agent's own doing: only a change it did not
	// make is news (see attached). said: the person's last message, read
	// to tell the files they referred to from the ones a compaction
	// brought back by itself.
	wrote map[string]bool
	said  string
	// notedLast: the file the latest note of them named last, so that one
	// reported twice running is named once even past maxNoted.
	notedLast string
	gone      []goneItem // removed from it, to arrive still (as queued_command): that arrival is of these
	since     int64      // (unix milliseconds) what was queued before was to another process: not kept
	// Skipped counts lines that were not JSON or of no use to the view.
	Skipped int
	orphans map[string]orphan // results whose call is not in what was read (see Prepend)
	trimmed bool              // entries were dropped as old
	// What the part read said itself (a part before it, put before, says
	// only what this one did not): a custom title (even cleared), the whole
	// task list (TodoWrite). The changes made to the list since the last
	// whole one (one task added, one updated) are kept, to be made again: over
	// the list a part before gives, until a whole one is said; over that one
	// (taskBase) once a part before answers a call whose result came after it.
	myTitleSaid, tasksSaid bool
	branchSaid             bool // (a row said the branch, if only that there is none)
	ctxSaid                bool // (the context was said or, by a compaction, made unknown: the part before has no say)
	// lastReq: the model the conversation's latest request went to, and
	// whether it asked for the 1M window (the context-1m beta): read from
	// Claude Code's api-request rows, for Meta's window.
	// sent is also when it went out, for how long the answer to it took
	// (see answered); of the last attempt, where a request was retried.
	lastReq struct {
		model string // (as claudeKey has it)
		wide  bool
		sent  time.Time
	}
	answerID string // the requestId of the answer Meta's Answer is of
	// The turn under way's tokens (Meta's TurnOut): each answer's by its
	// requestId, the most any row of it said, so that an answer is counted
	// once however its rows fall — next to each other or not, in one part of
	// the log or two; turnFolded: what was counted before the map grew past
	// maxTurnAnswers and was folded into a sum; turnBegun: a message of the
	// person's read in this part.
	turnOuts    map[string]int64
	turnSum     int64 // (of turnOuts, kept as it changes)
	turnFolded  int64
	turnBegun   bool
	taskBase    []taskItem
	taskOps     []taskOp
	taskOpsFull bool              // more were made than are kept: the list is not made again (see Prepend)
	late        map[string]taskOp // (while Prepend pairs results: their changes, to be made in their turn)
	tree        rowTree           // what each row hangs on, to tell what a rewind took back (see rewound)
}

// taskOp is a change made to the task list; or (orphan: the result's call
// id), the place of one its call, not read yet, may make, made there once
// the call is read (see Prepend).
type taskOp struct {
	f      func(c *Claude)
	whole  bool // (TodoWrite: the whole list)
	orphan string
}

// maxTaskOps is how many changes to the task list are kept to be made again;
// maxTaskPlaces how many places of results whose call is not read yet.
const (
	maxTaskOps    = 500
	maxTaskPlaces = 4 * maxOrphans
)

type orphan struct {
	b       claudeBlock
	account json.RawMessage
	at      string // (the time of the row it came in)
	cwd     string // (the cwd of the row it came in)
}

type toolRef struct {
	e    *Entry
	t    *Tool
	line int // (the line it was called on)
	// task changes the task list, once the call has come back without an
	// error (TodoWrite, TaskUpdate; TaskCreate from its result).
	task func(c *Claude)
}

type goneItem struct {
	text string // (squashed)
	cut  bool   // its text was cut (see cutMatch)
	at   string // when it was removed
	from string // another session's, which: its arrival is told by that too
}

type queuedItem struct {
	from      string
	note      bool
	raw       string // as the log wrote it (a remove names it so)
	matchText string // normalized peer text (handles origin.Body-enqueued items)
	key       string // queueKey(Text), what its arrival is matched by
	cut       bool   // Text was cut (see cutMatch)
	Queued
}

type taskItem struct {
	id string // (TaskCreate's; none for TodoWrite's)
	Task
}

// maxEntries is how many entries are kept; older ones are dropped (and,
// once some are, no earlier part is put before them: see Prepend).
const maxEntries = 6000

// maxTaskIDs is how many task ids one notice is read for: markers and ones
// already over are among them, so it is not the count of what may be
// taken off the list (maxRunning).
const maxTaskIDs = 8 * maxRunning

// maxOrphans is how many results of calls not seen are kept, for a part of
// the log read later from before (see Prepend): those at the start of the
// part read first.
const maxOrphans = 256

func NewClaude() *Claude {
	return &Claude{tools: map[string]toolRef{}, running: map[string]Running{}, ranOut: map[string]int{}}
}

// NewClaudeSub reads a subagent's own log (subagents/agent-<id>.jsonl):
// all of its rows are of its side chain, which a session's log leaves out.
func NewClaudeSub() *Claude {
	c := NewClaude()
	c.sub = true
	return c
}

// Rev is the revision after the last Feed.
func (c *Claude) Rev() int { return c.rev }

// Title is the session's title: the one the person gave it, else Claude
// Code's ai-title, else summary, else the first substantive user prompt;
// "" when the log read has none.
func (c *Claude) Title() string {
	if c.myTitle != "" {
		return c.myTitle
	}
	if c.aiTitle != "" {
		return c.aiTitle
	}
	if c.summaryTitle != "" {
		return c.summaryTitle
	}
	return c.firstPrompt
}

// EarlierTitle takes the name the person or Claude Code gave the session in a
// part of its log before what was read (its "custom-title" or "ai-title" row),
// unless what was read gives one: that is later, as with Prepend.
func (c *Claude) EarlierTitle(line []byte) {
	var r struct {
		Type        string `json:"type"`
		CustomTitle string `json:"customTitle"`
		AITitle     string `json:"aiTitle"`
	}
	if json.Unmarshal(line, &r) != nil {
		return
	}
	switch r.Type {
	case "custom-title":
		if c.myTitleSaid {
			return
		}
		c.myTitle, c.myTitleSaid = strings.TrimSpace(clip(r.CustomTitle, maxTitle)), true
	case "ai-title":
		if c.aiTitle != "" {
			return
		}
		if t := strings.TrimSpace(clip(r.AITitle, maxTitle)); t != "" {
			c.aiTitle = t
		}
	}
}

// Meta is what the session runs with, as the log read last said it.
func (c *Claude) Meta() Meta {
	m := c.meta
	wide := c.lastReq.model != "" && c.lastReq.model == claudeKey(m.Model) && c.lastReq.wide
	m.Window, m.WindowBy = claudeWindow(m.Model, wide)
	return m
}

// claudeWindow: the context window of a Claude model (by its id, or the
// name /model said it switched to), which Claude Code's log does not say:
// 1M where its requests asked for it (wide: the context-1m beta; the [1m]
// Claude Code puts after an id, "(1M context)" after a name), else the
// model's own. Every model from Opus and Sonnet 4.6 on has 1M (Haiku from
// 5, Fable and Mythos all), older ones 200K; one not known, nothing.
func claudeWindow(model string, wide bool) (int64, string) {
	low := strings.ToLower(strings.TrimSpace(model))
	if wide || strings.HasSuffix(low, "[1m]") || strings.HasSuffix(low, "(1m context)") {
		return 1_000_000, "request"
	}
	key := claudeKey(model)
	if claudeOld.MatchString(key) {
		return 200_000, "model"
	}
	m := claudeModelID.FindStringSubmatch(key)
	if m == nil {
		return 0, ""
	}
	family := m[1] + m[4] + m[7]
	major, _ := strconv.Atoi(m[2] + m[5])
	minor, _ := strconv.Atoi(m[3] + m[6])
	switch {
	case family == "fable" || family == "mythos":
	case family == "haiku" && major < 5:
		return 200_000, "model"
	case (family == "opus" || family == "sonnet") && (major < 4 || major == 4 && minor < 6):
		return 200_000, "model"
	}
	return 1_000_000, "model"
}

// claudeKey: a Claude model's id as one, however it is written: without a
// platform's prefix or suffix (Bedrock's anthropic. and us./eu./global.,
// -v1:0; Vertex's @date), a date, or what Claude Code puts after it ([1m],
// " (1M context)"): what a request named and what its answer did are then
// the same model. (A name as /model says it, lowered.)
func claudeKey(model string) string {
	k := strings.ToLower(strings.TrimSpace(model))
	k = claudeAfter.ReplaceAllString(k, "")
	k = claudePlatform.ReplaceAllString(k, "")
	return claudeDated.ReplaceAllString(k, "")
}

// (claude-opus-5-5, claude-mythos-preview; "opus 5.5", "mythos preview" as
// /model says them. claudeOld: the 3.x ids, family last.)
var (
	claudeModelID  = regexp.MustCompile(`^(?:claude-(opus|sonnet|haiku|fable|mythos)-(\d+)(?:-(\d{1,2}))?|(opus|sonnet|haiku|fable|mythos) (\d+)(?:\.(\d+))?)$|^(?:claude-|)(fable|mythos)\b`)
	claudeOld      = regexp.MustCompile(`^claude-3(?:-[57])?-(?:opus|sonnet|haiku)`)
	claudeAfter    = regexp.MustCompile(`(?:\[[^\]]*\]| \([^)]*\))$`)
	claudePlatform = regexp.MustCompile(`^(?:[a-z]{2,6}\.)?anthropic\.`)
	claudeDated    = regexp.MustCompile(`(?:-\d{8})?(?:-v\d+(?::\d+)?)?(?:@\d{8})?$`)
)

// Queued is what the person sent that waits to be taken in, oldest first.
// (Of the log read: what was queued before the part read is not known.)
// Running is what the agent set going and has not been told has ended.
func (c *Claude) Running() []Running {
	out := make([]Running, 0, len(c.running))
	now := time.Now()
	for _, id := range c.runOrder {
		if r, ok := c.running[id]; ok && (r.until.IsZero() || now.Before(r.until)) {
			out = append(out, r)
		}
	}
	return out
}

// maxEndedCmds bounds how many ended background commands are retained per log.
const maxEndedCmds = 32

// EndedCmds returns finished background commands observed in the conversation
// log (in appearance order, excluding any ID currently running).
func (c *Claude) EndedCmds() []EndedCmd {
	if len(c.endedOrder) == 0 {
		return nil
	}
	out := make([]EndedCmd, 0, len(c.endedOrder))
	for _, id := range c.endedOrder {
		if _, live := c.running[id]; live {
			continue
		}
		if ec, ok := c.endedCmds[id]; ok {
			out = append(out, ec)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// maxMonitorEvent: of what a Monitor's event said, how much is shown in the
// conversation (its whole is in its output, and with the agent).
const maxMonitorEvent = 300

// monitorGrace: how long past its time a Monitor is still taken for going
// (its notice of that may come late).
const monitorGrace = 2 * time.Minute

func (c *Claude) Queued() []Queued {
	var out []Queued
	for _, q := range c.queue {
		x := q.Queued
		x.From, x.Note = q.from, q.note
		out = append(out, x)
	}
	return out
}

// PeerRefs returns all unique verified (PID, Start) peer references present in
// kept EventPeer entries and queued peer messages.
func (c *Claude) PeerRefs() []PeerRef {
	if !c.hasPeers {
		return nil
	}
	var out []PeerRef
	seen := map[PeerRef]struct{}{}
	add := func(pid, start int64) {
		if pid <= 0 || start <= 0 {
			return
		}
		ref := PeerRef{PID: pid, Start: start}
		if _, ok := seen[ref]; ok {
			return
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	for _, e := range c.entries {
		for i := range e.Parts {
			p := &e.Parts[i]
			if p.Event != nil && p.Event.Kind == EventPeer {
				add(p.Event.PeerPID, p.Event.PeerStart)
			}
		}
	}
	for _, q := range c.queue {
		add(q.PeerPID, q.PeerStart)
	}
	return out
}

// ClearQueue forgets what waits.
func (c *Claude) ClearQueue() { c.queue, c.gone = nil, nil }

// QueueSince says when the process the log is read for started (unix
// milliseconds; 0 when not known): what was queued before was to another process
// of the same session (one gone, and resumed) and went with it, so it is
// dropped, and not kept when read.
func (c *Claude) QueueSince(started int64) {
	if started == c.since {
		return
	}
	c.since = started
	// (Removals of the process before: their arrivals are not this one's.)
	gone := c.gone[:0:0]
	for _, g := range c.gone {
		if c.ofNow(g.at) {
			gone = append(gone, g)
		}
	}
	c.gone = gone
	keep := c.queue[:0:0]
	for _, q := range c.queue {
		if c.ofNow(q.Time) {
			keep = append(keep, q)
		}
	}
	c.queue = keep
}

func (c *Claude) ofNow(ts string) bool {
	if c.since <= 0 {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && at.UnixMilli() >= c.since
}

// Tasks is the agent's task list as the log read has it (a task created
// before the part read is not known). Nil when there is none.
func (c *Claude) Tasks() []Task {
	if len(c.tasks) == 0 {
		return nil
	}
	out := make([]Task, len(c.tasks))
	for i, t := range c.tasks {
		out[i] = t.Task
	}
	return out
}

// Feed reads a batch of whole lines (each ending in "\n"; a last line
// without one is ignored). Entries it adds or changes get the next revision.
func (c *Claude) Feed(lines []byte) {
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

// Since copies the entries changed after revision rev, in order.
func (c *Claude) Since(rev int) []Entry { return since(c.entries, rev) }

// LastAssistantReply scans from the tail without copying history.
func (c *Claude) LastAssistantReply() (AssistantReply, bool) { return lastAssistantReply(c.entries) }

// since copies the entries changed after revision rev, in order.
func since(entries []*Entry, rev int) []Entry {
	out := []Entry{}
	for _, e := range entries {
		if e.Rev > rev {
			cp := *e
			cp.Parts = make([]Part, len(e.Parts))
			for i, p := range e.Parts {
				cp.Parts[i] = p
				if p.Tool != nil {
					t := *p.Tool
					cp.Parts[i].Tool = &t
				}
				if p.Noted != nil {
					n := *p.Noted
					n.Paths = append([]string(nil), p.Noted.Paths...)
					cp.Parts[i].Noted = &n
				}
			}
			out = append(out, cp)
		}
	}
	return out
}

// taskSaid notes a change made to the task list: all of it (whole), or one
// change kept to be made again (see taskOps, taskBase).
// Past maxTaskOps, the changes before are not all known any more: none are.
func (c *Claude) taskSaid(op taskOp) {
	if op.whole {
		c.tasksSaid, c.taskOps, c.taskOpsFull = true, nil, false
		c.taskBase = append([]taskItem(nil), c.tasks...)
		return
	}
	if c.taskOpsFull {
		return
	}
	// (A place for a result (op.orphan) counts apart: most are of other tools.)
	n := 0
	for _, o := range c.taskOps {
		if (o.orphan == "") == (op.orphan == "") {
			n++
		}
	}
	if (op.orphan == "" && n >= maxTaskOps) || (op.orphan != "" && n >= maxTaskPlaces) {
		c.taskOps, c.taskOpsFull = nil, true
		return
	}
	c.taskOps = append(c.taskOps, op)
}

// Trimmed says entries were dropped as old: nothing more is put before.
func (c *Claude) Trimmed() bool { return c.trimmed }

// Prepend puts before c's entries those of o, a parser fed the part of the
// log just before the part c was fed: they take Seqs below c's first (as
// low as it takes: they may be negative) and this revision, so a reader
// of Since gets them as changed. A call of o answered in c's part gets its
// result (kept by c, see maxOrphans); one not answered yet is c's to
// answer, as the log goes on. o's own results of calls further back are
// kept for the part before it. Past maxEntries, the oldest of o are left
// out, and Trimmed says so. Of o's state, what c's part did not say itself
// (a title, a custom one, the task list) is taken: the rest is c's later word.
func (c *Claude) Prepend(other Parser) {
	o, ok := other.(*Claude)
	if !ok {
		return
	}
	// (The changes to the task list those results make are made where c
	// read them, among its own: below.)
	late := map[string]taskOp{}
	o.late = late
	for id, r := range c.orphans {
		if _, ok := o.tools[id]; ok {
			o.resultAt = r.at
			o.resultCwd = r.cwd
			o.result(r.b, r.account)
			o.resultAt = ""
			o.resultCwd = ""
			delete(c.orphans, id)
		}
	}
	o.late = nil
	for id, r := range o.orphans {
		if c.orphans == nil {
			c.orphans = map[string]orphan{}
		}
		if len(c.orphans) < maxOrphans {
			c.orphans[id] = r
		}
	}
	// What the part before set going and was never told had ended: its own,
	// unless what was read since says it has ended (or set it going again).
	// What the part before was told had ended, whose start is older still:
	// kept, so that reading that start later does not set it going again.
	// (Of one set going again here, what the part before says is of a run
	// before this one, over by then.)
	for id := range o.ranOut {
		if _, there := o.running[id]; !there && !c.resumed[id] {
			c.endRun(id)
			if _, noted := c.ranOut[id]; noted {
				c.ranOut[id] = 0 // (told before all c read)
			}
			if pe, ok := o.pendingEnd[id]; ok {
				if _, live := c.running[id]; !live {
					if _, done := c.endedCmds[id]; !done {
						if _, has := c.pendingEnd[id]; !has {
							c.notePendingEnd(id, pe)
						}
					}
				}
			}
		}
	}
	for _, id := range o.runOrder {
		r, there := o.running[id]
		if c.resumed[id] {
			continue
		}
		if _, over := c.ranOut[id]; !there || over {
			if there {
				if r.Kind == "cmd" {
					c.resolveEndedCmd(r)
				}
				delete(c.pendingEnd, id)
			}
			delete(c.ranOut, id)
			continue
		}
		if _, 已 := c.running[id]; 已 || len(c.running) >= maxRunning {
			continue
		}
		if newer, ok := c.bgOut[id]; ok && newer.text != "" {
			r.Output, r.OutputCut = newer.text, newer.cut
		}
		c.running[id] = r
		c.runOrder = append([]string{id}, c.runOrder...)
	}
	if len(o.endedOrder) > 0 {
		var earlier []string
		for _, id := range o.endedOrder {
			ec, ok := o.endedCmds[id]
			if !ok {
				continue
			}
			if _, live := c.running[id]; live {
				continue
			}
			if cur, exists := c.endedCmds[id]; exists {
				c.endedCmds[id] = mergeEndedCmd(cur, ec)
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
	for id, entry := range o.bgOut {
		if entry.text == "" {
			continue
		}
		if _, exists := c.bgOut[id]; !exists {
			if c.bgOut == nil {
				c.bgOut = map[string]bgOutputEntry{}
			}
			if len(c.bgOut) < maxRunning*4 {
				c.bgOut[id] = entry
			}
		}
	}
	// What the part before said each subagent was sent off for, and which
	// it set going again (so that a part before that one does not end or
	// revive them either). One set going again here, named by what it was
	// sent now for want of better, is named by what it was sent off for.
	for id, s := range o.sentFor {
		if _, there := c.sentFor[id]; !there {
			c.noteSentFor(id, s)
		}
		if r, there := c.running[id]; there && c.resumed[id] && s != "" {
			r.What = clip(clean(s), maxTitle)
			c.running[id] = r
		}
	}
	for id := range o.resumed {
		c.noteResumed(id)
	}
	// What the part before wrote is the agent's own doing as much (see
	// attached). What it says of files already read stands: an attachment
	// read then was answered by what was known then.
	for p := range o.wrote {
		c.wroteFile(p)
	}
	if len(c.entries) == 0 {
		c.notedLast = o.notedLast // (its last note is the one to go on from)
	}
	if c.aiTitle == "" {
		c.aiTitle = o.aiTitle
	}
	if !c.myTitleSaid {
		c.myTitle, c.myTitleSaid = o.myTitle, o.myTitleSaid
	}
	if c.summaryTitle == "" {
		c.summaryTitle = o.summaryTitle
	}
	if o.firstPrompt != "" {
		c.firstPrompt = o.firstPrompt
	}
	answered := false
	for _, op := range c.taskOps {
		if _, ok := late[op.orphan]; ok && op.orphan != "" {
			answered = true
			break
		}
	}
	if !c.taskOpsFull && (!c.tasksSaid || answered) {
		// (Over the list before, or the whole one c's part said, the changes
		// made since, in order.)
		ops := c.taskOps
		if c.tasksSaid {
			c.tasks, c.taskOps = append([]taskItem(nil), c.taskBase...), nil
		} else {
			c.tasks, c.tasksSaid, c.taskBase, c.taskOps, c.taskOpsFull = o.tasks, o.tasksSaid, o.taskBase, o.taskOps, o.taskOpsFull
		}
		for _, op := range ops {
			if l, ok := late[op.orphan]; ok && op.orphan != "" {
				op = l
			}
			if op.f != nil {
				op.f(c)
			}
			c.taskSaid(op)
		}
	}
	// (What the session ran with, as the part before last said it, where
	// c's part did not say.)
	if c.meta.Model == "" {
		c.meta.Model = o.meta.Model
	}
	if c.meta.Mode == "" {
		c.meta.Mode = o.meta.Mode
	}
	c.seenAuto = c.seenAuto || o.seenAuto
	c.seenBypass = c.seenBypass || o.seenBypass
	if c.meta.Effort == "" {
		c.meta.Effort = o.meta.Effort
	}
	if c.meta.Version == "" {
		c.meta.Version = o.meta.Version
	}
	if !c.branchSaid {
		c.meta.Branch, c.branchSaid = o.meta.Branch, o.branchSaid
	}
	if !c.ctxSaid {
		c.meta.Context, c.ctxSaid = o.meta.Context, o.ctxSaid
	}
	if c.meta.Cost == nil {
		c.meta.Cost = o.meta.Cost // (running totals: the later stands, never added to)
	}
	if c.meta.Answer == nil {
		// (Of the latest answer read: the later part's stands. Its requestId
		// with it, so that a further row of it read after is the same answer.)
		c.meta.Answer, c.answerID = o.meta.Answer, o.answerID
	}
	// (The turn under way begun before c's part: o's answers of it counted
	// too — the one c's part begins with once, where o's part ends in it.)
	if !c.turnBegun {
		c.turnFolded += o.turnFolded
		for id, out := range o.turnOuts {
			// (Kept apart while there is room, or where c's part has it; else
			// counted in the folded sum: never folding c's own, the latest — its
			// further rows, read after, are still the same answer. Review, 11-26.)
			if _, ok := c.turnOuts[id]; ok || len(c.turnOuts) < maxTurnAnswers {
				c.turnOut(id, out)
			} else {
				c.turnFolded += out
			}
		}
		c.turnBegun = o.turnBegun
		c.meta.TurnOut = c.turnTotal()
	}
	if c.lastReq.model == "" {
		// (Its sent comes along: of no use here, as the rows of this part
		// have been read already, and the model is what it is kept for.)
		c.lastReq = o.lastReq
	}
	// (Pictures: the sources waiting — c's, o's own — tried with both parts'
	// messages and attachments, all of them; then what is still to be told
	// kept, within bounds, the sources from as far up as they now go.)
	var waiting []imageSourceRow
	for _, w := range append(c.sourcesWaiting, o.sourcesWaiting...) {
		at := c.up(o.up(w.at, c.attachedRows), o.attachedRows)
		e, of := c.imaged[at], c
		if e == nil {
			e, of = o.imaged[at], o
		}
		if e != nil && c.linkImages(e, w.paths) {
			of.told(at)
		} else if len(waiting) < maxImaged {
			waiting = append(waiting, imageSourceRow{at: at, paths: w.paths})
		}
	}
	c.sourcesWaiting = waiting
	for i := len(o.imagedOrder) - 1; i >= 0; i-- { // (the latest of o's first: they are the nearer)
		id := o.imagedOrder[i]
		if e := o.imaged[id]; e != nil && len(c.imaged) < maxImaged {
			if c.imaged == nil {
				c.imaged = map[string]*Entry{}
			}
			c.imaged[id] = e
			c.imagedOrder = append([]string{id}, c.imagedOrder...)
		}
	}
	for id, up := range o.attachedRows {
		if c.attachedRows == nil {
			c.attachedRows = map[string]string{}
		}
		if len(c.attachedRows) < maxAttachedRows {
			c.attachedRows[id] = up
		}
	}
	if o.hasPeers {
		c.hasPeers = true
	}
	if len(o.peers) > 0 {
		if c.peers == nil {
			c.peers = map[string]string{}
		}
		for addr, name := range o.peers {
			if len(c.peers) >= maxPeers {
				break
			}
			if _, exists := c.peers[addr]; !exists {
				c.peers[addr] = name
			}
		}
	}
	// (What c's rewinds into o's part took back, there and here.)
	mine := c.treeBefore(o)
	add := o.entries
	if room := max(0, maxEntries-len(c.entries)); len(add) > room {
		add = add[len(add)-room:]
		c.trimmed = true
	}
	// o's calls still to be answered: of the entries put before (and, as in
	// trim, those that change the task list, whose entry was left out).
	kept := make(map[*Entry]bool, len(add))
	for _, e := range add {
		kept[e] = true
	}
	if c.tools == nil {
		c.tools = map[string]toolRef{}
	}
	for id, ref := range o.tools {
		if _, ok := c.tools[id]; !ok && (kept[ref.e] || ref.task != nil || ref.t.Name == "TaskCreate") {
			c.tools[id] = ref
		}
	}
	if len(add) > 0 || len(mine) > 0 {
		c.rev++
	}
	for _, e := range mine {
		e.Rev = c.rev
	}
	if len(add) == 0 {
		return
	}
	first := c.seq + 1
	if len(c.entries) > 0 {
		first = c.entries[0].Seq
	}
	for i, e := range add {
		e.Seq = first - len(add) + i
		e.Rev = c.rev
	}
	c.entries = append(append([]*Entry(nil), add...), c.entries...)
}

// First is the Seq of the oldest entry kept (0 when there are none).
func (c *Claude) First() int {
	if len(c.entries) == 0 {
		return 0
	}
	return c.entries[0].Seq
}

func (c *Claude) trim() {
	if n := len(c.entries) - maxEntries; n > 0 {
		c.trimmed = true
		for _, e := range c.entries[:n] {
			for _, p := range e.Parts {
				// (A log that reuses an id has the map point at the later call.
				// One that changes the task list stays, to be answered: the
				// list is not the entries'.)
				if p.Tool == nil {
					continue
				}
				if ref, ok := c.tools[p.Tool.ID]; ok && ref.t == p.Tool && ref.task == nil && p.Tool.Name != "TaskCreate" {
					delete(c.tools, p.Tool.ID)
				}
			}
		}
		c.entries = append([]*Entry(nil), c.entries[n:]...)
	}
}

type claudeRow struct {
	Type             string          `json:"type"`
	UUID             string          `json:"uuid"`
	ParentUUID       json.RawMessage `json:"parentUuid"`        // (null on a row hanging on none; absent in logs that keep no tree)
	LogicalParent    string          `json:"logicalParentUuid"` // (across a compaction, where parentUuid is empty)
	Retracted        []string        `json:"retractedMessageUuids"`
	Timestamp        string          `json:"timestamp"`
	Cwd              string          `json:"cwd"`
	IsMeta           bool            `json:"isMeta"`
	IsSidechain      bool            `json:"isSidechain"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	PromptSource     string          `json:"promptSource"`
	Origin           *claudeOrigin   `json:"origin"`
	AITitle          string          `json:"aiTitle"`
	CustomTitle      string          `json:"customTitle"`
	Summary          string          `json:"summary"`
	ToolUseResult    json.RawMessage `json:"toolUseResult"`
	Subtype          string          `json:"subtype"`
	Operation        string          `json:"operation"` // (queue-operation rows)
	Content          json.RawMessage `json:"content"`   // (system rows)
	GitBranch        *string         `json:"gitBranch"` // (present and empty: not on a branch)
	Version          string          `json:"version"`
	PermissionMode   string          `json:"permissionMode"`
	Effort           string          `json:"effort"` // (assistant rows: how hard it was asked to think)
	// (api-request rows: what a request to the model asked for.)
	QuerySource string `json:"querySource"`
	Params      *struct {
		Model string          `json:"model"`
		Betas json.RawMessage `json:"betas"` // (looked through, not read into a list: it may be long)
	} `json:"params"`
	// What went wrong, on the rows that say so (see trouble).
	// (system rows of a compaction, a scheduled task's turn, a retry: each
	// read on its own, so one of an unlooked-for kind costs only itself)
	CompactMetadata json.RawMessage `json:"compactMetadata"`
	Prompt          json.RawMessage `json:"prompt"`
	TaskKind        json.RawMessage `json:"taskKind"`
	TurnOrigin      json.RawMessage `json:"turnOrigin"`
	// (an assistant row Claude Code wrote of an error: the plan's usage limit reached)
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Level             json.RawMessage `json:"level"` // (an informational's: notice, warning)
	QuotaLimits       json.RawMessage `json:"quotaLimits"`
	RetryAttempt      json.RawMessage `json:"retryAttempt"`
	MaxRetries        json.RawMessage `json:"maxRetries"`
	// (cost-state rows: what the session used so far)
	TotalCostUSD        float64         `json:"totalCostUSD"`
	TotalAPIDuration    int64           `json:"totalAPIDuration"`
	TotalLinesAdded     int64           `json:"totalLinesAdded"`
	TotalLinesRemoved   int64           `json:"totalLinesRemoved"`
	TotalDuration       int64           `json:"totalDuration"`
	DurationMs          int64           `json:"durationMs"`
	StartTime           int64           `json:"startTime"`
	ModelUsage          json.RawMessage `json:"modelUsage"`
	HasUnknownModelCost bool            `json:"hasUnknownModelCost"`
	RetryInMs           json.RawMessage `json:"retryInMs"`

	OriginalModel         string   `json:"originalModel"`
	FallbackModel         string   `json:"fallbackModel"`
	APIRefusalExplanation string   `json:"apiRefusalExplanation"`
	RequestID             string   `json:"requestId"`
	HookErrors            []string `json:"hookErrors"`
	PreventedContinuation bool     `json:"preventedContinuation"`
	// Error is an object on the rows that carry one, and a word on others
	// ("error":"rate_limit", with what was said in the message): read as
	// it comes, so neither kind costs the row it is on.
	Error   json.RawMessage `json:"error"`
	Message *struct {
		Content    json.RawMessage `json:"content"`
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Usage      *struct {
			Input      int64 `json:"input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			// Output is the whole answer's, thinking among it, and the
			// same on every row of one answer (see answered).
			Output int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
	Attachment *struct {
		Type        string          `json:"type"`
		Prompt      json.RawMessage `json:"prompt"`
		CommandMode string          `json:"commandMode"`
		IsMeta      bool            `json:"isMeta"`
		// A file this one is about: its whole path (Filename for a file
		// that changed or was referred to, Path for a folder) and the
		// path as Claude Code shows it.
		Filename    string `json:"filename"`
		Path        string `json:"path"`
		DisplayPath string `json:"displayPath"`
		// The model the session runs with, as Claude Code tells the agent
		// at its start (before any answer has named one).
		Identity *struct {
			ModelID       string `json:"modelId"`
			MarketingName string `json:"marketingName"`
		} `json:"identity"`
		// A hook of the person's this one is about: which it is, what it
		// said, and what became of it.
		HookName   string `json:"hookName"`
		HookEvent  string `json:"hookEvent"`
		Stderr     string `json:"stderr"`
		ExitCode   int    `json:"exitCode"`
		TimedOut   bool   `json:"timedOut"`
		TimeoutMs  int64  `json:"timeoutMs"`
		DurationMs int64  `json:"durationMs"`
		// Background work this one is about (a "task_status" row): which,
		// how it stands, and the latest it has said of itself.
		TaskID       string `json:"taskId"`
		Status       string `json:"status"`
		DeltaSummary string `json:"deltaSummary"`
		Description  string `json:"description"`
		Timestamp    string `json:"timestamp"`
		// (goal_status: /goal's condition set, or judged)
		Met       json.RawMessage `json:"met"`
		Sentinel  json.RawMessage `json:"sentinel"`
		Condition json.RawMessage `json:"condition"`
		Reason    json.RawMessage `json:"reason"`
	} `json:"attachment"`
}

type claudeOrigin struct {
	Kind                  string          `json:"kind"`
	From                  string          `json:"from"`
	VerifiedPeerPID       json.RawMessage `json:"verifiedPeerPid"`
	VerifiedPeerProcStart json.RawMessage `json:"verifiedPeerProcStart"`
	MsgID                 string          `json:"msg_id"`
	Name                  string          `json:"name"`
	FromMode              string          `json:"fromMode"`
	Body                  string          `json:"body"`
}

// rawPositiveInt64 parses a positive base-10 integer from a JSON number or
// quoted decimal string (e.g. 530048 or "193322812"). Returns 0 otherwise.
func rawPositiveInt64(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0
			}
		}
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// ClaudeThinkingTag extracts the thinking-block kind ("narration", "thinking",
// etc.) from a Claude Code thinking block's base64-encoded protobuf signature:
// field 2 (length-delimited) -> field 1 (length-delimited) -> field 8 (string).
// Any missing, malformed, truncated, or unparseable input returns "".
func ClaudeThinkingTag(sig string) string {
	sig = strings.TrimSpace(sig)
	if sig == "" {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(sig, "="))
		if err != nil {
			return ""
		}
	}
	f2, ok := protoLengthDelimited(b, 2)
	if !ok {
		return ""
	}
	f1, ok := protoLengthDelimited(f2, 1)
	if !ok {
		return ""
	}
	f8, ok := protoLengthDelimited(f1, 8)
	if !ok || !utf8.Valid(f8) {
		return ""
	}
	return string(f8)
}

// protoLengthDelimited scans a protobuf message for the first length-delimited
// field with field number want, returning its payload bytes without panicking
// on truncated, overflowed, or malformed wire input.
func protoLengthDelimited(b []byte, want uint64) ([]byte, bool) {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, false
		}
		b = b[n:]
		fieldNum := tag >> 3
		wireType := tag & 7
		if fieldNum == 0 {
			return nil, false
		}
		switch wireType {
		case 0: // varint
			_, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, false
			}
			b = b[n:]
		case 1: // 64-bit
			if len(b) < 8 {
				return nil, false
			}
			b = b[8:]
		case 2: // length-delimited
			ln, n := binary.Uvarint(b)
			if n <= 0 || ln > uint64(len(b)-n) {
				return nil, false
			}
			b = b[n:]
			val := b[:ln]
			b = b[ln:]
			if fieldNum == want {
				return val, true
			}
		case 5: // 32-bit
			if len(b) < 4 {
				return nil, false
			}
			b = b[4:]
		default:
			return nil, false
		}
	}
	return nil, false
}

func (c *Claude) line(b []byte) {
	c.lines++
	var r claudeRow
	if json.Unmarshal(b, &r) != nil || (r.IsSidechain && !c.sub) {
		c.Skipped++
		return
	}
	if r.GitBranch != nil {
		// ("HEAD": Claude Code's word where there is no branch — a folder
		// that is no repository, a commit checked out —: none.)
		br := *r.GitBranch
		if br == "HEAD" {
			br = ""
		}
		c.meta.Branch, c.branchSaid = clip(br, maxMeta), true
	}
	if v := strings.TrimSpace(r.Version); v != "" {
		c.meta.Version = clip(v, maxMeta)
	}
	switch r.Type {
	case "user", "assistant", "attachment", "system":
		var parent string
		_ = json.Unmarshal(r.ParentUUID, &parent)
		if parent == "" {
			parent = r.LogicalParent
		}
		c.tree.add(clip(r.UUID, maxID), clip(parent, maxID))
		c.tree.curRoot = parent == "" && string(r.ParentUUID) == "null"
	default:
		c.tree.cur = -1
	}
	switch r.Type {
	case "user":
		if r.Message != nil {
			c.user(&r)
			return
		}
	case "assistant":
		if r.Message != nil {
			c.assistant(&r)
			return
		}
	case "attachment":
		c.attachedRow(&r)
		if a := r.Attachment; a != nil {
			if a.Type == "queued_command" && !a.IsMeta {
				c.queued(&r)
				return
			}
			if a.Type == "goal_status" {
				if ev := goalOf(a.Met, a.Sentinel, a.Condition, a.Reason); ev != nil {
					c.add(&r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
				}
				return
			}
			if c.attached(&r) {
				return
			}
		}
	case "api-request":
		c.request(&r)
		return
	case "cost-state":
		c.meta.Cost = costOf(&r)
		return
	case "ai-title":
		if t := strings.TrimSpace(clip(r.AITitle, maxTitle)); t != "" {
			c.aiTitle = t
		}
		return
	case "custom-title":
		c.myTitle = strings.TrimSpace(clip(r.CustomTitle, maxTitle))
		c.myTitleSaid = true
		return
	case "summary":
		if t := strings.TrimSpace(clip(clean(firstLineOf(r.Summary)), maxTitle)); t != "" {
			c.summaryTitle = t
		}
		return
	case "permission-mode":
		c.setMode(r.PermissionMode)
		return
	case "queue-operation":
		c.queueOp(&r)
		return
	case "system":
		if r.Subtype == "local_command" {
			var s string
			if json.Unmarshal(r.Content, &s) == nil {
				if text, ok := slashCommand(s); ok {
					c.add(&r, RoleUser, []Part{textPart(KindText, text)})
					if n := len(c.entries); n > 0 && c.entries[n-1].ID == clip(r.UUID, maxID) {
						c.entries[n-1].RewindDisplay = clip(clean(text), 1024)
					}
				}
			}
			return
		}
		if r.Subtype == "turn_duration" {
			c.turnOver(r.Timestamp)
			if r.DurationMs > 0 {
				for i := len(c.entries) - 1; i >= 0; i-- {
					e := c.entries[i]
					if e.Gone {
						continue
					}
					if e.Role == RoleUser && !e.Mid {
						break
					}
					if e.Role == RoleAssistant {
						e.DurationMs = r.DurationMs
						e.Rev = c.rev
						break
					}
				}
			}
		}
		if len(r.Retracted) > 0 { // (an answer the model's safeguards stopped, withdrawn as another model answers)
			c.withdraw(r.Retracted)
		}
		if t := c.systemTrouble(&r); t != nil {
			c.add(&r, RoleNote, []Part{{Kind: KindTrouble, Trouble: t}})
			return
		}
		if ev := systemEvent(&r); ev != nil {
			c.add(&r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
			return
		}
	}
	c.Skipped++
}

func (c *Claude) add(r *claudeRow, role string, parts []Part) {
	if len(parts) == 0 {
		return
	}
	if len(parts) > maxParts {
		parts = append([]Part(nil), parts[:maxParts]...)
	}
	c.seq++
	id := clip(r.UUID, maxID)
	// (Gone as it comes: it hangs on a row taken back.)
	c.entries = append(c.entries, &Entry{Seq: c.seq, Rev: c.rev, ID: id, Role: role, Time: clip(r.Timestamp, 64), Parts: parts, Gone: id != "" && c.tree.dead[id]})
	e := c.entries[len(c.entries)-1]
	pictures := false
	for i := range e.Parts {
		if t := e.Parts[i].Tool; t != nil && t.ID != "" {
			c.tools[t.ID] = toolRef{e: e, t: t, line: c.lines}
		}
		pictures = pictures || e.Parts[i].Kind == KindImage
	}
	if role == RoleUser && pictures && id != "" {
		if c.imaged == nil {
			c.imaged = map[string]*Entry{}
		}
		c.imaged[id] = e
		c.imagedOrder = append(c.imagedOrder, id)
		if len(c.imagedOrder) > maxImaged {
			delete(c.imaged, c.imagedOrder[0])
			c.imagedOrder = c.imagedOrder[1:]
		}
	}
}

// attachedRow keeps where an attachment's row hangs, for imageSources.
func (c *Claude) attachedRow(r *claudeRow) {
	var parent string
	_ = json.Unmarshal(r.ParentUUID, &parent)
	if r.UUID == "" || parent == "" {
		return
	}
	if c.attachedRows == nil || len(c.attachedRows) >= maxAttachedRows {
		c.attachedRows = map[string]string{} // (forgotten all at once: few are wanted, and only of late)
	}
	c.attachedRows[clip(r.UUID, maxID)] = clip(parent, maxID)
}

// imagePath is a picture's file as an agent told it, if it is a path the
// page can ask for: absolute, of no control characters, not too long.
func imagePath(p string) string {
	if !strings.HasPrefix(p, "/") || len(p) > maxImagePath || strings.IndexFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return ""
	}
	return p
}

// imageSourceRow is a source row's paths, and the row its chain of
// attachments ended at, not read yet.
type imageSourceRow struct {
	at    string
	paths []string
}

// told forgets a message whose pictures were told their files.
func (c *Claude) told(id string) {
	delete(c.imaged, id)
	for i, x := range c.imagedOrder {
		if x == id {
			c.imagedOrder = append(c.imagedOrder[:i:i], c.imagedOrder[i+1:]...)
			break
		}
	}
}

// linkImages gives e's pictures their files, if as many as it has.
func (c *Claude) linkImages(e *Entry, paths []string) bool {
	var at []int
	for i := range e.Parts {
		if e.Parts[i].Kind == KindImage {
			at = append(at, i)
		}
	}
	if len(paths) == 0 || len(paths) != len(at) {
		return false
	}
	for k, i := range at {
		e.Parts[i].Path = imagePath(paths[k])
	}
	e.Rev = c.rev
	return true
}

// up follows a row up through the attachments' rows (of c's part, and
// also of another's) to the first row that is not one.
func (c *Claude) up(id string, also map[string]string) string {
	for n := 0; n < 32; n++ {
		p, ok := c.attachedRows[id]
		if !ok {
			if p, ok = also[id]; !ok {
				return id
			}
		}
		id = p
	}
	return id
}

// imageSources gives the pictures of a message of the person's the files
// they came from. Claude Code, given a picture's path, writes a row of its
// own (isMeta) of "[Image: source: <path>]" texts, a picture each in
// order, hanging on that message through the attachments it put between
// (of this machine's logs, all 300 such rows; the count always the
// message's pictures'). Where the count is not the same, none is taken;
// a path not absolute is left out, its picture keeping its place.
func (c *Claude) imageSources(r *claudeRow) {
	var texts []string
	var s string
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &s) == nil {
		texts = []string{s}
	} else if json.Unmarshal(r.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
	}
	var paths []string
	for _, t := range texts {
		if m := imageSource.FindStringSubmatch(strings.TrimSpace(t)); m != nil {
			paths = append(paths, m[1])
		}
	}
	if len(paths) == 0 {
		return
	}
	var parent string
	_ = json.Unmarshal(r.ParentUUID, &parent)
	at := c.up(parent, nil)
	if e := c.imaged[at]; e != nil {
		if c.linkImages(e, paths) {
			c.told(at)
		}
		return
	}
	// (Its message not read: of the part before, maybe.)
	if at != "" && len(c.sourcesWaiting) < maxImaged {
		c.sourcesWaiting = append(c.sourcesWaiting, imageSourceRow{at: clip(at, maxID), paths: paths})
	}
}

func isPeerOrigin(o *claudeOrigin) bool {
	return o != nil && o.Kind == "peer"
}

func hasCompletePeerOrigin(o *claudeOrigin) bool {
	return isPeerOrigin(o) && rawPositiveInt64(o.VerifiedPeerPID) > 0 && rawPositiveInt64(o.VerifiedPeerProcStart) > 0
}

const peerEnvelopePrefix = "Another Claude session sent a message:"

// crossSessionEnvelope returns the substring beginning at <cross-session-message
// ONLY when the XML envelope appears at the start of s (allowing leading
// whitespace, or Claude Code's fixed "Another Claude session sent a message:"
// header line immediately before it). Mid-body example tags are treated as
// ordinary text and return ("", false).
func crossSessionEnvelope(s string) (string, bool) {
	t := strings.TrimLeftFunc(s, unicode.IsSpace)
	if strings.HasPrefix(t, "<cross-session-message") {
		return t, true
	}
	if rest, ok := strings.CutPrefix(t, peerEnvelopePrefix); ok {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if strings.HasPrefix(rest, "<cross-session-message") {
			return rest, true
		}
	}
	return "", false
}

func normPeerQueueText(s string) string {
	if i := strings.Index(s, relayedMark); i >= 0 {
		s = s[:i]
	}
	return clean(blankEnds(strings.TrimSpace(s)))
}

func extractCrossSessionAttr(re *regexp.Regexp, s string) (string, bool) {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return clip(m[1], maxMeta), true
	}
	return clip(m[2], maxMeta), true
}

// peerAddrMismatch reports whether a leading XML <cross-session-message ...>
// envelope is present and either lacks a parseable non-empty from attribute or
// disagrees with origin.from. When true, verified (pid, start) must be discarded.
func peerAddrMismatch(s string, o *claudeOrigin) bool {
	if !isPeerOrigin(o) {
		return false
	}
	env, ok := crossSessionEnvelope(s)
	if !ok {
		return false
	}
	xmlAddr, ok := extractCrossSessionAttr(crossSessionAddr, env)
	if !ok || xmlAddr == "" {
		return true
	}
	originAddr := clip(o.From, maxMeta)
	return originAddr != "" && xmlAddr != originAddr
}

func extractClaudeText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []claudeBlock
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (c *Claude) user(r *claudeRow) {
	// (A message of the person's, not a tool's result, tells by where it
	// hangs of a rewind. Not one Claude Code wrote itself (isMeta): /exit's
	// caveat hangs where the message before the last does, and the session
	// resumed goes on from that last one.)
	if r.IsMeta || isPeerOrigin(r.Origin) {
		if r.IsMeta {
			c.imageSources(r)
			// Some Claude Code builds write "[Request interrupted by user...]" as an
			// isMeta user row; preserve it as RoleNote so the interrupted marker still shows.
			if s := strings.TrimSpace(extractClaudeText(r.Message.Content)); strings.HasPrefix(s, "[Request interrupted by user") && strings.HasSuffix(s, "]") && len(s) < 80 {
				c.add(r, RoleNote, []Part{textPart(KindText, s)})
				return
			}
		}
		// (Not shown. But one Claude Code sent on its own may be what waited:
		// another session's message, a scheduled task's prompt, which it
		// writes so when it takes them in — the waiting is over.)
		if r.PromptSource == "system" || isPeerOrigin(r.Origin) {
			s := extractClaudeText(r.Message.Content)
			if s != "" || isPeerOrigin(r.Origin) {
				c.metaArrived(s, r.Origin)
			}
			// (Another session's message, taken in: shown where it came,
			// whose and its words — 11-15, gone from sight once it was no
			// longer waiting, the turn it set going told by nothing.)
			if ev := c.peerOf(s, r.Origin); ev != nil {
				c.add(r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
			}
		}
		return
	}
	c.setMode(r.PermissionMode)
	var s string
	if json.Unmarshal(r.Message.Content, &s) == nil {
		c.rewound()
		n, notice := noticeOf(s)
		if notice {
			c.ended(n, r.Timestamp)
		}
		if r.IsCompactSummary {
			c.compacted()
			c.add(r, RoleSummary, []Part{textPart(KindText, compactSummaryText(s))})
			return
		}
		if sh, ok := shellOutput(s); ok {
			if sh != nil { // (nothing printed: nothing shown, not its empty tags)
				c.add(r, RoleNote, []Part{{Kind: KindShell, Shell: sh}})
			}
			return
		}
		if ev := taskEnded(n); ev != nil {
			c.add(r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
			return
		}
		role, text := classifyUserText(s)
		if role == "" {
			return
		}
		if role == RoleNote {
			c.modelSet(text)
		}
		if role == RoleUser && word(r.TurnOrigin) == "scheduled" {
			c.scheduledTurn(r, text)
			return
		}
		if role == RoleUser && r.PromptSource == "system" {
			role = RoleNote
		}
		c.add(r, role, []Part{textPart(KindText, text)})
		if role == RoleUser {
			if n := len(c.entries); n > 0 && c.entries[n-1].ID == clip(r.UUID, maxID) {
				if disp, ok := claudeDisplayForString(s, text); ok {
					c.entries[n-1].RewindDisplay = clip(disp, 1024)
				} else {
					c.entries[n-1].NoRewind = true
				}
			}
			c.turnBegins()
			// (A shell command the person typed with "!": shown so, it waited
			// as the command alone.)
			if strings.Contains(s, "<bash-input>") {
				c.arrived(arrivalOf(strings.TrimPrefix(text, "! ")))
			} else {
				c.arrived(arrivalOf(text))
			}
			c.wasSaid(text)
			if c.firstPrompt == "" {
				if cleaned := CleanPromptTitle(text); cleaned != "" {
					c.firstPrompt = clip(clean(cleaned), maxTitle)
				}
			}
		}
		return
	}
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return
	}
	// (Claude Code's account of the call is the row's: of its one result.)
	results := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		}
	}
	if results == 0 {
		c.rewound()
	}
	images := false
	for _, b := range blocks {
		images = images || b.Type == "image"
	}
	var parts, notes []Part
	pics := 0 // (the pictures of the row so far: which one each is, to be had again, ImageOf)
	if cwd := strings.TrimSpace(clip(clean(r.Cwd), maxDetail)); cwd != "" {
		c.lastCwd = cwd
	}
	c.resultAt = clip(r.Timestamp, 64)
	c.resultCwd = strings.TrimSpace(clip(clean(r.Cwd), maxDetail))
	defer func() { c.resultAt, c.resultCwd = "", "" }()
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			if results == 1 {
				c.result(b, r.ToolUseResult)
			} else {
				c.result(b, nil)
			}
		case "text":
			if n, notice := noticeOf(b.Text); notice {
				c.ended(n, r.Timestamp)
				if ev := taskEnded(n); ev != nil {
					notes = append(notes, Part{Kind: KindEvent, Event: ev})
					continue
				}
			}
			if sh, ok := shellOutput(b.Text); ok {
				if sh != nil {
					notes = append(notes, Part{Kind: KindShell, Shell: sh})
				}
				continue
			}
			switch role, text := classifyUserText(b.Text); role {
			case RoleUser:
				if images {
					text = noImageTokens(text)
				}
				if text != "" {
					parts = append(parts, textPart(KindText, text))
				}
			case RoleNote:
				c.modelSet(text)
				notes = append(notes, textPart(KindText, text))
			}
		case "image":
			parts = append(parts, Part{Kind: KindImage, From: imageFrom(r.UUID, pics)})
			pics++
		}
	}
	if r.IsCompactSummary { // (the summary written as a session was compacted, as blocks)
		c.compacted()
		for i := range parts {
			if parts[i].Kind == KindText {
				parts[i].Text = compactSummaryText(parts[i].Text) // (its wrapping off, as the string's)
			}
		}
		c.add(r, RoleSummary, parts)
		return
	}
	role := RoleUser
	if results == 0 && len(parts) > 0 && word(r.TurnOrigin) == "scheduled" {
		c.scheduledTurn(r, partsText(parts))
		c.add(r, RoleNote, notes)
		return
	}
	if r.PromptSource == "system" {
		role = RoleNote
	}
	c.add(r, role, parts)
	if role == RoleUser && len(parts) > 0 {
		if n := len(c.entries); n > 0 && c.entries[n-1].ID == clip(r.UUID, maxID) {
			if disp := claudeDisplayForBlocks(blocks); len(disp) > 0 {
				c.entries[n-1].RewindDisplay = clip(disp[0], 1024)
			} else {
				c.entries[n-1].NoRewind = true
			}
		}
		c.turnBegins()
		c.arrived(arrivalOfParts(parts))
		said := partsText(parts)
		c.wasSaid(said)
		if c.firstPrompt == "" && said != "" {
			if cleaned := CleanPromptTitle(said); cleaned != "" {
				c.firstPrompt = clip(clean(cleaned), maxTitle)
			}
		}
	}
	c.add(r, RoleNote, notes) // (Claude Code's own word that it was stopped, say)
}

func (c *Claude) queueOp(r *claudeRow) {
	var s string
	_ = json.Unmarshal(r.Content, &s)
	switch r.Operation {
	case "enqueue":
		// What waits there is the person's message, another session's
		// agent writing to this one, or a notice from the harness; what
		// belongs to no one of these (a background task's notice) is not
		// shown at all.
		text, from, note := queuedTextWithOrigin(s, r.Origin)
		if text != "" && c.ofNow(r.Timestamp) {
			q := queuedItem{raw: s, from: from, note: note}
			if note && from != "" {
				q.matchText = normPeerQueueText(text)
			}
			q.Text, q.cut = cut(clean(blankEnds(text)), maxText)
			q.key = queueKey(q.Text)
			q.Time = clip(r.Timestamp, 64)
			// Only attach verified (pid, start) when this queue record itself
			// carries complete verified peer origin fields and its leading XML
			// envelope address (if present) agrees with origin.from.
			if hasCompletePeerOrigin(r.Origin) && !peerAddrMismatch(s, r.Origin) {
				q.PeerPID = rawPositiveInt64(r.Origin.VerifiedPeerPID)
				q.PeerStart = rawPositiveInt64(r.Origin.VerifiedPeerProcStart)
				c.hasPeers = true
			}
			c.queue = append(c.queue, q)
			if n := len(c.queue) - maxQueue; n > 0 {
				c.queue = append([]queuedItem(nil), c.queue[n:]...)
			}
		}
	case "remove":
		_, envOK := crossSessionEnvelope(s)
		peerRemove := isPeerOrigin(r.Origin) || envOK
		var remText, remFrom string
		if peerRemove {
			remText, remFrom, _ = queuedTextWithOrigin(s, r.Origin)
			remText = normPeerQueueText(remText)
		}
		for i, q := range c.queue {
			matched := false
			if peerRemove {
				// Peer removals ONLY match peer queue items, never human user
				// queued messages even when their raw text is identical.
				if !q.note || q.from == "" {
					continue
				}
				fromOK := remFrom == "" || remFrom == "?" || q.from == remFrom
				if fromOK {
					qMatch := q.matchText
					if qMatch == "" {
						qMatch = normPeerQueueText(bodyAfterTag(q.raw, "cross-session-message"))
					}
					matched = sameCrossSession(q, s) || (remText != "" && qMatch == remText) || (s != "" && q.raw == s)
				}
			} else {
				// Non-peer removals never delete peer queued items.
				if q.from != "" {
					continue
				}
				matched = q.raw == s
			}
			if matched {
				c.queue = append(c.queue[:i:i], c.queue[i+1:]...)
				c.gone = append(c.gone, goneItem{q.key, q.cut, clip(r.Timestamp, 64), q.from})
				if n := len(c.gone) - maxQueue; n > 0 {
					c.gone = append([]goneItem(nil), c.gone[n:]...)
				}
				break
			}
		}
	case "popOne":
		if n := len(c.queue); n > 0 {
			c.queue = c.queue[:n-1]
		}
	case "popAll", "clear":
		c.queue = nil
	}
}

// bodyAfterTag: what follows an opening tag, without the tag and its
// attributes, and without its closing tag where there is one (the harness
// writes some of these open-ended).
func bodyAfterTag(s, tag string) string {
	i := strings.Index(s, "<"+tag)
	if i < 0 {
		return strings.TrimSpace(s)
	}
	j := strings.IndexByte(s[i:], '>')
	if j < 0 {
		return strings.TrimSpace(s)
	}
	body := s[i+j+1:]
	if k := strings.LastIndex(body, "</"+tag+">"); k >= 0 {
		body = body[:k]
	}
	return strings.TrimSpace(body)
}

// relayedMark: Claude Code's mark, after another session's words, that the
// session may pass on what others wrote (a paragraph of its own follows).
const relayedMark = "<artifact-content-authored-by-others/>"

// peerWords: another session's words, its envelope off, and Claude Code's
// note of words relayed (the mark and its paragraph, at their end) taken off
// as well, and whether there was one.
func peerWords(s string) (string, bool) {
	body := bodyAfterTag(s, "cross-session-message")
	if i := strings.Index(body, relayedMark); i >= 0 {
		return strings.TrimSpace(body[:i]), true
	}
	return body, false
}

// peerOf: a message another session's agent wrote to this one (as Claude
// Code takes it in: "Another Claude session sent a message:" and its
// envelope, and/or origin.kind=="peer"), as an event; nil where neither is one.
// Verified (pid, procStart) comes strictly from THIS message's own origin
// (and is discarded if XML from= disagrees with origin.from). c.peers keeps
// only address -> display name for SendMessage labels (never pid/start).
func (c *Claude) peerOf(s string, origin *claudeOrigin) *Event {
	var name, addr, words string
	var relayed bool
	if env, ok := crossSessionEnvelope(s); ok {
		if n, ok := extractCrossSessionAttr(crossSession, env); ok {
			name = n
		}
		if a, ok := extractCrossSessionAttr(crossSessionAddr, env); ok {
			addr = a
		}
		if name != "" || isPeerOrigin(origin) {
			words, relayed = peerWords(env)
		}
	}
	mismatch := peerAddrMismatch(s, origin)
	var pid, start int64
	if isPeerOrigin(origin) {
		if name == "" && origin.Name != "" {
			name = clip(origin.Name, maxMeta)
		}
		if addr == "" && origin.From != "" {
			addr = clip(origin.From, maxMeta)
		}
		if words == "" && origin.Body != "" {
			words = origin.Body
			if j := strings.Index(words, relayedMark); j >= 0 {
				words, relayed = strings.TrimSpace(words[:j]), true
			}
		}
		if words == "" && strings.TrimSpace(s) != "" {
			words = strings.TrimSpace(s)
			if j := strings.Index(words, relayedMark); j >= 0 {
				words, relayed = strings.TrimSpace(words[:j]), true
			}
		}
		if !mismatch {
			p := rawPositiveInt64(origin.VerifiedPeerPID)
			st := rawPositiveInt64(origin.VerifiedPeerProcStart)
			if p > 0 && st > 0 {
				pid, start = p, st
			}
		}
	}
	words = clean(words)
	if words == "" || (!isPeerOrigin(origin) && name == "" && pid == 0) {
		return nil
	}
	if addr != "" && name != "" && !mismatch {
		if c.peers == nil || len(c.peers) >= maxPeers {
			c.peers = map[string]string{}
		}
		c.peers[addr] = name
	}
	if pid > 0 && start > 0 {
		c.hasPeers = true
	}
	return &Event{Kind: EventPeer, From: name, Text: clip(words, maxDetail), Relayed: relayed, PeerPID: pid, PeerStart: start}
}

// queuedTextWithOrigin classifies a queued enqueue row, recognizing peer
// messages carried by origin.kind=="peer" even when content is plain text
// without a leading <cross-session-message> XML envelope (so they never enter
// the user queue or show "Send now").
func queuedTextWithOrigin(s string, origin *claudeOrigin) (text, from string, note bool) {
	if isPeerOrigin(origin) {
		if env, ok := crossSessionEnvelope(s); ok {
			if n, ok := extractCrossSessionAttr(crossSession, env); ok {
				from = n
			}
			text, _ = peerWords(env)
		}
		if from == "" && origin.Name != "" {
			from = clip(origin.Name, maxMeta)
		}
		if from == "" {
			from = "?"
		}
		if text == "" && origin.Body != "" {
			text = strings.TrimSpace(origin.Body)
			if j := strings.Index(text, relayedMark); j >= 0 {
				text = strings.TrimSpace(text[:j])
			}
		}
		if text == "" {
			text = strings.TrimSpace(s)
		}
		if text == "" {
			return "", "", false
		}
		return text, from, true
	}
	return queuedText(s)
}

// queuedText: what a message waiting to be taken in says, who it is from
// (another session's agent) and whether it is a notice rather than anyone's
// message. "" when it is of none of these.
func queuedText(s string) (text, from string, note bool) {
	if env, ok := crossSessionEnvelope(s); ok {
		if n, ok := extractCrossSessionAttr(crossSession, env); ok {
			// (The envelope says where it came from, down to a socket and the
			// hops it took: of that, only which session it was.)
			w, _ := peerWords(env) // (Claude Code's note of words relayed: not the sender's)
			return w, n, true
		}
	}
	if strings.HasPrefix(strings.TrimSpace(s), "[Cross-session idle notice]") {
		return strings.TrimSpace(s), "", true
	}
	if role, t := classifyUserText(s); role == RoleUser {
		return t, "", false
	}
	return "", "", false
}

// arrived: the person's message with this text came in (as a turn, or taken
// in during one): it waits no more.
// (One removed already, by its text, is the one arriving: not another of
// the same text that still waits.)
// (The same words first, among the removed and the waiting both; only then
// one cut, see cutMatch.)
func (c *Claude) arrived(a arrival) {
	for _, exact := range []bool{true, false} {
		if c.goneOf(a, "", exact) {
			return
		}
		// (The person's: not another session's that has the same words.)
		if i := matchAt(len(c.queue), func(i int) (string, bool, bool) {
			q := c.queue[i]
			return q.key, q.cut, q.from == ""
		}, a, exact); i >= 0 {
			c.queue = append(c.queue[:i:i], c.queue[i+1:]...)
			return
		}
	}
}

// metaArrived: a message Claude Code sent on its own (not shown): another
// session's (by who and its words) or one of its own making (a scheduled
// task's prompt: its words whole). What waited and is that, by the same
// sender and the same words, stops waiting — the first such, as they are
// taken in; one removed meanwhile (and queued again since) is that one.
func (c *Claude) metaArrived(s string, origin *claudeOrigin) {
	text, from := s, ""
	peer := isPeerOrigin(origin)
	env, hasEnv := crossSessionEnvelope(s)
	if hasEnv {
		n, ok := extractCrossSessionAttr(crossSession, env)
		if !ok {
			if !peer {
				return
			}
		} else {
			text, from, peer = bodyAfterTag(env, "cross-session-message"), n, true
		}
	}
	if peer {
		if from == "" && origin != nil && origin.Name != "" {
			from = clip(origin.Name, maxMeta)
		}
		if from == "" {
			from = "?"
		}
		if !hasEnv {
			if origin != nil && origin.Body != "" {
				text = origin.Body
			} else {
				text = strings.TrimSpace(s)
			}
		}
	}
	if text == "" {
		return
	}
	wantNorm := ""
	if peer {
		wantNorm = normPeerQueueText(text)
	}
	// (The same words first, among the removed and the waiting both; only
	// then one removed, cut, see cutMatch.)
	a := arrivalOf(text)
	if c.goneOf(a, from, true) {
		return
	}
	for i, q := range c.queue {
		// Peer arrivals only clear peer queued items (never human user queued
		// messages with identical text), and vice versa.
		if peer && (!q.note || q.from == "") {
			continue
		}
		if !peer && q.from != "" {
			continue
		}
		if peer {
			qMatch := q.matchText
			if qMatch == "" {
				if qEnv, ok := crossSessionEnvelope(q.raw); ok {
					qMatch = normPeerQueueText(bodyAfterTag(qEnv, "cross-session-message"))
				} else {
					qMatch = normPeerQueueText(q.raw)
				}
			}
			if q.from == from && qMatch == wantNorm {
				c.queue = append(c.queue[:i:i], c.queue[i+1:]...)
				return
			}
			continue
		}
		if q.from == from && q.raw == text {
			c.queue = append(c.queue[:i:i], c.queue[i+1:]...)
			return
		}
	}
	c.goneOf(a, from, false)
}

// sameCrossSession: s is another session's message q waits as, by who and
// its words (its envelope's attributes are not always written alike: a
// hop-chain, in older versions, on its enqueue and not its removal).
func sameCrossSession(q queuedItem, s string) bool {
	if q.from == "" {
		return false
	}
	env, ok := crossSessionEnvelope(s)
	if !ok {
		return false
	}
	n, ok := extractCrossSessionAttr(crossSession, env)
	if !ok || n != q.from {
		return false
	}
	qEnv, qOK := crossSessionEnvelope(q.raw)
	if !qOK {
		return false
	}
	return bodyAfterTag(env, "cross-session-message") == bodyAfterTag(qEnv, "cross-session-message")
}

// turnOver: a turn has ended (its "turn_duration" row). A slash command
// that waited is not waiting now: Claude Code runs it itself as the turn
// ends, writing nothing of it. (Messages are told gone by their arrival.)
func (c *Claude) turnOver(at string) {
	end, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return
	}
	keep := c.queue[:0:0]
	for _, q := range c.queue {
		// (Queued before it ended, as times, not as text; when not known, kept.)
		t, err := time.Parse(time.RFC3339Nano, q.Time)
		if err != nil || !t.Before(end) || q.from != "" || !strings.HasPrefix(q.raw, "/") {
			keep = append(keep, q)
		}
	}
	c.queue = keep
}

func (c *Claude) goneOf(a arrival, from string, exact bool) bool {
	i := matchAt(len(c.gone), func(i int) (string, bool, bool) {
		g := c.gone[i]
		return g.text, g.cut, g.from == from
	}, a, exact)
	if i < 0 {
		return false
	}
	c.gone = append(c.gone[:i:i], c.gone[i+1:]...)
	return true
}

func squashed(s string) string { return strings.Join(strings.Fields(s), " ") }

// queueKey is what a queued message and its arrival are matched by: its
// words, without the "[Image #N]" a queued one has and one taken in may not.
func queueKey(s string) string { return squashed(imageToken.ReplaceAllString(s, " ")) }

// arrival is an arriving message as it is matched with what waited: its
// key; and, where a part of it was cut on the way (a message as blocks, see
// textPart), the key of it up to that part's cut, what is after it not to be
// compared (see cutMatch).
type arrival struct {
	key    string
	cut    bool
	cutKey string
}

// arrivalOf: one come whole, as the log wrote it.
func arrivalOf(text string) arrival { return arrival{key: queueKey(clean(text))} }

// arrivalOfParts: one come as parts, each cut where long.
func arrivalOfParts(parts []Part) arrival {
	a := arrival{key: queueKey(partsText(parts))}
	for i, p := range parts {
		if p.Kind == KindText && p.Truncated {
			a.cut, a.cutKey = true, queueKey(partsText(parts[:i+1]))
			break
		}
	}
	return a
}

// matchAt: which of n that waited (each its key, whether its text was cut,
// and whether it may be this one's at all) the arrival is, by the same words
// (exact) or as cut (cutMatch); -1 none.
func matchAt(n int, at func(int) (string, bool, bool), a arrival, exact bool) int {
	for i := 0; i < n; i++ {
		k, cut, ok := at(i)
		if ok && (exact && k == a.key || !exact && cutMatch(k, cut, a)) {
			return i
		}
	}
	return -1
}

// cutMatch: a long message waiting and arriving, cut at different places
// (a paste arrives without its wrapper's blank lines, see unpasted, while a
// message as blocks comes cut with them): the words of the one cut shorter
// the start of the other's. (Two messages the same up to where one was cut
// cannot be told apart: the first such waiting is taken.)
func cutMatch(key string, cut bool, a arrival) bool {
	other, otherCut := a.key, a.cut
	if a.cut {
		other = a.cutKey
	}
	if len(key) > len(other) {
		key, cut, other = other, otherCut, key
	}
	return cut && key != "" && strings.HasPrefix(other, key)
}

// mid marks the entry just added as taken in during the agent's turn.
func (c *Claude) mid() {
	if n := len(c.entries); n > 0 && c.entries[n-1].Rev == c.rev {
		c.entries[n-1].Mid = true
	}
}

func (c *Claude) queued(r *claudeRow) {
	a := r.Attachment
	var s string
	if json.Unmarshal(a.Prompt, &s) == nil {
		if a.CommandMode == "task-notification" {
			if n, notice := noticeOf(s); notice {
				s = n
			}
			c.ended(s, r.Timestamp) // (what it says of work set going: ended, or at it still)
			if ev := taskEnded(s); ev != nil {
				c.add(r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
				return
			}
			if _, text := classifyUserText(s); text != "" {
				c.add(r, RoleNote, []Part{textPart(KindText, text)})
			}
			return
		}
		if a.CommandMode == "prompt" {
			if role, text := classifyUserText(s); role != "" {
				n := len(c.entries)
				c.add(r, role, []Part{textPart(KindText, text)})
				if role == RoleUser && len(c.entries) > n {
					c.mid()
					c.arrived(arrivalOf(text))
					c.wasSaid(text)
				}
			}
		}
		return
	}
	var blocks []claudeBlock
	if a.CommandMode != "prompt" || json.Unmarshal(a.Prompt, &blocks) != nil {
		return
	}
	images := false
	for _, b := range blocks {
		images = images || b.Type == "image"
	}
	var parts []Part
	pics := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if role, text := classifyUserText(b.Text); role == RoleUser {
				if images {
					text = noImageTokens(text)
				}
				if text != "" {
					parts = append(parts, textPart(KindText, text))
				}
			}
		case "image":
			parts = append(parts, Part{Kind: KindImage, From: imageFrom(r.UUID, pics)})
			pics++
		}
	}
	n := len(c.entries)
	c.add(r, RoleUser, parts)
	if len(c.entries) > n {
		c.mid()
		c.arrived(arrivalOfParts(parts))
		c.wasSaid(partsText(parts))
	}
}

// partsText is a message's text, its parts' joined (as it was queued).
func partsText(parts []Part) string {
	var t []string
	for _, p := range parts {
		if p.Kind == KindText {
			t = append(t, p.Text)
		}
	}
	return strings.Join(t, "\n")
}

// attached takes in an attachment row that is about a file: one Claude Code
// found changed, or one the person referred to in what they wrote. It
// answers whether the row was of use.
//
// Both come without being said in the conversation, so without them the
// agent is seen acting on something nobody mentioned. Both are also
// written for reasons no one would want to read:
//   - Claude Code reports a file as changed whenever its modification time
//     did, which is mostly the agent's own writing (a shell command's, which
//     the turn already shows as its own edit): only a change it did not make
//     is kept, and whose it is cannot be told (the person's, another
//     session's, a formatter's).
//   - It attaches a file for each one the person referred to, but also for
//     every file a turn had read before a compaction, which nobody asked
//     for: only those the person's last message names are kept.
func (c *Claude) attached(r *claudeRow) bool {
	a := r.Attachment
	if t := hookTrouble(a.Type, a.HookName, a.HookEvent, a.Stderr, a.ExitCode, a.TimedOut, a.TimeoutMs); t != nil {
		c.add(r, RoleNote, []Part{{Kind: KindTrouble, Trouble: t}})
		return true
	}
	switch a.Type {
	case "model":
		// Which model the session runs with, said at its start: until this
		// was read, nothing named one before the first answer came, so a
		// session not yet answered showed none and could not be switched.
		if a.Identity != nil {
			if id := strings.TrimSpace(a.Identity.ModelID); id != "" {
				c.meta.Model = clip(id, maxMeta)
			} else if name := strings.TrimSpace(a.Identity.MarketingName); name != "" {
				c.meta.Model = clip(name, maxMeta)
			}
		}
		return true // (read; nothing of it to show in the thread, the bar says it)
	case "edited_text_file":
		p, _ := cut(clean(a.Filename), maxDetail)
		if p == "" || c.wrote[p] {
			return false
		}
		return c.noted(r, "changed", p, "")
	case "task_status":
		// What Claude Code says of background work of its own accord.
		at := a.Timestamp
		if at == "" {
			at = r.Timestamp
		}
		c.taskStatusSaid(a.TaskID, a.Status, a.DeltaSummary, a.Description, at)
		return true // (read; nothing of it to show in the thread, the bar says it)
	case "file", "directory":
		whole := a.Filename
		if whole == "" {
			whole = a.Path
		}
		p, _ := cut(clean(whole), maxDetail)
		show, _ := cut(clean(a.DisplayPath), maxDetail)
		if p == "" && show == "" {
			return false
		}
		if !c.referred(show) && !c.referred(p) {
			return false
		}
		return c.noted(r, "brought", p, show)
	}
	return false
}

// referred: the person's last message named this file (as "@" and its path,
// which is how Claude Code puts one in), the whole of it and not the start
// of a longer name ("@x.go.bak" is not "x.go").
func (c *Claude) referred(path string) bool {
	if path == "" {
		return false
	}
	for rest := c.said; ; {
		i := strings.Index(rest, "@"+path)
		if i < 0 {
			return false
		}
		rest = rest[i+1+len(path):]
		if rest == "" {
			return true
		}
		if r, _ := utf8.DecodeRuneInString(rest); !isPathRune(r) {
			return true
		}
	}
}

// isPathRune: a character a file's name goes on with (so that a match
// ending in one is of a longer name). A letter or a digit of any script,
// or one of the marks a path is written with: what follows a reference in
// a sentence ("@x.go，再说" or "@x.go.") ends it.
func isPathRune(r rune) bool {
	switch r {
	case '.', '/', '-', '_', '~', '+', '#', '@', '%', '=', '&':
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// noted puts a file beside the ones a note before it named, where that note
// is the latest thing read and of the same kind; else it makes the note.
func (c *Claude) noted(r *claudeRow, kind, path, show string) bool {
	if show == "" {
		show = path
	}
	if n := c.lastNoted(kind); n != nil {
		if c.notedLast == show {
			return true
		}
		for _, had := range n.Paths {
			if had == show {
				return true
			}
		}
		c.notedLast = show
		if len(n.Paths) >= maxNoted {
			n.More++
		} else {
			n.Paths = append(n.Paths, show)
		}
		c.entries[len(c.entries)-1].Rev = c.rev
		return true
	}
	c.notedLast = show
	c.add(r, RoleNote, []Part{{Kind: KindNoted, Noted: &Noted{Kind: kind, Paths: []string{show}}}})
	return true
}

// lastNoted is the note of these files the log last gave, where it is the
// latest entry and names files of the same kind.
func (c *Claude) lastNoted(kind string) *Noted {
	if len(c.entries) == 0 {
		return nil
	}
	e := c.entries[len(c.entries)-1]
	if e.Role != RoleNote || len(e.Parts) != 1 || e.Parts[0].Kind != KindNoted {
		return nil
	}
	if n := e.Parts[0].Noted; n != nil && n.Kind == kind {
		return n
	}
	return nil
}

// wasSaid keeps the person's message, to read the files it refers to from
// (see attached). Only its start: a reference is typed, not pasted in bulk.
func (c *Claude) wasSaid(text string) {
	c.said, _ = cut(text, maxSaid)
}

// wroteFile remembers that the agent itself wrote a file (see attached).
func (c *Claude) wroteFile(path string) {
	if path == "" {
		return
	}
	if c.wrote == nil {
		c.wrote = map[string]bool{}
	}
	// (Full: a file written long ago may be reported as changed by someone
	// else. One note too many beats dropping what the agent did.)
	if len(c.wrote) < maxWrote {
		c.wrote[path] = true
	}
}

func (c *Claude) assistant(r *claudeRow) {
	if cwd := strings.TrimSpace(clip(clean(r.Cwd), maxDetail)); cwd != "" {
		c.lastCwd = cwd
	}
	if ev := limitOf(r); ev != nil {
		c.add(r, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
		return
	}
	// (Stopped by the model's safeguards with nothing to fall back on, Claude
	// Code makes up an answer of its own, "API Error: …", right after the row
	// that says so: the same thing said again, as if the model had said it, and
	// with keys of the terminal's. The note says it.)
	if r.IsAPIErrorMessage && r.Message.StopReason == "refusal" && c.lastIsRefused() {
		c.Skipped++
		return
	}
	// (A row Claude Code made up itself, an error say, is of no model.)
	if m := r.Message.Model; m != "" && m != "<synthetic>" {
		c.meta.Model = clip(m, maxMeta)
		if e := r.Effort; e != "" {
			c.meta.Effort = clip(e, maxMeta)
		}
	}
	if u := r.Message.Usage; u != nil && r.Message.Model != "<synthetic>" {
		if n := u.Input + u.CacheWrite + u.CacheRead; n > 0 {
			c.meta.Context, c.ctxSaid = n, true
		}
		c.answered(r, u.Output)
	}
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return
	}
	var parts []Part
	var results []claudeBlock
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" && t != "(no content)" {
				parts = append(parts, textPart(KindText, b.Text))
			}
		case "thinking":
			if ClaudeThinkingTag(b.Signature) == "narration" {
				if t := strings.TrimSpace(b.Thinking); t != "" && t != "(no content)" {
					parts = append(parts, textPart(KindText, b.Thinking))
				}
			} else if strings.TrimSpace(b.Thinking) != "" {
				parts = append(parts, textPart(KindThinking, b.Thinking))
			}
		case "tool_use", "server_tool_use":
			t := &Tool{ID: clip(b.ID, maxID), Name: clip(b.Name, 128)}
			t.Title, t.Detail, t.Old, t.New, t.detailCut = toolInput(b.Name, b.Input)
			// (Another session written to by its address: display its name,
			// not a socket's path; never inherit verified pid/start onto SendMessage.)
			if b.Name == "SendMessage" && strings.HasPrefix(t.Title, "uds:") {
				if name := c.peers[t.Title]; name != "" {
					t.Title = name
				}
			}
			// (What a subagent hands back is its answer, shown as one: kept as a text is.)
			if b.Name == subagentHandback {
				var h struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(b.Input, &h) == nil && h.Message != "" {
					t.Report, t.ReportCut = cut(clean(h.Message), maxText)
				}
			}
			t.Add, t.Del = editLines(b.Name, b.Input)
			switch b.Name {
			case "AskUserQuestion":
				t.Asks = asksOf(b.Input)
			case "ExitPlanMode":
				t.Plan, t.PlanCut, t.PlanPath = planOf(b.Input)
			}
			parts = append(parts, Part{Kind: KindTool, Tool: t})
		default:
			// What a tool of the model's own answered comes back in a row
			// of its own ("…_tool_result": the advisor's, say): the call it
			// answers is done.
			if strings.HasSuffix(b.Type, "_tool_result") && b.ToolUseID != "" {
				results = append(results, b)
			}
		}
	}
	c.add(r, RoleAssistant, parts)
	// An answer that ran into the model's limit stops mid-sentence with
	// nothing said of why: a note after it says so. (One stopped by the
	// model's safeguards has a row of its own: see systemTrouble.)
	if r.Message.StopReason == "max_tokens" {
		c.add(r, RoleNote, []Part{{Kind: KindTrouble, Trouble: &Trouble{Kind: TroubleCut}}})
	}
	for _, b := range results {
		c.result(b, nil)
	}
	for _, b := range blocks {
		if f := taskChange(b.Name, b.Input); f != nil && b.Type == "tool_use" {
			if ref, ok := c.tools[clip(b.ID, maxID)]; ok {
				ref.task = f
				c.tools[clip(b.ID, maxID)] = ref
			}
		}
	}
}

// lastIsRefused: the last entry says the model's safeguards stopped it.
func (c *Claude) lastIsRefused() bool {
	n := len(c.entries)
	if n == 0 || c.entries[n-1].Role != RoleNote {
		return false
	}
	for _, p := range c.entries[n-1].Parts {
		if p.Kind == KindTrouble && p.Trouble != nil && p.Trouble.Kind == TroubleRefused {
			return true
		}
	}
	return false
}

// request takes in what a request of the conversation itself asked for
// (not one made beside it, as for a title): its model, and whether it was
// given the 1M window. (The latest says: a session switched back drops it.)
func (c *Claude) request(r *claudeRow) {
	if r.QuerySource != "" && r.QuerySource != "repl_main_thread" && r.QuerySource != "sdk" {
		return
	}
	// When it went out, even where the row says nothing of the model: it is
	// the start of the answer that follows it (see answered). Of a session
	// the SDK drives as well as one a person types in — the rows are the
	// one session's either way — while what the request asked for, below,
	// is of the conversation's own thread alone.
	if at, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil {
		c.lastReq.sent = at
	}
	p := r.Params
	if p == nil || p.Model == "" || r.QuerySource == "sdk" {
		return
	}
	c.lastReq.model = claudeKey(clip(p.Model, maxMeta))
	betas := bytes.TrimSpace(p.Betas)
	c.lastReq.wide = len(betas) > 0 && betas[0] == '[' && bytes.Contains(betas, []byte(`"context-1m`))
}

// maxAnswerTook: longer than this between the request going out and the
// answer being whole is not taken for how long the answer took. Nothing
// says the two belong together — a log read from the middle, or a resumed
// session's rows copied in with the times they had — and a rate worked out
// of such a pair would be nonsense rather than slow.
const maxAnswerTook = time.Hour

// answered takes in the answer a row is of: how many tokens the model
// wrote and how long that took, which the chat page shows as a rate.
//
// One answer is written as a row per block of it, and every one of them
// carries the whole answer's tokens — so they are never added up: the rows
// of one requestId count once, and the last of them says when the answer
// was whole. A row with no requestId (a handful in a long log) is left out
// rather than guessed at.
func (c *Claude) answered(r *claudeRow, out int64) {
	if out <= 0 || r.RequestID == "" {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
	if err != nil {
		return
	}
	ms := int64(0)
	if s := c.lastReq.sent; !s.IsZero() && at.After(s) && at.Sub(s) <= maxAnswerTook {
		ms = at.Sub(s).Milliseconds()
	}
	id := clip(r.RequestID, maxID)
	if id == c.answerID && c.meta.Answer != nil {
		// (A further block of the same answer: the answer ended later than
		// the block before it. Its tokens are the same ones; the larger is
		// taken all the same, so a log that ever says otherwise is not read
		// as an answer cut short.)
		c.meta.Answer.Ms = ms
		if out > c.meta.Answer.Out {
			c.meta.Answer.Out = out
		}
		c.turnOut(id, out)
		c.meta.TurnOut = c.turnTotal()
		return
	}
	c.answerID, c.meta.Answer = id, &Answer{Out: out, Ms: ms}
	c.turnOut(id, out)
	c.meta.TurnOut = c.turnTotal()
}

// maxTurnAnswers: answers of one turn told apart by their requestId; past
// it, what was counted is folded into a sum (a turn of thousands of answers:
// one of them coming back after that is then counted again, a small error
// against a map without end).
const maxTurnAnswers = 2048

// turnOut takes in what a row says of its answer's tokens: the most said of
// that answer counts.
func (c *Claude) turnOut(id string, out int64) {
	if out <= c.turnOuts[id] {
		return
	}
	if c.turnOuts == nil {
		c.turnOuts = map[string]int64{}
	}
	if _, there := c.turnOuts[id]; !there && len(c.turnOuts) >= maxTurnAnswers {
		c.turnFolded, c.turnOuts, c.turnSum = c.turnTotal(), map[string]int64{}, 0
	}
	c.turnSum += out - c.turnOuts[id]
	c.turnOuts[id] = out
}

func (c *Claude) turnTotal() int64 { return c.turnFolded + c.turnSum }

// turnBegins: a message of the person's — the turn's tokens counted from
// nought. (Not a message that waited and is taken in as the agent works —
// queued(): that one is let into the turn under way, and Claude Code's
// count goes on through it. Review b9-1, not taken.)
func (c *Claude) turnBegins() {
	c.turnOuts, c.turnSum, c.turnFolded, c.turnBegun, c.meta.TurnOut = nil, 0, 0, true, 0
}

// compacted: what filled the context before is gone; how full it is now is
// not known until the next answer says.
func (c *Claude) compacted() {
	c.meta.Context, c.ctxSaid = 0, true
}

// modelSet takes in what /model said it switched to ("Set model to
// `Sonnet 5.5` and saved as…", "Set model to opus"): the model shown until
// the next answer names its id.
var modelSetText = regexp.MustCompile("^Set model to (?:`([^`]+)`|(.+?)(?:\\s+and saved\\b.*)?$)")

func (c *Claude) modelSet(text string) {
	m := modelSetText.FindStringSubmatch(text)
	if m == nil {
		return
	}
	name := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m[1]+m[2]), "(default)"))
	if name != "" {
		c.meta.Model = clip(name, maxMeta)
	}
	// "… for this session only with `high` effort" (the model menu's effort
	// line, set with it): the effort shown too, until the next answer names
	// its own. Not said: left as it was.
	if e := modelSetEffort.FindStringSubmatch(text); e != nil {
		c.meta.Effort = clip(strings.ToLower(e[1]), maxMeta)
	}
}

var modelSetEffort = regexp.MustCompile("\\bwith `?([A-Za-z]+)`? effort\\b")

func (c *Claude) setMode(m string) {
	if m = strings.TrimSpace(clip(m, maxMeta)); m != "" {
		c.meta.Mode = m
		switch m {
		case "auto":
			c.seenAuto = true
		case "bypassPermissions":
			c.seenBypass = true
		}
	}
}

// SeenOptionalModes reports optional permission modes ("bypassPermissions",
// "auto") observed in this session's transcript.
func (c *Claude) SeenOptionalModes() []string {
	var out []string
	if c.seenBypass {
		out = append(out, "bypassPermissions")
	}
	if c.seenAuto {
		out = append(out, "auto")
	}
	return out
}

// result fills in the call a tool_result answers, with Claude Code's
// account of it (account: the row's toolUseResult, or nil). A result for a
// call not kept (dropped as old, or never seen) is ignored.
func (c *Claude) result(b claudeBlock, account json.RawMessage) {
	b.ToolUseID = clip(b.ToolUseID, maxID) // (as its call's is kept)
	ref, ok := c.tools[b.ToolUseID]
	if !ok {
		if c.orphans == nil {
			c.orphans = map[string]orphan{}
		}
		if len(c.orphans) < maxOrphans && b.ToolUseID != "" {
			c.orphans[b.ToolUseID] = orphan{b, append(json.RawMessage(nil), account...), c.resultAt, c.resultCwd}
			if !b.IsError {
				c.taskSaid(taskOp{orphan: b.ToolUseID})
			}
		}
		return
	}
	text, images, refs := resultText(b.Content)
	// Every file the call wrote is the agent's own doing, whatever Claude
	// Code reports later of that file having changed (see attached): the
	// ones a command named as changed, beyond those whose patch is kept
	// (a command that failed may have written them all the same), and the
	// file an edit went through on.
	for _, p := range wroteFiles(ref.t.Name, account, ref.t.Detail, b.IsError) {
		c.wroteFile(p)
	}
	// Work the agent stopped itself has ended, though nothing is sent to
	// say so (the notice only comes for work that ends of its own accord).
	if ref.t.Name == "TaskStop" && !b.IsError {
		at := c.resultAt
		if at == "" {
			at = ref.e.Time
		}
		// Do not hardcode Task:"cmd": TaskStop can stop either a background
		// command or a subagent. Unknown kinds stay pending until start is read.
		c.finishRun(clip(ref.t.Detail, maxID), at, &Event{Kind: EventTask, Status: "stopped"}, "")
	}
	if !b.IsError {
		ref.t.Add, ref.t.Del = madeLines(ref.t.Name, account, ref.t.Add, ref.t.Del)
		if ref.t.Name == "Edit" || ref.t.Name == "MultiEdit" || ref.t.Name == "Write" {
			if h, cut, said := patchOf(account); said {
				// (An empty patch: a file written over with what it held.)
				ref.t.Patch, ref.t.PatchCut, ref.t.Old, ref.t.New = h, cut, "", ""
				ref.t.Same = len(h) == 0
			}
		}
		// A subagent's report, where it came back later: what the call
		// answered then is only that it was sent off (it is sent again, to
		// the one waiting for it, as an agent-message).
		if rep := handbackReport(account); rep != "" {
			text = rep
		}
		// (Since it was set going, the row answering the call: not since the
		// call began to be written, which for a long prompt is minutes before.)
		at := c.resultAt
		if at == "" {
			at = ref.e.Time
		}
		c.setGoing(ref.t, account, at, text, ref.line)
		if ref.t.Name == "BashOutput" || ref.t.Name == "TaskOutput" {
			if structOut := bgAccountOutput(account); structOut != "" {
				text = structOut
			}
			if tid := bgOutputTaskID(ref.t.Detail, account); tid != "" {
				if out := bgResultOutput(account, text); out != "" {
					c.noteBgOutput(tid, out)
				}
			}
		}
		// What a command changed, as Claude Code reports it: the files, each
		// with its patch. The lines of the turn's changes count them too.
		if files, more := bashFiles(account); len(files) > 0 {
			ref.t.Files, ref.t.MoreFiles = files, more
			for _, f := range files {
				ref.t.Add, ref.t.Del = ref.t.Add+f.Add, ref.t.Del+f.Del
			}
		}
		var op taskOp
		if ref.task != nil {
			op = taskOp{f: ref.task, whole: ref.t.Name == "TodoWrite"}
		} else if ref.t.Name == "TaskCreate" {
			acc, txt := append(json.RawMessage(nil), account...), text
			op = taskOp{f: func(c *Claude) { c.created(acc, txt) }}
		}
		if op.f != nil && c.late != nil {
			c.late[b.ToolUseID] = op
		} else if op.f != nil {
			op.f(c)
			c.taskSaid(op)
		}
	}
	if len(ref.t.Asks) > 0 && !b.IsError {
		ref.t.Answers = answersOf(ref.t.Asks, account)
	}
	if id := subagentOf(account); id != "" {
		ref.t.AgentID = id
	}
	ref.t.Done = true
	ref.t.Error = b.IsError
	ref.t.Rejected = b.IsError && isClaudeRejectedResult(text)
	ref.t.ResultLines = strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
	if text == "" {
		ref.t.ResultLines = 0
	}
	ref.t.setResult(text)
	ref.t.Images, ref.t.Refs = images, refs
	ref.e.Rev = c.rev
	delete(c.tools, b.ToolUseID)
}

// isClaudeRejectedResult preserves the baseline (b2267e81) conversation
// parser rejection heuristic for Tool.Rejected display in normal chats.
func isClaudeRejectedResult(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	return strings.Contains(low, "the user doesn't want to proceed with this tool use") ||
		strings.Contains(low, "user rejected tool use") ||
		strings.Contains(low, "user declined") ||
		strings.Contains(low, "rejected by user") ||
		strings.Contains(low, "rejected by the user") ||
		strings.Contains(low, "denied by user") ||
		strings.Contains(low, "denied by the user") ||
		(strings.Contains(low, "permission to use ") && strings.Contains(low, "has been denied"))
}

// isClaudeReceiptRejectedResult is the strict rejection predicate used ONLY by
// v2 approval receipt classification: output starting with "Exit code N" proves
// the command ran (never denied), and rejection text must match a fixed Claude
// rejection prefix rather than an arbitrary substring inside command stdout.
func isClaudeReceiptRejectedResult(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "<tool_use_error>") && strings.HasSuffix(s, "</tool_use_error>") {
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "<tool_use_error>"), "</tool_use_error>"))
	}
	low := strings.ToLower(s)
	if low == "" {
		return false
	}
	if claudeExitCodeLineRe.MatchString(low) {
		return false
	}
	return strings.HasPrefix(low, "the user doesn't want to proceed with this tool use") ||
		strings.HasPrefix(low, "user rejected tool use") ||
		strings.HasPrefix(low, "user declined") ||
		strings.HasPrefix(low, "rejected by user") ||
		strings.HasPrefix(low, "rejected by the user") ||
		strings.HasPrefix(low, "denied by user") ||
		strings.HasPrefix(low, "denied by the user") ||
		(strings.HasPrefix(low, "permission to use ") && strings.Contains(low, "has been denied"))
}

var claudeExitCodeLineRe = regexp.MustCompile(`^exit code \d+\b`)

// lineCount is how many lines s has ("" none; a last newline ends a line).
func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

// replaced counts the lines a replacement of old by new adds and removes,
// leaving out the lines both begin and end with (a last newline ends a line,
// it does not begin one).
func replaced(old, new string) (add, del int) {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	a, b := split(old), split(new)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	return len(b), len(a)
}

// editLines is what an edit's input says it changes: a guess (a file
// written over may have had lines), until its result says.
func editLines(name string, raw json.RawMessage) (add, del int) {
	var in struct {
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
		Content   string `json:"content"`
		Edits     []struct {
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		} `json:"edits"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return 0, 0
	}
	switch name {
	case "Edit":
		return replaced(in.OldString, in.NewString)
	case "MultiEdit":
		for _, e := range in.Edits {
			a, d := replaced(e.OldString, e.NewString)
			add, del = add+a, del+d
		}
		return add, del
	case "Write":
		return lineCount(in.Content), 0
	}
	return 0, 0
}

// madeLines is what Claude Code says an edit changed: the lines of its
// patch, or all of a file it created; else what was guessed.
func madeLines(name string, account json.RawMessage, add, del int) (int, int) {
	if len(account) == 0 || (name != "Edit" && name != "MultiEdit" && name != "Write") {
		return add, del
	}
	var a struct {
		Type    string `json:"type"`
		Content string `json:"content"`
		Patch   *[]struct {
			Lines []string `json:"lines"`
		} `json:"structuredPatch"`
	}
	if json.Unmarshal(account, &a) != nil {
		return add, del
	}
	if a.Type == "create" {
		return lineCount(a.Content), 0
	}
	// (A patch, even an empty one: a file written over with what it held.)
	if a.Patch != nil {
		add, del = 0, 0
		for _, h := range *a.Patch {
			for _, l := range h.Lines {
				switch {
				case strings.HasPrefix(l, "+"):
					add++
				case strings.HasPrefix(l, "-"):
					del++
				}
			}
		}
		return add, del
	}
	return add, del
}

// rawHunk is a patch's hunk as Claude Code writes it.
type rawHunk struct {
	OldStart int      `json:"oldStart"`
	NewStart int      `json:"newStart"`
	Lines    []string `json:"lines"`
}

// hunksOf reads them, within what is left of a budget (size, counted up):
// short says some of it was left out.
func hunksOf(in []rawHunk, size *int) (hunks []Hunk, short bool) {
	for _, h := range in {
		out := Hunk{OldStart: max(h.OldStart, 0), NewStart: max(h.NewStart, 0)}
		for _, l := range h.Lines {
			if l == "" || (l[0] != ' ' && l[0] != '-' && l[0] != '+') {
				continue // ("\\ No newline at end of file", and the like)
			}
			l, c := cut(clean(l), maxPatchLine)
			if *size+len(l) > maxPatch {
				if len(out.Lines) > 0 {
					hunks = append(hunks, out)
				}
				return hunks, true
			}
			*size += len(l)
			out.Lines = append(out.Lines, l)
			short = short || c
		}
		if len(out.Lines) > 0 {
			hunks = append(hunks, out)
		}
	}
	return hunks, short
}

// countLines: what the hunks added and removed, whole (the patch kept may
// be less of it, where there was no room for all of it).
func countLines(hunks []rawHunk) (add, del int) {
	for _, h := range hunks {
		for _, l := range h.Lines {
			switch {
			case strings.HasPrefix(l, "+"):
				add++
			case strings.HasPrefix(l, "-"):
				del++
			}
		}
	}
	return add, del
}

// subagentHandback: the call with which a subagent ends, its report in it.
const subagentHandback = "SubagentHandback"

// setGoing: the call set work going that is left to itself (a command in
// the background, a subagent sent off on its own). It stays there until
// the agent is told it has ended.
func (c *Claude) setGoing(t *Tool, account json.RawMessage, at, said string, called int) {
	if len(account) == 0 {
		return
	}
	var a struct {
		Background string `json:"backgroundTaskId"`
		Task       string `json:"taskId"` // (a Monitor's: what it watches runs in the background)
		Timeout    int64  `json:"timeoutMs"`
		Persistent bool   `json:"persistent"`
		Agent      string `json:"agentId"`
		Async      bool   `json:"isAsync"`
		Status     string `json:"status"`
		Resumed    string `json:"resumedAgentId"` // (SendMessage to a subagent that had ended: it works again)
	}
	if json.Unmarshal(account, &a) != nil {
		return
	}
	id, kind := "", "cmd"
	resumed := false
	switch {
	case a.Background != "":
		id = a.Background
	case a.Task != "" && t.Name == "Monitor":
		id = a.Task
	case a.Async && a.Agent != "" && a.Status != "completed":
		id, kind = a.Agent, "agent"
	case a.Resumed != "" && t.Name == "SendMessage":
		id, kind, resumed = a.Resumed, "agent", true
	}
	id = clip(id, maxID)
	if id == "" {
		return
	}
	if kind == "agent" && !resumed && t.Title != "" {
		c.noteSentFor(id, t.Title)
	}
	if resumed {
		c.noteResumed(id)
	}
	// (Told it had ended before this came: it is over, not going. Of one
	// set going again, only where told so since it was asked to go on: an
	// end told before that was of its run before.)
	if line, over := c.ranOut[id]; over {
		delete(c.ranOut, id)
		if !resumed || line > called {
			if kind == "cmd" {
				what := t.Title
				if what == "" {
					what = t.Detail
				}
				r := Running{ID: id, What: clip(clean(what), maxTitle), Kind: kind, Time: at}
				var ccut bool
				r.Cmd, ccut = cut(clean(t.Detail), maxDetail)
				r.CmdCut = t.detailCut || ccut
				if cwd := c.resultCwd; cwd != "" {
					r.Cwd = cwd
				} else if c.lastCwd != "" {
					r.Cwd = c.lastCwd
				}
				if m := bgOutFile.FindStringSubmatch(said); m != nil {
					r.Out = clip(clean(m[1]), maxDetail)
				}
				c.resolveEndedCmd(r)
			}
			delete(c.pendingEnd, id)
			return
		}
	}
	if _, there := c.running[id]; there || len(c.running) >= maxRunning {
		return
	}
	what := t.Title
	if what == "" || resumed {
		what = t.Detail // (a resumed one: what it was sent now, unless what it was sent off for is known)
		if s := c.sentFor[id]; resumed && s != "" {
			what = s
		}
	}
	r := Running{ID: id, What: clip(clean(what), maxTitle), Kind: kind, Time: at}
	// (A Monitor runs out of time by itself: past that, it is not taken for
	// going, though no word of its end was read.)
	if t.Name == "Monitor" && a.Task != "" && !a.Persistent && a.Timeout > 0 {
		if since, err := time.Parse(time.RFC3339Nano, at); err == nil {
			r.until = since.Add(time.Duration(min(a.Timeout, int64(24*time.Hour/time.Millisecond)))*time.Millisecond + monitorGrace)
		}
	}
	if kind == "cmd" {
		var ccut bool
		r.Cmd, ccut = cut(clean(t.Detail), maxDetail)
		r.CmdCut = t.detailCut || ccut
		if cwd := c.resultCwd; cwd != "" {
			r.Cwd = cwd
		} else if c.lastCwd != "" {
			r.Cwd = c.lastCwd
		}
		if m := bgOutFile.FindStringSubmatch(said); m != nil {
			r.Out = clip(clean(m[1]), maxDetail)
		}
		if initOut := bgAccountOutput(account); initOut != "" {
			r.Output, r.OutputCut = tailCut(initOut, maxBgOutput)
			c.noteBgOutput(id, initOut)
		}
		if newer, ok := c.bgOut[id]; ok && newer.text != "" {
			r.Output, r.OutputCut = newer.text, newer.cut
		}
	}
	c.running[id] = r
	c.runOrder = append(c.runOrder, id)
}

// ended: what the agent was told of work it set going — that it has ended
// (a status), or what it said of itself meanwhile (an event).
func (c *Claude) ended(s, at string) {
	// The file the work writes as it goes is the agent's own, however
	// Claude Code later reports that file as changed (see attached).
	outPath := ""
	if f := taskOutFile.FindStringSubmatch(s); f != nil {
		if p, _ := cut(clean(strings.TrimSpace(f[1])), maxDetail); p != "" {
			c.wroteFile(p)
			outPath = p
		}
	}
	// One notice may be of several at once: a session that ended with work
	// still going says so of all of it in one ("marked stopped"), with a
	// marker among them that is no task of its own.
	ids := taskID.FindAllStringSubmatch(s, maxTaskIDs)
	if ids == nil {
		return
	}
	ev := taskEnded(s)
	rawStatus := ""
	if sm := taskStatus.FindStringSubmatch(s); sm != nil {
		rawStatus = strings.TrimSpace(sm[1])
	}
	over := rawStatus != ""
	var note string
	expired := false
	if evTag := taskEvent.FindStringSubmatch(s); evTag != nil {
		note = clip(clean(strings.TrimSpace(evTag[1])), maxTitle)
		// (A Monitor that ran out of time says so as one of its events,
		// with no status: it is over all the same.)
		expired = monitorExpired.MatchString(strings.TrimSpace(evTag[1]))
		over = over || expired
	}
	if ev == nil && over {
		st := normalizeTaskStatus(rawStatus)
		if st == "" {
			if expired {
				st = "stopped"
			} else if sm := taskSummary.FindStringSubmatch(s); sm != nil && strings.Contains(strings.ToLower(sm[1]), "didn't finish") {
				st = "stopped"
			} else {
				st = "done"
			}
		}
		ev = &Event{Kind: EventTask, Status: st}
	}
	for _, m := range ids {
		id := clip(strings.TrimSpace(m[1]), maxID)
		if id == "" || strings.HasPrefix(id, "__orphan_summary") {
			continue
		}
		if over {
			c.finishRun(id, at, ev, outPath)
			continue
		}
		if r, ok := c.running[id]; ok && note != "" {
			r.Note = note
			c.running[id] = r
		}
	}
}

type pendingEnd struct {
	status  string
	endedAt string
	code    *int
	out     string
	what    string
}

func normalizeTaskStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "failed", "error":
		return "failed"
	case "stopped", "killed", "cancelled", "canceled":
		return "stopped"
	case "completed", "finished", "done":
		return "done"
	default:
		return ""
	}
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func mergeEndedCmd(cur, earlier EndedCmd) EndedCmd {
	if cur.What == "" || (cur.Cmd != "" && cur.What == cur.Cmd && earlier.What != "" && earlier.What != earlier.Cmd) {
		if earlier.What != "" {
			cur.What = earlier.What
		}
	}
	if cur.Time == "" {
		cur.Time = earlier.Time
	}
	if cur.EndedAt == "" {
		cur.EndedAt = earlier.EndedAt
	}
	if cur.Status == "" {
		cur.Status = earlier.Status
	}
	if cur.Code == nil && earlier.Code != nil {
		cur.Code = cloneIntPtr(earlier.Code)
	}
	if cur.Cmd == "" || (cur.CmdCut && earlier.Cmd != "" && !earlier.CmdCut) {
		cur.Cmd = earlier.Cmd
		cur.CmdCut = earlier.CmdCut
	}
	if cur.Cwd == "" {
		cur.Cwd = earlier.Cwd
	}
	if cur.Out == "" {
		cur.Out = earlier.Out
	}
	return cur
}

func (c *Claude) trimEndedCmds() {
	for len(c.endedOrder) > maxEndedCmds {
		drop := c.endedOrder[0]
		c.endedOrder = c.endedOrder[1:]
		delete(c.endedCmds, drop)
	}
}

func (c *Claude) recordEndedCmd(ec EndedCmd) {
	if ec.ID == "" {
		return
	}
	if c.endedCmds == nil {
		c.endedCmds = map[string]EndedCmd{}
	}
	if cur, exists := c.endedCmds[ec.ID]; exists {
		c.endedCmds[ec.ID] = mergeEndedCmd(cur, ec)
		return
	}
	c.endedCmds[ec.ID] = ec
	c.endedOrder = append(c.endedOrder, ec.ID)
	c.trimEndedCmds()
}

func (c *Claude) notePendingEnd(id string, pe pendingEnd) {
	if id == "" {
		return
	}
	if c.pendingEnd == nil {
		c.pendingEnd = map[string]pendingEnd{}
	}
	if cur, exists := c.pendingEnd[id]; exists {
		if cur.status == "" {
			cur.status = pe.status
		}
		if cur.endedAt == "" {
			cur.endedAt = pe.endedAt
		}
		if cur.code == nil && pe.code != nil {
			cur.code = cloneIntPtr(pe.code)
		}
		if cur.out == "" {
			cur.out = pe.out
		}
		if cur.what == "" {
			cur.what = pe.what
		}
		c.pendingEnd[id] = cur
		return
	}
	if len(c.pendingEnd) >= maxRunning*4 {
		for k := range c.pendingEnd {
			delete(c.pendingEnd, k)
			break
		}
	}
	c.pendingEnd[id] = pe
}

func (c *Claude) resolveEndedCmd(r Running) {
	if r.ID == "" || r.Kind != "cmd" {
		return
	}
	earlier := EndedCmd{
		ID:     r.ID,
		What:   r.What,
		Time:   r.Time,
		Cmd:    r.Cmd,
		CmdCut: r.CmdCut,
		Cwd:    r.Cwd,
		Out:    r.Out,
	}
	if cur, ok := c.endedCmds[r.ID]; ok {
		c.endedCmds[r.ID] = mergeEndedCmd(cur, earlier)
		return
	}
	if pe, ok := c.pendingEnd[r.ID]; ok {
		ec := earlier
		ec.EndedAt = pe.endedAt
		ec.Status = pe.status
		if ec.Status == "" {
			ec.Status = "done"
		}
		ec.Code = cloneIntPtr(pe.code)
		if ec.Out == "" && pe.out != "" {
			ec.Out = pe.out
		}
		if ec.What == "" && pe.what != "" {
			ec.What = pe.what
		}
		c.recordEndedCmd(ec)
	}
}

func (c *Claude) finishRun(id, at string, ev *Event, outPath string) {
	if id == "" {
		return
	}
	r, wasLive := c.running[id]
	c.endRun(id)
	if wasLive {
		delete(c.pendingEnd, id)
		if r.Kind != "cmd" {
			return
		}
		ec := EndedCmd{
			ID:      r.ID,
			What:    r.What,
			Time:    r.Time,
			EndedAt: at,
			Status:  "done",
			Cmd:     r.Cmd,
			CmdCut:  r.CmdCut,
			Cwd:     r.Cwd,
			Out:     r.Out,
		}
		if ec.Out == "" && outPath != "" {
			ec.Out = outPath
		}
		if ev != nil && (ev.Status == "done" || ev.Status == "failed" || ev.Status == "stopped") {
			ec.Status = ev.Status
			ec.Code = cloneIntPtr(ev.Code)
			if ec.What == "" && ev.Text != "" {
				ec.What = ev.Text
			}
		}
		c.recordEndedCmd(ec)
		return
	}
	if ev != nil && (ev.Task == "cmd" || ev.Task == "monitor") && (ev.Status == "done" || ev.Status == "failed" || ev.Status == "stopped") {
		delete(c.pendingEnd, id)
		ec := EndedCmd{
			ID:      id,
			What:    ev.Text,
			EndedAt: at,
			Status:  ev.Status,
			Code:    cloneIntPtr(ev.Code),
			Out:     outPath,
		}
		c.recordEndedCmd(ec)
		return
	}
	if ev != nil && ev.Task == "" && (ev.Status == "done" || ev.Status == "failed" || ev.Status == "stopped") {
		c.notePendingEnd(id, pendingEnd{
			status:  ev.Status,
			endedAt: at,
			code:    cloneIntPtr(ev.Code),
			out:     outPath,
			what:    ev.Text,
		})
	}
}

// noteSentFor and noteResumed keep what is known of a subagent (see sentFor,
// resumed), within bounds: past them, what is not kept is only less told.
func (c *Claude) noteSentFor(id, what string) {
	if c.sentFor == nil {
		c.sentFor = map[string]string{}
	}
	if _, there := c.sentFor[id]; there || len(c.sentFor) < maxRunning*4 {
		c.sentFor[id] = what
	}
}

func (c *Claude) noteResumed(id string) {
	if c.resumed == nil {
		c.resumed = map[string]bool{}
	}
	if len(c.resumed) < maxRunning*4 {
		c.resumed[id] = true
	}
}

// endRun takes work off the list of what is still going. Where what set it
// going has not been read (the log read from its middle), it is noted as
// over, so that reading the start later does not set it going again.
func (c *Claude) endRun(id string) {
	if id == "" {
		return
	}
	if _, ok := c.running[id]; !ok {
		if c.ranOut == nil {
			c.ranOut = map[string]int{}
		}
		// (Full: the newest word is the one worth keeping, so one makes
		// way. Work told of as over twice takes one place, not two.)
		for _, twice := c.ranOut[id]; len(c.ranOut) >= maxRunning && !twice; _, twice = c.ranOut[id] {
			for k := range c.ranOut {
				delete(c.ranOut, k)
				break
			}
		}
		c.ranOut[id] = c.lines
		return
	}
	delete(c.running, id)
	c.runOrder = slices.DeleteFunc(c.runOrder, func(x string) bool { return x == id })
}

// taskStatusSaid takes in what Claude Code says of a background task of its own
// accord (a "task_status" attachment): that it has ended, or what it has
// said of itself since. Without this, work the agent stopped itself stays
// on the list as going for as long as the conversation is read.
func (c *Claude) taskStatusSaid(id, status, note, desc, at string) {
	id = clip(id, maxID)
	if id == "" {
		return
	}
	if status != "" && status != "running" && status != "pending" {
		st := normalizeTaskStatus(status)
		if st == "" {
			st = "done"
		}
		c.finishRun(id, at, &Event{Kind: EventTask, Status: st, Text: clip(clean(strings.TrimSpace(desc)), maxTitle)}, "")
		return
	}
	if r, ok := c.running[id]; ok && note != "" {
		r.Note = clip(clean(strings.TrimSpace(note)), maxTitle)
		c.running[id] = r
	}
}

type bgOutputEntry struct {
	text string
	cut  bool
}

var bgOutputTag = regexp.MustCompile(`(?s)<output>(.*?)</output>`)

func (c *Claude) noteBgOutput(id, raw string) {
	id = clip(strings.TrimSpace(id), maxID)
	text := strings.TrimSpace(clean(raw))
	if id == "" || text == "" {
		return
	}
	clipped, truncated := tailCut(text, maxBgOutput)
	entry := bgOutputEntry{text: clipped, cut: truncated}
	if c.bgOut == nil {
		c.bgOut = map[string]bgOutputEntry{}
	}
	if _, exists := c.bgOut[id]; exists || len(c.bgOut) < maxRunning*4 {
		c.bgOut[id] = entry
	}
	if r, ok := c.running[id]; ok && r.Kind == "cmd" {
		r.Output, r.OutputCut = entry.text, entry.cut
		c.running[id] = r
	}
}

func bgOutputTaskID(detail string, account json.RawMessage) string {
	if id := clip(strings.TrimSpace(detail), maxID); id != "" {
		return id
	}
	if len(account) == 0 {
		return ""
	}
	var a struct {
		BashID  string `json:"bash_id"`
		TaskID  string `json:"task_id"`
		ShellID string `json:"shell_id"`
		Task    struct {
			TaskID string `json:"task_id"`
			ID     string `json:"id"`
		} `json:"task"`
	}
	if json.Unmarshal(account, &a) != nil {
		return ""
	}
	for _, s := range []string{a.BashID, a.TaskID, a.ShellID, a.Task.TaskID, a.Task.ID} {
		if id := clip(strings.TrimSpace(s), maxID); id != "" {
			return id
		}
	}
	return ""
}

func bgAccountOutput(account json.RawMessage) string {
	if len(account) == 0 {
		return ""
	}
	var a struct {
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
		Output string `json:"output"`
		Task   struct {
			Output string `json:"output"`
		} `json:"task"`
	}
	if json.Unmarshal(account, &a) != nil {
		return ""
	}
	var parts []string
	if s := strings.TrimSpace(clean(a.Stdout)); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(clean(a.Stderr)); s != "" {
		parts = append(parts, s)
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if s := strings.TrimSpace(clean(a.Output)); s != "" {
		return s
	}
	if s := strings.TrimSpace(clean(a.Task.Output)); s != "" {
		return s
	}
	return ""
}

func bgResultOutput(account json.RawMessage, fallback string) string {
	if out := bgAccountOutput(account); out != "" {
		return out
	}
	if m := bgOutputTag.FindStringSubmatch(fallback); m != nil {
		return strings.TrimSpace(clean(m[1]))
	}
	return strings.TrimSpace(clean(fallback))
}

// handbackReport: the report a subagent handed back, as Claude Code keeps
// it with the call that sent it off (since 2.1.300). "" when there is none.
func handbackReport(account json.RawMessage) string {
	if len(account) == 0 {
		return ""
	}
	var a struct {
		Report string `json:"handbackReport"`
	}
	if json.Unmarshal(account, &a) != nil {
		return ""
	}
	return clean(a.Report)
}

// wroteFiles are the files a call wrote, as Claude Code's account of it
// says: the ones a command changed (all that it names, beyond those whose
// patch is kept) and, for an edit that went through, the file it was of.
func wroteFiles(name string, account json.RawMessage, path string, failed bool) []string {
	var out []string
	if !failed {
		switch name {
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			if path != "" {
				out = append(out, path)
			}
		}
	}
	if len(account) == 0 {
		return out
	}
	var a struct {
		Diff *struct {
			Files []struct {
				Path string `json:"filePath"`
			} `json:"files"`
			Changed []string `json:"changedFiles"`
		} `json:"bashEditDiff"`
	}
	if json.Unmarshal(account, &a) != nil || a.Diff == nil {
		return out
	}
	had := make(map[string]bool, len(a.Diff.Files)+len(a.Diff.Changed))
	for _, p := range out {
		had[p] = true
	}
	add := func(p string) {
		p, _ = cut(clean(p), maxDetail)
		if p == "" || had[p] || len(out) >= maxWrote {
			return
		}
		had[p] = true
		out = append(out, p)
	}
	for _, f := range a.Diff.Files {
		add(f.Path)
	}
	for _, p := range a.Diff.Changed {
		add(p)
	}
	return out
}

// bashFiles are the files a command changed, as Claude Code reports them
// (toolUseResult's bashEditDiff): each with its patch, within maxPatch for
// all of them together; more: it changed that many more than are kept.
func bashFiles(account json.RawMessage) (files []ToolFile, more int) {
	if len(account) == 0 {
		return nil, 0
	}
	var a struct {
		Diff *struct {
			Files []struct {
				Path  string    `json:"filePath"`
				Hunks []rawHunk `json:"hunks"`
			} `json:"files"`
			More int `json:"moreFiles"`
		} `json:"bashEditDiff"`
	}
	if json.Unmarshal(account, &a) != nil || a.Diff == nil {
		return nil, 0
	}
	size := 0
	for _, f := range a.Diff.Files {
		path, _ := cut(clean(f.Path), maxDetail)
		if path == "" {
			continue
		}
		if len(files) >= maxFiles {
			more++
			continue
		}
		out := ToolFile{Path: path}
		out.Patch, out.PatchCut = hunksOf(f.Hunks, &size)
		out.Add, out.Del = countLines(f.Hunks)
		out.PatchCut = out.PatchCut || len(out.Patch) == 0
		files = append(files, out)
	}
	return files, more + max(a.Diff.More, 0)
}

// patchOf is the edit Claude Code reports having made (toolUseResult's
// structuredPatch), within maxPatch; said: it reports one (even empty: a
// file written over with what it held), not for a file it created (whose
// content New already holds). short: some of it was left out.
func patchOf(account json.RawMessage) (hunks []Hunk, short, said bool) {
	if len(account) == 0 {
		return nil, false, false
	}
	var a struct {
		Type  string     `json:"type"`
		Patch *[]rawHunk `json:"structuredPatch"`
	}
	if json.Unmarshal(account, &a) != nil || a.Patch == nil || (a.Type == "create" && len(*a.Patch) == 0) {
		return nil, false, false
	}
	size := 0
	for _, h := range *a.Patch {
		out := Hunk{OldStart: max(h.OldStart, 0), NewStart: max(h.NewStart, 0)}
		for _, l := range h.Lines {
			if l == "" || (l[0] != ' ' && l[0] != '-' && l[0] != '+') {
				continue // ("\\ No newline at end of file", and the like)
			}
			l, c := cut(clean(l), maxPatchLine)
			if size+len(l) > maxPatch {
				if len(out.Lines) > 0 {
					hunks = append(hunks, out)
				}
				return hunks, true, true
			}
			size += len(l)
			out.Lines = append(out.Lines, l)
			short = short || c
		}
		if len(out.Lines) > 0 {
			hunks = append(hunks, out)
		}
	}
	return hunks, short, true
}

// The task list. TodoWrite gives all of it; TaskCreate adds one (its id is
// in its result), TaskUpdate changes one by its id.
var taskCreated = regexp.MustCompile(`^Task #(\w{1,32}) created successfully: (.*)`)

func taskState(s string) string {
	switch s {
	case "pending", "in_progress", "completed":
		return s
	}
	return "pending"
}

func taskChange(name string, raw json.RawMessage) func(c *Claude) {
	switch name {
	case "TodoWrite":
		var in struct {
			Todos []struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"todos"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil
		}
		var list []taskItem
		for _, t := range in.Todos {
			list = append(list, taskItem{Task: Task{Subject: clip(t.Content, maxTitle), Status: taskState(t.Status)}})
		}
		return func(c *Claude) { c.tasks = list; c.trimTasks() }
	case "TaskUpdate":
		var in struct {
			TaskID  string `json:"taskId"`
			Status  string `json:"status"`
			Subject string `json:"subject"`
		}
		if json.Unmarshal(raw, &in) != nil || in.TaskID == "" {
			return nil
		}
		return func(c *Claude) {
			for i := range c.tasks {
				if c.tasks[i].id != in.TaskID {
					continue
				}
				if in.Status == "deleted" {
					c.tasks = append(c.tasks[:i:i], c.tasks[i+1:]...)
					return
				}
				if in.Status != "" {
					c.tasks[i].Status = taskState(in.Status)
				}
				if in.Subject != "" {
					c.tasks[i].Subject = clip(in.Subject, maxTitle)
				}
				return
			}
		}
	}
	return nil
}

// created adds the task a TaskCreate made, from Claude Code's account of it
// or, without one, its result's text.
func (c *Claude) created(account json.RawMessage, text string) {
	var a struct {
		Task struct {
			ID      string `json:"id"`
			Subject string `json:"subject"`
		} `json:"task"`
	}
	id, subject := "", ""
	if json.Unmarshal(account, &a) == nil && a.Task.ID != "" {
		id, subject = a.Task.ID, a.Task.Subject
	} else if m := taskCreated.FindStringSubmatch(text); m != nil {
		id, subject = m[1], m[2]
	}
	if id == "" {
		return
	}
	c.tasks = append(c.tasks, taskItem{id: clip(id, maxID), Task: Task{Subject: clip(subject, maxTitle), Status: "pending"}})
	c.trimTasks()
}

func (c *Claude) trimTasks() {
	if n := len(c.tasks) - maxTasks; n > 0 {
		c.tasks = append([]taskItem(nil), c.tasks[n:]...)
	}
}

// resultText: what came back from a call, as words; images and refs count
// what came back that is not words (pictures read, tools found), for the
// view to say in the language it is read in.
func resultText(raw json.RawMessage) (text string, images, refs int) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return clean(s), 0, 0
	}
	var blocks []claudeBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0, 0
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			images++ // (a picture read: not shown here, but that it came back is)
		case "tool_reference":
			refs++ // (tools found by a search)
		}
	}
	return clean(strings.Join(parts, "\n")), images, refs
}

// Envelopes in user rows. Claude Code wraps what it writes there for its own
// purposes in tags; the person's own text that happens to start with "<" is
// kept as it is.
var (
	envelopeTag      = regexp.MustCompile(`^\s*<([a-z][a-z0-9-]*)[\s>]`)
	taskSummary      = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	taskStatus       = regexp.MustCompile(`(?s)<status>(.*?)</status>`)
	taskID           = regexp.MustCompile(`(?s)<task-id>(.*?)</task-id>`)
	crossSession     = regexp.MustCompile(`^\s*<cross-session-message[^>]*\bfrom-name\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	crossSessionAddr = regexp.MustCompile(`^\s*<cross-session-message[^>]*\sfrom\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	taskEvent        = regexp.MustCompile(`(?s)<event>(.*?)</event>`)
	// "[Monitor expired after 30m with 2 events delivered. Re-arm it if you
	// still need the watch.]", "[Monitor timed out — re-arm if needed.]",
	// "[Monitor stopped]"…
	monitorExpired = regexp.MustCompile(`^\[Monitor (?:expired|timed out|stopped)\b`)
	taskOutFile    = regexp.MustCompile(`(?s)<output-file>(.*?)</output-file>`)
	// (A command set going in the background: "Output is being written to: /tmp/…/tasks/<id>.output. You will…")
	bgOutFile     = regexp.MustCompile(`Output is being written to: (/\S+?)\.?(?:\s|$)`)
	commandName   = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	commandArgs   = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	tagContent    = regexp.MustCompile(`(?s)^\s*<([a-z-]+)>(.*?)</[a-z-]+>\s*$`)
	pastedContent = regexp.MustCompile(`(?s)<pasted_content id="([^"]*)">\n?(.*?)\n?</pasted_content id="([^"]*)">`)
	imageToken    = regexp.MustCompile(`\[Image #\d+\]`)
	imageSource   = regexp.MustCompile(`^\[Image: source: (.+)\]$`)
	ansiSequence  = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|\x1b[@-_]")
)

// classifyUserText says what a user row's text is: the person's ("user"),
// a note, or nothing to show (""), and the text to show for it.
func classifyUserText(s string) (role, text string) {
	// (What Claude Code writes when it was stopped: a note, not the person's.)
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "[Request interrupted by user") && strings.HasSuffix(t, "]") && len(t) < 80 {
		return RoleNote, t
	}
	m := envelopeTag.FindStringSubmatch(s)
	if m == nil {
		if strings.TrimSpace(s) == "" {
			return "", ""
		}
		return RoleUser, unpasted(s)
	}
	switch m[1] {
	case "command-message":
		// (Its name may follow: the command, as when the name comes first.)
		if text, ok := slashCommand(s); ok {
			return RoleUser, text
		}
		return "", ""
	case "system-reminder":
		if rest := withoutReminders(s); rest != "" && rest != s {
			return classifyUserText(rest)
		}
		return "", ""
	case "local-command-caveat", "user-memory-input":
		return "", ""
	// Another session's agent writing to this one: its words, not the
	// person's (the envelope says the socket it came by and the hops it
	// took, which is nothing to read).
	case "cross-session-message":
		if t := clean(bodyAfterTag(s, "cross-session-message")); t != "" {
			return RoleNote, t
		}
		return "", ""
	// (A subagent handing its report back to the session that sent it: the
	// agent's own, not the person's, though it waits in the queue as one.)
	case "agent-message":
		return "", ""
	case "command-name":
		if text, ok := slashCommand(s); ok {
			return RoleUser, text
		}
		return "", ""
	case "local-command-stdout", "local-command-stderr", "bash-stdout", "bash-stderr":
		if t := strings.TrimSpace(clean(inner(s))); t != "" {
			return RoleNote, t
		}
		return "", ""
	case "bash-input":
		return RoleUser, "! " + strings.TrimSpace(inner(s))
	case "task-notification":
		n, notice := noticeOf(s)
		if !notice {
			return RoleUser, unpasted(s) // (a notice with words around it: the person's, quoting one, whole)
		}
		s = n
		if sm := taskSummary.FindStringSubmatch(s); sm != nil {
			sum := clip(strings.TrimSpace(html.UnescapeString(sm[1])), maxDetail)
			// (What a Monitor's event said, on the line after its summary:
			// "Monitor event: \"<what>\"" alone says nothing of it.)
			if strings.HasPrefix(sum, "Monitor event:") {
				if ev := taskEvent.FindStringSubmatch(s); ev != nil {
					if t := clip(strings.TrimSpace(clean(html.UnescapeString(ev[1]))), maxMonitorEvent); t != "" {
						sum += "\n" + t
					}
				}
			}
			return RoleNote, sum
		}
		if st := taskStatus.FindStringSubmatch(s); st != nil {
			return RoleNote, strings.TrimSpace(st[1])
		}
		return "", ""
	}
	return RoleUser, unpasted(s)
}

// taskEnded: a notice that work set going in the background ended (or
// waits), as Claude Code words its summary — `Background command "<what>"
// completed (exit code 0)`, `Agent "<what>" finished`, `Monitor "<what>"
// script failed (exit 1)`…: what it was, its name (a command's
// description, else the command itself), how it ended. nil, another
// wording (said as a note, as it is).
func taskEnded(s string) *Event {
	// (Only a notice itself, whole: not the person's words that quote one.)
	if !taskNotice(s) {
		return nil
	}
	t := strings.TrimSpace(s)
	sm := taskSummary.FindStringSubmatch(t)
	if sm == nil {
		return nil
	}
	m := taskSaid.FindStringSubmatch(strings.TrimSpace(html.UnescapeString(sm[1])))
	if m == nil {
		return nil
	}
	ev := &Event{Kind: EventTask, Task: map[string]string{"Background command": "cmd", "Agent": "agent", "Monitor": "monitor"}[m[1]]}
	if idm := taskID.FindStringSubmatch(t); idm != nil {
		if id := clip(strings.TrimSpace(idm[1]), maxID); id != "" && !strings.HasPrefix(id, "__orphan_summary") {
			ev.TaskID = id
		}
	}
	how := m[3]
	switch {
	case taskDone.MatchString(how):
		ev.Status = "done"
	case taskFailed.MatchString(how):
		ev.Status = "failed"
	case taskWaiting.MatchString(how):
		ev.Status = "waiting"
	case taskStopped.MatchString(how):
		ev.Status = "stopped"
	default:
		return nil // (another wording: said as it is)
	}
	ev.Text, ev.Cut = cut(clean(m[2]), maxDetail)
	// (Its exit code as its wording says it: not one a reason it was stopped for mentions.)
	if cm := taskCode.FindStringSubmatch(how); cm != nil && ev.Status != "stopped" && ev.Status != "waiting" {
		if n, err := strconv.Atoi(cm[1]); err == nil {
			ev.Code = &n
			if n != 0 && ev.Status == "done" {
				ev.Status = "failed"
			}
		}
	}
	return ev
}

// noticeOf: s as one notice of Claude Code's (taskNotice), the reminders it
// may put after one dropped (see withoutReminders); ok false, s as it is
// (the person's words, quoting a notice and a reminder, are kept whole).
// (A paste of exactly a notice and a reminder reads as a notice: the log
// does not say who wrote it. review510)
func noticeOf(s string) (string, bool) {
	if taskNotice(s) {
		return s, true
	}
	if t := withoutReminders(s); t != s && taskNotice(t) {
		return t, true
	}
	return s, false
}

func hasReminderTag(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "<system-reminder") || strings.Contains(l, "</system-reminder")
}

// withoutReminders: s without the reminders Claude Code puts after a notice
// of its own (a /goal check-in: <task-notification>…</task-notification>
// then <system-reminder>…</system-reminder>), which are none of what is
// shown: the notice alone, as one (it was shown as tags, as the person's).
// If nested or unclosed reminder tags remain after stripping, returns s
// unchanged so callers hide the row instead of exposing stray fragments.
func withoutReminders(s string) string {
	if !strings.Contains(s, "<system-reminder>") {
		return s
	}
	out := strings.TrimSpace(reminderBlock.ReplaceAllString(s, ""))
	if hasReminderTag(out) {
		return s
	}
	return out
}

var reminderBlock = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// taskNotice: s is one notice of Claude Code's (task-notification) and
// nothing else: what it says of work set going is taken (not the person's
// words that quote one, nor one with words of theirs around it).
// EndedAgents is the subagents a notice of Claude Code's says ended —
// finished, failed or stopped, not one waiting —, by their task ids (by
// its summary where it gives none): none where it is no such notice. The
// background prober (web/herdr_bg.go) takes them off the count a turn's end
// wrote: a subagent back with no turn begun after it (Claude Code at rest,
// a compaction since) is no longer out. (By id, as one notice may be
// written twice — an attachment and a user row — or a subagent woken again
// end twice.)
func EndedAgents(s string) []string {
	n, notice := noticeOf(s)
	if !notice {
		return nil
	}
	ev := taskEnded(n)
	if ev == nil || ev.Task != "agent" || ev.Status == "waiting" {
		return nil
	}
	var ids []string
	for _, m := range taskID.FindAllStringSubmatch(n, maxTaskIDs) {
		if id := strings.TrimSpace(m[1]); id != "" && !strings.HasPrefix(id, "__orphan_summary") {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		ids = []string{"summary:" + ev.Text}
	}
	return ids
}

func taskNotice(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "<task-notification>") && strings.HasSuffix(t, "</task-notification>") && strings.Count(t, "<task-notification>") == 1
}

// How Claude Code words a background task's end (2.1.31x): each wording
// whole, its exit code in one of its forms.
var (
	taskSaid    = regexp.MustCompile(`(?s)^(Background command|Agent|Monitor) "(.*)" ([^"]*)$`)
	taskDone    = regexp.MustCompile(`^(?:completed|finished)(?: \(exit code -?\d{1,4}(?:: [^)]*)?\))?$`)
	taskFailed  = regexp.MustCompile(`^(?:failed|script failed)(?: with exit code -?\d{1,4}| \(exit(?: code)? -?\d{1,4}(?:: [^)]*)?\))?$`)
	taskWaiting = regexp.MustCompile(`^is waiting on its own background work$`)
	taskStopped = regexp.MustCompile(`^was (?:stopped|killed)(?:: .*)?$`)
	taskCode    = regexp.MustCompile(`exit(?: code)? (-?\d{1,4})`)
)

// unpasted is the text with what Claude Code wraps a paste in taken off
// (<pasted_content id="…">…</pasted_content id="…">, the same id at both
// ends): as it was typed.
// (The wrapper comes with newlines of its own around it, and the paste's
// own at its ends: blank lines at the message's start and end are let go,
// what is indented at its first line's start kept.)
func unpasted(s string) string {
	if !strings.Contains(s, "<pasted_content id=") {
		return s
	}
	s = pastedContent.ReplaceAllStringFunc(s, func(w string) string {
		m := pastedContent.FindStringSubmatch(w)
		if m[1] != m[3] {
			return w
		}
		return m[2]
	})
	return blankEnds(s)
}

// blankEnds is a text without blank lines at its start and end (what is
// indented at its first line's start kept).
func blankEnds(s string) string {
	return strings.TrimRight(blankLead.ReplaceAllString(s, ""), " \t\r\n")
}

// (Blank lines at a text's start.)
var blankLead = regexp.MustCompile(`^(?:[ \t\r]*\n)+`)

// noImageTokens is a message's text without the "[Image #N]" Claude Code
// puts in for each picture it carries (the pictures are parts of their own).
func noImageTokens(s string) string {
	t := imageToken.ReplaceAllString(s, "")
	if t == s {
		return s
	}
	return strings.TrimSpace(t)
}

func slashCommand(s string) (string, bool) {
	m := commandName.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	name := strings.TrimSpace(m[1])
	if name == "" {
		return "", false
	}
	if a := commandArgs.FindStringSubmatch(s); a != nil && strings.TrimSpace(a[1]) != "" {
		name += " " + strings.TrimSpace(a[1])
	}
	return name, true
}

func inner(s string) string {
	if m := tagContent.FindStringSubmatch(s); m != nil {
		return m[2]
	}
	return s
}

// toolInput picks what to show of a call's input: what it is for and what
// it acts on. detailCut reports whether the detail string was truncated at
// maxDetail (used by Bash/Monitor to avoid synthetic command-text matching on
// truncated commands).
func toolInput(name string, raw json.RawMessage) (title, detail, old, new string, detailCut bool) {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return "", "", "", "", false
	}
	str := func(k string) string {
		v, _ := in[k].(string)
		return v
	}
	d := func(s string) string { s, _ = cut(clean(s), maxDetail); return s }
	switch name {
	case "Bash":
		cmd, cut := cut(clean(str("command")), maxDetail)
		return d(str("description")), cmd, "", "", cut
	case "Read", "Write", "Edit", "MultiEdit", "NotebookEdit":
		p := str("file_path")
		if p == "" {
			p = str("notebook_path")
		}
		switch name {
		case "Edit":
			return "", d(p), d(str("old_string")), d(str("new_string")), false
		case "Write":
			return "", d(p), "", d(str("content")), false
		case "MultiEdit":
			var olds, news []string
			if edits, ok := in["edits"].([]any); ok {
				for _, e := range edits {
					if m, ok := e.(map[string]any); ok {
						o, _ := m["old_string"].(string)
						n, _ := m["new_string"].(string)
						olds, news = append(olds, o), append(news, n)
					}
				}
			}
			return "", d(p), d(strings.Join(olds, "\n…\n")), d(strings.Join(news, "\n…\n")), false
		}
		return "", d(p), "", "", false
	case "Grep", "Glob":
		s := str("pattern")
		if p := str("path"); p != "" {
			s += "  " + p
		}
		return "", d(s), "", "", false
	case "WebFetch":
		return "", d(str("url")), "", "", false
	case "WebSearch", "ToolSearch":
		return "", d(str("query")), "", "", false
	case "Agent", "Task":
		return d(str("description")), d(str("prompt")), "", "", false
	case "Skill":
		return "", d(str("skill")), "", "", false
	case "Monitor":
		cmd, cut := cut(clean(str("command")), maxDetail)
		return d(str("description")), cmd, "", "", cut
	case "TaskStop":
		return "", d(str("task_id")), "", "", false
	case "BashOutput", "TaskOutput":
		return "", d(told(in, "bash_id", "task_id", "shell_id")), "", "", false
	case "Artifact":
		// Which of the tool's doings it is (publishing, when it does not say).
		act := str("action")
		if act == "" {
			act = "publish"
		}
		return "", d(strings.TrimSpace(act + " " + told(in, "title", "file_path", "url", "type_url", "intent"))), "", "", false
	case "ArtifactData":
		return "", d(strings.TrimSpace(str("action") + " " + told(in, "collection", "doc_id", "url"))), "", "", false
	case "SendMessage":
		return d(str("to")), d(told(in, "summary", "message", "content")), "", "", false
	case "ScheduleWakeup":
		return "", d(told(in, "reason", "prompt")), "", "", false
	case "CronCreate", "CronDelete", "CronList":
		return "", d(strings.TrimSpace(str("cron") + " " + told(in, "prompt", "id"))), "", "", false
	case "ListAgents", "advisor":
		return "", "", "", "", false // (nothing of its own to say: its line is the verb)
	case "TaskCreate", "TaskUpdate":
		s := str("subject")
		if name == "TaskUpdate" {
			s = strings.TrimSpace("#" + str("taskId") + " " + str("status") + " " + s)
		}
		return "", d(s), "", "", false
	case "TodoWrite":
		var lines []string
		if todos, ok := in["todos"].([]any); ok {
			for _, t := range todos {
				if m, ok := t.(map[string]any); ok {
					s, _ := m["content"].(string)
					mark := "[ ]"
					switch m["status"] {
					case "completed":
						mark = "[x]"
					case "in_progress":
						mark = "[~]"
					}
					lines = append(lines, mark+" "+s)
				}
			}
		}
		return "", d(strings.Join(lines, "\n")), "", "", false
	case "AskUserQuestion":
		var qs []string
		if list, ok := in["questions"].([]any); ok {
			for _, q := range list {
				if m, ok := q.(map[string]any); ok {
					s, _ := m["question"].(string)
					qs = append(qs, s)
				}
			}
		}
		return "", d(strings.Join(qs, "\n")), "", "", false
	}
	// An MCP server's tool: its own name (most of the whole one is the
	// server's) and what it acts on. A browser's doing says "browser" on
	// its line already, so its name keeps only the doing.
	if _, tool, ok := mcpTool(name); ok {
		tool = strings.TrimPrefix(tool, "browser_")
		return "", d(strings.TrimSpace(tool + " " + anyText(in))), "", "", false
	}
	// Another tool nothing here knows: what it acts on, if its input says.
	return "", d(anyText(in)), "", "", false
}

// mcpTool splits an MCP server's tool name (mcp__<server>__<tool>) into the
// server and the tool's own name.
func mcpTool(name string) (server, tool string, ok bool) {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return "", "", false
	}
	i := strings.LastIndex(rest, "__")
	if i <= 0 || i+2 >= len(rest) {
		return "", rest, rest != ""
	}
	return rest[:i], rest[i+2:], true
}

// toldFirst are the fields that say what a call acts on, most telling
// first: a tool nothing here knows is read by them before anything else
// its input holds (which is how "engine", "level" or "colorScheme" used to
// end up on the line).
var toldFirst = []string{
	"url", "path", "file_path", "filename", "file", "dir", "query", "q", "sql",
	"command", "cmd", "text", "prompt", "message", "content", "summary", "name",
	"app", "page_id", "doc_id", "id", "element", "key", "pattern", "regex",
	"code", "function", "collection", "skill", "reason", "cron", "task_id",
	"action", "kind", "intent",
}

// told is the first of the given fields the input holds.
func told(in map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := in[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// anyText is what an unknown tool's input says it acts on: the most telling
// field it holds, else its first text field by name.
func anyText(in map[string]any) string {
	if s := told(in, toldFirst...); s != "" {
		return s
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := in[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func textPart(kind, s string) Part {
	s, trunc := cut(clean(s), maxText)
	return Part{Kind: kind, Text: s, Truncated: trunc}
}

// clean makes text from the log safe to show as text: valid UTF-8, without
// terminal escape sequences, control characters other than tab and newline,
// or the direction overrides that make text read other than it is.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = ansiSequence.ReplaceAllString(s, "")
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
}

// cut shortens s to at most n bytes, at a character boundary. What it keeps
// is a copy: a slice of a long line would keep the whole line in memory.
func cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return strings.Clone(s), false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n]), true
}

func clip(s string, n int) string {
	s, _ = cut(clean(s), n)
	return s
}

// What went wrong that the thread would otherwise not show at all. Claude
// Code writes each of these as a row of its own and says it on the screen;
// without them the agent is seen falling silent, or answering half a
// sentence, with nothing said of why.
//
// (An answer stopped by the model's safeguards also has stop_reason
// "refusal" and no words in it; of 13 sessions where that happened, every
// one had the system row too, so that row alone is shown.)
func (c *Claude) systemTrouble(r *claudeRow) *Trouble {
	switch r.Subtype {
	case "model_refusal_fallback", "model_refusal_no_fallback":
		// (Its own words first, as Claude Code shows them; else what the
		// interface said of it.)
		text := ""
		var said string
		if json.Unmarshal(r.Content, &said) == nil {
			text = strings.TrimSpace(said)
		}
		if text == "" {
			text = strings.TrimSpace(r.APIRefusalExplanation)
		}
		// (Which request, to tell the provider of it: what the row Claude Code
		// makes up after this one said too, which is not shown: see assistant.)
		if id := strings.TrimSpace(r.RequestID); id != "" {
			text = strings.TrimSpace(text + "\nRequest ID: " + clip(id, maxMeta))
		}
		said, cutOff := cut(text, maxTrouble)
		t := &Trouble{Kind: TroubleRefused, Text: said, Cut: cutOff}
		if m := strings.TrimSpace(r.FallbackModel); m != "" && r.Subtype == "model_refusal_fallback" {
			t.Name, t.Again = clip(m, maxMeta), true
		}
		return t
	case "api_error":
		var e struct {
			Message   string `json:"message"`
			Formatted string `json:"formatted"`
			Status    int    `json:"status"`
		}
		if len(r.Error) == 0 || json.Unmarshal(r.Error, &e) != nil {
			return nil
		}
		text := strings.TrimSpace(e.Formatted)
		if text == "" {
			text = strings.TrimSpace(e.Message)
		}
		if text == "" && e.Status == 0 {
			return nil
		}
		said, cutOff := cut(text, maxTrouble)
		t := &Trouble{Kind: TroubleAPI, Text: said, Status: e.Status, Cut: cutOff}
		if a, m := count(r.RetryAttempt), count(r.MaxRetries); a > 0 && m >= a && m < 1000 {
			t.Attempt, t.Max, t.RetryMs = int(a), int(m), count(r.RetryInMs)
		}
		return t
	case "stop_hook_summary":
		// (Written after every turn, almost always with nothing to say:
		// only one that failed or held the agent back is shown.)
		text := ""
		for _, e := range r.HookErrors {
			if e = strings.TrimSpace(e); e != "" {
				text = e
				break
			}
		}
		if text == "" && !r.PreventedContinuation {
			return nil
		}
		said, cutOff := cut(text, maxTrouble)
		return &Trouble{Kind: TroubleHook, Text: said, Cut: cutOff, Again: r.PreventedContinuation}
	}
	return nil
}

// scheduledTurn: a scheduled task's prompt, written as a message of the
// person's (not as Claude Code's own, as it mostly is): not theirs, but its
// firing, told as such (Echo: where its firing was written just before it,
// the view shows one of the two, whatever part of the log each was read in).
func (c *Claude) scheduledTurn(r *claudeRow, text string) {
	said, cutOff := cut(text, maxTrouble)
	c.add(r, RoleNote, []Part{{Kind: KindEvent, Event: &Event{Kind: EventScheduled, Text: said, Cut: cutOff, Echo: true}}})
}

// systemEvent: what a system row tells of the session itself (see Event),
// else nil.
func systemEvent(r *claudeRow) *Event {
	switch r.Subtype {
	case "compact_boundary":
		var m struct {
			Trigger    json.RawMessage `json:"trigger"`
			PreTokens  json.RawMessage `json:"preTokens"`
			PostTokens json.RawMessage `json:"postTokens"`
			DurationMs json.RawMessage `json:"durationMs"`
		}
		_ = json.Unmarshal(r.CompactMetadata, &m)
		trigger := word(m.Trigger)
		if trigger != "auto" && trigger != "manual" {
			trigger = ""
		}
		return &Event{Kind: EventCompact, Trigger: trigger, Pre: count(m.PreTokens), Post: count(m.PostTokens), Ms: count(m.DurationMs)}
	case "informational":
		var s string
		if json.Unmarshal(r.Content, &s) != nil {
			return nil
		}
		switch {
		case strings.HasPrefix(s, "Compacted while idle"),
			// (A summary written in the background while the person was away,
			// taken as they came back: compacted while idle as well.)
			strings.HasPrefix(s, "Compacted using a summary written while you were away"):
			return &Event{Kind: EventIdleCompact}
		case strings.HasPrefix(s, "Usage limit reached") && strings.Contains(s, "continuing automatically"):
			return &Event{Kind: EventLimitWait}
		case strings.HasPrefix(s, "Usage limit reset"):
			return &Event{Kind: EventLimitReset}
		case strings.HasPrefix(s, "Automatic continue cancelled"):
			said, cutOff := cut(clean(s), maxTrouble)
			return &Event{Kind: EventLimitCancelled, Text: said, Cut: cutOff}
		}
		// (Any other: as it was said, how loud it was.)
		if t := strings.TrimSpace(s); t != "" {
			said, cutOff := cut(clean(t), maxNotice)
			level := word(r.Level)
			if level != "warning" {
				level = "notice"
			}
			return &Event{Kind: EventNotice, Text: said, Cut: cutOff, Level: level}
		}
	case "away_summary":
		var s string
		if json.Unmarshal(r.Content, &s) == nil && strings.TrimSpace(s) != "" {
			said, cutOff := cut(clean(strings.TrimSpace(s)), maxRecap)
			return &Event{Kind: EventRecap, Text: said, Cut: cutOff}
		}
	case "scheduled_task_fire":
		var s string
		_ = json.Unmarshal(r.Prompt, &s)
		said, cutOff := cut(clean(strings.TrimSpace(s)), maxTrouble)
		return &Event{Kind: EventScheduled, Text: said, Cut: cutOff, Loop: word(r.TaskKind) == "loop"}
	}
	return nil
}

// limitOf: an error row of Claude Code's that says the plan's usage limit
// was reached ({status: "rejected", resetsAt}), as an event; else nil (any
// other error, a rate limit of the interface's own, shows as it is).
func limitOf(r *claudeRow) *Event {
	if !r.IsAPIErrorMessage || word(r.Error) != "rate_limit" || len(r.QuotaLimits) == 0 {
		return nil
	}
	var q struct {
		Status        json.RawMessage `json:"status"`
		ResetsAt      json.RawMessage `json:"resetsAt"`
		RateLimitType json.RawMessage `json:"rateLimitType"`
	}
	if json.Unmarshal(r.QuotaLimits, &q) != nil || word(q.Status) != "rejected" {
		return nil
	}
	at := count(q.ResetsAt)
	if at == 0 {
		return nil
	}
	var text string
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "text" {
				text = b.Text
				break
			}
		}
	}
	said, cutOff := cut(clean(strings.TrimSpace(text)), maxTrouble)
	return &Event{Kind: EventLimit, ResetsAt: at, LimitKind: word(q.RateLimitType), Text: said, Cut: cutOff}
}

// goalOf: a goal_status attachment as an event: the goal set (sentinel),
// or judged met or not, with why; nil without a condition.
func goalOf(met, sentinel, condition, reason json.RawMessage) *Event {
	var cond, why string
	_ = json.Unmarshal(condition, &cond)
	_ = json.Unmarshal(reason, &why)
	if strings.TrimSpace(cond) == "" {
		return nil
	}
	var m, s bool
	_ = json.Unmarshal(met, &m)
	_ = json.Unmarshal(sentinel, &s)
	g, cutG := cut(clean(strings.TrimSpace(cond)), maxRecap)
	w, cutW := cut(clean(strings.TrimSpace(why)), maxRecap)
	return &Event{Kind: EventGoal, Goal: g, Set: s && !m, Met: m, Why: w, Cut: cutG || cutW}
}

// count: a number a row says of something counted (0 for none, or one
// that cannot be a count: not a number, below 0, past any real count).
func count(raw json.RawMessage) int64 {
	var f float64
	if json.Unmarshal(raw, &f) != nil || f < 0 || f > 1<<50 {
		return 0
	}
	return int64(f)
}

// word: a short string a row says ("" for none, or one not a string).
func word(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return clip(s, maxMeta)
}

// hookTrouble: a hook of the person's that failed, by the kind of row
// Claude Code wrote for it. nil for anything else (a hook that worked, or
// one with something to say, is no trouble of theirs).
func hookTrouble(kind, name, event, stderr string, exit int, timedOut bool, timeout int64) *Trouble {
	which := strings.TrimSpace(name)
	if which == "" {
		which = strings.TrimSpace(event)
	}
	switch kind {
	case "hook_cancelled":
		t := &Trouble{Kind: TroubleHook, Name: clip(which, maxMeta)}
		if timedOut && timeout > 0 {
			t.Secs = int(min((timeout+999)/1000, 1<<20)) // (what it was given, in whole seconds)
		}
		return t
	case "hook_non_blocking_error":
		said, cutOff := cut(strings.TrimSpace(stderr), maxTrouble)
		return &Trouble{Kind: TroubleHook, Name: clip(which, maxMeta), Text: said, Cut: cutOff, Status: exit}
	}
	return nil
}

// subagentOf: the subagent a call sent off (Agent, Task), by its id as
// Claude Code's account of the call gives it; "" for none, or one not of
// the form of its log's name.
func subagentOf(account json.RawMessage) string {
	if len(account) == 0 {
		return ""
	}
	var a struct {
		Agent json.RawMessage `json:"agentId"`
	}
	if json.Unmarshal(account, &a) != nil {
		return ""
	}
	if id := word(a.Agent); SubagentID(id) {
		return id
	}
	return ""
}

// SubagentID: an id of a subagent, as its log is named (agent-<id>.jsonl).
func SubagentID(id string) bool {
	if len(id) < 6 || len(id) > 40 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// asksOf: the questions of an AskUserQuestion's input, within bounds.
func asksOf(input json.RawMessage) []Ask {
	var in struct {
		Questions []struct {
			Header      string `json:"header"`
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Multiple    bool   `json:"multiple"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
				Preview     string `json:"preview"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	var out []Ask
	for i, q := range in.Questions {
		if i == maxAsks {
			for j := range out { // (more than are kept: none of them is drawn from here)
				out[j].Cut = true
			}
			break
		}
		a := Ask{Header: clip(q.Header, maxMeta), Multi: q.MultiSelect || q.Multiple}
		var cutQ bool
		a.Question, cutQ = cut(clean(q.Question), maxAskText)
		a.Cut = cutQ || len(q.Options) > maxOptions
		for j, o := range q.Options {
			if j == maxOptions {
				break
			}
			label, cutL := cut(clean(o.Label), maxAskText)
			p, cutP := cut(clean(o.Preview), maxPreview)
			a.Cut = a.Cut || cutL
			a.Options = append(a.Options, AskOption{Label: label, Description: clip(o.Description, maxAskText), Preview: p, PreviewCut: cutP})
		}
		out = append(out, a)
	}
	return out
}

// answersOf: what was answered to each question, as Claude Code's account
// of the call says it ({answers: {question: answer}}).
func answersOf(asks []Ask, account json.RawMessage) []string {
	var acc struct {
		Answers map[string]string `json:"answers"`
	}
	if json.Unmarshal(account, &acc) != nil || len(acc.Answers) == 0 {
		return nil
	}
	// (By the question as it is kept: cut and cleaned as it was; two that
	// are kept alike are told by neither.)
	got := make(map[string]string, len(acc.Answers))
	alike := map[string]bool{}
	for q, v := range acc.Answers {
		k, _ := cut(clean(q), maxAskText)
		if _, ok := got[k]; ok {
			alike[k] = true
		}
		got[k] = v
	}
	for k := range alike {
		delete(got, k)
	}
	kept := map[string]int{}
	for _, a := range asks {
		kept[a.Question]++
	}
	out := make([]string, len(asks))
	for i, a := range asks {
		if kept[a.Question] == 1 {
			out[i] = clip(got[a.Question], maxAskText)
		}
	}
	return out
}

// planOf: the plan an ExitPlanMode puts to the person (Claude Code writes
// it into the call's input, from the plan's file), and that file.
func planOf(input json.RawMessage) (string, bool, string) {
	var in struct {
		Plan         string `json:"plan"`
		PlanFilePath string `json:"planFilePath"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", false, ""
	}
	p, cutP := cut(clean(in.Plan), maxPlan)
	return p, cutP, clip(in.PlanFilePath, maxDetail)
}

// costOf reads a cost-state row. Its modelUsage is an object by model, or
// (some versions) that object as a string.
func costOf(r *claudeRow) *Cost {
	c := &Cost{USD: r.TotalCostUSD, Unknown: r.HasUnknownModelCost, Added: r.TotalLinesAdded, Removed: r.TotalLinesRemoved, APIMs: r.TotalAPIDuration}
	if r.StartTime > 0 && r.TotalDuration > 0 {
		c.At = r.StartTime + r.TotalDuration
	}
	raw := r.ModelUsage
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var by map[string]struct {
		In         int64   `json:"inputTokens"`
		Out        int64   `json:"outputTokens"`
		CacheRead  int64   `json:"cacheReadInputTokens"`
		CacheWrite int64   `json:"cacheCreationInputTokens"`
		USD        float64 `json:"costUSD"`
	}
	if json.Unmarshal(raw, &by) == nil {
		for m, u := range by {
			c.Models = append(c.Models, ModelCost{Model: clip(m, maxMeta), In: u.In, Out: u.Out, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, USD: u.USD})
		}
		sort.Slice(c.Models, func(i, j int) bool {
			if c.Models[i].USD != c.Models[j].USD {
				return c.Models[i].USD > c.Models[j].USD
			}
			return c.Models[i].Model < c.Models[j].Model
		})
		if len(c.Models) > maxCostModels {
			c.Models = c.Models[:maxCostModels]
		}
	}
	return c
}

// shellOutput reads what a "!" command printed: Claude Code's
// <bash-stdout>…</bash-stdout><bash-stderr>…</bash-stderr> (its text with
// &lt; &gt; &amp; written for < > &, as in XML); ok false where s is not
// that, sh nil where nothing was printed.
func shellOutput(s string) (sh *Shell, ok bool) {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "<bash-stdout>") && !strings.HasPrefix(t, "<bash-stderr>") {
		return nil, false
	}
	of := func(re *regexp.Regexp) string {
		m := re.FindStringSubmatch(t)
		if m == nil {
			return ""
		}
		return strings.TrimRight(clean(html.UnescapeString(m[1])), "\n ")
	}
	out, errs := of(shellStdout), of(shellStderr)
	if strings.TrimSpace(out) == "" && strings.TrimSpace(errs) == "" {
		return nil, true
	}
	var as Tool
	as.setResult(out)
	sh = &Shell{Out: as.Result, OutTail: as.ResultTail, Omitted: as.Omitted, Truncated: as.Truncated}
	if errs != "" {
		sh.Err = clip(errs, maxShellErr)
		sh.ErrCut = len(sh.Err) < len(errs)
	}
	return sh, true
}

var (
	shellStdout = regexp.MustCompile(`(?s)<bash-stdout>(.*?)</bash-stdout>`)
	shellStderr = regexp.MustCompile(`(?s)<bash-stderr>(.*?)</bash-stderr>`)
)
