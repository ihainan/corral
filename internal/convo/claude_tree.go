package convo

import (
	"encoding/json"
	"strings"
	"time"
)

// What a rewind took back, in Claude Code's log.
//
// Each row of the conversation names the row it follows (uuid,
// parentUuid; logicalParentUuid across a compaction): the log is a tree.
// Most of its forks are of calls made together, the next call and the
// result of the one before both hanging on that one: all of it stands. A
// rewind is the other kind of fork. The person's next message hangs on a
// row from before, with rows already written below that one: those are
// what the conversation went back from, and the agent no longer has them.
// Esc Esc and /rewind do so; so does a message taken back by Esc as soon
// as it was sent. (Of 7814 messages in 252 of this machine's sessions, 138
// hung so; every other one hung on the row written just before it.) What
// Claude Code writes itself (isMeta) is not taken for one: /exit's caveat
// hangs where the message before the last does, and the session, resumed,
// goes on from the last.
//
// What was taken back is known when that next message comes, not before:
// a message taken back as it went, with nothing sent since, still shows.
// An answer the model's safeguards stopped, answered again by another
// model, is withdrawn by name (retractedMessageUuids).

// rowTree holds, of the rows read (up to maxTreeRows of the latest), what
// each hangs on and its place (ord) among them.
type rowTree struct {
	at   map[string]int // uuid → ord
	up   []string       // the row each hangs on, by ord - base ("" for none)
	ids  []string       // each row's uuid, by ord - base
	base int            // the ord of the first kept
	next int            // the ord the next row takes
	cur  int            // the ord of the row being read (-1: none)
	// curRoot: it says it hangs on none (parentUuid null, not absent: a
	// log written without them says nothing of where a row hangs).
	curRoot bool
	lost    bool // rows were dropped as old: one not here may be among them
	// cuts: rewinds to a row in a part of the log before the one read,
	// to be told once that part is put before (see Prepend).
	cuts []treeCut
	// withdrawn: answers withdrawn whose rows were not read: of that part.
	withdrawn map[string]bool
	// again: for a row the conversation went back to, where the last such
	// message was: what hung below it before that was taken back then, so
	// going back to it again (and again) looks only from there on.
	again map[string]int
	// dead: the rows taken back; a row read later hanging on one of them
	// (a result come late, of a call taken back) is taken back with it.
	dead map[string]bool
}

// cut keeps a rewind to a row not read yet. One to a row already kept
// for is that one, from the latest message going back to it: what it
// takes back takes in the earlier ones'.
func (t *rowTree) cut(parent string, at int) {
	for i, k := range t.cuts {
		if k.parent == parent {
			t.cuts[i].at = max(k.at, at)
			return
		}
	}
	if len(t.cuts) < maxTreeCuts {
		t.cuts = append(t.cuts, treeCut{parent, at})
	}
}

type treeCut struct {
	parent string
	at     int // the ord of the message that went back
}

const (
	maxTreeRows  = 60000
	maxTreeCuts  = 64
	maxWithdrawn = 256
)

// add reads in a row: its uuid and what it hangs on. A uuid read again
// keeps its first place.
func (t *rowTree) add(id, parent string) {
	t.cur = -1
	if id == "" {
		return
	}
	if t.at == nil {
		t.at = map[string]int{}
	}
	if o, ok := t.at[id]; ok {
		t.cur = o
		return
	}
	if t.dead[parent] {
		t.dead[id] = true
	}
	t.at[id] = t.next
	t.ids = append(t.ids, id)
	t.up = append(t.up, parent)
	t.cur = t.next
	t.next++
	if len(t.ids) > maxTreeRows {
		t.drop(len(t.ids) - maxTreeRows + maxTreeRows/6) // (a sixth at a time: not at every row)
	}
}

// drop forgets the n oldest rows.
func (t *rowTree) drop(n int) {
	n = min(n, len(t.ids))
	for _, id := range t.ids[:n] {
		delete(t.at, id)
		delete(t.dead, id)
	}
	t.ids = append([]string(nil), t.ids[n:]...)
	t.up = append([]string(nil), t.up[n:]...)
	t.base += n
	t.lost = true
}

// below: the rows read between parent and the row at ord before that hang
// (at any depth) on parent, from ord from on. One pass: a row's parent
// comes before it. parent "": the conversation went back to its start (a
// message hanging on none): every row before.
func (t *rowTree) below(parent string, from, before int) map[string]bool {
	out := map[string]bool{}
	if parent == "" {
		for o := max(from, t.base); o < before && o < t.next; o++ {
			if id := t.ids[o-t.base]; id != "" {
				out[id] = true
			}
		}
		return out
	}
	p, ok := t.at[parent]
	if !ok {
		return nil
	}
	in := map[string]bool{parent: true}
	for o := max(p+1, from); o < before && o < t.next; o++ {
		i := o - t.base
		// (Hanging on a row taken back before: one gone back from already,
		// below it, or of another rewind.)
		if id := t.ids[i]; id != "" && (in[t.up[i]] || t.dead[t.up[i]]) { // (a row read twice keeps its first place: see treeBefore)
			in[id] = true
			out[id] = true
		}
	}
	return out
}

// rewound: the row being read is a message of the person's. Where rows
// were read below the row it hangs on, before it, the
// conversation went back: they are taken back. Where that row is not
// read (in the part before), that is told when the part is put before.
func (c *Claude) rewound() {
	t := &c.tree
	if t.cur < 0 {
		return
	}
	parent := t.up[t.cur-t.base]
	if parent == "" && !t.curRoot {
		return
	}
	if parent == "" {
		// (A message hanging on none: the first of the session, or one sent
		// after going back to its start. Of 252 sessions here, none of the
		// latter; but then all before it is taken back, the part before too.)
		if t.cur > t.base {
			c.takeBack(c.entries, t.below("", t.base, t.cur))
		}
		if !t.lost {
			t.cut("", t.cur)
		}
		return
	}
	p, ok := t.at[parent]
	if !ok {
		if !t.lost {
			t.cut(parent, t.cur)
		}
		return
	}
	if p == t.cur-1 { // (the row just before: as nearly always)
		return
	}
	from, seen := t.again[parent]
	if !seen {
		from = p + 1
	}
	c.takeBack(c.entries, t.below(parent, from, t.cur))
	if t.again == nil {
		t.again = map[string]int{}
	}
	if len(t.again) < maxTreeCuts || seen {
		t.again[parent] = t.cur
	}
}

// withdraw takes back the answers the model's safeguards withdrew, by
// their rows' uuids; those not read are kept to be told in the part before.
func (c *Claude) withdraw(ids []string) {
	want := map[string]bool{}
	for _, id := range ids {
		if id = clip(id, maxID); id != "" {
			want[id] = true
		}
	}
	// (Not taken back as a branch is: the answer given again hangs on the
	// one withdrawn, through Claude Code's row saying so.)
	for _, e := range goneMark(c.entries, want) {
		e.Rev = c.rev
	}
	t := &c.tree
	for id := range want {
		if _, read := t.at[id]; read || t.lost {
			continue
		}
		if t.withdrawn == nil {
			t.withdrawn = map[string]bool{}
		}
		if len(t.withdrawn) < maxWithdrawn {
			t.withdrawn[id] = true
		}
	}
}

// takeBack marks the entries of these rows gone, as of this revision, and
// the rows themselves taken back.
func (c *Claude) takeBack(entries []*Entry, ids map[string]bool) {
	c.tree.kill(ids)
	for _, e := range goneMark(entries, ids) {
		e.Rev = c.rev
	}
}

// kill notes these rows taken back (those read).
func (t *rowTree) kill(ids map[string]bool) {
	for id := range ids {
		if _, read := t.at[id]; read {
			if t.dead == nil {
				t.dead = map[string]bool{}
			}
			t.dead[id] = true
		}
	}
}

// treeBefore puts o's tree before c's (o read the part of the log before
// c's), then tells what c's rewinds and withdrawals into that part took
// back: of o's entries, and of c's own (a rewind's message in c's part to
// a row in o's takes back what hangs below it in both). It marks them
// gone without setting Rev (Prepend sets it, as it does for what it puts
// before) and gives those of c's own that it marked.
func (c *Claude) treeBefore(o *Claude) []*Entry {
	t, u := &c.tree, &o.tree
	shift := t.base - u.next // (o's rows end where c's begin)
	if t.at == nil {
		t.at = map[string]int{}
	}
	ids := make([]string, 0, len(u.ids)+len(t.ids))
	up := make([]string, 0, len(u.ids)+len(t.ids))
	for i, id := range u.ids {
		if _, dup := t.at[id]; dup {
			// (Read again later: its place is that one. A message in c's part
			// hanging on such a row is not told again as a rewind: no log of
			// this machine's writes a uuid twice.)
			id = ""
		} else {
			t.at[id] = u.base + i + shift
		}
		ids = append(ids, id)
		up = append(up, u.up[i])
	}
	t.ids = append(ids, t.ids...)
	t.up = append(up, t.up...)
	t.base = u.base + shift
	t.lost = t.lost || u.lost
	for id := range u.dead {
		if t.dead == nil {
			t.dead = map[string]bool{}
		}
		t.dead[id] = true
	}
	// (A row o took back read again in c's part: its entries there too.)
	mine := goneMark(c.entries, u.dead)
	if len(t.ids) > maxTreeRows {
		// (The oldest go: they are o's, before anything a cut of c's names.)
		n := len(t.ids) - maxTreeRows
		for _, id := range t.ids[:n] {
			if id != "" {
				delete(t.at, id)
			}
		}
		t.ids, t.up = t.ids[n:], t.up[n:]
		t.base += n
		t.lost = true
	}
	var keep []treeCut
	for _, k := range t.cuts {
		if _, ok := t.at[k.parent]; ok || k.parent == "" {
			below := t.below(k.parent, t.base, k.at)
			t.kill(below)
			goneMark(o.entries, below)
			mine = append(mine, goneMark(c.entries, below)...)
			if k.parent == "" && !t.lost { // (back to the start: a part before that is taken back too)
				keep = append(keep, k)
			}
		} else if !t.lost {
			keep = append(keep, k)
		}
	}
	t.cuts = keep
	for _, k := range u.cuts { // (o's own, to a part before it)
		t.cut(k.parent, k.at+shift)
	}
	if len(t.withdrawn) > 0 {
		goneMark(o.entries, t.withdrawn)
		for id := range t.withdrawn {
			if _, read := t.at[id]; read || t.lost {
				delete(t.withdrawn, id)
			}
		}
	}
	for id := range u.withdrawn {
		if t.withdrawn == nil {
			t.withdrawn = map[string]bool{}
		}
		if len(t.withdrawn) < maxWithdrawn {
			t.withdrawn[id] = true
		}
	}
	// Rows hanging on one taken back (by o's part, or by what was told
	// just now): taken back too, in either part. One pass: a row's parent
	// comes before it.
	var late map[string]bool
	for o := t.base; o < t.next && len(t.dead) > 0; o++ {
		i := o - t.base
		if id := t.ids[i]; id != "" && !t.dead[id] && t.dead[t.up[i]] {
			t.dead[id] = true
			if late == nil {
				late = map[string]bool{}
			}
			late[id] = true
		}
	}
	goneMark(o.entries, late)
	return append(mine, goneMark(c.entries, late)...)
}

// goneMark marks the entries of these rows gone (their Rev is the
// caller's to set), and gives those it marked.
func goneMark(entries []*Entry, ids map[string]bool) []*Entry {
	var out []*Entry
	for _, e := range entries {
		if !e.Gone && ids[e.ID] {
			e.Gone = true
			out = append(out, e)
		}
	}
	return out
}

// UserIDs returns the set of all non-empty user entry IDs currently parsed
// (including already-gone entries), used to tell existing log messages from
// new ones written after an in-place rewind.
func (c *Claude) UserIDs() map[string]bool {
	out := make(map[string]bool)
	for _, e := range c.entries {
		if e.Role == RoleUser && e.ID != "" {
			out[e.ID] = true
		}
	}
	return out
}

// SeqOf returns the Seq of the entry with the given ID, if present.
func (c *Claude) SeqOf(id string) (int, bool) {
	if id == "" {
		return 0, false
	}
	for _, e := range c.entries {
		if e.ID == id {
			return e.Seq, true
		}
	}
	return 0, false
}

// RewindSettled reports whether a new user message written after since (and
// not in knownUsers) has appeared in the log with its parentUuid pointing
// before targetID, meaning Claude Code's JSONL log has taken over the rewind.
func (c *Claude) RewindSettled(targetID string, since time.Time, knownUsers map[string]bool) bool {
	t := &c.tree
	tOrd, hasTarget := t.at[targetID]
	for _, e := range c.entries {
		if e.Role != RoleUser || e.ID == "" || knownUsers[e.ID] {
			continue
		}
		if !since.IsZero() {
			ts, err := time.Parse(time.RFC3339Nano, e.Time)
			if err != nil || !ts.After(since) {
				continue
			}
		}
		ord, ok := t.at[e.ID]
		if !ok {
			continue
		}
		if hasTarget && ord <= tOrd {
			continue
		}
		parent := t.up[ord-t.base]
		if parent == "" {
			if hasTarget && t.dead[targetID] {
				return true
			}
			for _, k := range t.cuts {
				if k.parent == "" && k.at >= ord {
					return true
				}
			}
			continue
		}
		if hasTarget {
			if pOrd, pOK := t.at[parent]; pOK {
				if pOrd < tOrd {
					return true
				}
				continue
			}
		}
		for _, k := range t.cuts {
			if k.parent == parent && k.at >= ord {
				return true
			}
		}
	}
	return false
}

// ClaudeRewindMessage holds the texts extracted from a raw Claude Code JSONL
// user row for in-place rewind: DisplayTexts for matching Claude Code's Rewind
// picker and confirmation screen, RefillText for the web composer (without
// [Image #N] tokens when image blocks are present), RawText for verifying
// Claude Code's terminal input refill, and ImageCount for image-only detection.
type ClaudeRewindMessage struct {
	RefillText   string
	DisplayTexts []string
	RawText      string
	ImageCount   int
	Timestamp    time.Time
}

func parseClaudeRowTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// StripClaudeDisplayTags replicates Claude Code's picker/confirm tag stripping:
// paired lowercase tags (<tag ...>...</tag>, non-greedy, plus one optional
// trailing newline) are removed; uppercase tags, unclosed tags, self-closing
// tags (<br/>, <hr />), and generics (Map<string, number>) are preserved.
// If removing tags leaves only whitespace, the original string is returned.
func StripClaudeDisplayTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] != '<' {
			b.WriteByte(s[i])
			i++
			continue
		}
		// Tag name must start with ASCII lowercase a-z.
		if i+1 >= len(s) || s[i+1] < 'a' || s[i+1] > 'z' {
			b.WriteByte('<')
			i++
			continue
		}
		j := i + 2
		for j < len(s) {
			c := s[j]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
				j++
				continue
			}
			break
		}
		tag := s[i+1 : j]
		if j >= len(s) {
			b.WriteByte('<')
			i++
			continue
		}
		// After tag name: must be '>' or ASCII whitespace (attributes).
		c := s[j]
		if c != '>' && c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\v' && c != '\f' {
			b.WriteByte('<')
			i++
			continue
		}
		openEnd := j
		if c != '>' {
			rel := strings.IndexByte(s[j:], '>')
			if rel < 0 {
				b.WriteByte('<')
				i++
				continue
			}
			openEnd = j + rel
		}
		// Self-closing tag (<br/>, <hr />): keep literal.
		if openEnd > i+1 && s[openEnd-1] == '/' {
			b.WriteByte('<')
			i++
			continue
		}
		closeTag := "</" + tag + ">"
		relClose := strings.Index(s[openEnd+1:], closeTag)
		if relClose < 0 {
			b.WriteByte('<')
			i++
			continue
		}
		next := openEnd + 1 + relClose + len(closeTag)
		if next < len(s) {
			if s[next] == '\r' && next+1 < len(s) && s[next+1] == '\n' {
				next += 2
			} else if s[next] == '\n' {
				next++
			}
		}
		i = next
	}
	out := b.String()
	if strings.TrimSpace(out) == "" {
		return s
	}
	return out
}

func isClaudeCommandOrBash(s string) bool {
	m := envelopeTag.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	switch m[1] {
	case "command-message", "command-name", "bash-input":
		return true
	}
	return false
}

func claudeDisplayForString(raw, classified string) (string, bool) {
	if isClaudeCommandOrBash(raw) {
		t := clean(classified)
		return t, strings.TrimSpace(t) != ""
	}
	// String-form messages unwrap <pasted_content> before tag stripping.
	base := clean(unpasted(raw))
	disp := StripClaudeDisplayTags(base)
	if strings.TrimSpace(disp) == "" {
		disp = base
	}
	return disp, strings.TrimSpace(disp) != ""
}

func claudeDisplayForBlocks(blocks []claudeBlock) []string {
	var rawParts []string
	var unwrappedParts []string
	hasPasted := false
	for _, b := range blocks {
		if b.Type != "text" {
			continue
		}
		if n, notice := noticeOf(b.Text); notice && taskEnded(n) != nil {
			continue
		}
		if _, ok := shellOutput(b.Text); ok {
			continue
		}
		if role, text := classifyUserText(b.Text); role == RoleUser {
			if isClaudeCommandOrBash(b.Text) {
				c := clean(text)
				rawParts = append(rawParts, c)
				unwrappedParts = append(unwrappedParts, c)
			} else {
				raw := clean(b.Text)
				rawParts = append(rawParts, raw)
				if strings.Contains(b.Text, "<pasted_content id=") {
					hasPasted = true
				}
				unwrappedParts = append(unwrappedParts, clean(unpasted(b.Text)))
			}
		}
	}
	if len(rawParts) == 0 {
		return nil
	}
	var out []string
	addCand := func(s string) {
		if strings.TrimSpace(s) == "" {
			return
		}
		for _, prev := range out {
			if prev == s {
				return
			}
		}
		out = append(out, s)
	}
	// Array-form messages keep <pasted_content> intact and keep [Image #N],
	// while still stripping paired lowercase tags.
	rawJoined := strings.Join(rawParts, "\n")
	addCand(StripClaudeDisplayTags(rawJoined))
	if hasPasted {
		unwJoined := strings.Join(unwrappedParts, "\n")
		addCand(StripClaudeDisplayTags(unwJoined))
	}
	return out
}

// ClaudeRewindMessageOf extracts display, refill, and raw texts from a raw
// JSONL line of Claude Code's session log matching uuid. Unlike Claude.Feed,
// it does not clip text to maxText (64 KiB), and it supports image-only
// messages (RefillText == "" while DisplayTexts holds "[Image #N]").
func ClaudeRewindMessageOf(line []byte, uuid string) (ClaudeRewindMessage, bool) {
	if uuid == "" {
		return ClaudeRewindMessage{}, false
	}
	var r claudeRow
	if json.Unmarshal(line, &r) != nil || r.IsSidechain || !strings.EqualFold(r.UUID, uuid) {
		return ClaudeRewindMessage{}, false
	}
	if r.Type == "system" && r.Subtype == "local_command" {
		var s string
		if json.Unmarshal(r.Content, &s) == nil {
			if text, ok := slashCommand(s); ok {
				t := clean(text)
				return ClaudeRewindMessage{
					RefillText:   t,
					DisplayTexts: []string{t},
					RawText:      t,
					Timestamp:    parseClaudeRowTime(r.Timestamp),
				}, true
			}
		}
		return ClaudeRewindMessage{}, false
	}
	if r.Type != "user" || r.IsMeta || r.IsCompactSummary || r.PromptSource == "system" || r.Message == nil {
		return ClaudeRewindMessage{}, false
	}
	var s string
	if json.Unmarshal(r.Message.Content, &s) == nil {
		if _, ok := shellOutput(s); ok {
			return ClaudeRewindMessage{}, false
		}
		if n, notice := noticeOf(s); notice && taskEnded(n) != nil {
			return ClaudeRewindMessage{}, false
		}
		role, text := classifyUserText(s)
		if role != RoleUser || word(r.TurnOrigin) == "scheduled" {
			return ClaudeRewindMessage{}, false
		}
		disp, ok := claudeDisplayForString(s, text)
		if !ok {
			return ClaudeRewindMessage{}, false
		}
		raw := clean(s)
		if isClaudeCommandOrBash(s) {
			raw = clean(text)
		}
		return ClaudeRewindMessage{
			RefillText:   clean(text),
			DisplayTexts: []string{disp},
			RawText:      raw,
			Timestamp:    parseClaudeRowTime(r.Timestamp),
		}, true
	}
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return ClaudeRewindMessage{}, false
	}
	results := 0
	images := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		} else if b.Type == "image" {
			images++
		}
	}
	if results == 0 && word(r.TurnOrigin) == "scheduled" {
		return ClaudeRewindMessage{}, false
	}
	var refillParts []string
	var rawParts []string
	for _, b := range blocks {
		if b.Type != "text" {
			continue
		}
		if n, notice := noticeOf(b.Text); notice && taskEnded(n) != nil {
			continue
		}
		if _, ok := shellOutput(b.Text); ok {
			continue
		}
		if role, text := classifyUserText(b.Text); role == RoleUser {
			if isClaudeCommandOrBash(b.Text) {
				rawParts = append(rawParts, clean(text))
			} else {
				rawParts = append(rawParts, clean(b.Text))
			}
			if images > 0 {
				text = noImageTokens(text)
			}
			if text != "" {
				refillParts = append(refillParts, clean(text))
			}
		}
	}
	displays := claudeDisplayForBlocks(blocks)
	if len(displays) == 0 {
		return ClaudeRewindMessage{}, false
	}
	return ClaudeRewindMessage{
		RefillText:   strings.Join(refillParts, "\n"),
		DisplayTexts: displays,
		RawText:      strings.Join(rawParts, "\n"),
		ImageCount:   images,
		Timestamp:    parseClaudeRowTime(r.Timestamp),
	}, true
}

// ClaudeUserTextOf extracts the full, untruncated user text from a raw JSONL
// line of Claude Code's session log matching uuid. Unlike Claude.Feed, it does
// not clip text parts to maxText (64 KiB).
func ClaudeUserTextOf(line []byte, uuid string) (string, bool) {
	msg, ok := ClaudeRewindMessageOf(line, uuid)
	if !ok || strings.TrimSpace(msg.RefillText) == "" {
		return "", false
	}
	return msg.RefillText, true
}
