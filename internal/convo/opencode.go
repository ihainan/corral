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

// OpenCode reads an OpenCode session into entries as Claude does Claude
// Code's log. OpenCode keeps no log: its sessions are rows of a SQLite
// database (~/.local/share/opencode/opencode.db), a "message" row for each
// message (its role, model, tokens, how it ended) and a "part" row for each
// piece of one (text, reasoning, a tool call and its result), rows that are
// written over as they go on (a tool call pending, running, completed). The
// gateway reads the rows changed since its last look and feeds them here,
// one JSON line each (see OpenCodeRow); a row fed again, changed, takes the
// place of what it was.
type OpenCode struct {
	entries []*Entry
	seq     int
	rev     int
	msgs    map[string]*ocMsg
	// orphans: parts of messages not read (yet): a part read before its
	// message, kept until it comes (bounded).
	orphans map[string]map[string]ocPart
	title   string
	cwd     string // workspace working directory from message path metadata
	meta    Meta
	// Session-level overrides from OpenCode 2's session_v2 table (authoritative
	// immediately after model/variant/agent switches, before any new reply).
	sessModel   string
	sessVariant string
	sessAgent   string
	// Configured default model from OpenCode config (fallback before any
	// session_v2.model override or assistant message exists).
	defaultModel string
	// modeAt, effortAt: when the step that said meta's Mode and Effort was made.
	modeAt, effortAt int64
	tasks            []Task
	tasksAt          int64 // (when the task list kept was written)
	// floor: the first message read back to (created, id): one before it,
	// fed as it is written over (an old one's summary, say), is not taken
	// for new; reading back goes on from it. (hasFloor: there is one.)
	floorC   int64
	floorID  string
	hasFloor bool
	working  bool
	known    bool
	trimmed  bool
	Skipped  int
	// What /undo took back (see gone): the message it went back to
	// (revertAt, "" for none) and whether it went back to a part of that
	// message (revertPart). OpenCode hides what came after; when the next
	// message is sent it deletes it (that message too, without a part).
	revertAt   string
	revertPart bool
	// (OpenCode 2's) revertOrder: where the message /undo went back to is
	// in the conversation (2's own order: a message sent while it worked
	// keeps the id it was given then, its place among the others later).
	revertOrder int64
	// (OpenCode 2's) busySaid: its session says whether it is at work
	// (busy), from when it was set going till it came to rest — what its
	// answers' steps say only of each; queue: what was sent while it
	// worked, not taken in yet, as last read.
	busySaid bool
	busy     bool
	schema   string // ("v1", "v20_24", "v25", or "" when unknown)
	queue    []Queued
}

// OpenCodeRow is one line fed: K "m" a message, "p" a part (of message M),
// "s" the session (its title); C and U when it was created and last
// written (unix milliseconds); D the row's own JSON, as it is stored.
type OpenCodeRow struct {
	K     string `json:"k"`
	ID    string `json:"id,omitempty"`
	M     string `json:"m,omitempty"`
	C     int64  `json:"c,omitempty"`
	U     int64  `json:"u,omitempty"`
	D     string `json:"d,omitempty"`
	Title string `json:"title,omitempty"`
	// "s": what /undo went back to (Revert: a message's id; RevertPart: to
	// a part of it), "" for none.
	Revert     string `json:"rv,omitempty"`
	RevertPart bool   `json:"rvp,omitempty"`
	// (OpenCode 2's) "s": RevertOrder, where that message is (its own
	// order: O); Busy, whether it is at work. "m": O, the message's place;
	// NP, how many pieces it holds (its parts, numbered after it: those
	// numbered after these, held before, are no longer of it). "q": Q,
	// what waits to be taken in, all of it.
	RevertOrder  int64      `json:"rvo,omitempty"`
	Busy         *bool      `json:"busy,omitempty"`
	Schema       string     `json:"sc,omitempty"`
	Model        string     `json:"model,omitempty"`
	DefaultModel string     `json:"dm,omitempty"`
	Variant      string     `json:"variant,omitempty"`
	Agent        string     `json:"agent,omitempty"`
	O            int64      `json:"o,omitempty"`
	NP           *int       `json:"np,omitempty"`
	Q            []ocQueued `json:"q,omitempty"`
	// "ids": the messages there are now, of those made before U (the
	// last look's cursor) from the first read (sent when fewer are there
	// than were read: some were deleted).
	IDs []string `json:"ids,omitempty"`
}

type ocQueued struct {
	ID string `json:"id"`
	C  int64  `json:"c"`
	T  string `json:"t"`
}

type ocMsg struct {
	id      string
	created int64
	order   int64 // (OpenCode 2's own: 0 where not said)
	updated int64
	raw     string // (the row as last fed: one written over in the same millisecond is told by it)
	deleted bool   // (no longer in the database: taken back by /undo, then deleted)
	data    ocMessage
	parts   map[string]ocPart
	e       *Entry // (nil until it has something to show)
	aborted *Entry // (RoleNote "[Request interrupted by user]" when Error.Name == MessageAbortedError)
}

type ocPart struct {
	updated int64
	raw     string
	data    ocPartData
}

type ocMessage struct {
	Role       string `json:"role"`
	ModelID    string `json:"modelID"`
	ProviderID string `json:"providerID"`
	// (2.x: the agent it ran as — build, plan, or one of the person's own —
	// and the model's variant, how hard it thinks: high, say. 1.x said the
	// agent as "mode".)
	Agent   string `json:"agent"`
	Mode    string `json:"mode"`
	Variant string `json:"variant"`
	Model   *struct {
		ModelID string `json:"modelID"`
	} `json:"model"`
	Finish string `json:"finish"`
	Path   *struct {
		Cwd  string `json:"cwd"`
		Root string `json:"root"`
	} `json:"path"`
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Tokens *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
		Cache  struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message    string `json:"message"`
			StatusCode int    `json:"statusCode"`
		} `json:"data"`
	} `json:"error"`
}

type ocPartData struct {
	Type      string       `json:"type"`
	Text      string       `json:"text"`
	Synthetic bool         `json:"synthetic"`
	Ignored   bool         `json:"ignored"`
	Mime      string       `json:"mime"`
	Filename  string       `json:"filename"`
	Tool      string       `json:"tool"`
	CallID    string       `json:"callID"`
	State     *ocToolState `json:"state"`
}

type ocToolState struct {
	Status string          `json:"status"`
	Input  json.RawMessage `json:"input"`
	Output string          `json:"output"`
	Error  string          `json:"error"`
	Title  string          `json:"title"`
	Time   *struct {
		Start int64 `json:"start"`
		End   int64 `json:"end"`
	} `json:"time"`
	Metadata *struct {
		Exit     *int   `json:"exit"`
		Diff     string `json:"diff"`
		FileDiff *struct {
			Patch     string `json:"patch"`
			Additions int    `json:"additions"`
			Deletions int    `json:"deletions"`
		} `json:"filediff"`
		Files []struct {
			FilePath     string `json:"filePath"`
			RelativePath string `json:"relativePath"`
			Type         string `json:"type"`
			Diff         string `json:"diff"`
			Before       string `json:"before"`
			After        string `json:"after"`
			Additions    int    `json:"additions"`
			Deletions    int    `json:"deletions"`
		} `json:"files"`
	} `json:"metadata"`
}

// Bounds of what is held of rows not shown, and of what waits.
const (
	maxOcOrphanMsgs  = 64
	maxOcOrphanParts = 256
	maxOcQueue       = 20
)

// ocPiece: where the part id is in message msg, read as OpenCode 2's
// pieces are numbered ("prt_" the message's id's but "msg_", then four
// digits); ok false for any other id (1's own).
func ocPiece(id, msg string) (int, bool) {
	head := "prt_" + strings.TrimPrefix(msg, "msg_")
	if len(id) != len(head)+4 || !strings.HasPrefix(id, head) {
		return 0, false
	}
	n, err := strconv.Atoi(id[len(head):])
	return n, err == nil && n >= 0
}

func NewOpenCode() *OpenCode {
	return &OpenCode{msgs: map[string]*ocMsg{}, orphans: map[string]map[string]ocPart{}}
}

func (c *OpenCode) Rev() int      { return c.rev }
func (c *OpenCode) Title() string { return c.title }
func (c *OpenCode) Meta() Meta {
	m := c.meta
	if c.sessModel != "" {
		m.Model = c.sessModel
	} else if m.Model == "" && c.defaultModel != "" {
		m.Model = c.defaultModel
	}
	if c.sessVariant != "" {
		m.Effort = c.sessVariant
	}
	if c.sessAgent != "" {
		m.Mode = c.sessAgent
	}
	return m
}
func (c *OpenCode) Trimmed() bool      { return c.trimmed }
func (c *OpenCode) Tasks() []Task      { return c.tasks }
func (c *OpenCode) Queued() []Queued   { return c.queue }
func (c *OpenCode) Running() []Running { return nil }
func (c *OpenCode) QueueSince(int64)   {}

// IsV2 reports whether the session was read from OpenCode 2's session_v2 table
// (as opposed to 1.x's session/message/part tables).
func (c *OpenCode) IsV2() bool { return c.busySaid }

// Schema returns the OpenCode database schema version detected for this session:
// "v1" (1.x), "v20_24" (2.0-2.4 without session_part), "v25" (2.5+ with
// session_part), or "" when unknown.
func (c *OpenCode) Schema() string { return c.schema }

// OpenTool returns the tool call OpenCode is held on: the last part of its
// latest answer (entries reverted by /undo aside), where that is a call not
// come back. Nil when anything follows it — words of its after the call mean
// it went on (a call row left "running" a moment after it did, above all) —
// or when the person spoke last or a notice (an interruption) closed it.
func (c *OpenCode) OpenTool() *Tool {
	for i := len(c.entries) - 1; i >= 0; i-- {
		e := c.entries[i]
		if e.Gone || e.Role != RoleAssistant && e.Role != RoleUser && e.Role != RoleNote {
			continue
		}
		if e.Role != RoleAssistant || len(e.Parts) == 0 {
			return nil // (the person's, or a notice: an interrupted turn's above all)
		}
		if p := e.Parts[len(e.Parts)-1]; p.Kind == KindTool && p.Tool != nil && !p.Tool.Done {
			return p.Tool
		}
		return nil
	}
	return nil
}

// Status is "busy" while its last answer goes on, "idle" after it, "" when
// nothing has said.
func (c *OpenCode) Status() string {
	switch {
	case c.busySaid:
		if c.busy {
			return "busy"
		}
		return "idle"
	case !c.known:
		return ""
	case c.working:
		return "busy"
	}
	return "idle"
}

func (c *OpenCode) First() int {
	if len(c.entries) == 0 {
		return 0
	}
	return c.entries[0].Seq
}

func (c *OpenCode) Since(rev int) []Entry { return since(c.entries, rev) }

func (c *OpenCode) LastAssistantReply() (AssistantReply, bool) { return lastAssistantReply(c.entries) }

// SetFloor says the first message read (created, id): what is before it
// is read in as older (Prepend), not fed.
func (c *OpenCode) SetFloor(created int64, id string) {
	if !c.hasFloor || ocBefore(created, id, c.floorC, c.floorID) {
		c.floorC, c.floorID, c.hasFloor = created, id, true
	}
}

// Floor is the first message read: what is before it is read back.
func (c *OpenCode) Floor() (created int64, id string, ok bool) {
	return c.floorC, c.floorID, c.hasFloor
}

func ocBefore(c1 int64, id1 string, c2 int64, id2 string) bool {
	return c1 < c2 || (c1 == c2 && id1 < id2)
}

func (c *OpenCode) Feed(lines []byte) {
	c.rev++
	var rows []OpenCodeRow
	for len(lines) > 0 {
		i := bytes.IndexByte(lines, '\n')
		if i < 0 {
			break
		}
		var r OpenCodeRow
		if json.Unmarshal(lines[:i], &r) == nil {
			rows = append(rows, r)
		} else {
			c.Skipped++
		}
		lines = lines[i+1:]
	}
	c.take(rows)
	c.trim()
}

// take: messages first, oldest first (their entries in that order), then
// their parts.
func (c *OpenCode) take(rows []OpenCodeRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if (a.K == "m") != (b.K == "m") {
			return a.K == "m"
		}
		if a.C != b.C {
			return a.C < b.C
		}
		return a.ID < b.ID
	})
	touched := map[*ocMsg]bool{}
	for _, r := range rows {
		switch r.K {
		case "ids":
			c.present(r.IDs, r.U)
		case "s":
			c.title = ocTitle(r.Title)
			c.revertAt, c.revertPart, c.revertOrder = clip(r.Revert, maxID), r.RevertPart, r.RevertOrder
			if r.Busy != nil {
				c.busySaid, c.busy = true, *r.Busy
			}
			if r.Schema != "" {
				c.schema = r.Schema
			}
			if r.Model != "" {
				c.sessModel = clip(clean(r.Model), maxMeta)
				c.sessVariant = clip(clean(r.Variant), maxMeta)
			}
			if r.DefaultModel != "" {
				c.defaultModel = clip(clean(r.DefaultModel), maxMeta)
			}
			if r.Agent != "" {
				c.sessAgent = clip(clean(r.Agent), maxMeta)
			}
		case "q":
			q := make([]Queued, 0, min(len(r.Q), maxOcQueue))
			for _, x := range r.Q {
				if len(q) == maxOcQueue {
					break
				}
				t, _ := cut(clean(x.T), maxText)
				q = append(q, Queued{Text: t, Time: ocTime(x.C), ID: clip(x.ID, maxID)})
			}
			c.queue = q
		case "m":
			if m := c.message(r); m != nil {
				touched[m] = true
			}
		case "p":
			if m := c.part(r); m != nil {
				touched[m] = true
			}
		}
	}
	for _, m := range c.inOrder(touched) {
		c.show(m)
	}
	c.goneNow(c.entries)
}

// present: of the messages read that were made at or before cursor (unix
// ms), these are the ones in the database still; the rest were deleted
// (what /undo took back, once the next message was sent). One made since
// is not of them: it may be read in the same look.
func (c *OpenCode) present(ids []string, cursor int64) {
	there := make(map[string]bool, len(ids))
	for _, id := range ids {
		there[id] = true
	}
	for id, m := range c.msgs {
		if !there[id] && m.created <= cursor && (!c.hasFloor || !ocBefore(m.created, m.id, c.floorC, c.floorID)) {
			m.deleted = true
		}
	}
}

// KnownBefore counts the messages read that were made at or before cursor
// (unix ms), from the first read on: as many as the database has, unless
// some were deleted since (see present). -1 while /undo's state is on: the
// messages there are named at every look then, so that the state cleared
// (/redo, or the next message sent and what was taken back deleted) is
// told apart in the same look, not one shown again meanwhile.
func (c *OpenCode) KnownBefore(cursor int64) int {
	if c.revertAt != "" {
		return -1
	}
	n := 0
	for _, m := range c.msgs {
		if m.created <= cursor && !m.deleted && (!c.hasFloor || !ocBefore(m.created, m.id, c.floorC, c.floorID)) {
			n++
		}
	}
	return n
}

// gone: what /undo took back: the messages after the one it went back
// to, and that one unless it went back to a part of it (OpenCode's ids are
// in the order they were made); and what was deleted.
func (c *OpenCode) gone(m *ocMsg) bool {
	if m.deleted {
		return true
	}
	if c.revertAt == "" {
		return false
	}
	if c.revertOrder > 0 && m.order > 0 {
		return m.order > c.revertOrder || (m.id == c.revertAt && !c.revertPart)
	}
	return m.id > c.revertAt || (m.id == c.revertAt && !c.revertPart)
}

// goneNow marks these entries gone, or not (a /redo), as it is now.
func (c *OpenCode) goneNow(entries []*Entry) {
	for _, e := range entries {
		if m := c.msgs[e.ID]; m != nil && m.e == e {
			if g := c.gone(m); g != e.Gone {
				e.Gone, e.Rev = g, c.rev
			}
			continue
		}
		if base, ok := strings.CutSuffix(e.ID, "-int"); ok {
			if m := c.msgs[base]; m != nil && m.aborted == e {
				if g := c.gone(m); g != e.Gone {
					e.Gone, e.Rev = g, c.rev
				}
			}
		}
	}
}

func (c *OpenCode) message(r OpenCodeRow) *ocMsg {
	if r.ID == "" {
		return nil
	}
	m := c.msgs[r.ID]
	if m != nil && (r.U < m.updated || (r.U == m.updated && r.D == m.raw)) {
		return nil // (the same row again, or one behind it)
	}
	if m == nil && c.hasFloor && ocBefore(r.C, r.ID, c.floorC, c.floorID) {
		return nil // (before what is read: read back in its turn)
	}
	var d ocMessage
	if json.Unmarshal([]byte(r.D), &d) != nil || (d.Role != "user" && d.Role != "assistant") {
		c.Skipped++
		return nil
	}
	if m == nil {
		m = &ocMsg{id: r.ID, created: r.C, parts: map[string]ocPart{}}
		c.msgs[r.ID] = m
		for id, p := range c.orphans[r.ID] {
			m.parts[id] = p
		}
		delete(c.orphans, r.ID)
	}
	m.updated, m.data, m.raw = r.U, d, r.D
	if d.Path != nil {
		if p := cleanSlashPath(firstNonEmpty(d.Path.Cwd, d.Path.Root)); p != "" {
			c.cwd = p
		}
	}
	if r.O > 0 {
		m.order = r.O
	}
	if r.NP != nil {
		// (What it holds now, as OpenCode 2 writes it over: pieces numbered
		// past its count are no longer of it.)
		for id := range m.parts {
			if n, ok := ocPiece(id, m.id); ok && n >= *r.NP {
				delete(m.parts, id)
			}
		}
	}
	return m
}

func (c *OpenCode) part(r OpenCodeRow) *ocMsg {
	if r.ID == "" || r.M == "" {
		return nil
	}
	var d ocPartData
	if json.Unmarshal([]byte(r.D), &d) != nil {
		c.Skipped++
		return nil
	}
	p := ocPart{updated: r.U, raw: r.D, data: d}
	m := c.msgs[r.M]
	if m == nil {
		// (Its message is not read: before what was read, or its row not
		// come yet. Kept a while, so it is not lost if it comes.)
		o := c.orphans[r.M]
		if o == nil {
			if len(c.orphans) >= maxOcOrphanMsgs {
				return nil
			}
			o = map[string]ocPart{}
			c.orphans[r.M] = o
		}
		if len(o) < maxOcOrphanParts {
			if was, ok := o[r.ID]; !ok || r.U > was.updated || (r.U == was.updated && r.D != was.raw) {
				o[r.ID] = p
			}
		}
		return nil
	}
	if was, ok := m.parts[r.ID]; ok && (r.U < was.updated || (r.U == was.updated && r.D == was.raw)) {
		return nil
	}
	m.parts[r.ID] = p
	return m
}

func (c *OpenCode) inOrder(ms map[*ocMsg]bool) []*ocMsg {
	out := make([]*ocMsg, 0, len(ms))
	for m := range ms {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].created != out[j].created {
			return out[i].created < out[j].created
		}
		return out[i].id < out[j].id
	})
	return out
}

// show makes a message's entry anew from what it holds now: one with
// nothing to show has none (yet).
func (c *OpenCode) show(m *ocMsg) {
	role := RoleAssistant
	if m.data.Role == "user" {
		role = RoleUser
	}
	parts := c.partsOf(m)
	if role == RoleAssistant {
		c.saw(m)
	}
	if len(parts) == 0 {
		// (Shown before, holding nothing now — OpenCode 2's written over
		// with fewer pieces —: what it held is not shown either.)
		if m.e != nil && len(m.e.Parts) > 0 {
			m.e.Rev, m.e.Parts = c.rev, nil
		}
	} else {
		if len(parts) > maxParts {
			parts = parts[:maxParts]
		}
		if m.e == nil {
			c.seq++
			ts := m.created
			if role == RoleAssistant && m.data.Time.Completed > ts {
				ts = m.data.Time.Completed
			}
			m.e = &Entry{Seq: c.seq, ID: clip(m.id, maxID), Role: role, Time: ocTime(ts)}
			c.entries = append(c.entries, m.e)
		} else if role == RoleAssistant && m.data.Time.Completed > m.created {
			m.e.Time = ocTime(m.data.Time.Completed)
		}
		m.e.Rev, m.e.Parts = c.rev, parts
	}
	if role == RoleAssistant && m.data.Error != nil && m.data.Error.Name == "MessageAbortedError" {
		if m.aborted == nil {
			c.seq++
			ts := m.updated
			if ts == 0 {
				ts = m.created
			}
			m.aborted = &Entry{
				Seq:   c.seq,
				Rev:   c.rev,
				ID:    clip(m.id, maxID) + "-int",
				Role:  RoleNote,
				Time:  ocTime(ts),
				Parts: []Part{textPart(KindText, "[Request interrupted by user]")},
				Gone:  c.gone(m),
			}
			c.entries = append(c.entries, m.aborted)
		}
	}
}

// saw takes what an answer says of the session: its model, how full the
// context is, whether it goes on (the latest answer's say).
func (c *OpenCode) saw(m *ocMsg) {
	// (What its status line shows beside the model, "Build · … · high":
	// of the newest step that says it — a step that went wrong may not.)
	if a := firstNonEmpty(m.data.Agent, m.data.Mode); a != "" && m.created >= c.modeAt {
		c.meta.Mode, c.modeAt = clip(clean(a), maxMeta), m.created
	}
	if v := clean(m.data.Variant); v != "" && m.created >= c.effortAt {
		c.meta.Effort, c.effortAt = clip(v, maxMeta), m.created
	}
	latest := true
	for _, o := range c.msgs {
		if o.data.Role == "assistant" && (o.created > m.created || (o.created == m.created && o.id > m.id)) {
			latest = false
			break
		}
	}
	if !latest {
		return
	}
	model := m.data.ModelID
	if model == "" && m.data.Model != nil {
		model = m.data.Model.ModelID
	}
	if model != "" {
		c.meta.Model = clip(model, maxMeta)
	}
	if t := m.data.Tokens; t != nil && t.Input+t.Cache.Read+t.Cache.Write > 0 {
		c.meta.Context = t.Input + t.Cache.Read + t.Cache.Write
	}
	c.known = true
	c.working = m.data.Time.Completed == 0 && m.data.Error == nil
}

func (c *OpenCode) partsOf(m *ocMsg) []Part {
	ids := make([]string, 0, len(m.parts))
	for id := range m.parts {
		ids = append(ids, id)
	}
	sort.Strings(ids) // (OpenCode's ids are in the order they were made)
	var out []Part
	for _, id := range ids {
		p := m.parts[id].data
		switch p.Type {
		case "text":
			if p.Synthetic || p.Ignored || strings.TrimSpace(p.Text) == "" {
				continue
			}
			t, cut := cut(clean(strings.TrimLeft(p.Text, "\n")), maxText)
			out = append(out, Part{Kind: KindText, Text: t, Truncated: cut})
		case "reasoning":
			if strings.TrimSpace(p.Text) == "" {
				continue
			}
			t, cut := cut(clean(strings.TrimSpace(p.Text)), maxText)
			out = append(out, Part{Kind: KindThinking, Text: t, Truncated: cut})
		case "file":
			if strings.HasPrefix(p.Mime, "image/") {
				out = append(out, Part{Kind: KindImage})
			}
		case "tool":
			for _, t := range c.tools(p, m.parts[id].updated) {
				out = append(out, Part{Kind: KindTool, Tool: t})
			}
		}
	}
	if e := m.data.Error; e != nil && e.Name != "MessageAbortedError" {
		text := e.Data.Message
		if text == "" {
			text = e.Name
		}
		t, cut := cut(clean(text), maxTrouble)
		kind := TroubleAPI
		low := strings.ToLower(text)
		switch {
		case e.Data.StatusCode == 429 || strings.Contains(low, "quota reached") || strings.Contains(low, "quota exceeded") || strings.Contains(low, "usage limit") || strings.Contains(low, "rate limit"):
			kind = TroubleLimit
		case strings.Contains(low, "safety filter") || strings.Contains(low, "content policy") || strings.Contains(low, "safeguards"):
			kind = TroubleRefused
		}
		out = append(out, Part{Kind: KindTrouble, Trouble: &Trouble{Kind: kind, Text: t, Status: e.Data.StatusCode, Cut: cut}})
	} else if m.data.Finish == "length" {
		out = append(out, Part{Kind: KindTrouble, Trouble: &Trouble{Kind: TroubleCut}})
	}
	return out
}

// ocTools: OpenCode's tools by the names the view knows them by (Claude
// Code's), their inputs' keys as Claude Code's are.
var ocTools = map[string]string{
	"bash": "Bash", "read": "Read", "edit": "Edit", "multiedit": "MultiEdit", "write": "Write",
	"glob": "Glob", "grep": "Grep", "list": "LS", "webfetch": "WebFetch", "websearch": "WebSearch",
	"codesearch": "WebSearch", "task": "Task", "todowrite": "TodoWrite", "todoread": "TodoRead",
	"skill": "Skill", "question": "AskUserQuestion",
	// (OpenCode 2's names for them)
	"shell": "Bash", "subagent": "Task",
}

var ocKeys = map[string]string{"filePath": "file_path", "oldString": "old_string", "newString": "new_string", "replaceAll": "replace_all"}

func (c *OpenCode) tools(p ocPartData, at int64) []*Tool {
	st := p.State
	if st == nil {
		return nil
	}
	if p.Tool == "apply_patch" || p.Tool == "patch" {
		// (What GPT models edit with: Codex's patch, whose files are told of
		// each as an edit — keep every file in multi-file patches.)
		var in struct {
			Patch     string `json:"patchText"`
			PatchText string `json:"patch"`
		}
		_ = json.Unmarshal(st.Input, &in)
		ts := patchTools(firstNonEmpty(in.Patch, in.PatchText))
		if len(ts) > 0 {
			enrichOpenCodePatchTools(ts, st.Metadata, c.cwd)
			baseID := clip(p.CallID, maxID)
			groupID := baseID
			if groupID == "" && at > 0 {
				groupID = "oc-patch:" + strconv.FormatInt(at, 10)
			}
			for i, t := range ts {
				if baseID != "" {
					if i == 0 {
						t.ID = baseID
					} else {
						t.ID = clip(baseID+"#"+strconv.Itoa(i), maxID)
					}
				}
				if len(ts) > 1 && groupID != "" {
					t.CallGroup = groupID
				}
				c.done(t, st)
			}
			return ts
		}
	}
	if t := c.toolSingle(p, st, at); t != nil {
		return []*Tool{t}
	}
	return nil
}

func (c *OpenCode) toolSingle(p ocPartData, st *ocToolState, at int64) *Tool {
	name := ocTools[p.Tool]
	if name == "" {
		name = clip(p.Tool, 128)
	}
	// Its input, keyed as Claude Code's tools' are, says what it acts on.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(st.Input, &raw)
	in := map[string]json.RawMessage{}
	for k, v := range raw {
		if kk, ok := ocKeys[k]; ok {
			k = kk
		}
		in[k] = v
	}
	// (OpenCode 2's: a file's "path", where 1's was "filePath" — not a
	// search's, whose path is where it looks, as Claude Code's; a
	// subagent's kind, "agent".)
	switch name {
	case "Read", "Edit", "MultiEdit", "Write":
		if v, ok := raw["path"]; ok && in["file_path"] == nil {
			in["file_path"] = v
			delete(in, "path")
		}
	case "Task":
		if v, ok := raw["agent"]; ok && in["subagent_type"] == nil {
			in["subagent_type"] = v
			delete(in, "agent")
		}
	}
	b, _ := json.Marshal(in)
	t := &Tool{ID: clip(p.CallID, maxID), Name: name}
	t.Title, t.Detail, t.Old, t.New, t.detailCut = toolInput(name, b)
	switch name {
	case "Edit", "MultiEdit", "Write":
		t.Add, t.Del = editLines(name, b)
	case "TodoWrite":
		c.todos(b, at)
	case "AskUserQuestion":
		t.Asks = asksOf(b)
	}
	if md := st.Metadata; md != nil && (name == "Edit" || name == "MultiEdit" || name == "Write") {
		diff := md.Diff
		if md.FileDiff != nil && md.FileDiff.Patch != "" {
			diff = md.FileDiff.Patch
		}
		if hunks, add, del, short := unifiedHunks(diff); len(hunks) > 0 {
			t.Patch, t.PatchCut, t.Add, t.Del, t.Old, t.New = hunks, short, add, del, "", ""
		}
	}
	c.done(t, st)
	return t
}

// done: what came back of a call, once it has.
func (c *OpenCode) done(t *Tool, st *ocToolState) {
	if st.Time != nil && st.Time.Start > 0 {
		t.StartedAt = ocTime(st.Time.Start)
	}
	switch st.Status {
	case "running":
		t.Running = true
	case "completed":
		t.Done, t.Running = true, false
		t.setResult(clean(st.Output))
		t.ResultLines = lineCount(st.Output)
		if md := st.Metadata; md != nil && md.Exit != nil && *md.Exit != 0 {
			t.Error = true
		}
	case "error":
		t.Done, t.Running, t.Error = true, false, true
		t.Rejected = isOpenCodeRejectedResult(st.Error)
		t.setResult(clean(st.Error))
		t.ResultLines = lineCount(st.Error)
	}
}

func isOpenCodeRejectedResult(errText string) bool {
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" {
		return false
	}
	return strings.Contains(low, "rejected permission") ||
		strings.Contains(low, "user rejected") ||
		strings.Contains(low, "rejected by user") ||
		strings.Contains(low, "rejected by the user") ||
		strings.Contains(low, "permission denied") ||
		strings.Contains(low, "denied by user") ||
		strings.Contains(low, "denied by the user") ||
		strings.Contains(low, "user declined")
}

// enrichOpenCodePatchTools backfills per-file hunks and line counts (notably
// for `*** Delete File:` declarations whose patch text carries no body lines)
// from OpenCode's apply_patch metadata (`metadata.files`, `metadata.diff`, or
// `metadata.filediff`). Paths are normalized relative to the workspace root
// and matched strictly by exact equality (never loose suffix matching).
func enrichOpenCodePatchTools(ts []*Tool, md *struct {
	Exit     *int   `json:"exit"`
	Diff     string `json:"diff"`
	FileDiff *struct {
		Patch     string `json:"patch"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
	} `json:"filediff"`
	Files []struct {
		FilePath     string `json:"filePath"`
		RelativePath string `json:"relativePath"`
		Type         string `json:"type"`
		Diff         string `json:"diff"`
		Before       string `json:"before"`
		After        string `json:"after"`
		Additions    int    `json:"additions"`
		Deletions    int    `json:"deletions"`
	} `json:"files"`
}, cwd string) {
	if md == nil || len(ts) == 0 {
		return
	}
	root := cleanSlashPath(cwd)
	if root == "" {
		for _, f := range md.Files {
			fp := cleanSlashPath(f.FilePath)
			rp := cleanSlashPath(f.RelativePath)
			if strings.HasPrefix(fp, "/") && rp != "" && !strings.HasPrefix(rp, "/") && strings.HasSuffix(fp, "/"+rp) {
				r := fp[:len(fp)-len(rp)-1]
				if r == "" {
					r = "/"
				}
				root = r
				break
			}
		}
	}
	var perFile map[string]string
	if md.Diff != "" {
		perFile = splitUnifiedDiffByFile(md.Diff)
	}
	if root == "" {
		var toolPaths, metaPaths []string
		for _, t := range ts {
			toolPaths = append(toolPaths, t.Detail)
		}
		for _, f := range md.Files {
			if f.FilePath != "" {
				metaPaths = append(metaPaths, f.FilePath)
			}
		}
		for p := range perFile {
			metaPaths = append(metaPaths, p)
		}
		root = inferCommonRoot(toolPaths, metaPaths)
	}
	canonMatches := func(toolPath, candPath, candRel string) bool {
		tk := canonicalRelPath(toolPath, root)
		if tk == "" {
			return false
		}
		if candRel != "" {
			if canonicalRelPath(candRel, root) == tk {
				return true
			}
			// When relativePath is explicitly provided, do not fall back to a
			// differently-rooted filePath.
			return false
		}
		if candPath != "" {
			return canonicalRelPath(candPath, root) == tk
		}
		return false
	}
	// 1. Per-file metadata.files (OpenCode 2.x apply_patch).
	for _, t := range ts {
		if t.Add > 0 || t.Del > 0 || len(t.Patch) > 0 {
			continue
		}
		for _, f := range md.Files {
			if !canonMatches(t.Detail, f.FilePath, f.RelativePath) {
				continue
			}
			if f.Diff != "" {
				if hunks, add, del, short := unifiedHunks(f.Diff); len(hunks) > 0 || add > 0 || del > 0 {
					t.Patch, t.Add, t.Del, t.PatchCut = hunks, add, del, short
					break
				}
			}
			if f.Type == "delete" && f.Before != "" {
				lines := strings.Split(strings.TrimSuffix(f.Before, "\n"), "\n")
				syn := fmt.Sprintf("@@ -1,%d +0,0 @@\n-%s", len(lines), strings.Join(lines, "\n-"))
				t.Patch, t.Add, t.Del, t.PatchCut = unifiedHunks(syn)
				break
			}
			if f.Additions > 0 || f.Deletions > 0 {
				t.Add, t.Del = f.Additions, f.Deletions
				break
			}
		}
	}
	// 2. Combined unified diff in metadata.diff (split per file header).
	if len(perFile) > 0 {
		for _, t := range ts {
			if t.Add > 0 || t.Del > 0 || len(t.Patch) > 0 {
				continue
			}
			for p, chunk := range perFile {
				if !canonMatches(t.Detail, p, "") {
					continue
				}
				if hunks, add, del, short := unifiedHunks(chunk); len(hunks) > 0 || add > 0 || del > 0 {
					t.Patch, t.Add, t.Del, t.PatchCut = hunks, add, del, short
					break
				}
			}
		}
	}
	// 3. Single-file metadata.filediff fallback.
	if len(ts) == 1 && md.FileDiff != nil && ts[0].Add == 0 && ts[0].Del == 0 && len(ts[0].Patch) == 0 {
		if md.FileDiff.Patch != "" {
			if hunks, add, del, short := unifiedHunks(md.FileDiff.Patch); len(hunks) > 0 || add > 0 || del > 0 {
				ts[0].Patch, ts[0].Add, ts[0].Del, ts[0].PatchCut = hunks, add, del, short
			}
		}
		if ts[0].Add == 0 && ts[0].Del == 0 && (md.FileDiff.Additions > 0 || md.FileDiff.Deletions > 0) {
			ts[0].Add, ts[0].Del = md.FileDiff.Additions, md.FileDiff.Deletions
		}
	}
}

var unifiedHunkRangeRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func splitUnifiedDiffByFile(diff string) map[string]string {
	out := map[string]string{}
	var curPath string
	var cur []string
	oldRem, newRem := 0, 0
	hasHunk, seenPlus := false, false
	flush := func() {
		if curPath != "" && len(cur) > 0 {
			out[curPath] = strings.Join(cur, "\n")
		}
		curPath = ""
		cur = nil
		oldRem, newRem = 0, 0
		hasHunk, seenPlus = false, false
	}
	stripPrefix := func(p string) string {
		p = strings.TrimSpace(p)
		if idx := strings.IndexByte(p, '\t'); idx >= 0 {
			p = strings.TrimSpace(p[:idx])
		}
		if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
			p = p[2:]
		}
		return p
	}
	parseCount := func(s string) int {
		if s == "" {
			return 1
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return 0
		}
		return n
	}
	for _, line := range strings.Split(diff, "\n") {
		if oldRem > 0 || newRem > 0 {
			// Inside a hunk: consume strictly according to @@ line counts so
			// deleted lines starting with "-- " (rendered as "--- ...") are
			// never mistaken for a new file header.
			cur = append(cur, line)
			switch {
			case line == "":
				if oldRem > 0 {
					oldRem--
				}
				if newRem > 0 {
					newRem--
				}
			case line[0] == '-':
				if oldRem > 0 {
					oldRem--
				}
			case line[0] == '+':
				if newRem > 0 {
					newRem--
				}
			case line[0] == ' ':
				if oldRem > 0 {
					oldRem--
				}
				if newRem > 0 {
					newRem--
				}
			case line[0] == '\\':
				// "\ No newline at end of file" does not consume hunk lines.
			}
			continue
		}
		if m := unifiedHunkRangeRe.FindStringSubmatch(line); m != nil {
			oldRem = parseCount(m[2])
			newRem = parseCount(m[4])
			hasHunk = true
			cur = append(cur, line)
			continue
		}
		switch {
		case strings.HasPrefix(line, "Index: "):
			flush()
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "Index: "))
		case strings.HasPrefix(line, "diff --git "):
			flush()
		case strings.HasPrefix(line, "--- "):
			p := stripPrefix(strings.TrimPrefix(line, "--- "))
			if hasHunk || seenPlus {
				flush()
			}
			if p != "" && p != "/dev/null" {
				curPath = p
			}
			cur = append(cur, line)
		case strings.HasPrefix(line, "+++ "):
			p := stripPrefix(strings.TrimPrefix(line, "+++ "))
			seenPlus = true
			if curPath == "" && p != "" && p != "/dev/null" {
				curPath = p
			}
			cur = append(cur, line)
		default:
			if curPath != "" || len(cur) > 0 {
				cur = append(cur, line)
			}
		}
	}
	flush()
	return out
}

// todos: the task list a todowrite set, if it is the latest.
func (c *OpenCode) todos(in []byte, at int64) {
	if at < c.tasksAt {
		return
	}
	var v struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	if json.Unmarshal(in, &v) != nil {
		return
	}
	tasks := []Task{}
	for _, t := range v.Todos {
		if len(tasks) >= maxTasks {
			break
		}
		tasks = append(tasks, Task{Subject: clip(clean(t.Content), maxTitle), Status: clip(t.Status, 32)})
	}
	c.tasks, c.tasksAt = tasks, at
}

var hunkHead = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)`)

// unifiedHunks reads a unified diff (OpenCode's of an edit): its hunks,
// the lines it adds and removes (all of them, where fewer are kept), and
// whether some were left out.
func unifiedHunks(diff string) (hunks []Hunk, add, del int, short bool) {
	size := 0
	var h *Hunk
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "@@") {
			if m := hunkHead.FindStringSubmatch(l); m != nil {
				a, _ := strconv.Atoi(m[1])
				b, _ := strconv.Atoi(m[2])
				hunks = append(hunks, Hunk{OldStart: a, NewStart: b})
				h = &hunks[len(hunks)-1]
			}
			continue
		}
		if h == nil || l == "" || (l[0] != ' ' && l[0] != '-' && l[0] != '+') {
			continue // (the header before the first hunk; "\ No newline at end of file")
		}
		switch l[0] {
		case '+':
			add++
		case '-':
			del++
		}
		l, c := cut(clean(l), maxPatchLine)
		if size+len(l) > maxPatch {
			short = true
			continue
		}
		size += len(l)
		h.Lines = append(h.Lines, l)
		short = short || c
	}
	out := hunks[:0]
	for _, h := range hunks {
		if len(h.Lines) > 0 {
			out = append(out, h)
		}
	}
	return out, add, del, short
}

// Prepend puts o, older messages read on their own, before c's.
func (c *OpenCode) Prepend(other Parser) {
	o, ok := other.(*OpenCode)
	if !ok {
		return
	}
	resort := false
	for id, m := range o.msgs {
		if c.msgs[id] == nil {
			c.msgs[id] = m
			merged := false
			for pid, p := range c.orphans[id] {
				if was, ok := m.parts[pid]; !ok || p.updated > was.updated {
					m.parts[pid], merged = p, true
				}
			}
			delete(c.orphans, id)
			if merged {
				if m.e != nil {
					m.e.Parts = o.partsOf(m) // (as it is now: its Rev is set below)
				} else {
					o.show(m)
					resort = true
				}
			}
		}
	}
	before := func() {} // (o's floor, once it is known what of o is kept)
	if o.hasFloor {
		before = func() { c.SetFloor(o.floorC, o.floorID) }
	}
	if c.title == "" {
		c.title = o.title
	}
	if c.meta.Model == "" {
		c.meta.Model = o.meta.Model
	}
	if c.meta.Mode == "" {
		c.meta.Mode, c.modeAt = o.meta.Mode, o.modeAt
	}
	if c.meta.Effort == "" {
		c.meta.Effort, c.effortAt = o.meta.Effort, o.effortAt
	}
	if c.meta.Context == 0 {
		c.meta.Context = o.meta.Context
	}
	if o.tasksAt > c.tasksAt {
		c.tasks, c.tasksAt = o.tasks, o.tasksAt
	}
	if !c.known {
		c.working, c.known = o.working, o.known
	}
	if resort { // (one shown only now, its text read after it: in its place)
		at := func(e *Entry) *ocMsg { return o.msgs[e.ID] }
		sort.SliceStable(o.entries, func(i, j int) bool {
			a, b := at(o.entries[i]), at(o.entries[j])
			return a != nil && b != nil && ocBefore(a.created, a.id, b.created, b.id)
		})
	}
	var add []*Entry
	for _, e := range o.entries {
		if c.msgs[e.ID] != nil && c.msgs[e.ID].e == e {
			add = append(add, e)
		}
	}
	if room := max(0, maxEntries-len(c.entries)); len(add) > room {
		for _, e := range add[:len(add)-room] {
			delete(c.msgs, e.ID)
		}
		add = add[len(add)-room:]
		c.trimmed = true
		// (What was let go stays below the floor; with none kept, it stays.)
		before = func() {}
		first := c.entries
		if len(add) > 0 {
			first = add
		}
		if len(first) > 0 {
			if m := c.msgs[first[0].ID]; m != nil {
				c.floorC, c.floorID, c.hasFloor = m.created, m.id, true
			}
		}
	}
	before()
	if len(add) == 0 {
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
		if m := c.msgs[e.ID]; m != nil {
			e.Gone = c.gone(m) // (what /undo took back, as c knows it now)
		}
	}
	c.entries = append(append([]*Entry(nil), add...), c.entries...)
}

func (c *OpenCode) trim() {
	if n := len(c.entries) - maxEntries; n > 0 {
		c.trimmed = true
		for _, e := range c.entries[:n] {
			delete(c.msgs, e.ID)
		}
		c.entries = append([]*Entry(nil), c.entries[n:]...)
		// (What was let go is before the floor now: fed again, not new.)
		if m := c.msgs[c.entries[0].ID]; m != nil {
			c.floorC, c.floorID, c.hasFloor = m.created, m.id, true
		}
	}
}

// ocTitle: the session's title, but for the one OpenCode gives a session
// before it has named it ("New session - 2026-10-23T01:46:00.484Z").
func ocTitle(t string) string {
	if strings.HasPrefix(t, "New session - ") || strings.HasPrefix(t, "Child session - ") {
		return ""
	}
	return clip(clean(t), maxTitle)
}

func ocTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}
