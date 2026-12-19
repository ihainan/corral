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
	entries []*Entry
	seq     int
	rev     int
	title   string
	meta    Meta
	working bool
	known   bool
	trimmed bool
	Skipped int

	// pending: tool calls awaiting their GENERIC result rows, in call order.
	pending []agyPending
	// orphans: leading GENERIC rows read before their PLANNER_RESPONSE (when
	// reading from the tail of a long log), paired in Prepend.
	orphans []agyRow
	// sawTurn records whether this chunk has started a real turn (USER_INPUT
	// with a human prompt, PLANNER_RESPONSE, or ERROR_MESSAGE) so Prepend knows
	// whether unmatched trailing o.pending tool calls are still live.
	sawTurn bool

	// running: background tasks (run_command with status RUNNING) and native
	// subagents (invoke_subagent / send_message) until a SYSTEM_MESSAGE or
	// manage_subagents kill reports them finished.
	running  map[string]Running
	runOrder []string
	ranOut   map[string]bool
	since    int64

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
	subTarget     string
	subKillAction string
	subKillIDs    []string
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
	MimeType string `json:"mime_type"`
	URI      string `json:"uri"`
}

const (
	maxAgyPending = 64
	maxAgyOrphans = 64
)

func NewAgy() *Agy { return &Agy{} }

func (c *Agy) Rev() int      { return c.rev }
func (c *Agy) Title() string { return c.title }
func (c *Agy) SetTitle(t string) {
	if c.title == "" && t != "" {
		c.title = clip(clean(firstLineOf(t)), maxTitle)
	}
}
func (c *Agy) Meta() Meta       { return c.meta }
func (c *Agy) Trimmed() bool    { return c.trimmed }
func (c *Agy) Tasks() []Task    { return nil }
func (c *Agy) Queued() []Queued { return nil }

func (c *Agy) Running() []Running {
	var out []Running
	for _, id := range c.runOrder {
		if r, ok := c.running[id]; ok && c.ofNow(r.Time) {
			out = append(out, r)
		}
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

func (c *Agy) userInput(r agyRow) {
	// Subagent/task wakeup notifications may arrive as source="USER" or
	// type="USER_INPUT" wrapped in <SYSTEM_MESSAGE> without <USER_REQUEST>.
	// Do NOT clear c.pending here: a wakeup may interleave between two parallel
	// tool calls' GENERIC results in the same turn.
	if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
		trimmed := strings.TrimSpace(r.Content)
		if strings.HasPrefix(trimmed, "<SYSTEM_MESSAGE>") || strings.HasPrefix(trimmed, "The following is a <SYSTEM_MESSAGE>") {
			c.systemMessage(r)
			return
		}
	}

	// A new user message starts a new turn; any stale unmatched tool calls
	// from an interrupted turn should not pair with later results.
	c.pending = nil
	c.sawTurn = true
	c.working, c.known = true, true

	text := agyExtractUserText(r.Content)
	var parts []Part
	if text != "" {
		t, truncated := cut(clean(text), maxText)
		parts = append(parts, Part{Kind: KindText, Text: t, Truncated: truncated})
		if c.title == "" {
			c.title = clip(clean(firstLineOf(text)), maxTitle)
		}
	}
	for _, m := range r.Media {
		if len(parts) >= maxParts {
			break
		}
		if strings.HasPrefix(strings.ToLower(m.MimeType), "image/") {
			p := agyMediaPath(m.URI)
			parts = append(parts, Part{Kind: KindImage, Path: clip(p, maxImagePath)})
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

func (c *Agy) plannerResponse(r agyRow) {
	c.sawTurn = true
	if r.Model != "" {
		c.meta.Model = clip(r.Model, maxMeta)
		if eff := agyEffortOfModel(r.Model); eff != "" {
			c.meta.Effort = eff
		}
		if w := agyModelWindow(r.Model); w > 0 {
			c.meta.Window = w
			c.meta.WindowBy = "model"
		}
	}
	if ctx := r.InputTokens + r.CacheReadTokens; ctx > 0 {
		c.meta.Context = ctx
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
		c.pending = nil
		for idx, tc := range r.ToolCalls {
			if len(parts) >= maxParts {
				break
			}
			t, pend := agyBuildToolPending(fmt.Sprintf("step-%d-%d", r.StepIndex, idx), tc, e)
			parts = append(parts, Part{Kind: KindTool, Tool: t})
			if len(c.pending) < maxAgyPending {
				c.pending = append(c.pending, pend)
			}
		}
		c.working, c.known = true, true
	} else {
		c.working, c.known = false, true
	}

	if r.Error != "" || r.Status == "ERROR" {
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
	if len(c.pending) == 0 {
		body := agyStripTimestamps(r.Content)
		rejected := isAgyRejectedResult(r.Status, r.Error, body)
		failed := r.Status == "ERROR" || rejected || strings.TrimSpace(r.Error) != ""
		if !failed {
			for _, id := range agyParseBgCancel(body) {
				c.endRun(id)
			}
		}
		// Read from the tail of a long log: keep for Prepend to pair.
		if len(c.orphans) < maxAgyOrphans {
			c.orphans = append(c.orphans, r)
		}
		return
	}
	p := c.pending[0]
	c.pending = c.pending[1:]
	c.applyGeneric(p, r)
}

func (c *Agy) applyGeneric(p agyPending, r agyRow) {
	e, t := p.entry, p.tool
	body := agyStripTimestamps(r.Content)

	rejected := isAgyRejectedResult(r.Status, r.Error, body)
	failed := r.Status == "ERROR" || rejected || strings.TrimSpace(r.Error) != ""

	// Background task launched by run_command (status RUNNING).
	if !failed && !rejected && (r.Status == "RUNNING" || strings.Contains(body, "Tool is running as a background task with task id:")) {
		if id, desc, logPath := agyParseBgStart(body); id != "" {
			what := desc
			if what == "" {
				what = firstNonEmpty(t.Title, t.Detail)
			}
			c.setGoing(id, "cmd", what, t.Detail, t.detailCut, logPath, r.CreatedAt)
		}
	}
	// Background task cancelled/killed via manage_task (only on successful results).
	if !failed && !rejected {
		for _, id := range agyParseBgCancel(body) {
			c.endRun(id)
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

func (c *Agy) systemMessage(r agyRow) {
	raw := r.Content
	// Check subagent wakeup messages (`[Message] ... sender=<36-char-uuid>`,
	// without `/`) BEFORE background command regex matching so a subagent reply
	// quoting "Task id ... finished / Command exited with code 0" still ends
	// the subagent cleanly instead of being misclassified as a shell task.
	inner := agyExtractTag(raw, "SYSTEM_MESSAGE")
	if inner != "" {
		if subID := agyParseSubagentMessage(inner); subID != "" {
			what := ""
			if cur, ok := c.running[subID]; ok {
				what = cur.What
			}
			what = firstNonEmpty(what, firstNonEmpty(c.subRoles[subID], subID))
			c.endSubagent(subID, agySubEvent{step: r.StepIndex, at: r.CreatedAt, set: true})
			ev := &Event{
				Kind:   EventTask,
				Task:   "agent",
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
	// Background task completion notification.
	if id, status, code, summary := agyParseBgDone(raw); id != "" {
		what := ""
		if cur, ok := c.running[id]; ok {
			what = cur.What
		}
		c.endRun(id)
		ev := &Event{
			Kind:   EventTask,
			Task:   "cmd",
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
	// Other system wakeups (timer/system notices): keep concise notice if meaningful.
	if inner == "" {
		return
	}
	line := firstLineOf(inner)
	if line == "" || strings.HasPrefix(line, "Reminder:") {
		return
	}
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
	if pre > 0 {
		c.meta.Context = pre
	}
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
	c.pending = nil
	c.sawTurn = true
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

func (c *Agy) setGoing(id, kind, what, cmd string, cmdCut bool, outPath, at string) {
	if id == "" || c.ranOut[id] {
		delete(c.ranOut, id)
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
		Out:    clip(outPath, maxImagePath),
	}
	c.runOrder = append(c.runOrder, id)
}

func (c *Agy) endRun(id string) {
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
	c.setGoing(id, "agent", what, detail, detailCut, "", at)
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
	for len(c.orphans) > 0 && len(o.pending) > 0 {
		r := c.orphans[0]
		c.orphans = c.orphans[1:]
		p := o.pending[0]
		o.pending = o.pending[1:]
		o.applyGeneric(p, r)
	}
	// If c has not started a newer turn yet (e.g. tail chunk only held the
	// first GENERIC of a multi-tool PLANNER_RESPONSE), carry o's remaining
	// unmatched pending tool calls forward so subsequent incremental GENERIC
	// rows pair with them cleanly.
	if !c.sawTurn && len(o.pending) > 0 {
		c.pending = append(append([]agyPending(nil), o.pending...), c.pending...)
		if len(c.pending) > maxAgyPending {
			c.pending = c.pending[:maxAgyPending]
		}
	}
	c.sawTurn = c.sawTurn || o.sawTurn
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
		// Backfill EventTask completion notices in c that fell back to raw UUID.
		var backfilled []*Entry
		for _, e := range c.entries {
			for i := range e.Parts {
				if ev := e.Parts[i].Event; ev != nil && ev.Kind == EventTask && ev.Task == "agent" {
					if role := c.subRoles[ev.Text]; role != "" {
						ev.Text = clip(clean(role), maxTitle)
						backfilled = append(backfilled, e)
					}
				}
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
		if c.ranOut[id] {
			delete(c.ranOut, id)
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
	if c.title == "" {
		c.title = o.title
	}
	if c.meta.Model == "" {
		c.meta.Model = o.meta.Model
	}
	if c.meta.Effort == "" {
		c.meta.Effort = o.meta.Effort
	}
	if c.meta.Window == 0 && o.meta.Window > 0 {
		c.meta.Window, c.meta.WindowBy = o.meta.Window, o.meta.WindowBy
	}
	if c.meta.Context == 0 {
		c.meta.Context = o.meta.Context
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
	"write_file":                 "Write",
	"edit_file":                  "Edit",
	"replace_file_content":       "Edit",
	"multi_replace_file_content": "MultiEdit",
	"grep_search":                "Grep",
	"grep":                       "Grep",
	"find_by_name":               "Glob",
	"glob":                       "Glob",
	"list_dir":                   "LS",
	"search_web":                 "WebSearch",
	"read_url_content":           "WebFetch",
	"web_fetch":                  "WebFetch",
	"ask_question":               "AskUserQuestion",
	"invoke_subagent":            "Agent",
	"send_message":               "SendMessage",
	"schedule":                   "CronCreate",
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

func agyBuildToolPending(id string, tc agyToolCall, entry *Entry) (*Tool, agyPending) {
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
	case "Read":
		t.Detail = d(str("Path", "AbsolutePath", "file_path", "path"))
	case "Write":
		t.Detail = d(str("Path", "TargetFile", "file_path", "path"))
		content := str("Content", "CodeContent", "content")
		t.New = d(content)
		if content != "" {
			t.Add = lineCount(content)
		}
	case "Edit":
		t.Detail = d(str("Path", "TargetFile", "file_path", "path"))
		if editsRaw, ok := args["Edits"].([]any); ok && len(editsRaw) > 0 {
			var chunks []agyEditChunk
			for _, ed := range editsRaw {
				if m, ok := ed.(map[string]any); ok {
					o, _ := m["Target"].(string)
					n, _ := m["Replacement"].(string)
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
		if chunksRaw, ok := args["ReplacementChunks"].([]any); ok {
			var chunks []agyEditChunk
			for _, ch := range chunksRaw {
				if m, ok := ch.(map[string]any); ok {
					o, _ := m["TargetContent"].(string)
					n, _ := m["ReplacementContent"].(string)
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
		t.Detail = d(str("query", "Query"))
	case "WebFetch":
		t.Detail = d(str("Url", "url"))
	case "Agent":
		t.Title = d(firstNonEmpty(str("Role", "role"), firstNonEmpty(str("TypeName", "type_name"), str("description", "Description"))))
		t.Detail, t.detailCut = cut(clean(str("Prompt", "prompt")), maxDetail)
	case "SendMessage":
		recip := strings.TrimSpace(str("Recipient", "to"))
		t.Title = d(recip)
		t.Detail, t.detailCut = cut(clean(str("Message", "message", "content")), maxDetail)
		if low := strings.ToLower(recip); isAgyUUID(low) {
			pend.subTarget = low
		}
	case "CronCreate":
		when := str("CronExpression")
		if when == "" {
			if sec, ok := args["DurationSeconds"].(float64); ok && sec > 0 {
				when = fmt.Sprintf("%ds", int(sec))
			}
		}
		t.Detail = d(strings.TrimSpace(when + " " + str("Prompt", "prompt")))
	case "AskUserQuestion":
		t.Asks = agyParseAsks(args)
		if len(t.Asks) > 0 {
			t.Detail = d(t.Asks[0].Question)
		}
	default:
		switch tc.Name {
		case "manage_task":
			t.Detail = d(strings.TrimSpace(str("Action") + " " + str("TaskId")))
		case "manage_subagents":
			act := strings.ToLower(strings.TrimSpace(str("Action", "action")))
			rawIDs := agyArgStringSlice(args, "ConversationIds", "conversation_ids")
			var ids []string
			for _, rawID := range rawIDs {
				if low := strings.ToLower(strings.TrimSpace(rawID)); isAgyUUID(low) {
					ids = append(ids, low)
				}
			}
			pend.subKillAction = act
			pend.subKillIDs = ids
			t.Detail = d(strings.TrimSpace(act + " " + strings.Join(ids, ", ")))
		case "swarm":
			t.Detail = d(strings.TrimSpace(str("action") + " " + str("name") + " " + str("title")))
		case "run_workflow":
			t.Detail = d(firstNonEmpty(str("Description"), str("ScriptPath")))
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
		case float64:
			if v > 0 {
				return int(v)
			}
		case int:
			if v > 0 {
				return v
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
	qs, ok := args["questions"].([]any)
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
		qText, _ := m["question"].(string)
		qText = strings.TrimSpace(qText)
		if qText == "" {
			continue
		}
		qClean, qCut := cut(clean(qText), maxAskText)
		multi, _ := m["is_multi_select"].(bool)
		var opts []AskOption
		optCut := false
		if rawOpts, ok := m["options"].([]any); ok {
			for _, ro := range rawOpts {
				if len(opts) >= maxOptions {
					optCut = true
					break
				}
				switch v := ro.(type) {
				case string:
					l, c := cut(clean(v), maxAskText)
					optCut = optCut || c
					opts = append(opts, AskOption{Label: l})
				case map[string]any:
					lbl, _ := v["label"].(string)
					desc, _ := v["description"].(string)
					l, c1 := cut(clean(lbl), maxAskText)
					ds, c2 := cut(clean(desc), maxAskText)
					optCut = optCut || c1 || c2
					opts = append(opts, AskOption{Label: l, Description: ds})
				}
			}
		}
		out = append(out, Ask{
			Question: qClean,
			Multi:    multi,
			Options:  opts,
			Cut:      qCut || optCut,
		})
	}
	return out
}

// agyExtractUserText unwraps <USER_REQUEST>…</USER_REQUEST> and strips
// <ADDITIONAL_METADATA> / <USER_SETTINGS_CHANGE> envelopes.
func agyExtractUserText(s string) string {
	if req := agyExtractTag(s, "USER_REQUEST"); req != "" {
		return req
	}
	s = agyStripBlock(s, "ADDITIONAL_METADATA")
	s = agyStripBlock(s, "USER_SETTINGS_CHANGE")
	return strings.TrimSpace(s)
}

func agyExtractTag(s, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	if j := strings.Index(s, closeTag); j >= 0 {
		// Use the last openTag before closeTag so an inline mention in a
		// preamble (e.g. "The following is a <SYSTEM_MESSAGE> not actually sent
		// by the user...") is skipped in favor of the actual tagged block.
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
		return strings.TrimPrefix(uri, "file://")
	}
	return uri
}

func agyEffortOfModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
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
	agyBgDescRe = regexp.MustCompile(`(?m)^Task Description:\s*(.+)$`)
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

var (
	agyBgDoneRe   = regexp.MustCompile(`Task (?:id )?"([^"]+)" (?:finished with result:|cancelled|canceled|killed|stopped|failed)`)
	agyBgCancelRe = regexp.MustCompile(`Task (?:id )?"([^"]+)" (?:cancelled|canceled|killed|stopped)`)
	agyExitRe     = regexp.MustCompile(`Command exited with code (-?\d+)`)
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

func agyParseBgDone(raw string) (id, status string, code *int, summary string) {
	m := agyBgDoneRe.FindStringSubmatch(raw)
	if m == nil {
		return "", "", nil, ""
	}
	id = m[1]
	status = "done"
	lower := strings.ToLower(m[0])
	switch {
	case strings.Contains(lower, "cancel"), strings.Contains(lower, "kill"), strings.Contains(lower, "stop"):
		status = "stopped"
	case strings.Contains(lower, "fail"):
		status = "failed"
	}
	if em := agyExitRe.FindStringSubmatch(raw); em != nil {
		if n, err := strconv.Atoi(em[1]); err == nil {
			code = &n
			if n != 0 {
				status = "failed"
			}
		}
	}
	return id, status, code, ""
}

var agyAnswerLineRe = regexp.MustCompile(`(?m)^A(\d+):\s*(.*)$`)

func agyParseAnswers(body string, count int) []string {
	matches := agyAnswerLineRe.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	ans := make([]string, count)
	found := false
	for _, m := range matches {
		idx, err := strconv.Atoi(m[1])
		if err != nil || idx < 1 || idx > count {
			continue
		}
		ans[idx-1] = clip(clean(strings.TrimSpace(m[2])), maxAskText)
		found = true
	}
	if !found {
		return nil
	}
	return ans
}

// AgyPendingApproval holds the single trustworthy pending tool call extracted
// from Antigravity CLI's transcript_full.jsonl for an A+ read-only approval
// card. Complete is true only when exactly one pending tool call remains in the
// latest PLANNER_RESPONSE and its tool name and full command/target payload are
// present and untruncated.
type AgyPendingApproval struct {
	Complete bool
	ToolName string
	Command  string
	CWD      string
}

// ExtractAgyPendingApproval inspects transcript_full.jsonl tail bytes and
// returns the sole pending tool call from the latest turn, if any. It never
// guesses or backfills from other calls when multiple calls are pending, when
// the JSONL is malformed/partial, or when the payload is empty.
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
		case "USER_INPUT", "ERROR_MESSAGE":
			pending = nil
		case "PLANNER_RESPONSE":
			sawPlanner = true
			if len(r.ToolCalls) > 0 {
				pending = append([]agyToolCall(nil), r.ToolCalls...)
			} else {
				pending = nil
			}
		case "GENERIC":
			if len(pending) > 0 {
				pending = pending[1:]
			}
		}
	}
	if len(pending) != 1 {
		return AgyPendingApproval{}
	}
	tc := pending[0]
	var args map[string]any
	if len(tc.Args) == 0 || json.Unmarshal(tc.Args, &args) != nil || args == nil {
		return AgyPendingApproval{}
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	name := agyTools[tc.Name]
	if name == "" {
		name = strings.TrimSpace(tc.Name)
	}
	if name == "" {
		return AgyPendingApproval{}
	}
	cwd := strings.TrimSpace(str("Cwd", "cwd", "WorkingDirectory", "working_directory", "DirectoryPath", "SearchDirectory"))
	var cmd string
	switch name {
	case "Bash":
		cmd = str("CommandLine", "command")
	case "Read", "Write", "Edit", "MultiEdit":
		cmd = str("Path", "TargetFile", "AbsolutePath", "file_path", "path")
	case "LS":
		cmd = str("DirectoryPath", "path")
	case "Grep":
		cmd = str("Query", "pattern", "query")
	case "Glob":
		cmd = str("Pattern", "pattern")
	case "WebSearch":
		cmd = str("query", "Query")
	case "WebFetch":
		cmd = str("Url", "url")
	default:
		cmd = str("CommandLine", "command", "Path", "TargetFile", "file_path", "path", "Url", "url", "Prompt", "prompt")
	}
	if strings.TrimSpace(cmd) == "" {
		return AgyPendingApproval{}
	}
	return AgyPendingApproval{
		Complete: true,
		ToolName: clip(clean(name), 128),
		Command:  clean(cmd),
		CWD:      clip(clean(cwd), 4096),
	}
}
