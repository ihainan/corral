package convo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Codex reads Codex's session log (~/.codex/sessions/…/rollout-*.jsonl),
// fed in order, into entries as Claude does Claude Code's:
//   - "event_msg" rows of type item_completed with a UserMessage item hold
//     what the person wrote (the "user" response items also hold what
//     Codex sends on their behalf: instructions, the environment);
//   - "response_item" rows hold the model's output: a message (its text),
//     reasoning (its summary, as thinking), a tool call (custom_tool_call:
//     a script calling tools.exec_command, tools.apply_patch…; or a
//     function_call) and, by call_id, what came back;
//   - task_started, task_complete and turn_aborted say whether it works
//     (task_complete also what went wrong with the turn, if anything);
//   - turn_context and thread_settings_applied say the model and the
//     approval policy; token_count how full the context is;
//   - "compacted" rows hold the summary of a compacted session.
type Codex struct {
	entries []*Entry
	seq     int
	rev     int
	tools   map[string][]*Tool // by call_id (an apply_patch of several files is one call)
	// seen: the things Codex tells of on their own (a command it ran, a
	// search it made), by the id it gives them, so that one told of again
	// (as it goes on, then as it ends) is the one line throughout.
	seen map[string]*Tool
	// itemCmds: it tells of each command on its own in this conversation,
	// so the lines of the calls that run them are not shown (they would be
	// the same commands again).
	itemCmds   bool
	orphans    map[string]codexOut
	meta       Meta
	cwd        string // session/turn working directory for canonical path matching
	title      string // (its first message: Codex names no session)
	working    bool
	known      bool // (a row said whether it works)
	trimmed    bool
	ctxSaid    bool
	effortSaid bool // an effective setting, including the default (null), was read
	errSaid    bool // (an older Codex's error row said what went wrong with this turn)
	// importCalls: the imported tool calls (see importedRecord) whose
	// results have not come, in their order: the next imported result is
	// the first's (several called at once, their results come in turn).
	importCalls []*Tool
	importLost  bool // (too many waited: none paired after)
	Skipped     int
	// Turns, to tell what a backtrack takes back: the first entry of each
	// turn not taken back (a turn starts at task_started; its first entry is
	// the person's message), the latest last. turnOpen: a turn has started
	// and has no entry yet. backPending: turns a backtrack took back that
	// began in the part before (told when it is put before).
	turns       []*Entry
	turnOpen    bool
	backPending int
	// plans: the task lists update_plan gave, each with the line it gave it
	// on (the latest not taken back is the list; see Tasks).
	plans []codexPlan
	// asked: questions put to the person (request_user_input) not yet
	// answered: the next message of theirs answers them.
	asked []*Tool
	// hidden: calls of the code mode's whose lines went (each of their
	// things told of on its own): what comes back of them is let be.
	hidden map[string]bool
	// running: work it set going and left to itself — a command still
	// running when its call came back (by its call's id), a subagent sent
	// off (by its id) — till it is told of as ended; runOrder, as set going.
	// ranOut: ended with no start read (it is in a part before): kept, so
	// that reading that start later does not set it going again. since: when
	// the process the log is read for started (unix ms; 0 not known): what
	// was set going before went with the process before.
	running  map[string]Running
	runOrder []string
	ranOut   map[string]bool
	since    int64
	// scriptCmds: the commands of code-mode calls (by call id); procs: the
	// processes their scripts left running, by session id (codex_bg.go).
	scriptCmds map[string][]codexScriptCmd
	procs      map[string]*codexProc
	// procsOver: processes told of as ended with no start of theirs read
	// (it is in a part before, or comes after): by session id, the step
	// that told it (codex_bg.go).
	procsOver map[string]*Tool
	// polls: the sessions a code-mode call's script looks at again (by call
	// id); cells: a script that yielded, by its cell; waits: a wait's cell,
	// by the wait's call id (codex_bg.go).
	polls map[string][]string
	rowAt string // the row being read's time
	// procsOverAt: when each process in procsOver was told of as ended.
	procsOverAt map[string]string
	cells       map[string]string
	waits       map[string]string
	// provs: code-mode calls out whose commands are shown meanwhile, by
	// call id: the entry that has them.
	provs map[string]*Entry
}

type codexPlan struct {
	e     *Entry
	t     *Tool
	tasks []Task
}

// Bounds of what is kept of plans, questions and hidden calls.
const (
	maxPlans  = 200
	maxAsked  = 16
	maxHidden = 1024
)

// maxTurns is how many turns' starts are kept (a backtrack goes back one
// or two).
const maxTurns = 1000

type codexOut struct {
	text   string
	failed bool
	images int
	ran    bool     // true when output came from an executed command/script (not harness rejection)
	goesOn bool     // (a command still running when its call came back)
	going  []string // (processes a code-mode script left running: codeModeGoing)
	at     string   // (when it came back: of an orphan, for leftGoing when its call is read)
}

func NewCodex() *Codex { return &Codex{tools: map[string][]*Tool{}} }

func (c *Codex) Rev() int      { return c.rev }
func (c *Codex) Title() string { return c.title }

// SetTitle supplies a fallback title from the head of a long log when reading
// from the tail.
func (c *Codex) SetTitle(t string) {
	if c.title == "" {
		if s := strings.TrimSpace(clip(clean(firstLineOf(t)), maxTitle)); s != "" {
			c.title = s
		}
	}
}
func (c *Codex) Meta() Meta {
	m := c.meta
	if m.Window > 0 {
		m.WindowBy = "log"
	}
	return m
}
func (c *Codex) Trimmed() bool { return c.trimmed }

// Tasks: the list the last update_plan not taken back gave (none, where
// all of them were taken back or none was given).
func (c *Codex) Tasks() []Task {
	for i := len(c.plans) - 1; i >= 0; i-- {
		if !c.plans[i].e.Gone {
			return append([]Task(nil), c.plans[i].tasks...)
		}
	}
	return nil
}
func (c *Codex) Queued() []Queued { return nil }
func (c *Codex) Running() []Running {
	var out []Running
	for _, id := range c.runOrder {
		if r, ok := c.running[id]; ok && c.ofNow(r.Time) {
			out = append(out, r)
		}
	}
	return out
}

// (Codex's queue is not in its log.)
func (c *Codex) ClearQueue() {}

// QueueSince: when the process the log is read for started (unix ms; 0
// not known). Its commands and subagents end with it: what was set going
// before that is not running.
func (c *Codex) QueueSince(started int64) { c.since = started }

func (c *Codex) ofNow(ts string) bool {
	if c.since <= 0 {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && at.UnixMilli() >= c.since
}

// setGoing: work set going and left to itself (see running).
func (c *Codex) setGoing(id, kind, what, at string) {
	c.setGoingCmd(id, kind, what, "", at, false)
}

func (c *Codex) setGoingCmd(id, kind, what, cmd, at string, cmdCut bool) {
	if id == "" || c.ranOut[id] {
		delete(c.ranOut, id)
		return
	}
	if _, there := c.running[id]; there || !c.room() {
		return
	}
	if c.running == nil {
		c.running = map[string]Running{}
	}
	var keptCmd string
	var cutCmd bool
	if kind == "cmd" && cmd != "" {
		keptCmd, cutCmd = cut(clean(cmd), maxDetail)
	}
	c.running[id] = Running{
		ID:     id,
		What:   clip(clean(firstLineOf(what)), maxTitle),
		Kind:   kind,
		Time:   at,
		Cmd:    keptCmd,
		CmdCut: cmdCut || cutCmd,
	}
	c.runOrder = append(c.runOrder, id)
}

// room: a place for one more running: full, one of a process before this
// one's (not shown, see Running) makes way — review503: what the process
// before left takes no place from this one's; kept, not dropped, so that
// a start of the process told wrong a while loses nothing.
func (c *Codex) room() bool {
	if len(c.running) < maxRunning {
		return true
	}
	for i, id := range c.runOrder {
		if !c.ofNow(c.running[id].Time) {
			delete(c.running, id)
			c.runOrder = append(c.runOrder[:i:i], c.runOrder[i+1:]...)
			return true
		}
	}
	return false
}

// endRun: work told of as ended.
func (c *Codex) endRun(id string) {
	if id == "" {
		return
	}
	if _, there := c.running[id]; there {
		delete(c.running, id)
		for i, x := range c.runOrder {
			if x == id {
				c.runOrder = append(c.runOrder[:i:i], c.runOrder[i+1:]...)
				break
			}
		}
		return
	}
	if c.ranOut == nil {
		c.ranOut = map[string]bool{}
	}
	// (Full: one makes way, not all — review502; told of as over twice
	// takes one place, as Claude's.)
	for len(c.ranOut) >= maxRunning && !c.ranOut[id] {
		for k := range c.ranOut {
			delete(c.ranOut, k)
			break
		}
	}
	c.ranOut[id] = true
}

// leftGoing: what came back of a call says it set work going: a command
// still running ("Process running with session ID …"), a subagent sent off
// (its id on its line, see answer).
func (c *Codex) leftGoing(r *codexRow, ts []*Tool, out codexOut) {
	for _, t := range ts {
		switch {
		case t.Name == "Bash" && !out.failed && out.goesOn:
			c.setGoingCmd(t.ID, "cmd", t.Detail, t.Detail, r.Timestamp, t.detailCut)
		case t.Name == "Agent" && t.AgentID != "":
			c.setGoing(t.AgentID, "agent", t.Title, r.Timestamp)
		}
	}
}

// subagentEnded: what Codex tells the conversation of a subagent of its
// (a "user" message of its own, not the person's): one that has ended —
// any state but still running — is no longer running.
func (c *Codex) subagentEnded(text string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<subagent_notification>") || !strings.HasSuffix(text, "</subagent_notification>") {
		return
	}
	var n struct {
		Agent  string          `json:"agent_path"`
		Status json.RawMessage `json:"status"`
	}
	body := strings.TrimSuffix(strings.TrimPrefix(text, "<subagent_notification>"), "</subagent_notification>")
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &n) != nil || !CodexAgentID(n.Agent) {
		return
	}
	// (Its state a word — "shutdown", "not_found" — or an object of one
	// key, with what it said: review502.)
	var states []string
	var word string
	var of map[string]json.RawMessage
	switch {
	case json.Unmarshal(n.Status, &word) == nil && word != "":
		states = []string{word}
	case json.Unmarshal(n.Status, &of) == nil && len(of) > 0:
		for k := range of {
			states = append(states, k)
		}
	default:
		return
	}
	for _, k := range states {
		if k == "running" || k == "pending_init" {
			return
		}
	}
	c.endRun(n.Agent)
}

// Status is "busy" while a turn goes on, "idle" after it, "" when no row
// has said.
func (c *Codex) Status() string {
	switch {
	case !c.known:
		return ""
	case c.working:
		return "busy"
	}
	return "idle"
}

func (c *Codex) First() int {
	if len(c.entries) == 0 {
		return 0
	}
	return c.entries[0].Seq
}

func (c *Codex) Feed(lines []byte) {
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

func (c *Codex) Since(rev int) []Entry { return since(c.entries, rev) }

func (c *Codex) LastAssistantReply() (AssistantReply, bool) { return lastAssistantReply(c.entries) }

// Prepend puts o, a part of the log read on its own from before what c
// read, before c's entries; what of o's calls came back in c's part is
// filled in.
func (c *Codex) Prepend(other Parser) {
	o, ok := other.(*Codex)
	if !ok {
		return
	}
	for id, out := range c.orphans {
		if o.provDone(id) {
			// (Its commands shown in the part before only while it was out:
			// what it did is told of on its own; what it left running, so.)
			o.procsGoing(&codexRow{Timestamp: out.at}, id, out.going)
			delete(c.orphans, id)
			continue
		}
		if ts, ok := o.tools[id]; ok {
			o.answer(ts, out)
			o.leftGoing(&codexRow{Timestamp: out.at}, ts, out) // (its call in the part before: going all the same — review502)
			o.procsGoing(&codexRow{Timestamp: out.at}, id, out.going)
			delete(c.orphans, id)
		} else if o.hidden[id] && len(out.going) > 0 {
			// (Its call's lines gone in the part before — each command told
			// of on its own: what it left running, all the same.)
			o.procsGoing(&codexRow{Timestamp: out.at}, id, out.going)
			delete(c.orphans, id)
		}
	}
	// A thing told of in this part whose call is in the part before, or
	// told of there as well (as it went on): one line, this part's (what is
	// latest of it), with what only the call said of it (what it was for).
	// The part before's line goes: none of it was shown yet.
	dropIDs := map[string]bool{}
	var changed []*Entry
	for id, ct := range c.seen {
		if ots, ok := o.tools[id]; ok && len(ots) > 0 {
			if e := mergeCall(ct, ots); e != nil {
				changed = append(changed, e)
				// (The call's id is this line's now: what comes back of it
				// is put on it.)
				var lines []*Tool
				for _, p := range e.Parts {
					if p.Tool != nil && p.Tool.ID == ct.ID {
						lines = append(lines, p.Tool)
					}
				}
				c.tools[id] = lines
			}
			dropIDs[id] = true
			delete(o.tools, id)
		}
		if ot := o.seen[id]; ot != nil && ot != ct {
			dropIDs[id] = true // (all of its lines there: a change of several files told twice)
			delete(o.seen, id)
		}
	}
	if len(dropIDs) > 0 {
		o.entries = dropToolIDs(o.entries, dropIDs)
		o.turns = keptTurns(o.turns, o.entries)
	}
	if len(changed) > 0 {
		c.rev++
		for _, e := range changed {
			e.Rev = c.rev
		}
	}
	// Its plans before this part's; its questions answered by a message of
	// the person's in this one.
	c.plans = append(append([]codexPlan(nil), o.plans...), c.plans...)
	if n := len(c.plans) - maxPlans; n > 0 {
		c.plans = c.plans[n:]
	}
	answered := false
	for _, e := range c.entries {
		if e.Role == RoleUser {
			answered = true
			break
		}
	}
	if answered {
		for _, t := range o.asked {
			t.Done = true
		}
	} else {
		c.asked = append(append([]*Tool(nil), o.asked...), c.asked...)
		if n := len(c.asked) - maxAsked; n > 0 {
			for _, t := range c.asked[:n] {
				t.Done = true // (let go of, as over)
			}
			c.asked = c.asked[n:]
		}
	}
	// (Each command told of on its own in either part: the lines of the
	// calls that run them go, in the part before this one too — before
	// the processes are put together: those left running before it was
	// known get their steps so.)
	if c.itemCmds || o.itemCmds {
		if !c.itemCmds {
			c.rev++       // (this part's entries change: told as of a revision after the page's)
			c.itemsTell() // (told of on their own in the part before: this part's script lines go too)
		}
		o.itemCmds = false
		o.itemsTell()
	}
	c.prependProcs(o) // (its processes left running: codex_bg.go)
	// What the part before set going and was never told had ended: still
	// going, unless what was read since says it has ended. What the part
	// before was told had ended, whose start is older still: kept as ended,
	// so that reading that start later does not set it going again.
	for id := range o.ranOut {
		if _, there := o.running[id]; !there {
			c.endRun(id)
		}
	}
	var before []string
	for _, id := range o.runOrder {
		r, there := o.running[id]
		if !there || c.ranOut[id] {
			delete(c.ranOut, id)
			continue
		}
		if _, already := c.running[id]; already {
			continue // (merged whatever process it is of: shown or not by Running, as the start told then — review504)
		}
		if c.running == nil {
			c.running = map[string]Running{}
		}
		c.running[id] = r
		before = append(before, id)
	}
	c.runOrder = append(before, c.runOrder...)
	// (All merged, then back to as many as are kept: those of a process
	// before this one go first, then the oldest — review505: room, asked
	// as they came, could not let go of ones not in the order yet.)
	for len(c.running) > maxRunning {
		at := 0
		for i, id := range c.runOrder {
			if !c.ofNow(c.running[id].Time) {
				at = i
				break
			}
		}
		delete(c.running, c.runOrder[at])
		c.runOrder = append(c.runOrder[:at:at], c.runOrder[at+1:]...)
	}
	// (Its calls whose lines went, then or now: what came back of them here is let be.)
	for id := range o.hidden {
		delete(c.orphans, id) // (what came back of a call whose things are told of on their own)
		if c.hidden == nil {
			c.hidden = map[string]bool{}
		}
		if len(c.hidden) < maxHidden {
			c.hidden[id] = true
		}
	}
	for id, t := range o.seen {
		if len(c.seen) >= maxSeenItems {
			break
		}
		if c.seen == nil {
			c.seen = map[string]*Tool{}
		}
		if _, there := c.seen[id]; !there {
			c.seen[id] = t
		}
	}
	if o.title != "" { // (its first message is the session's first)
		c.title = o.title
	}
	if c.meta.Model == "" {
		c.meta.Model = o.meta.Model
	}
	if c.meta.Collab == "" {
		c.meta.Collab = o.meta.Collab
	}
	if c.meta.Mode == "" {
		c.meta.Mode = o.meta.Mode
	}
	if c.meta.ApprovalsReviewer == "" {
		c.meta.ApprovalsReviewer = o.meta.ApprovalsReviewer
	}
	if !c.effortSaid {
		c.meta.Effort, c.effortSaid = o.meta.Effort, o.effortSaid
	}
	if c.meta.Branch == "" {
		c.meta.Branch = o.meta.Branch
	}
	if c.meta.Version == "" {
		c.meta.Version = o.meta.Version
	}
	if !c.ctxSaid {
		c.meta.Context, c.ctxSaid = o.meta.Context, o.ctxSaid
	}
	if c.meta.Window == 0 {
		c.meta.Window = o.meta.Window
	}
	c.meta.Quota = c.meta.Quota.withOlder(o.meta.Quota) // (each window: the later part's, else the earlier's)
	if !c.known {
		c.working, c.known = o.working, o.known
	}
	// What c's backtracks took back of o's part: its last turns. (A turn o
	// began with nothing in it yet is the one c's entries start, already
	// counted as of the part before: one fewer of o's.)
	if k := c.backPending; k > 0 {
		if o.turnOpen && len(c.entries) > 0 {
			k--
		}
		c.backPending = 0
		if k > 0 {
			if k <= len(o.turns) {
				from := o.turns[len(o.turns)-k].Seq
				o.turns = o.turns[:len(o.turns)-k]
				goneFrom(o.entries, from)
			} else {
				c.backPending = min(k-len(o.turns), maxTurns)
				o.turns = nil
				goneFrom(o.entries, minSeq)
			}
		}
	}
	c.backPending = min(c.backPending+o.backPending, maxTurns)
	// (A turn o began with nothing in it yet begins with c's first entry;
	// with none, with c's next.)
	if o.turnOpen && len(c.entries) == 0 {
		c.turnOpen = true
	}
	if o.turnOpen && len(c.entries) > 0 && !c.entries[0].Gone && (len(c.turns) == 0 || c.turns[0] != c.entries[0]) {
		c.turns = append([]*Entry{c.entries[0]}, c.turns...)
	}
	if len(o.turns) > 0 {
		c.turns = append(append([]*Entry(nil), o.turns...), c.turns...)
		if n := len(c.turns) - maxTurns; n > 0 {
			c.turns = c.turns[n:]
		}
	}
	add := o.entries
	if room := max(0, maxEntries-len(c.entries)); len(add) > room {
		add = add[len(add)-room:]
		c.trimmed = true
		// (Turns begun in what is left out: the first of them kept begins
		// with the first entry kept.)
		c.turns = keptTurns(c.turns, append(append([]*Entry(nil), add...), c.entries...))
	}
	for id, ts := range o.tools {
		if _, ok := c.tools[id]; !ok {
			c.tools[id] = ts
		}
	}
	// (What came back in o's part of calls before it: kept, for a part read before o.)
	for id, out := range o.orphans {
		if c.orphans == nil {
			c.orphans = map[string]codexOut{}
		}
		if _, ok := c.orphans[id]; !ok && len(c.orphans) < maxOrphans {
			c.orphans[id] = out
		}
	}
	if len(add) == 0 {
		c.keepOfEntries()
		return
	}
	c.rev++
	first := c.seq + 1
	if len(c.entries) > 0 {
		first = c.entries[0].Seq
	}
	for i, e := range add {
		e.Seq = first - len(add) + i
		e.Rev = c.rev
	}
	c.entries = append(append([]*Entry(nil), add...), c.entries...)
	c.keepOfEntries()
}

// keepOfEntries: of plans and questions, those of the entries kept (a
// part put before may have been cut to the room left).
func (c *Codex) keepOfEntries() {
	in := make(map[*Entry]bool, len(c.entries))
	for _, e := range c.entries {
		in[e] = true
	}
	plans := c.plans[:0]
	for _, p := range c.plans {
		if in[p.e] {
			plans = append(plans, p)
		}
	}
	c.plans = plans
	asked := c.asked[:0]
	for _, t := range c.asked {
		if in[t.at] {
			asked = append(asked, t)
		}
	}
	c.asked = asked
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *Codex) trim() {
	if n := len(c.entries) - maxEntries; n > 0 {
		c.trimmed = true
		gone := map[*Tool]bool{}
		for _, e := range c.entries[:n] {
			for _, p := range e.Parts {
				if p.Tool != nil {
					gone[p.Tool] = true
				}
			}
		}
		for id, ts := range c.tools {
			if len(ts) > 0 && gone[ts[0]] {
				delete(c.tools, id)
			}
		}
		for id, t := range c.seen {
			if gone[t] {
				delete(c.seen, id)
			}
		}
		// (A plan, a question, of what is left out: no longer of the view.)
		plans := c.plans[:0]
		for _, p := range c.plans {
			if !gone[p.t] {
				plans = append(plans, p)
			}
		}
		c.plans = plans
		asked := c.asked[:0]
		for _, t := range c.asked {
			if !gone[t] {
				asked = append(asked, t)
			}
		}
		c.asked = asked
		c.entries = append([]*Entry(nil), c.entries[n:]...)
		c.turns = keptTurns(c.turns, c.entries)
	}
}

// keptTurns: of turns' starts, those among entries (what is left after
// some were left out); a turn begun in what was left out begins with the
// first entry kept.
func keptTurns(turns, entries []*Entry) []*Entry {
	in := make(map[*Entry]bool, len(entries))
	for _, e := range entries {
		in[e] = true
	}
	var out []*Entry
	for _, e := range turns {
		if in[e] {
			out = append(out, e)
		}
	}
	if len(out) < len(turns) && len(entries) > 0 && !entries[0].Gone && (len(out) == 0 || out[0] != entries[0]) {
		out = append([]*Entry{entries[0]}, out...)
	}
	return out
}

type codexRow struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Namespace string          `json:"namespace"`
	Input     string          `json:"input"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
	Item      *codexItem      `json:"item"`
	Info      *struct {
		Last *struct {
			Input int64 `json:"input_tokens"`
		} `json:"last_token_usage"`
		Window int64 `json:"model_context_window"`
	} `json:"info"`
	RateLimits *codexLimits    `json:"rate_limits"` // (token_count)
	Reason     string          `json:"reason"`
	Error      json.RawMessage `json:"error"`     // (task_complete)
	NumTurns   int             `json:"num_turns"` // (thread_rolled_back)
	// turn_context, thread_settings_applied
	Model             string          `json:"model"`
	Cwd               string          `json:"cwd"`
	ApprovalPolicy    string          `json:"approval_policy"`
	ApprovalsReviewer string          `json:"approvals_reviewer"`
	Effort            json.RawMessage `json:"effort"`
	Settings          *struct {
		Model             string          `json:"model"`
		ApprovalPolicy    string          `json:"approval_policy"`
		ApprovalsReviewer string          `json:"approvals_reviewer"`
		Effort            json.RawMessage `json:"reasoning_effort"`
		Collab            *struct {
			Mode string `json:"mode"`
		} `json:"collaboration_mode"`
	} `json:"thread_settings"`
	Git *struct {
		Branch string `json:"branch"`
	} `json:"git"`
	ForkedFrom      string `json:"forked_from_id"` // (session_meta: a copy's, "codex fork" — its log has only what came after)
	CLIVersion      string `json:"cli_version"`    // (session_meta: Codex CLI version, e.g. "0.172.0")
	TurnID          string `json:"turn_id"`        // (item_completed: an imported turn's is "external-import-turn-<n>")
	MetaPassthrough *struct {
		TurnID string `json:"turn_id"`
	} `json:"internal_chat_message_metadata_passthrough"`
	// compacted; user_message and error (older Codex)
	Message string `json:"message"`
	// web_search_end, view_image_tool_call, mcp_tool_call_end (older Codex)
	Query      string `json:"query"`
	Path       string `json:"path"`
	Invocation *struct {
		Server    string          `json:"server"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"invocation"`
	Result json.RawMessage `json:"result"`
	// exited_review_mode
	Review *struct {
		Explanation string `json:"overall_explanation"`
	} `json:"review_output"`
	// thread_goal_updated
	Goal *struct {
		Objective string `json:"objective"`
		Status    string `json:"status"`
	} `json:"goal"`
}

func (c *Codex) line(b []byte) {
	var r codexRow
	if json.Unmarshal(b, &r) != nil {
		c.Skipped++
		return
	}
	var p codexPayload
	_ = json.Unmarshal(r.Payload, &p)
	c.rowAt = r.Timestamp // (when what is told now was written: codex_bg.go)
	switch r.Type {
	case "session_meta":
		if cpath := cleanSlashPath(p.Cwd); cpath != "" {
			c.cwd = cpath
		}
		if p.Git != nil && p.Git.Branch != "" {
			c.meta.Branch = clip(p.Git.Branch, maxMeta)
		}
		if v := strings.TrimSpace(p.CLIVersion); v != "" {
			c.meta.Version = clip(v, maxMeta)
		}
		if p.ForkedFrom != "" {
			c.meta.Forked = true
		}
	case "turn_context":
		if cpath := cleanSlashPath(p.Cwd); cpath != "" {
			c.cwd = cpath
		}
		c.settings(p.Model, p.ApprovalPolicy, p.ApprovalsReviewer, p.Effort)
	case "compacted":
		if t := strings.TrimSpace(p.Message); t != "" {
			c.add(&r, p.ID, RoleSummary, []Part{textPart(KindText, t)})
		}
		c.meta.Context, c.ctxSaid = 0, true
	case "event_msg":
		c.event(&r, &p)
	case "response_item":
		c.item(&r, &p)
	default:
		c.Skipped++
	}
}

func (c *Codex) settings(model, policy, reviewer string, effort json.RawMessage) {
	// A null effort means the model's default, not an older explicit level.
	// A different model without an effort also cannot inherit the old one's.
	if len(effort) > 0 || (model != "" && model != c.meta.Model) {
		var level string
		_ = json.Unmarshal(effort, &level)
		c.meta.Effort, c.effortSaid = clip(strings.TrimSpace(level), maxMeta), true
	}
	if m := strings.TrimSpace(model); m != "" {
		c.meta.Model = clip(m, maxMeta)
	}
	if m := strings.TrimSpace(policy); m != "" {
		c.meta.Mode = clip(m, maxMeta)
	}
	if r := strings.TrimSpace(reviewer); r != "" {
		c.meta.ApprovalsReviewer = clip(r, maxMeta)
	}
}

func (c *Codex) event(r *codexRow, p *codexPayload) {
	switch p.Type {
	case "task_started":
		c.working, c.known = true, true
		c.turnOpen = true
		c.errSaid = false
	case "thread_rolled_back":
		// Codex's backtrack (Esc Esc, then a message edited and sent
		// again): the last turns go, the person's message with all that
		// came of it and the turn's interruption.
		c.backtrack(p.NumTurns)
	case "task_complete":
		c.working, c.known = false, true
		c.provAllDone() // (a call of its never answered: not left running)
		if t := codexTrouble(p.Error); t != nil && !c.errSaid {
			c.add(r, "", RoleNote, []Part{{Kind: KindTrouble, Trouble: t}})
		}
		c.errSaid = false
	case "turn_aborted":
		c.working, c.known = false, true
		c.provAllDone()
		if p.Reason == "interrupted" {
			c.add(r, "", RoleNote, []Part{textPart(KindText, "[Request interrupted by user]")})
		}
	case "thread_settings_applied":
		if p.Settings != nil {
			c.settings(p.Settings.Model, p.Settings.ApprovalPolicy, p.Settings.ApprovalsReviewer, p.Settings.Effort)
			if p.Settings.Collab != nil && p.Settings.Collab.Mode != "" {
				c.meta.Collab = clip(p.Settings.Collab.Mode, maxMeta) // (written as it is switched, a turn or none)
			}
		}
	case "token_count":
		if p.Info != nil && p.Info.Last != nil && p.Info.Last.Input > 0 {
			c.meta.Context, c.ctxSaid = p.Info.Last.Input, true
		}
		if p.Info != nil && p.Info.Window > 0 {
			c.meta.Window = p.Info.Window
		}
		if q := p.RateLimits.quota(r.Timestamp, c.meta.Quota); q != nil {
			c.meta.Quota = q
		}
	case "item_completed":
		if p.Item == nil {
			return
		}
		// (A command it ran, a search it made, a file it changed…: told of
		// here, where it is done: the line of the call of the same id, if
		// there is one, is the one it makes up. What it said and thought is
		// told of again as response_item rows, and is read from those.)
		it := p.Item
		switch it.Type {
		case "CommandExecution":
			c.ranCommand(r, it)
		case "WebSearch":
			c.searched(r, it.ID, it.Query)
		case "Extension":
			if it.Kind == "web.search" && it.Action != nil {
				c.searched(r, it.ID, strings.Join(append([]string{it.Action.Query}, it.Action.Queries...), "\n"))
			}
		case "FileChange":
			c.fileChanged(r, it.ID, it.Changes, it.Status == "failed")
		case "ImageView":
			c.done(r, it.ID, &Tool{Name: "Read", Detail: clip(strings.TrimPrefix(it.Path, "file://"), maxDetail)}, "", false)
		case "McpToolCall":
			text, failed, pics := mcpResult(it.Result)
			t := codexMCP(it.Server, it.Tool, it.Arguments)
			t.Images = pics
			c.done(r, it.ID, t, text, failed || it.Status == "failed")
		case "ContextCompaction":
			c.add(r, it.ID, RoleNote, []Part{{Kind: KindEvent, Event: &Event{Kind: EventCompact}}})
		case "UserMessage":
			var parts []Part
			blocks := codexContent(it.Content)
			pics := 0
			for _, b := range blocks {
				if strings.Contains(b.Type, "image") {
					pics++
				}
			}
			for _, b := range blocks {
				switch {
				case b.Type == "text" || b.Type == "input_text":
					text := b.Text
					if pics > 0 {
						text = codexNoPlaceholders(b) // (its pictures shown as such)
					}
					// (Imported from Claude Code: its own envelopes in what the
					// person's rows hold — a command run, its output, a
					// reminder — told as Claude Code's are.)
					if strings.HasPrefix(p.TurnID, "external-import-turn-") {
						// (The summary Claude Code began a compacted session
						// with: a summary, as its own view shows it.)
						if strings.HasPrefix(strings.TrimSpace(text), claudeContinued) {
							c.add(r, "", RoleSummary, []Part{textPart(KindText, text)})
							continue
						}
						role, said := importedUserText(text)
						switch role {
						case "":
							continue
						case RoleNote:
							c.add(r, "", RoleNote, []Part{textPart(KindText, said)})
							continue
						}
						text = said
					}
					if strings.TrimSpace(text) != "" {
						parts = append(parts, textPart(KindText, text))
					}
				case strings.Contains(b.Type, "image"):
					parts = append(parts, Part{Kind: KindImage, Path: imagePath(b.Path)})
				}
			}
			c.userSaid(r, it.ID, parts)
		}
	// An older Codex's account (to 0.147; its error rows seen to 0.128):
	// what the person wrote, what went wrong, a review, and what its tools did when it told of them so.
	case "user_message":
		if strings.TrimSpace(p.Message) != "" {
			c.userSaid(r, "", []Part{textPart(KindText, p.Message)})
		}
	case "error":
		if t := strings.TrimSpace(p.Message); t != "" {
			said, cutOff := cut(clean(t), maxTrouble)
			c.add(r, "", RoleNote, []Part{{Kind: KindTrouble, Trouble: &Trouble{Kind: TroubleAPI, Text: said, Cut: cutOff}}})
			c.errSaid = true
		}
	case "exited_review_mode":
		if p.Review != nil && strings.TrimSpace(p.Review.Explanation) != "" {
			c.add(r, "", RoleAssistant, []Part{textPart(KindText, p.Review.Explanation)})
		}
	case "context_compacted":
		c.add(r, "", RoleNote, []Part{{Kind: KindEvent, Event: &Event{Kind: EventCompact}}})
	case "web_search_end":
		c.searched(r, p.CallID, p.Query)
	case "view_image_tool_call":
		c.done(r, p.CallID, &Tool{Name: "Read", Detail: clip(strings.TrimPrefix(p.Path, "file://"), maxDetail)}, "", false)
	case "mcp_tool_call_end":
		if p.Invocation != nil {
			text, failed, pics := mcpResult(p.Result)
			t := codexMCP(p.Invocation.Server, p.Invocation.Tool, p.Invocation.Arguments)
			t.Images = pics
			c.done(r, p.CallID, t, text, failed)
		}
	case "thread_goal_updated":
		if p.Goal != nil && strings.TrimSpace(p.Goal.Objective) != "" {
			c.add(r, "", RoleAssistant, []Part{{Kind: KindTool, Tool: &Tool{Name: "update_goal", Detail: clip(clean(p.Goal.Objective), maxDetail), Done: true}}})
		}
	}
}

// codexRetryAt: when a usage limit lifts, as Codex says it at the end of
// the error ("… or try again at 6:48 PM.", in its host's time; all 15 seen
// so far say it so). Not said so, no time is given.
var codexRetryAt = regexp.MustCompile(`(?i)\btry again at ([^\n]{1,40}?)\.?\s*$`)

// codexTrouble: what went wrong with a turn, as Codex writes it (seen
// from 0.146; before, as an error row of its own) on the turn's
// task_complete: {message, codex_error_info}, the info a word
// ("server_overloaded", "other", "cyber_policy", "usage_limit_exceeded"…)
// or {what: {http_status_code}} ("http_connection_failed",
// "response_too_many_failed_attempts"…). Without it the turn is seen
// ending with no answer and nothing said of why.
func codexTrouble(raw json.RawMessage) *Trouble {
	var e struct {
		Message string          `json:"message"`
		Info    json.RawMessage `json:"codex_error_info"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &e) != nil {
		return nil
	}
	var word string
	status := 0
	if json.Unmarshal(e.Info, &word) != nil {
		var what map[string]struct {
			Status int `json:"http_status_code"`
		}
		if json.Unmarshal(e.Info, &what) == nil && len(what) == 1 {
			for k, v := range what {
				word, status = k, v.Status
			}
		}
	}
	text := strings.TrimSpace(e.Message)
	if text == "" {
		text = word
	}
	if text == "" {
		return nil
	}
	if status < 100 || status > 599 {
		status = 0
	}
	said, cutOff := cut(clean(text), maxTrouble)
	switch word {
	case "cyber_policy":
		return &Trouble{Kind: TroubleRefused, Text: said, Cut: cutOff}
	case "usage_limit_exceeded":
		t := &Trouble{Kind: TroubleLimit, Text: said, Cut: cutOff}
		if m := codexRetryAt.FindStringSubmatch(text); m != nil {
			t.Until = clip(m[1], 40)
		}
		return t
	}
	return &Trouble{Kind: TroubleAPI, Text: said, Status: status, Cut: cutOff}
}

// userSaid: a message of the person's. The first names the conversation
// (Codex names none); it answers the questions put to them before.
// ask: t is put to the person, waiting on their answer (a question, a
// plan): answered by their next message (userSaid).
func (c *Codex) ask(t *Tool) {
	if len(c.asked) >= maxAsked {
		c.asked[0].Done = true // (the oldest goes, as over: the latest is to be answered)
		c.touch(c.asked[:1])
		c.asked = append([]*Tool(nil), c.asked[1:]...)
	}
	c.asked = append(c.asked, t)
}

func (c *Codex) userSaid(r *codexRow, id string, parts []Part) {
	if len(parts) == 0 {
		return
	}
	internalReply := false
	for i := range parts {
		if parts[i].Kind != KindText {
			continue
		}
		if ev := codexTaskNotice(parts[i].Text); ev != nil {
			c.add(r, id, RoleNote, []Part{{Kind: KindEvent, Event: ev}})
			return
		}
		if text, ok := codexReplyText(parts[i].Text); ok {
			parts[i].Text = text
			internalReply = true
		}
	}
	if c.title == "" && !internalReply {
		for _, pt := range parts {
			if pt.Kind == KindText {
				c.title = codexTitle(pt.Text)
				break
			}
		}
	}
	for _, t := range c.asked {
		t.Done = true
	}
	c.touch(c.asked)
	c.asked = nil
	c.add(r, id, RoleUser, parts)
}

// codexMCP: an MCP server's tool called (its name as Claude Code's are:
// mcp__<server>__<tool>; Codex's own web tool as a search).
func codexMCP(server, tool string, args json.RawMessage) *Tool {
	if server == "codex_apps" && strings.HasSuffix(tool, "web_run") {
		var a map[string]json.RawMessage
		_ = json.Unmarshal(args, &a)
		return webRun(a)[0]
	}
	return &Tool{Name: clip("mcp__"+server+"__"+tool, 128), Detail: clip(compactJSON(string(args)), maxDetail)}
}

// done: a thing Codex did, told of when done: on the line of its call (of
// the same id), else one of its own (once: told again, the same line). A
// question its call put that waits stays open: the person answers it.
func (c *Codex) done(r *codexRow, id string, t *Tool, text string, failed bool) {
	id = clip(id, maxID)
	if ts, ok := c.tools[id]; ok && len(ts) > 0 {
		for _, x := range ts {
			if !x.waits {
				x.Done = true
				x.Error = x.Error || failed
			}
		}
		if text != "" && ts[0].Result == "" {
			ts[0].setResult(clean(text))
			ts[0].ResultLines = lineCount(text)
		}
		if ts[0].Images == 0 {
			ts[0].Images = t.Images
		}
		c.touch(ts)
		return
	}
	if was := c.seen[id]; id != "" && was != nil {
		was.Done, was.Error = true, was.Error || failed
		c.touch([]*Tool{was})
		return
	}
	c.itemsTell() // (of no call of its id: the code mode's, its script's lines go)
	t.ID, t.Done, t.Error = id, true, failed
	if text != "" {
		t.setResult(clean(text))
		t.ResultLines = lineCount(text)
	}
	c.add(r, id, RoleAssistant, []Part{{Kind: KindTool, Tool: t}})
	if id != "" {
		c.mark(id, t)
	}
}

// fileChanged: files a change made (FileChange). On the lines of the call
// that made it (a patch applied by a command: one line a file), what the
// patch did not say (a file moved, one it did not name, its failing); else
// a line of its own, as the code mode's changes have.
func (c *Codex) fileChanged(r *codexRow, id string, changes map[string]codexChange, failed bool) {
	id = clip(id, maxID)
	if len(changes) == 0 || id == "" {
		return
	}
	ts, more := changeTools(changes)
	if was, ok := c.tools[id]; ok && len(was) > 0 {
		at := was[0].at
		root := c.cwd
		if root == "" {
			var wasPaths, chPaths []string
			for _, x := range was {
				wasPaths = append(wasPaths, x.Detail)
			}
			for _, t := range ts {
				chPaths = append(chPaths, t.Detail)
			}
			root = inferCommonRoot(wasPaths, chPaths)
		}
		byPath := map[string]*Tool{}
		for _, t := range was {
			key := canonicalRelPath(t.Detail, root)
			if key != "" {
				byPath[key] = t
			}
			if !t.waits { // (a question its script put: the person answers it)
				t.Done, t.Error = true, t.Error || failed
			}
		}
		for _, t := range ts {
			key := canonicalRelPath(t.Detail, root)
			if old := byPath[key]; old != nil {
				if strings.Contains(t.Title, " → ") {
					old.Title = t.Title
				}
				if old.Add == 0 && old.Del == 0 && (t.Add > 0 || t.Del > 0 || len(t.Patch) > 0) {
					old.Patch, old.Add, old.Del, old.PatchCut = t.Patch, t.Add, t.Del, t.PatchCut
				}
				continue
			}
			if at == nil || len(at.Parts) >= maxParts {
				continue
			}
			t.ID, t.Done, t.Error, t.at = id, true, failed, at
			if was[0].CallGroup != "" {
				t.CallGroup = was[0].CallGroup
			} else if len(was) == 1 && (was[0].Name == "Edit" || was[0].Name == "Write") {
				was[0].CallGroup = id
				t.CallGroup = id
			}
			// If the original apply_patch truncated files into MoreFiles,
			// appending one of those omitted files satisfies one slot so the
			// combined file total never exceeds the actual patch size.
			for _, w := range was {
				if w.MoreFiles > 0 {
					w.MoreFiles--
					break
				}
			}
			at.Parts = append(at.Parts, Part{Kind: KindTool, Tool: t})
			c.tools[id] = append(c.tools[id], t)
			if key != "" {
				byPath[key] = t
			}
		}
		c.touch(c.tools[id])
		return
	}
	if c.seen[id] != nil {
		return
	}
	c.itemsTell()
	var parts []Part
	for _, t := range ts {
		t.ID, t.Done, t.Error = id, true, failed
		if len(ts) > 1 {
			t.CallGroup = id
		}
		parts = append(parts, Part{Kind: KindTool, Tool: t})
	}
	if more > 0 && len(ts) > 0 {
		ts[len(ts)-1].MoreFiles = more
	}
	c.add(r, id, RoleAssistant, parts)
	if len(ts) > 0 {
		c.mark(id, ts[0])
	}
}

// codexItem is a thing the agent did, as Codex tells of it when it is done
// (its newer account: a command it ran, a search it made).
// ranCommand: a command the agent ran, with what it printed and how it
// ended. Where the same one was told of as a call (an older Codex, or a
// tool of its own), that one holds it and this is let be.
func (c *Codex) ranCommand(r *codexRow, it *codexItem) {
	id := clip(it.ID, maxID)
	if id == "" {
		return
	}
	cmd := strings.Join(it.Command, " ")
	if len(it.Parsed) > 0 && it.Parsed[0].Cmd != "" {
		cmd = it.Parsed[0].Cmd // (what it means to run, without the shell it runs it in)
	}
	statusDeclined := it.Status == "declined" || it.Status == "rejected"
	nonZeroExit := it.ExitCode != nil && *it.ExitCode != 0
	failed := it.Status == "failed" || statusDeclined || nonZeroExit
	// Only treat structured declined/rejected status (or a failed harness call
	// with no child process exit code) as user rejection; never scan stdout of
	// an executed command (e.g. `cat fixture.txt` containing "rejected by the user").
	rejected := statusDeclined || (it.Status == "failed" && it.ExitCode == nil && isCodexRejectedResult(it.Output))
	out := it.Output
	if it.ExitCode != nil && *it.ExitCode != 0 {
		out = fmt.Sprintf("Exit code %d\n%s", *it.ExitCode, out)
	}
	if c.procEnded(it, out, failed) {
		return // (a process a script left running: its step, in its turn — codex_bg.go)
	}
	if it.Status != "in_progress" {
		c.endRun(id) // (a command left running when its call came back: ended now)
	}
	// (Of a function call's command: the call's line has it.)
	if ts, ok := c.tools[id]; ok {
		for _, t := range ts {
			if t.Name != "Bash" {
				continue
			}
			t.Done, t.Running, t.Error = it.Status != "in_progress", it.Status == "in_progress", failed
			if it.Status == "in_progress" && t.StartedAt == "" && r.Timestamp != "" {
				t.StartedAt = clip(r.Timestamp, 64)
			}
			t.Rejected = t.Rejected || rejected
			t.setResult(clean(out))
			t.ResultLines = lineCount(out)
		}
		c.touch(ts)
		if it.Status != "in_progress" && len(ts) > 0 {
			c.procOver(procID(it.ProcessID), ts[0])
		}
		return
	}
	c.itemsTell()
	if strings.TrimSpace(cmd) == "" {
		return
	}
	if it.Status != "in_progress" {
		c.provTold(cmd) // (shown meanwhile as its call's line: this is it)
	}
	detail, dcut := cut(clean(cmd), maxDetail)
	t := &Tool{ID: id, Name: "Bash", Detail: detail, detailCut: dcut}
	// (Told of again as it ends: the line it had is the one that changes.)
	if was, ok := c.seen[id]; ok {
		t = was
		t.Detail, t.detailCut = detail, dcut
	}
	t.Done, t.Running, t.Error = it.Status != "in_progress", it.Status == "in_progress", failed
	if it.Status == "in_progress" && t.StartedAt == "" && r.Timestamp != "" {
		t.StartedAt = clip(r.Timestamp, 64)
	}
	t.Rejected = t.Rejected || rejected
	t.setResult(clean(out))
	t.ResultLines = lineCount(out)
	if _, ok := c.seen[id]; ok {
		c.touch([]*Tool{t})
		if it.Status != "in_progress" {
			c.procOver(procID(it.ProcessID), t) // (its end, told on the step its start had: kept as ended)
		}
		return
	}
	c.add(r, id, RoleAssistant, []Part{{Kind: KindTool, Tool: t}})
	c.mark(id, t)
	if it.Status != "in_progress" {
		c.procOver(procID(it.ProcessID), t) // (of no start read: see codex_bg.go)
	}
}

// itemsTell: Codex tells of each command on its own in this conversation.
// What the calls that run them showed of those commands goes: the same
// commands, told twice, with less of them in the line of the call.
func (c *Codex) itemsTell() {
	if c.itemCmds {
		return
	}
	c.itemCmds = true
	for _, e := range c.entries {
		// (A new slice: steps put in place of a call's line may be more than
		// the parts gone before them — review r2a-6.)
		kept, dropped := make([]Part, 0, len(e.Parts)), false
		for _, p := range e.Parts {
			if p.Kind == KindTool && p.Tool != nil && p.Tool.fromCall {
				dropped = true
				if ts := c.tools[p.Tool.ID]; len(ts) > 0 && ts[0] == p.Tool {
					c.hide(p.Tool.ID)
					for _, s := range c.stepsInPlace(p.Tool.ID) {
						s.Tool.at = e
						kept = append(kept, s)
					}
				}
				continue
			}
			kept = append(kept, p)
		}
		if dropped {
			e.Parts, e.Rev = kept, c.rev
		}
	}
}

// searched: a search the agent made on the web (on its call's line, if
// it has one).
func (c *Codex) searched(r *codexRow, id, query string) {
	query = strings.TrimSpace(query)
	if id == "" || c.seen[clip(id, maxID)] != nil || (query == "" && c.tools[clip(id, maxID)] == nil) {
		return
	}
	c.done(r, id, &Tool{Name: "WebSearch", Detail: clip(clean(query), maxDetail)}, "", false)
}

// mark keeps the line a thing told of on its own was given, so that it is
// the one line throughout. (Bounded: beyond that, what comes again is not
// matched to its line and is let be rather than shown twice.)
func (c *Codex) mark(id string, t *Tool) {
	if c.seen == nil {
		c.seen = map[string]*Tool{}
	}
	c.seen[id] = t // (bounded by the entries kept: trim forgets those it leaves out)
}

type codexItem struct {
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Content  json.RawMessage `json:"content"`
	Command  []string        `json:"command"`
	Cwd      string          `json:"cwd"`
	Parsed   []codexParsed   `json:"parsed_cmd"`
	Status   string          `json:"status"`
	Output   string          `json:"aggregated_output"`
	ExitCode *int            `json:"exit_code"`
	Query    string          `json:"query"`
	// ProcessID: the process a command ran in (CommandExecution).
	ProcessID json.RawMessage `json:"process_id"`
	// FileChange, ImageView, McpToolCall, Extension
	Changes   map[string]codexChange `json:"changes"`
	Path      string                 `json:"path"`
	Server    string                 `json:"server"`
	Tool      string                 `json:"tool"`
	Arguments json.RawMessage        `json:"arguments"`
	Result    json.RawMessage        `json:"result"`
	Kind      string                 `json:"kind"`
	Action    *struct {
		Query   string   `json:"query"`
		Queries []string `json:"queries"`
		URL     string   `json:"url"`
	} `json:"action"`
}

type codexParsed struct {
	Cmd string `json:"cmd"`
}

type codexBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Path string `json:"path"` // (local_image) the picture's file
	// Elements: where in Text Codex put a placeholder of its own ("[Image
	// #1]" for a picture pasted in), by byte.
	Elements []struct {
		Range struct {
			Start int `json:"start"`
			End   int `json:"end"`
		} `json:"byte_range"`
		Placeholder string `json:"placeholder"`
	} `json:"text_elements"`
}

func codexContent(raw json.RawMessage) []codexBlock {
	var bs []codexBlock
	if json.Unmarshal(raw, &bs) == nil {
		return bs
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []codexBlock{{Type: "text", Text: s}}
	}
	return nil
}

func (c *Codex) item(r *codexRow, p *codexPayload) {
	switch p.Type {
	case "message":
		if p.Role == "user" {
			for _, b := range codexContent(p.Content) {
				c.subagentEnded(b.Text)
			}
		}
		if p.Role != "assistant" {
			return // (the person's is read from its event; the rest is Codex's own)
		}
		var parts []Part
		for _, b := range codexContent(p.Content) {
			t := strings.TrimSpace(b.Text)
			if t == "" || t == codexImportMark {
				continue
			}
			// (An imported tool's result: its call's, on that call's line.)
			if kind, _, body, ok := importedRecord(b.Text); ok && kind == "result" && len(c.importCalls) > 0 && !c.importLost {
				t := c.importCalls[0]
				c.importCalls = c.importCalls[1:]
				t.setResult(clean(body))
				t.ResultLines = lineCount(body)
				c.touch([]*Tool{t})
				continue
			}
			got := codexDisplayParts(b.Text)
			if pp, plan := codexPlanParts(b.Text); plan != nil {
				got = pp // (a plan it proposes, in plan mode: put to the person, as Claude Code's is)
				plan.ID = clip(p.ID+":plan", maxID)
				c.ask(plan)
			}
			// (Every call waits for its result, one whose long command was
			// kept as its result too: the result comes in its place.)
			if kind, _, _, ok := importedRecord(b.Text); ok && kind == "call" && len(got) == 1 && got[0].Tool != nil && !c.importLost {
				c.importCalls = append(c.importCalls, got[0].Tool)
				if len(c.importCalls) > 256 {
					c.importCalls, c.importLost = nil, true // (results not come for so many: none paired after, rather than each with another's)
				}
			}
			parts = append(parts, got...)
		}
		c.add(r, p.ID, RoleAssistant, parts)
	case "reasoning":
		var ts []string
		for _, s := range p.Summary {
			if t := strings.TrimSpace(s.Text); t != "" {
				ts = append(ts, t)
			}
		}
		if len(ts) > 0 {
			c.add(r, p.ID, RoleAssistant, []Part{textPart(KindThinking, strings.Join(ts, "\n\n"))})
		}
	case "custom_tool_call", "function_call":
		id := clip(p.CallID, maxID)
		var tools []*Tool
		var plan []Task
		if p.Type == "function_call" {
			tools, plan = codexFn(p.Namespace, p.Name, p.Arguments)
			if p.Name == "wait" {
				c.waitOn(id, p.Arguments) // (on a script's cell: what comes back of it is that script's)
			}
		} else {
			// (The code mode's script: what it runs is read out of it; each
			// thing it does is told of on its own as well, in a newer
			// Codex, and then its lines go.)
			tools = codexTools(p.Name, p.Input)
			for _, t := range tools {
				if t.Name != "request_user_input" {
					t.fromCall = true
				}
			}
			c.scriptRan(id, tools)
			c.scriptPolls(id, p.Input)
		}
		var parts []Part
		room := maxParts
		for _, t := range tools {
			if strings.HasPrefix(t.Name, "request_user_input") {
				room = maxParts - 1 // (a question it puts keeps its place: what it waits on)
			}
		}
		provisional := false
		for _, t := range tools {
			t.ID = id
			if t.CallGroup != "" {
				suffix := ":" + t.CallGroup
				base := id
				if base == "" {
					base = clip(p.ID, maxID)
				}
				if base == "" {
					base = "seq" + strconv.Itoa(c.seq+1)
				}
				if len(base)+len(suffix) > maxID && maxID > len(suffix) {
					base = clip(base, maxID-len(suffix))
				}
				t.CallGroup = clip(base+suffix, maxID)
			}
			if t.fromCall && c.itemCmds {
				// (Each of its things is told of on its own, once done: its
				// commands shown meanwhile, while it is out, as running —
				// gone when what it gave back comes, codex_bg.go.)
				if t.Name != "Bash" {
					continue
				}
				t.prov, provisional = true, true
			}
			if len(parts) >= room && !strings.HasPrefix(t.Name, "request_user_input") {
				parts[len(parts)-1].Tool.MoreFiles++ // (of what one call did, as many lines as an entry holds)
				continue
			}
			parts = append(parts, Part{Kind: KindTool, Tool: t})
		}
		if len(parts) == 0 {
			c.hide(id) // (its things are told of on their own: what comes back of it is let be)
			return
		}
		c.add(r, p.ID, RoleAssistant, parts)
		if provisional {
			c.provOut(id)
		}
		kept := make([]*Tool, 0, len(parts))
		for _, pt := range parts {
			kept = append(kept, pt.Tool)
		}
		if id != "" {
			c.tools[id] = kept
		}
		if plan != nil && len(kept) > 0 {
			c.plans = append(c.plans, codexPlan{e: kept[0].at, t: kept[0], tasks: plan})
			if n := len(c.plans) - maxPlans; n > 0 {
				c.plans = append([]codexPlan(nil), c.plans[n:]...)
			}
		}
		for _, t := range kept {
			if strings.HasPrefix(t.Name, "request_user_input") {
				c.ask(t)
			}
		}
		if out, ok := c.orphans[id]; ok {
			c.answer(kept, out)
			c.leftGoing(r, kept, out)
			delete(c.orphans, id)
		}
	case "custom_tool_call_output", "function_call_output":
		// (What a script, or a wait on it, gave back: processes it left
		// running, and those it looked at again that have ended — codex_bg.go.)
		script := clip(p.CallID, maxID)
		if p.Type == "custom_tool_call_output" {
			c.scriptYielded(script, p.Output)
		} else {
			script = c.scriptOfWait(clip(p.CallID, maxID))
		}
		defer func() {
			if script != "" {
				going := codeModeGoing(p.Output)
				if p.Type == "function_call_output" {
					c.procsGoing(r, script, going)
				}
				c.procsPolled(script, p.Output, going)
			}
		}()
		if c.provDone(clip(p.CallID, maxID)) {
			// (Its lines were shown only while it was out: what it did is
			// told of on its own; what it left running, as such.)
			if p.Type == "custom_tool_call_output" {
				c.procsGoing(r, clip(p.CallID, maxID), codeModeGoing(p.Output))
			}
			return
		}
		var out codexOut
		out.text, out.failed, out.images, out.ran = codexResultInfo(p.Output)
		out.goesOn, out.at = cmdGoesOn(p.Output), r.Timestamp
		if p.Type == "custom_tool_call_output" {
			out.going = codeModeGoing(p.Output)
		}
		id := clip(p.CallID, maxID)
		if ts, ok := c.tools[id]; ok {
			c.answer(ts, out)
			c.leftGoing(r, ts, out)
		} else if id != "" && !c.hidden[id] && len(c.orphans) < maxOrphans {
			if c.orphans == nil {
				c.orphans = map[string]codexOut{}
			}
			c.orphans[id] = out
		}
		if _, ok := c.tools[id]; ok || c.hidden[id] {
			c.procsGoing(r, id, out.going) // (processes its script left running: codex_bg.go)
		}
	}
}

// hide: a call whose line went (each thing it did told of on its own):
// what comes back of it is let be. (Bounded: a full set starts anew, and
// what comes back of one forgotten is kept as of a call not read.)
func (c *Codex) hide(id string) {
	if id == "" {
		return
	}
	if c.hidden == nil || len(c.hidden) >= maxHidden {
		c.hidden = map[string]bool{}
	}
	c.hidden[id] = true
	delete(c.tools, id)
}

// touch marks the entries of these calls as changed now (each line knows
// its entry: none is looked for).
func (c *Codex) touch(ts []*Tool) {
	for _, t := range ts {
		if t != nil && t.at != nil {
			t.at.Rev = c.rev
		}
	}
}

// answer: what came back of a call, on its first tool (a call's tools are
// its file edits, or its one command): the rest only done. A question put
// by the _async call is not answered by its being taken (its result,
// whatever it says): their next message answers it; one put by the other,
// by its result. A plan that failed is no list.
func (c *Codex) answer(ts []*Tool, out codexOut) {
	at := 0 // (its command's, if it ran one; else its first file's)
	for i, t := range ts {
		if t.Name == "Bash" {
			at = i
			break
		}
	}
	// Never scan output of an executed command (out.ran == true) for rejection
	// phrases: stdout text like `cat fixture.txt` printing "rejected by the user"
	// is ordinary command output, not a user approval rejection.
	rejected := !out.ran && isCodexRejectedResult(out.text)
	failed := out.failed || rejected || codexExit.MatchString(out.text)
	for i, t := range ts {
		if t.waits && !failed {
			continue // (taken, not answered: their next message answers it)
		}
		t.Done = true
		t.Running = false
		if i == at && t.Name != "request_user_input" {
			t.setResult(clean(out.text))
			t.ResultLines = lineCount(out.text)
			t.Images = out.images
		}
		t.Error = t.Error || failed // (as told when done: what came back does not undo it)
		t.Rejected = t.Rejected || rejected
		// (A subagent sent off: its id, by which its own log is opened, and
		// the name it goes by.)
		if t.Name == "Agent" && !failed && t.AgentID == "" {
			var sent struct {
				AgentID  string `json:"agent_id"`
				Nickname string `json:"nickname"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(out.text)), &sent) == nil && CodexAgentID(sent.AgentID) {
				t.AgentID = sent.AgentID
				if n := clean(sent.Nickname); n != "" && !strings.HasPrefix(t.Title, n) {
					t.Title = clip(strings.TrimSuffix(n+": "+t.Title, ": "), maxTitle)
				}
			}
		}
		if failed && t.Name == "TodoWrite" {
			for j := len(c.plans) - 1; j >= 0; j-- {
				if c.plans[j].t == t {
					c.plans = append(c.plans[:j:j], c.plans[j+1:]...)
					break
				}
			}
		}
	}
	c.touch(ts)
}

var (
	codexFailed = regexp.MustCompile(`^Script (failed|error)`)
	codexExit   = regexp.MustCompile(`(?m)^Process exited with code [1-9]`)
	codexHead   = regexp.MustCompile(`^Script (completed|failed)\nWall time [^\n]*\n(Output:\n)?`)
)

func isCodexRejectedResult(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	return strings.Contains(low, "rejected by user") ||
		strings.Contains(low, "rejected by the user") ||
		strings.Contains(low, "denied by user") ||
		strings.Contains(low, "denied by the user") ||
		strings.Contains(low, "user denied") ||
		strings.Contains(low, "user declined") ||
		strings.Contains(low, "approval rejected") ||
		strings.Contains(low, "exec command rejected") ||
		strings.Contains(low, "patch rejected")
}

var (
	patchStr   = regexp.MustCompile(`"\*\*\* Begin Patch(?:[^"\\]|\\.)*"`)
	patchTmpl  = regexp.MustCompile("`\\*\\*\\* Begin Patch(?:[^`\\\\]|\\\\.)*`")
	patchFile  = regexp.MustCompile(`(?m)^\*\*\* (Update|Add|Delete) File: (.+)$`)
	toolCalled = regexp.MustCompile(`tools\.([A-Za-z0-9_]+)\(`)
)

// jsTemplate reads a template literal without substitutions as its text.
func jsTemplate(lit string) (string, bool) {
	s := lit[1 : len(lit)-1]
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '$' && i+1 < len(s) && s[i+1] == '{':
			return "", false // (a substitution: not known here)
		case c == '\\' && i+1 < len(s):
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(s[i]) // (\` \$ \\ \' \": the character)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// jsUnquote reads a JavaScript string literal in double quotes as its text
// (JSON's escapes, and \' for a quote).
func jsUnquote(lit string) (string, bool) {
	lit = strings.ReplaceAll(lit, `\'`, `'`)
	var s string
	if json.Unmarshal([]byte(lit), &s) != nil {
		return "", false
	}
	return s, true
}

// codexTools: the calls a tool call makes, as the view shows them. A
// script's commands are Bash; a patch is an Edit (or Write, a new file)
// for each file; anything else by its name.
func codexTools(name, src string) []*Tool {
	var out []*Tool
	// (apply_patch called on its own: its input the patch.)
	if name == "apply_patch" && strings.Contains(src, "*** Begin Patch") {
		if out = patchTools(src); len(out) > 0 {
			if len(out) > 1 {
				for _, t := range out {
					t.CallGroup = "patch#0"
				}
			}
			return out
		}
	}
	// A script that types to a running command (write_stdin: a password, a
	// key, however it comes by it) is read for nothing: one line, no text of
	// it. (Each thing it did is told of on its own, in a newer Codex.)
	if strings.Contains(src, "write_stdin") {
		return []*Tool{{Name: clip(name, 128)}}
	}
	// What is code in it (its strings' and comments' insides blanked): what
	// is read out of it is what stands there — a string the code itself
	// writes, a call it makes.
	code := jsCode(src)
	readable := func(at int) bool { // (a string's opening quote, in the code)
		return at >= 0 && at < len(code) && code[at] == src[at]
	}
	// (At most so many of each read: counted as read, not as found.)
	patches := 0
	for _, m := range patchStr.FindAllStringIndex(src, -1) {
		if patch, ok := jsUnquote(src[m[0]:m[1]]); ok && readable(m[0]) && patches < 8 {
			pts := patchTools(patch)
			if len(pts) > 1 {
				tag := "patch#" + strconv.Itoa(patches)
				for _, t := range pts {
					t.CallGroup = tag
				}
			}
			out = append(out, pts...)
			patches++
		}
	}
	for _, m := range patchTmpl.FindAllStringIndex(src, -1) {
		if patch, ok := jsTemplate(src[m[0]:m[1]]); ok && readable(m[0]) && patches < 8 {
			pts := patchTools(patch)
			if len(pts) > 1 {
				tag := "patch#" + strconv.Itoa(patches)
				for _, t := range pts {
					t.CallGroup = tag
				}
			}
			out = append(out, pts...)
			patches++
		}
	}
	// (Its commands, one line each, as one: what came back is of them all.)
	execCalls := extractCodexExecCallsForDisplay(src, code)
	var cmds []string
	for _, c := range execCalls {
		cmds = append(cmds, c.Cmd)
	}
	if len(cmds) > 0 {
		detail, dcut := cut(clean(strings.Join(cmds, "\n")), maxDetail)
		title := ""
		if len(execCalls) == 1 && execCalls[0].Justification != "" {
			title = clip(strings.TrimSpace(clean(execCalls[0].Justification)), maxTitle)
		}
		out = append(out, &Tool{Name: "Bash", Title: title, Detail: detail, detailCut: dcut || len(cmds) > 1})
	}
	// The rest of what it calls, by name (its arguments are code, not read
	// here: what each did is told of on its own, in a newer Codex). Not the
	// commands and patches read above, nor what it types to a command.
	seen := map[string]bool{}
	asks := scriptCalls(code, "request_user_input") // (called, wherever it is among however many calls)
	for _, m := range toolCalled.FindAllStringSubmatch(code, 64) {
		n := m[1]
		if seen[n] || (isCodexExecHelperName(n) && len(cmds) > 0) || (n == "apply_patch" && len(out) > 0) || strings.HasPrefix(n, "request_user_input") {
			continue
		}
		seen[n] = true
		if t := scriptTool(n, src, code, readable); t != nil && len(out) < maxParts {
			out = append(out, t)
		}
	}
	// (It asks the person, last: what it waits on.)
	if asks {
		out = append(out, &Tool{Name: "request_user_input", waits: scriptCalls(code, "request_user_input_async")})
	}
	if len(out) > 0 {
		return out
	}
	// (Nothing it calls named: the script, none of it shown — it may hold
	// what it types to a command.)
	return []*Tool{{Name: clip(name, 128)}}
}

// scriptTool: a tool a script of the code mode calls, as the tool the view
// knows that does the same (its arguments not read: they are code).
func scriptTool(name, src, code string, readable func(int) bool) *Tool {
	switch name {
	case "exec_command", "shell_command", "shell", "local_shell":
		return &Tool{Name: "Bash"}
	case "write_stdin", "wait":
		return &Tool{Name: "BashOutput"}
	case "view_image":
		return &Tool{Name: "Read"}
	case "update_plan":
		return &Tool{Name: "TodoWrite"}
	case "web__run", "web_run":
		var qs []string
		if sp := callSpans(code, "tools."+name+"("); len(sp) > 0 {
			from, to := sp[0][0], sp[0][1]
			for _, m := range scriptQuery.FindAllStringSubmatchIndex(src[from:to], -1) {
				if len(qs) >= 8 || !readable(from+m[2]-1) {
					continue
				}
				if q, ok := jsUnquote(`"` + src[from+m[2]:from+m[3]] + `"`); ok && strings.TrimSpace(q) != "" {
					qs = append(qs, q)
				}
			}
		}
		return &Tool{Name: "WebSearch", Detail: clip(clean(strings.Join(qs, "\n")), maxDetail)}
	case "text", "image", "store", "load", "notify":
		return nil // (the script's own helpers: what it shows, keeps)
	}
	return &Tool{Name: clip(name, 128)}
}

// callSpans: where what a script's calls that begin so are given lies, in
// its code (strings and comments blanked: see jsCode): from after each
// one's "(" to the ")" that closes it (or the script's end).
func callSpans(code, call string) [][2]int {
	var out [][2]int
	for from := 0; len(out) < 64; {
		i := strings.Index(code[from:], call)
		if i < 0 {
			break
		}
		start, depth, end := from+i+len(call), 1, len(code)
		for j := start; j < len(code); j++ {
			if code[j] == '(' {
				depth++
			} else if code[j] == ')' {
				if depth--; depth == 0 {
					end = j
					break
				}
			}
		}
		out = append(out, [2]int{start, end})
		from = start
	}
	return out
}

// jsCode: a script as its code alone, the same length: what is inside its
// strings, template texts and regular expressions blanked ('_', their
// delimiters kept), its comments blanked (' '); a template's ${…} is code,
// blanked so in turn (to maxTplDepth deep: beyond, all of it as text).
func jsCode(src string) string {
	b := []byte(src)
	jsCodeFrom(b, 0, 0)
	return string(b)
}

const maxTplDepth = 32

// jsLineEnd: b[i] ends a line (LF, CR, U+2028, U+2029).
func jsLineEnd(b []byte, i int) bool {
	return b[i] == '\n' || b[i] == '\r' || (b[i] == 0xe2 && i+2 < len(b) && b[i+1] == 0x80 && (b[i+2] == 0xa8 || b[i+2] == 0xa9))
}

// jsRegexHere: a "/" at i begins a regular expression (not a division):
// what comes before it is no value.
func jsRegexHere(b []byte, i int) bool {
	j := i - 1
	for j >= 0 && (b[j] == ' ' || b[j] == '\t' || b[j] == '\n' || b[j] == '\r') {
		j--
	}
	if j < 0 {
		return true
	}
	if j > 0 && (b[j] == '+' || b[j] == '-') && b[j-1] == b[j] {
		return false // (x++ / 2)
	}
	if strings.IndexByte("(,=:[!&|?{};+-*%<>~^", b[j]) >= 0 {
		return true
	}
	for _, w := range []string{"return", "typeof", "case", "do", "else", "in", "of", "void", "await", "yield"} {
		k := j + 1 - len(w)
		if k >= 0 && string(b[k:j+1]) == w && (k == 0 || !jsWordByte(b[k-1])) {
			return true
		}
	}
	return false
}

func jsWordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// jsCodeFrom blanks from i on; in a template's ${…} (depth > 0), up to the
// "}" that closes it, whose index it returns (else len(b)).
func jsCodeFrom(b []byte, i, depth int) int {
	braces := 0
	for ; i < len(b); i++ {
		switch ch := b[i]; {
		case ch == '/' && i+1 < len(b) && b[i+1] == '/':
			for ; i < len(b) && !jsLineEnd(b, i); i++ {
				b[i] = ' '
			}
		case ch == '/' && i+1 < len(b) && b[i+1] == '*':
			for ; i < len(b) && !(b[i] == '*' && i+1 < len(b) && b[i+1] == '/'); i++ {
				if b[i] != '\n' {
					b[i] = ' '
				}
			}
			if i+1 < len(b) {
				b[i], b[i+1] = ' ', ' '
				i++
			}
		case ch == '/' && jsRegexHere(b, i):
			class := false
			for i++; i < len(b) && !jsLineEnd(b, i) && (class || b[i] != '/'); i++ {
				switch {
				case b[i] == '\\' && i+1 < len(b):
					b[i] = '_'
					i++
				case b[i] == '[':
					class = true
				case b[i] == ']':
					class = false
				}
				b[i] = '_'
			}
		case ch == '"' || ch == '\'':
			for i++; i < len(b) && b[i] != ch && b[i] != '\n' && b[i] != '\r'; i++ { // (U+2028/9 may stand in a string)
				if b[i] == '\\' && i+1 < len(b) {
					b[i] = '_'
					i++
					if b[i] == '\r' && i+1 < len(b) && b[i+1] == '\n' { // (a line continued: CRLF)
						b[i] = '_'
						i++
					}
				}
				b[i] = '_'
			}
		case ch == '`':
			for i++; i < len(b) && b[i] != '`'; i++ {
				switch {
				case b[i] == '\\' && i+1 < len(b):
					b[i], b[i+1] = '_', '_'
					i++
				case b[i] == '$' && i+1 < len(b) && b[i+1] == '{' && depth >= maxTplDepth:
					for ; i < len(b); i++ { // (nested past reason: all the rest as text)
						if b[i] != '\n' {
							b[i] = '_'
						}
					}
					return len(b)
				case b[i] == '$' && i+1 < len(b) && b[i+1] == '{':
					i = jsCodeFrom(b, i+2, depth+1) // (its code, to its "}")
				default:
					b[i] = '_'
				}
			}
		case depth > 0 && ch == '{':
			braces++
		case depth > 0 && ch == '}':
			if braces == 0 {
				return i
			}
			braces--
		}
	}
	return len(b)
}

// scriptCalls: a script's code calls tools.<name> (or <name>_async):
// the name, then — past any space of JavaScript's, an optional "?." — its
// "(" (not only names it).
func scriptCalls(code, name string) bool {
	call := "tools." + name
	for from := 0; from < len(code); {
		i := strings.Index(code[from:], call)
		if i < 0 {
			return false
		}
		at := from + i
		j := at + len(call)
		from = j
		if at > 0 && (jsWordByte(code[at-1]) || code[at-1] == '.') {
			continue // (another's: x.tools.…, mytools.…)
		}
		if strings.HasPrefix(code[j:], "_async") {
			j += len("_async")
		}
		if r, _ := utf8.DecodeRuneInString(code[j:]); r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue // (another name: request_user_input_other)
		}
		rest := strings.TrimLeftFunc(code[j:], func(r rune) bool { return unicode.IsSpace(r) || r == '\u2028' || r == '\u2029' || r == '\ufeff' })
		if strings.HasPrefix(strings.TrimPrefix(rest, "?."), "(") {
			return true
		}
	}
	return false
}

// scriptQuery: a search's words in a call's arguments ({q: "…"}), found
// in its code, read from the script.
var scriptQuery = regexp.MustCompile(`\bq"?\s*:\s*"((?:[^"\\]|\\.)*)"`)

// patchTools: an apply_patch's files, each with its lines added and
// removed and its hunks.
func patchTools(patch string) []*Tool {
	var out []*Tool
	var t *Tool
	var h *Hunk
	size := 0
	for _, l := range strings.Split(patch, "\n") {
		if m := patchFile.FindStringSubmatch(l); m != nil {
			if len(out) >= maxFiles {
				out[len(out)-1].MoreFiles++
				t, h = nil, nil
				continue
			}
			name := "Edit"
			if m[1] == "Add" {
				name = "Write"
			}
			t = &Tool{Name: name, Detail: clip(strings.TrimSpace(m[2]), maxDetail)}
			if m[1] == "Delete" {
				t.Title = "delete"
			}
			out, h = append(out, t), nil
			continue
		}
		if t != nil && strings.HasPrefix(l, "*** Move to: ") {
			t.Title = clip(t.Detail+" → "+strings.TrimSpace(strings.TrimPrefix(l, "*** Move to: ")), maxTitle)
			continue
		}
		if t == nil || strings.HasPrefix(l, "*** ") {
			continue
		}
		if strings.HasPrefix(l, "@@") {
			if len(t.Patch) >= maxHunks {
				t.PatchCut, h = true, nil
				continue
			}
			t.Patch = append(t.Patch, Hunk{})
			h = &t.Patch[len(t.Patch)-1]
			continue
		}
		if l == "" || (l[0] != '+' && l[0] != '-' && l[0] != ' ') {
			continue
		}
		switch l[0] {
		case '+':
			t.Add++
		case '-':
			t.Del++
		}
		if h == nil {
			if len(t.Patch) >= maxHunks {
				t.PatchCut = true
				continue
			}
			t.Patch = append(t.Patch, Hunk{})
			h = &t.Patch[len(t.Patch)-1]
		}
		if size+len(l) > maxPatch {
			t.PatchCut = true
			continue
		}
		size += len(l)
		h.Lines = append(h.Lines, clip(l, maxPatchLine))
	}
	// (A hunk none of whose lines were kept is none: the view draws lines.)
	for _, t := range out {
		kept := t.Patch[:0]
		for _, h := range t.Patch {
			if len(h.Lines) > 0 {
				kept = append(kept, h)
			}
		}
		t.Patch = kept
	}
	return out
}

// maxHunks: the hunks of one file's patch kept (its lines are bounded by
// maxPatch; this, how many it is cut into).
const maxHunks = 200

func (c *Codex) add(r *codexRow, id, role string, parts []Part) {
	if len(parts) == 0 {
		return
	}
	if len(parts) > maxParts {
		parts = parts[:maxParts]
	}
	c.seq++
	if id == "" {
		id = "c" + strconv.Itoa(c.seq)
	}
	e := &Entry{Seq: c.seq, Rev: c.rev, ID: clip(id, maxID), Role: role, Time: clip(r.Timestamp, 64), Parts: parts}
	for _, p := range parts {
		if p.Tool != nil {
			p.Tool.at = e
		}
	}
	c.entries = append(c.entries, e)
	if c.turnOpen {
		c.turnOpen = false
		c.turns = append(c.turns, c.entries[len(c.entries)-1])
		if n := len(c.turns) - maxTurns; n > 0 {
			// Drop the oldest starts without copying all maxTurns pointers
			// for every later turn. Clear them so the backing array does not
			// retain entries no longer kept by the parser.
			clear(c.turns[:n])
			c.turns = c.turns[n:]
		}
	}
}

// backtrack takes back the last n turns not taken back. Where fewer began
// in what was read, all of it goes, and the rest are of the part before
// (the entries before the first turn here are of its last turn).
func (c *Codex) backtrack(n int) {
	if n <= 0 {
		return
	}
	if n <= len(c.turns) {
		from := c.turns[len(c.turns)-n].Seq
		c.turns = c.turns[:len(c.turns)-n]
		c.takeBack(c.entries, from)
		return
	}
	c.backPending = min(c.backPending+n-len(c.turns), maxTurns)
	c.turns = nil
	c.takeBack(c.entries, minSeq)
}

// mergeCall: what only the call said of a thing told of when done, put on
// the line the telling made (it read in another part): what it was for,
// its command or file as the call named it, and what came back of it if
// the telling had nothing — as reading both together would have shown.
// Each of the line's files is matched to the call's of the same path; one
// of the call's the telling did not name is put with them. The entry
// changed, if any.
func mergeCall(ct *Tool, calls []*Tool) *Entry {
	e := ct.at
	if e == nil {
		return nil
	}
	var lines []*Tool
	for _, p := range e.Parts {
		if p.Tool != nil && p.Tool.ID == ct.ID {
			lines = append(lines, p.Tool)
		}
	}
	used := map[*Tool]bool{}
	for _, l := range lines {
		var call *Tool
		for _, x := range calls {
			if !used[x] && x.Name == l.Name && (x.Detail == l.Detail || (x.Detail != "" && strings.HasSuffix(l.Detail, "/"+x.Detail))) {
				call = x
				break
			}
		}
		if call == nil && len(calls) == 1 && len(lines) == 1 {
			call = calls[0]
		}
		if call == nil {
			continue
		}
		used[call] = true
		if call.Detail != "" {
			l.Detail = call.Detail
		}
		if l.Title == "" || !strings.Contains(l.Title, " → ") {
			l.Title = firstNonEmpty(call.Title, l.Title)
		}
		if l.Result == "" && call.Result != "" {
			l.Result, l.ResultLines, l.Truncated, l.ResultTail, l.Omitted = call.Result, call.ResultLines, call.Truncated, call.ResultTail, call.Omitted
		}
		if l.Images == 0 {
			l.Images = call.Images
		}
		l.Error = l.Error || call.Error
		if l.Stdin == nil {
			l.Stdin = call.Stdin
		}
	}
	for _, x := range calls {
		if !used[x] && len(e.Parts) < maxParts {
			x.at, x.Done, x.Error = e, x.Done || ct.Done && !x.waits, x.Error || ct.Error && !x.waits
			e.Parts = append(e.Parts, Part{Kind: KindTool, Tool: x})
		}
	}
	return e
}

// dropToolIDs: the entries without the lines of these ids (one with none
// left goes).
func dropToolIDs(entries []*Entry, drop map[string]bool) []*Entry {
	out := entries[:0]
	for _, e := range entries {
		kept := e.Parts[:0]
		for _, p := range e.Parts {
			if p.Tool != nil && p.Tool.ID != "" && drop[p.Tool.ID] {
				continue
			}
			kept = append(kept, p)
		}
		e.Parts = kept
		if len(kept) > 0 {
			out = append(out, e)
		}
	}
	return out
}

// minSeq is below any Seq (they go below 0 as parts are put before).
const minSeq = -1 << 62

// takeBack marks gone, as of this revision, the entries from Seq from on.
func (c *Codex) takeBack(entries []*Entry, from int) {
	for _, e := range entries {
		if e.Seq >= from && !e.Gone {
			e.Gone, e.Rev = true, c.rev
		}
	}
}

// goneFrom marks gone the entries from Seq from on (their Rev is the
// caller's to set: Prepend's, as it puts them before).
func goneFrom(entries []*Entry, from int) {
	for _, e := range entries {
		if e.Seq >= from {
			e.Gone = true
		}
	}
}

// codexLimits is a token_count row's rate_limits: the account's use of its
// windows (primary, secondary: which is which is by its minutes), or nulls
// (signed in by an API key, or through a relay). limit_id "codex" is the
// account's; others (a model of its own, "premium"…) are not, and an older
// Codex's says none.
type codexLimits struct {
	LimitID   *string           `json:"limit_id"`
	PlanType  *string           `json:"plan_type"`
	Primary   *codexLimitWindow `json:"primary"`
	Secondary *codexLimitWindow `json:"secondary"`
}

// codexPlanName maps Codex's rate_limits.plan_type enum (from Codex's rollout
// log / app-server PlanType schema) to OpenAI's official plan display name.
// Unknown or unrecognized values return "" so callers omit the tier.
func codexPlanName(raw *string) string {
	if raw == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(*raw)) {
	case "free":
		return "ChatGPT Free"
	case "go":
		return "ChatGPT Go"
	case "plus":
		return "ChatGPT Plus"
	case "pro":
		return "ChatGPT Pro"
	case "prolite":
		return "ChatGPT Pro Lite"
	case "promax":
		return "ChatGPT Pro Max"
	case "team":
		return "ChatGPT Team"
	case "business", "self_serve_business_prolite", "self_serve_business_usage_based":
		return "ChatGPT Business"
	case "enterprise", "ent26", "enterprise_cbp_automation", "enterprise_cbp_usage_based":
		return "ChatGPT Enterprise"
	case "edu", "education":
		return "ChatGPT Edu"
	case "edu_plus":
		return "ChatGPT Edu Plus"
	case "edu_pro":
		return "ChatGPT Edu Pro"
	case "sci":
		return "Academic Researchers"
	case "sci_plus":
		return "Academic Researchers Plus"
	default:
		return ""
	}
}

type codexLimitWindow struct {
	Used     *float64 `json:"used_percent"`
	Minutes  int64    `json:"window_minutes"`
	ResetsAt int64    `json:"resets_at"`
}

// quota is old with what l says of its windows put in, as of the row's time
// at (each window its own: one not said keeps its time); nil, it says
// nothing of them. (A new Quota: old is not changed.)
func (l *codexLimits) quota(at string, old *Quota) *Quota {
	if l == nil || l.LimitID != nil && *l.LimitID != "codex" {
		return nil
	}
	var said int64
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		said = t.Unix()
	}
	q := Quota{Plan: codexPlanName(l.PlanType)}
	for _, w := range []*codexLimitWindow{l.Primary, l.Secondary} {
		if w == nil || w.Used == nil || *w.Used < 0 || *w.Used > 100 || w.ResetsAt <= 0 || w.ResetsAt > 1e12 {
			continue
		}
		qw := &QuotaWindow{Used: *w.Used, ResetsAt: w.ResetsAt, At: said}
		switch {
		case w.Minutes > 0 && w.Minutes <= 360:
			q.FiveHour = qw
		case w.Minutes >= 8640 && w.Minutes <= 20160:
			q.Weekly = qw
		}
	}
	if q.FiveHour == nil && q.Weekly == nil {
		return nil
	}
	return q.withOlder(old)
}

// CodexAgentID: a Codex subagent's id, as spawn_agent gives it (a thread's
// UUID, in small letters): its log is named by it.
func CodexAgentID(id string) bool { return codexAgentID.MatchString(id) }

var codexAgentID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// codexNoPlaceholders: what the person wrote with the pictures they put in
// it taken out of it: Codex writes "[Image #1]" where each was ("[Image #1]
// [Image #2]  两张"), the pictures beside the words; only where it says it
// put one (text_elements, by byte), with the spaces it put after it — the
// same words written by the person stay (review505). None said: as it is.
func codexNoPlaceholders(b codexBlock) string {
	text := b.Text
	type cut struct{ from, to int }
	var cuts []cut
	for _, e := range b.Elements {
		from, to := e.Range.Start, e.Range.End
		if from < 0 || to > len(text) || from >= to || !codexPlaceholder.MatchString(text[from:to]) || text[from:to] != e.Placeholder {
			continue
		}
		for n := 0; n < 2 && to < len(text) && text[to] == ' '; n++ {
			to++
		}
		cuts = append(cuts, cut{from, to})
	}
	if len(cuts) == 0 {
		return text
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i].from < cuts[j].from })
	var out strings.Builder
	at := 0
	for _, c := range cuts {
		if c.from < at {
			continue // (overlapping: not as Codex writes them)
		}
		out.WriteString(text[at:c.from])
		at = c.to
	}
	out.WriteString(text[at:])
	return strings.TrimSpace(out.String())
}

var codexPlaceholder = regexp.MustCompile(`^\[Image #\d+\]$`)
