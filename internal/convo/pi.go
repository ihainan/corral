package convo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Pi reads pi coding agent's append-only session JSONL
// (~/.pi/agent/sessions/--<cwd>--/<timestamp>_<uuid>.jsonl).
//
// Each non-header line is a tree node with (id, parentId). The active
// conversation is the path from the last entry back along parentId; entries on
// abandoned branches are not shown. If an incremental Feed sees a new entry
// whose parentId is not the previous leaf, BranchSwitched() reports true so
// the caller can reload the file from scratch while the in-memory parser also
// rebuilds from retained nodes.
//
// Input comes from the host and is untrusted: every field is optional, lengths
// are bounded, malformed lines are skipped and counted, and nothing is treated
// as HTML.
type Pi struct {
	entries []*Entry
	seq     int
	rev     int
	title   string
	named   bool // true when title came from session_info.name
	meta    Meta
	trimmed bool
	Skipped int

	// Compact tree nodes kept for branch tracing and incremental branch-switch detection.
	nodes     []*piNode
	byID      map[string]int
	nodeBytes int
	evicted   bool // true once any node has been evicted by count or byte cap

	leafID         string // id of the last tree node seen on the active branch
	rootParentID   string // parentId of the earliest node on the active branch (for Prepend)
	branchSwitched bool   // true if an incremental Feed switched branches or hid an emitted entry
	emittedIDs     map[string]bool

	// Active context_edit state on current branch: targetId -> true if replacement == null.
	omitted map[string]bool

	// Pending tool calls awaiting toolResult by toolCallId.
	calls map[string]piCall
	// Leading toolResults read before their toolCall (from tail read), paired in Prepend.
	orphans []piParsedResult

	// Status tracking: "busy", "idle", or "" before any status-bearing row.
	status string
	known  bool
	hasEff bool // true once a thinking_level_change was seen on the active branch
	synthN int  // counter for legacy v1 rows lacking an id
}

type piCall struct {
	e *Entry
	t *Tool
}

// piParsedResult holds bounded, display-ready fields extracted from a toolResult
// message at parse time so raw tool outputs, images, and metadata are never
// retained in memory.
type piParsedResult struct {
	toolCallID   string
	toolName     string
	isError      bool
	images       int
	result       string
	resultTail   string
	resultLines  int
	omitted      int
	truncated    bool
	// Optional bash exit-code variant when toolName was empty on the toolResult
	// row (applied only if the paired toolCall is Bash).
	bashErr      bool
	bashRes      string
	bashResTail  string
	bashResLines int
	bashOmitted  int
	bashTrunc    bool
	// Parsed diff from details.diff (applied only to Edit tools).
	hasDiff  bool
	patch    []Hunk
	patchCut bool
	add      int
	del      int
}

// piNode is a compact, display-bounded tree node retained in memory. Raw JSON
// payloads (base64 images, long texts, system prompts, custom data) are
// discarded during parseLine.
type piNode struct {
	Type     string
	nodeID   string
	parentID string
	ts       string
	size     int // estimated retained bytes for maxPiNodeBytes cap

	model         string
	thinkingLevel string
	name          string
	tokensBefore  int64
	summary       string
	summaryCut    bool

	// context_edit
	targetID   string
	omitTarget bool // true when replacement == null
	hasReplace bool // true when replacement != null and non-empty

	// custom_message (display == true) or message
	display    bool
	role       string
	parts      []Part
	firstText  string // user fallback title (clipped to maxTitle)
	stopReason string
	errText    string
	errCut     bool
	durationMs int64
	usage      *piUsage

	// toolResult
	toolResult *piParsedResult

	// bashExecution
	bashCmd   string
	bashShell *Shell
}

// piRawNode and piRawMessage are transient JSON-decoding structs discarded
// immediately after parseLine builds a compact piNode.
type piRawNode struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	ParentID      *string         `json:"parentId"`
	Timestamp     string          `json:"timestamp"`
	Provider      string          `json:"provider"`
	ModelID       string          `json:"modelId"`
	ThinkingLevel string          `json:"thinkingLevel"`
	Name          string          `json:"name"`
	Summary       string          `json:"summary"`
	TokensBefore  int64           `json:"tokensBefore"`
	FromID        string          `json:"fromId"`
	TargetID      string          `json:"targetId"`
	Replacement   json.RawMessage `json:"replacement"`
	CustomType    string          `json:"customType"`
	Content       json.RawMessage `json:"content"`
	Display       bool            `json:"display"`
	Message       *piRawMessage   `json:"message"`
}

type piRawMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Provider     string          `json:"provider"`
	Model        string          `json:"model"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	DurationMs   int64           `json:"durationMs"`
	Usage        *piUsage        `json:"usage"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	IsError      bool            `json:"isError"`
	Details      map[string]any  `json:"details"`
	// bashExecution fields
	Command   string `json:"command"`
	Output    string `json:"output"`
	ExitCode  *int   `json:"exitCode"`
	Cancelled bool   `json:"cancelled"`
	Truncated bool   `json:"truncated"`
}

type piUsage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheWrite  int64 `json:"cacheWrite"`
	TotalTokens int64 `json:"totalTokens"`
}

type piBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	Redacted  bool           `json:"redacted"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

const (
	maxPiNodes     = 20000
	maxPiNodeBytes = 8 << 20 // 8 MiB retained compact node budget per parser
	maxPiCalls     = 4096
	maxPiOrphans   = 64
)

var (
	piBashExitLineRe = regexp.MustCompile(`^Command exited with code (-?\d+)$`)
	piUnifiedHunkRe  = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	piNumberedDiffRe = regexp.MustCompile(`^([ +-])(\d+)(?:\s|$)(.*)$`)
)

func NewPi() *Pi { return &Pi{} }

func (c *Pi) Rev() int           { return c.rev }
func (c *Pi) Title() string      { return c.title }
func (c *Pi) Trimmed() bool      { return c.trimmed }
func (c *Pi) Tasks() []Task      { return nil }
func (c *Pi) Queued() []Queued   { return nil }
func (c *Pi) Running() []Running { return nil }
func (c *Pi) QueueSince(int64)   {}
func (c *Pi) Since(rev int) []Entry {
	return since(c.entries, rev)
}

func (c *Pi) Meta() Meta {
	m := c.meta
	if c.known && m.Effort == "" {
		m.Effort = "off"
	}
	return m
}

func (c *Pi) First() int {
	if len(c.entries) == 0 {
		return 0
	}
	return c.entries[0].Seq
}

// SetTitle supplies a fallback title from the beginning of a long log when
// reading from the tail. A session_info.name or earlier user title already
// found takes precedence.
func (c *Pi) SetTitle(t string) {
	if !c.named && c.title == "" && t != "" {
		c.title = clip(clean(firstLineOf(t)), maxTitle)
	}
}

// Status returns "busy" when the last status-bearing entry on the active branch
// is user, toolResult, or assistant with stopReason=toolUse; "idle" on stop,
// aborted, error, length, bashExecution, etc.; "" before any entry is read.
func (c *Pi) Status() string {
	if !c.known {
		return ""
	}
	return c.status
}

// BranchSwitched reports whether an incremental Feed encountered an entry whose
// parentId did not match the previous leaf (or a context_edit hiding an emitted
// entry), signaling that the caller should reload the file from the beginning.
func (c *Pi) BranchSwitched() bool { return c.branchSwitched }

// ClearBranchSwitched clears the branch-switched flag (used during multi-chunk
// full reloads).
func (c *Pi) ClearBranchSwitched() { c.branchSwitched = false }

// RetainedBytes reports the estimated retained byte size of stored compact nodes.
func (c *Pi) RetainedBytes() int { return c.nodeBytes }

func (c *Pi) Feed(lines []byte) {
	c.rev++
	wasEmpty := c.leafID == ""
	var batch []*piNode
	prevNodeID := ""
	if len(c.nodes) > 0 {
		prevNodeID = c.nodes[len(c.nodes)-1].nodeID
	}

	for len(lines) > 0 {
		i := bytes.IndexByte(lines, '\n')
		if i < 0 {
			break
		}
		if n := c.parseLine(lines[:i], prevNodeID); n != nil {
			batch = append(batch, n)
			prevNodeID = n.nodeID
		}
		lines = lines[i+1:]
	}
	if len(batch) == 0 {
		return
	}

	targetLeaf := batch[len(batch)-1].nodeID

	if wasEmpty {
		for _, n := range batch {
			c.appendNode(n)
		}
		c.evictNodes(targetLeaf)
		c.rebuildFromNodes()
		c.trim()
		return
	}

	// Incremental append: check whether every new node continues linearly from
	// the previous leaf and does not hide an already-emitted entry.
	prevLeaf := c.leafID
	linear := true
	for _, n := range batch {
		if n.parentID != prevLeaf {
			linear = false
		}
		if n.Type == "context_edit" {
			linear = false
		}
		c.appendNode(n)
		prevLeaf = n.nodeID
	}

	c.evictNodes(targetLeaf)

	if !linear {
		c.branchSwitched = true
		c.rebuildFromNodes()
		c.trim()
		return
	}

	for _, n := range batch {
		c.applyNode(n, nil)
		c.leafID = n.nodeID
	}
	c.trim()
}

func (c *Pi) parseLine(raw []byte, prevNodeID string) *piNode {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var rn piRawNode
	if json.Unmarshal(raw, &rn) != nil || rn.Type == "" {
		c.Skipped++
		return nil
	}
	if rn.Type == "session" {
		// Session header: valid metadata line, not a tree node.
		c.known = true
		if c.status == "" {
			c.status = "idle"
		}
		return nil
	}
	n := &piNode{
		Type: rn.Type,
		ts:   clip(rn.Timestamp, 64),
	}
	id := clip(strings.TrimSpace(rn.ID), maxID)
	if id == "" {
		c.synthN++
		n.nodeID = fmt.Sprintf("v1-%d", c.synthN)
		n.parentID = prevNodeID
	} else {
		n.nodeID = id
		if rn.ParentID != nil {
			n.parentID = clip(strings.TrimSpace(*rn.ParentID), maxID)
		}
	}

	switch rn.Type {
	case "model_change":
		if m := piFormatModel(rn.Provider, rn.ModelID); m != "" {
			n.model = clip(m, maxMeta)
		}
	case "thinking_level_change":
		if lv := strings.TrimSpace(rn.ThinkingLevel); lv != "" {
			n.thinkingLevel = clip(lv, maxMeta)
		}
	case "session_info":
		if t := clip(clean(firstLineOf(strings.TrimSpace(rn.Name))), maxTitle); t != "" {
			n.name = t
		}
	case "compaction":
		n.tokensBefore = max(rn.TokensBefore, 0)
		if txt := strings.TrimSpace(rn.Summary); txt != "" {
			p := textPart(KindText, txt)
			n.summary, n.summaryCut = p.Text, p.Truncated
		}
	case "branch_summary":
		if txt := strings.TrimSpace(rn.Summary); txt != "" {
			p := textPart(KindText, txt)
			n.summary, n.summaryCut = p.Text, p.Truncated
		}
	case "context_edit":
		n.targetID = clip(strings.TrimSpace(rn.TargetID), maxID)
		if isJSONNull(rn.Replacement) {
			n.omitTarget = true
		} else if len(bytes.TrimSpace(rn.Replacement)) > 0 {
			n.hasReplace = true
		}
	case "custom_message":
		n.display = rn.Display
		if rn.Display {
			n.parts = piNoteContentParts(rn.Content)
		}
	case "custom", "label", "usage":
		// Invisible metadata/extension rows: keep only tree linkage.
	case "message":
		if rn.Message != nil {
			piCompactMessage(n, rn.Message)
		}
	}
	n.size = piNodeSize(n)
	return n
}

func piCompactMessage(n *piNode, msg *piRawMessage) {
	n.role = msg.Role
	switch msg.Role {
	case "system":
		// System prompt / tool loadout patches: not displayed; drop payload.
	case "user":
		parts, firstText := piUserContentParts(msg.Content)
		n.parts = parts
		if firstText != "" {
			n.firstText = clip(clean(firstLineOf(firstText)), maxTitle)
		}
	case "assistant":
		if m := piFormatModel(msg.Provider, msg.Model); m != "" {
			n.model = clip(m, maxMeta)
		}
		if msg.Usage != nil {
			u := *msg.Usage
			n.usage = &u
		}
		n.durationMs = max(msg.DurationMs, 0)
		n.stopReason = clip(strings.TrimSpace(msg.StopReason), 32)
		if n.stopReason == "error" || n.stopReason == "length" {
			n.errText, n.errCut = cut(clean(strings.TrimSpace(msg.ErrorMessage)), maxTrouble)
		}
		var blocks []piBlock
		if len(msg.Content) > 0 {
			_ = json.Unmarshal(msg.Content, &blocks)
		}
		var parts []Part
		for _, b := range blocks {
			if len(parts) >= maxParts {
				break
			}
			switch b.Type {
			case "thinking":
				if th := strings.TrimSpace(b.Thinking); th != "" {
					parts = append(parts, textPart(KindThinking, th))
				}
			case "text":
				if tx := strings.TrimSpace(b.Text); tx != "" {
					parts = append(parts, textPart(KindText, tx))
				}
			case "toolCall":
				parts = append(parts, Part{Kind: KindTool, Tool: piTool(b)})
			}
		}
		n.parts = parts
	case "toolResult":
		n.toolResult = piParseToolResult(msg)
	case "bashExecution":
		cmd := strings.TrimSpace(clean(msg.Command))
		if cmd != "" {
			p := textPart(KindText, "! "+cmd)
			n.bashCmd = p.Text
		}
		out := strings.TrimRight(clean(msg.Output), "\n")
		var as Tool
		as.setResult(out)
		sh := &Shell{
			Out:       as.Result,
			OutTail:   as.ResultTail,
			Omitted:   as.Omitted,
			Truncated: as.Truncated || msg.Truncated,
		}
		if msg.ExitCode != nil {
			code := *msg.ExitCode
			sh.ExitCode = &code
		}
		if msg.Cancelled {
			sh.Err = "(command cancelled)"
		}
		n.bashShell = sh
	}
}

func piParseToolResult(msg *piRawMessage) *piParsedResult {
	resText, images := piToolResultContent(msg.Content)
	pr := &piParsedResult{
		toolCallID: clip(msg.ToolCallID, maxID),
		toolName:   clip(msg.ToolName, 128),
		isError:    msg.IsError,
		images:     images,
	}
	if strings.EqualFold(pr.toolName, "bash") {
		if body, code, ok := piParseBashExit(resText); ok {
			if code != 0 {
				pr.isError = true
				if body != "" {
					resText = fmt.Sprintf("Exit code %d\n%s", code, body)
				} else {
					resText = fmt.Sprintf("Exit code %d", code)
				}
			} else {
				resText = body
			}
		}
	} else if pr.toolName == "" {
		// toolName omitted: precompute bounded bash exit variant in case paired call is Bash.
		if body, code, ok := piParseBashExit(resText); ok {
			alt := body
			if code != 0 {
				pr.bashErr = true
				if body != "" {
					alt = fmt.Sprintf("Exit code %d\n%s", code, body)
				} else {
					alt = fmt.Sprintf("Exit code %d", code)
				}
			}
			var bt Tool
			bc := clean(alt)
			bt.setResult(bc)
			pr.bashRes = bt.Result
			pr.bashResTail = bt.ResultTail
			pr.bashResLines = lineCount(bc)
			pr.bashOmitted = bt.Omitted
			pr.bashTrunc = bt.Truncated
		}
	}
	if msg.Details != nil {
		if diffStr, ok := msg.Details["diff"].(string); ok && strings.TrimSpace(diffStr) != "" {
			if hunks, add, del, cutPatch := piParseDiff(diffStr); len(hunks) > 0 {
				pr.hasDiff = true
				pr.patch = hunks
				pr.patchCut = cutPatch
				pr.add = add
				pr.del = del
			}
		}
	}
	var as Tool
	cleaned := clean(resText)
	as.setResult(cleaned)
	pr.result = as.Result
	pr.resultTail = as.ResultTail
	pr.resultLines = lineCount(cleaned)
	pr.omitted = as.Omitted
	pr.truncated = as.Truncated
	return pr
}

func piNodeSize(n *piNode) int {
	sz := 128 + len(n.Type) + len(n.nodeID) + len(n.parentID) + len(n.ts) +
		len(n.model) + len(n.thinkingLevel) + len(n.name) + len(n.summary) +
		len(n.targetID) + len(n.role) + len(n.firstText) + len(n.stopReason) +
		len(n.errText) + len(n.bashCmd)
	for _, p := range n.parts {
		sz += 64 + len(p.Text)
		if p.Tool != nil {
			t := p.Tool
			sz += 128 + len(t.ID) + len(t.Name) + len(t.Title) + len(t.Detail) +
				len(t.Old) + len(t.New) + len(t.Result) + len(t.ResultTail)
			for _, h := range t.Patch {
				sz += 32
				for _, l := range h.Lines {
					sz += len(l) + 16
				}
			}
		}
	}
	if pr := n.toolResult; pr != nil {
		sz += 128 + len(pr.toolCallID) + len(pr.toolName) + len(pr.result) +
			len(pr.resultTail) + len(pr.bashRes) + len(pr.bashResTail)
		for _, h := range pr.patch {
			sz += 32
			for _, l := range h.Lines {
				sz += len(l) + 16
			}
		}
	}
	if sh := n.bashShell; sh != nil {
		sz += 64 + len(sh.Out) + len(sh.OutTail) + len(sh.Err)
	}
	return sz
}

func isPiInvisible(n *piNode) bool {
	switch n.Type {
	case "custom", "label", "usage":
		return true
	case "custom_message":
		return !n.display
	case "message":
		return n.role == "system"
	}
	return false
}

func (c *Pi) appendNode(n *piNode) {
	if c.byID == nil {
		c.byID = map[string]int{}
	}
	c.byID[n.nodeID] = len(c.nodes)
	c.nodes = append(c.nodes, n)
	c.nodeBytes += n.size
}

// evictNodes enforces maxPiNodes and maxPiNodeBytes while preserving the active
// branch from keepLeafID back to root:
//  1. Drop oldest off-branch nodes first.
//  2. If still over budget, drop oldest invisible nodes on the active path and
//     reparent their children so the active ancestor chain stays unbroken.
//  3. If still over budget, drop oldest remaining active-path nodes and mark
//     Trimmed. Exceeding maxPiNodeBytes always marks Trimmed.
func (c *Pi) evictNodes(keepLeafID string) {
	if len(c.nodes) <= maxPiNodes && c.nodeBytes <= maxPiNodeBytes {
		return
	}
	overBytes := c.nodeBytes > maxPiNodeBytes
	if keepLeafID == "" && len(c.nodes) > 0 {
		keepLeafID = c.nodes[len(c.nodes)-1].nodeID
	}
	activePath, _ := c.tracePath(keepLeafID)
	activeSet := make(map[string]bool, len(activePath))
	for _, nd := range activePath {
		activeSet[nd.nodeID] = true
	}

	drop := make([]bool, len(c.nodes))
	remCount := len(c.nodes)
	remBytes := c.nodeBytes
	droppedActive := false

	// Pass 1: drop oldest off-branch nodes.
	for i, nd := range c.nodes {
		if remCount <= maxPiNodes && remBytes <= maxPiNodeBytes {
			break
		}
		if !activeSet[nd.nodeID] {
			drop[i] = true
			remCount--
			remBytes -= nd.size
		}
	}

	// Pass 2: drop oldest invisible nodes on the active path, reparenting children.
	var reparent map[string]string
	if remCount > maxPiNodes || remBytes > maxPiNodeBytes {
		reparent = map[string]string{}
		for i, nd := range c.nodes {
			if remCount <= maxPiNodes && remBytes <= maxPiNodeBytes {
				break
			}
			if !drop[i] && nd.nodeID != keepLeafID && isPiInvisible(nd) {
				drop[i] = true
				reparent[nd.nodeID] = nd.parentID
				remCount--
				remBytes -= nd.size
			}
		}
	}

	// Pass 3: drop oldest remaining active-path nodes if still over budget.
	if remCount > maxPiNodes || remBytes > maxPiNodeBytes {
		for i, nd := range c.nodes {
			if remCount <= maxPiNodes && remBytes <= maxPiNodeBytes {
				break
			}
			if !drop[i] && nd.nodeID != keepLeafID {
				drop[i] = true
				droppedActive = true
				remCount--
				remBytes -= nd.size
			}
		}
	}

	kept := make([]*piNode, 0, remCount)
	for i, nd := range c.nodes {
		if drop[i] {
			continue
		}
		if len(reparent) > 0 {
			steps := 0
			for p, ok := reparent[nd.parentID]; ok && steps <= len(reparent); p, ok = reparent[nd.parentID] {
				nd.parentID = p
				steps++
			}
		}
		kept = append(kept, nd)
	}
	c.nodes = kept
	c.byID = make(map[string]int, len(kept)+1)
	c.nodeBytes = 0
	for i, nd := range kept {
		c.byID[nd.nodeID] = i
		c.nodeBytes += nd.size
	}
	c.evicted = true
	if overBytes || droppedActive {
		c.trimmed = true
	}
}

// tracePath walks back from targetID along parentId in c.nodes/c.byID,
// returning the path in root-to-leaf order and the unresolved parentId of the
// earliest node on that path ("" if root).
func (c *Pi) tracePath(targetID string) (path []*piNode, rootParent string) {
	if len(c.nodes) == 0 {
		return nil, ""
	}
	if targetID == "" {
		targetID = c.nodes[len(c.nodes)-1].nodeID
	}
	idx, ok := c.byID[targetID]
	if !ok {
		return nil, ""
	}
	visited := make(map[string]bool, 64)
	for ok {
		nd := c.nodes[idx]
		if visited[nd.nodeID] {
			break
		}
		visited[nd.nodeID] = true
		path = append(path, nd)
		if nd.parentID == "" {
			rootParent = ""
			break
		}
		nextIdx, found := c.byID[nd.parentID]
		if !found {
			rootParent = nd.parentID
			break
		}
		idx, ok = nextIdx, true
	}
	// Reverse to root-to-leaf order.
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path, rootParent
}

// collectOmitted computes the latest context_edit effect along path: targetId -> true
// when the latest context_edit for targetId has replacement == null.
func collectOmitted(path []*piNode, extra map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, nd := range path {
		if nd.Type != "context_edit" || nd.targetID == "" {
			continue
		}
		if nd.omitTarget {
			out[nd.targetID] = true
		} else if nd.hasReplace {
			delete(out, nd.targetID)
		}
	}
	for k, v := range extra {
		if v {
			out[k] = true
		}
	}
	return out
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func (c *Pi) rebuildFromNodes() {
	c.entries = nil
	c.seq = 0
	c.title = ""
	c.named = false
	c.meta = Meta{}
	c.hasEff = false
	c.calls = nil
	c.orphans = nil
	c.emittedIDs = nil
	c.status = ""
	c.known = false

	if len(c.nodes) == 0 {
		c.leafID = ""
		c.rootParentID = ""
		c.omitted = nil
		return
	}

	leaf := c.nodes[len(c.nodes)-1].nodeID
	path, rootParent := c.tracePath(leaf)
	c.leafID = leaf
	c.rootParentID = rootParent
	if c.evicted && rootParent != "" {
		c.trimmed = true
	}
	c.omitted = collectOmitted(path, nil)
	for _, nd := range path {
		c.applyNode(nd, c.omitted)
	}
}

func (c *Pi) add(e *Entry, nodeID string) {
	c.seq++
	e.Seq, e.Rev = c.seq, c.rev
	c.entries = append(c.entries, e)
	if nodeID != "" {
		if c.emittedIDs == nil {
			c.emittedIDs = map[string]bool{}
		}
		c.emittedIDs[nodeID] = true
	}
}

func (c *Pi) trim() {
	if len(c.entries) <= maxEntries {
		return
	}
	c.entries = c.entries[len(c.entries)-maxEntries:]
	c.trimmed = true
}

func (c *Pi) setStatus(s string) {
	c.status = s
	c.known = true
}

func clonePiParts(src []Part) ([]Part, []*Tool) {
	if len(src) == 0 {
		return nil, nil
	}
	out := make([]Part, len(src))
	var tools []*Tool
	for i, p := range src {
		out[i] = p
		if p.Tool != nil {
			cp := *p.Tool
			if len(p.Tool.Patch) > 0 {
				cp.Patch = append([]Hunk(nil), p.Tool.Patch...)
			}
			out[i].Tool = &cp
			tools = append(tools, &cp)
		}
	}
	return out, tools
}

func (c *Pi) applyNode(n *piNode, omitted map[string]bool) {
	c.known = true
	if omitted[n.nodeID] {
		return
	}
	ts := n.ts
	switch n.Type {
	case "model_change":
		if n.model != "" {
			c.meta.Model = n.model
		}
	case "thinking_level_change":
		if n.thinkingLevel != "" {
			c.meta.Effort = n.thinkingLevel
			c.hasEff = true
		}
	case "session_info":
		if n.name != "" {
			c.title = n.name
			c.named = true
		}
	case "compaction":
		c.setStatus("idle")
		c.add(&Entry{
			ID:    n.nodeID + "-ev",
			Role:  RoleNote,
			Time:  ts,
			Parts: []Part{{Kind: KindEvent, Event: &Event{Kind: EventCompact, Pre: n.tokensBefore}}},
		}, n.nodeID)
		if n.summary != "" {
			c.add(&Entry{
				ID:    n.nodeID,
				Role:  RoleSummary,
				Time:  ts,
				Parts: []Part{{Kind: KindText, Text: n.summary, Truncated: n.summaryCut}},
			}, n.nodeID)
		}
	case "branch_summary":
		c.setStatus("idle")
		if n.summary != "" {
			c.add(&Entry{
				ID:    n.nodeID,
				Role:  RoleSummary,
				Time:  ts,
				Parts: []Part{{Kind: KindText, Text: n.summary, Truncated: n.summaryCut}},
			}, n.nodeID)
		}
	case "custom_message":
		if !n.display || len(n.parts) == 0 {
			return
		}
		parts, _ := clonePiParts(n.parts)
		c.add(&Entry{
			ID:    n.nodeID,
			Role:  RoleNote,
			Time:  ts,
			Parts: parts,
		}, n.nodeID)
	case "custom", "label", "usage", "context_edit":
		// Valid pi entries that are not displayed.
	case "message":
		if n.role == "" {
			return
		}
		c.applyMessage(n, ts)
	default:
		c.Skipped++
	}
}

func (c *Pi) applyMessage(n *piNode, ts string) {
	switch n.role {
	case "system":
		// System prompt / tool loadout patches: not displayed.
	case "user":
		c.setStatus("busy")
		if len(n.parts) == 0 {
			return
		}
		if !c.named && c.title == "" {
			if n.firstText != "" {
				c.title = n.firstText
			} else {
				c.title = "[图片]"
			}
		}
		parts, _ := clonePiParts(n.parts)
		c.add(&Entry{
			ID:    n.nodeID,
			Role:  RoleUser,
			Time:  ts,
			Parts: parts,
		}, n.nodeID)
	case "assistant":
		c.applyAssistant(n, ts)
	case "toolResult":
		c.applyToolResult(n.toolResult)
	case "bashExecution":
		c.applyBashExecution(n, ts)
	default:
		c.Skipped++
	}
}

func (c *Pi) applyAssistant(n *piNode, ts string) {
	if n.model != "" {
		c.meta.Model = n.model
	}
	if n.usage != nil {
		ctx := n.usage.Input + n.usage.CacheRead + n.usage.CacheWrite
		if ctx > 0 {
			c.meta.Context = ctx
		}
		if n.usage.Output > 0 {
			c.meta.Answer = &Answer{Out: n.usage.Output, Ms: n.durationMs}
		}
	}

	switch n.stopReason {
	case "toolUse", "pending":
		c.setStatus("busy")
	default:
		c.setStatus("idle")
	}

	parts, made := clonePiParts(n.parts)
	if len(parts) > 0 {
		e := &Entry{
			ID:    n.nodeID,
			Role:  RoleAssistant,
			Time:  ts,
			Parts: parts,
		}
		c.add(e, n.nodeID)
		for _, t := range made {
			if t.ID == "" {
				continue
			}
			if c.calls == nil {
				c.calls = map[string]piCall{}
			}
			if len(c.calls) >= maxPiCalls {
				for k := range c.calls {
					delete(c.calls, k)
					break
				}
			}
			c.calls[t.ID] = piCall{e: e, t: t}
		}
	}

	// On error or length stopReason, show the trouble note visibly in the thread.
	switch n.stopReason {
	case "error":
		c.add(&Entry{
			ID:    n.nodeID + "-err",
			Role:  RoleNote,
			Time:  ts,
			Parts: []Part{{Kind: KindTrouble, Trouble: &Trouble{Kind: TroubleAPI, Text: n.errText, Cut: n.errCut}}},
		}, n.nodeID)
	case "length":
		c.add(&Entry{
			ID:    n.nodeID + "-err",
			Role:  RoleNote,
			Time:  ts,
			Parts: []Part{{Kind: KindTrouble, Trouble: &Trouble{Kind: TroubleCut, Text: n.errText, Cut: n.errCut}}},
		}, n.nodeID)
	}
}

func (c *Pi) applyToolResult(pr *piParsedResult) {
	c.setStatus("busy")
	if pr == nil {
		return
	}
	id := pr.toolCallID
	call, ok := c.calls[id]
	if !ok {
		if id != "" && len(c.orphans) < maxPiOrphans {
			c.orphans = append(c.orphans, *pr)
		}
		return
	}
	delete(c.calls, id)
	piApplyParsedResult(call.t, pr)
	call.e.Rev = c.rev
}

func (c *Pi) applyBashExecution(n *piNode, ts string) {
	c.setStatus("idle")
	if n.bashCmd != "" {
		c.add(&Entry{
			ID:    n.nodeID + "-cmd",
			Role:  RoleUser,
			Time:  ts,
			Parts: []Part{{Kind: KindText, Text: n.bashCmd}},
		}, n.nodeID)
	}
	var sh *Shell
	if n.bashShell != nil {
		cp := *n.bashShell
		if n.bashShell.ExitCode != nil {
			code := *n.bashShell.ExitCode
			cp.ExitCode = &code
		}
		sh = &cp
	} else {
		sh = &Shell{}
	}
	c.add(&Entry{
		ID:    n.nodeID,
		Role:  RoleNote,
		Time:  ts,
		Parts: []Part{{Kind: KindShell, Shell: sh}},
	}, n.nodeID)
}

func piFormatModel(provider, model string) string {
	p := strings.TrimSpace(provider)
	m := strings.TrimSpace(model)
	switch {
	case p != "" && m != "":
		return p + "/" + m
	case m != "":
		return m
	default:
		return p
	}
}

func piUserContentParts(raw json.RawMessage) (parts []Part, firstText string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, ""
		}
		return []Part{textPart(KindText, s)}, s
	}
	var blocks []piBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil, ""
	}
	for _, b := range blocks {
		if len(parts) >= maxParts {
			break
		}
		switch b.Type {
		case "text":
			if tx := strings.TrimSpace(b.Text); tx != "" {
				if firstText == "" {
					firstText = tx
				}
				parts = append(parts, textPart(KindText, tx))
			}
		case "image":
			parts = append(parts, Part{Kind: KindImage})
		}
	}
	return parts, firstText
}

func piNoteContentParts(raw json.RawMessage) []Part {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		return []Part{textPart(KindText, s)}
	}
	var blocks []piBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var chunks []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if tx := strings.TrimSpace(b.Text); tx != "" {
				chunks = append(chunks, tx)
			}
		case "image":
			chunks = append(chunks, "[图片]")
		}
	}
	if len(chunks) == 0 {
		return nil
	}
	return []Part{textPart(KindText, strings.Join(chunks, "\n"))}
}

func piToolResultContent(raw json.RawMessage) (text string, images int) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", 0
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, 0
	}
	var blocks []piBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", 0
	}
	var out []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				out = append(out, b.Text)
			}
		case "image":
			images++
		}
	}
	return strings.Join(out, "\n"), images
}

var piTools = map[string]string{
	"bash":  "Bash",
	"read":  "Read",
	"edit":  "Edit",
	"write": "Write",
	"grep":  "Grep",
	"find":  "Glob",
	"glob":  "Glob",
	"ls":    "LS",
}

func piTool(b piBlock) *Tool {
	name := piTools[strings.ToLower(b.Name)]
	if name == "" {
		name = clip(b.Name, 128)
	}
	t := &Tool{ID: clip(b.ID, maxID), Name: name}
	a := b.Arguments
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := a[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	d := func(s string) string { s, _ = cut(clean(s), maxDetail); return s }
	switch name {
	case "Bash":
		t.Detail = d(str("command"))
	case "Read":
		t.Detail = d(str("path", "file_path"))
	case "Write":
		t.Detail = d(str("path", "file_path"))
		if s := str("content"); s != "" {
			t.New, t.Add = d(s), lineCount(s)
		}
	case "Edit":
		t.Detail = d(str("path", "file_path"))
		piApplyEditArgs(t, a, d)
	case "Grep", "Glob":
		q := str("pattern")
		if p := str("path"); p != "" {
			q += "  " + p
		}
		t.Detail = d(q)
	case "LS":
		t.Detail = d(str("path"))
	default:
		t.Detail = d(str("command", "path", "file_path", "query", "pattern", "url", "description", "prompt"))
	}
	return t
}

func piApplyEditArgs(t *Tool, a map[string]any, d func(string) string) {
	if a == nil {
		return
	}
	if edits, ok := a["edits"].([]any); ok && len(edits) > 0 {
		if len(edits) == 1 {
			if m, ok := edits[0].(map[string]any); ok {
				o, _ := m["oldText"].(string)
				n, _ := m["newText"].(string)
				t.Old, t.New = d(o), d(n)
				if o == n {
					t.Same = o != ""
				} else {
					t.Add, t.Del = replaced(o, n)
				}
				return
			}
		}
		var totalAdd, totalDel int
		var oldParts, newParts []string
		for _, raw := range edits {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			o, _ := m["oldText"].(string)
			n, _ := m["newText"].(string)
			add, del := replaced(o, n)
			totalAdd += add
			totalDel += del
			if o != "" {
				oldParts = append(oldParts, o)
			}
			if n != "" {
				newParts = append(newParts, n)
			}
		}
		t.Add, t.Del = totalAdd, totalDel
		t.Old = d(strings.Join(oldParts, "\n---\n"))
		t.New = d(strings.Join(newParts, "\n---\n"))
		return
	}
	o, _ := a["oldText"].(string)
	n, _ := a["newText"].(string)
	if o == "" && n == "" {
		o, _ = a["old_string"].(string)
		n, _ = a["new_string"].(string)
	}
	if o != "" || n != "" {
		t.Old, t.New = d(o), d(n)
		if o == n {
			t.Same = o != ""
		} else {
			t.Add, t.Del = replaced(o, n)
		}
	}
}

func piApplyParsedResult(t *Tool, pr *piParsedResult) {
	t.Done = true
	t.Error = pr.isError
	t.Images += pr.images

	if t.Name == "Bash" && pr.toolName == "" && (pr.bashErr || pr.bashRes != "") {
		if pr.bashErr {
			t.Error = true
		}
		t.Result = pr.bashRes
		t.ResultTail = pr.bashResTail
		t.ResultLines = pr.bashResLines
		t.Omitted = pr.bashOmitted
		t.Truncated = pr.bashTrunc
	} else {
		t.Result = pr.result
		t.ResultTail = pr.resultTail
		t.ResultLines = pr.resultLines
		t.Omitted = pr.omitted
		t.Truncated = pr.truncated
	}

	if (t.Name == "Edit" || strings.EqualFold(pr.toolName, "edit")) && pr.hasDiff {
		t.Patch = append([]Hunk(nil), pr.patch...)
		t.PatchCut = pr.patchCut
		t.Add, t.Del = pr.add, pr.del
		t.Old, t.New = "", ""
	}
}

// piParseBashExit recognizes pi's trailing "Command exited with code N" marker
// only when it is the final non-blank line of the entire result. Intermediate
// occurrences inside command output are preserved verbatim.
func piParseBashExit(text string) (body string, code int, ok bool) {
	trimmed := strings.TrimRight(text, " \t\r\n")
	if trimmed == "" {
		return text, 0, false
	}
	lastLine := trimmed
	prefix := ""
	if i := strings.LastIndexByte(trimmed, '\n'); i >= 0 {
		lastLine = trimmed[i+1:]
		prefix = trimmed[:i]
	}
	m := piBashExitLineRe.FindStringSubmatch(lastLine)
	if m == nil {
		return text, 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return text, 0, false
	}
	return strings.TrimRight(prefix, "\r\n"), n, true
}

// piParseDiff parses either unified diff (@@ -a,b +c,d @@) or pi's numbered
// diff output (+12 ..., -12 ..., " 12 ...") into bounded Hunks and line counts.
func piParseDiff(diff string) (hunks []Hunk, add, del int, cutPatch bool) {
	lines := strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n")
	var cur *Hunk
	bytesUsed := 0
	appendLine := func(prefix, body string) {
		if prefix == "+" {
			add++
		} else if prefix == "-" {
			del++
		}
		if cutPatch || cur == nil {
			return
		}
		l := prefix + clean(body)
		if len(l) > maxPatchLine {
			l, _ = cut(l, maxPatchLine)
		}
		if bytesUsed+len(l)+1 > maxPatch {
			cutPatch = true
			return
		}
		bytesUsed += len(l) + 1
		cur.Lines = append(cur.Lines, l)
	}
	flush := func() {
		if cur != nil && len(cur.Lines) > 0 {
			hunks = append(hunks, *cur)
		}
		cur = nil
	}

	hasUnified := false
	for _, raw := range lines {
		if piUnifiedHunkRe.MatchString(raw) {
			hasUnified = true
			break
		}
	}

	if hasUnified {
		for _, raw := range lines {
			if m := piUnifiedHunkRe.FindStringSubmatch(raw); m != nil {
				flush()
				os, _ := strconv.Atoi(m[1])
				ns, _ := strconv.Atoi(m[2])
				cur = &Hunk{OldStart: os, NewStart: ns}
				continue
			}
			if cur == nil || len(raw) == 0 {
				continue
			}
			switch raw[0] {
			case '+', '-', ' ':
				appendLine(raw[:1], raw[1:])
			}
		}
		flush()
		return hunks, add, del, cutPatch
	}

	// Fallback: pi numbered diff lines ("+12 text", "-12 text", " 12 text") or raw +/- lines.
	for _, raw := range lines {
		if raw == "" || strings.HasPrefix(raw, "...") {
			flush()
			continue
		}
		if m := piNumberedDiffRe.FindStringSubmatch(raw); m != nil {
			num, _ := strconv.Atoi(m[2])
			if cur == nil {
				cur = &Hunk{OldStart: num, NewStart: num}
			}
			appendLine(m[1], m[3])
			continue
		}
		if raw[0] == '+' || raw[0] == '-' || raw[0] == ' ' {
			if cur == nil {
				cur = &Hunk{OldStart: 1, NewStart: 1}
			}
			appendLine(raw[:1], raw[1:])
		}
	}
	flush()
	return hunks, add, del, cutPatch
}

// Prepend puts o (an earlier slice of the same session file) before c's
// entries, following c.rootParentID through o's tree so abandoned branches in
// the older slice are excluded and orphan toolResults in c are paired with
// their toolCalls in o.
func (c *Pi) Prepend(other Parser) {
	o, ok := other.(*Pi)
	if !ok || len(o.nodes) == 0 {
		return
	}

	// Pick the target node in o that connects to c's active branch.
	target := c.rootParentID
	if c.leafID == "" {
		target = ""
	} else if target == "" {
		// c's active branch already reached a root (parentId == null).
		return
	} else if _, found := o.byID[target]; !found {
		// The parent is even earlier in the file; nothing from this slice is on the branch.
		return
	}

	olderPath, olderRootParent := o.tracePath(target)
	if len(olderPath) == 0 {
		return
	}
	c.rootParentID = olderRootParent

	// Project only the active-branch segment from o, honoring any context_edit
	// from c that hides entries in o.
	tmp := NewPi()
	tmp.rev = 1
	omitted := collectOmitted(olderPath, c.omitted)
	for _, nd := range olderPath {
		tmp.applyNode(nd, omitted)
	}

	// Pair c's orphan toolResults with calls found in tmp.
	var left []piParsedResult
	for i := range c.orphans {
		orph := &c.orphans[i]
		if call, found := tmp.calls[orph.toolCallID]; found {
			delete(tmp.calls, orph.toolCallID)
			piApplyParsedResult(call.t, orph)
		} else {
			left = append(left, *orph)
		}
	}
	c.orphans = append(append([]piParsedResult(nil), tmp.orphans...), left...)
	if len(c.orphans) > maxPiOrphans {
		c.orphans = c.orphans[:maxPiOrphans]
	}

	// Merge metadata: later values in c take precedence, except fallback user title
	// (earliest user message wins when no session_info.name was seen).
	if !c.named {
		if tmp.named {
			c.title, c.named = tmp.title, true
		} else if tmp.title != "" {
			c.title = tmp.title
		}
	}
	if c.meta.Model == "" && tmp.meta.Model != "" {
		c.meta.Model = tmp.meta.Model
	}
	if !c.hasEff && tmp.hasEff {
		c.meta.Effort = tmp.meta.Effort
		c.hasEff = true
	}
	if c.meta.Context == 0 && tmp.meta.Context > 0 {
		c.meta.Context = tmp.meta.Context
	}
	if c.meta.Answer == nil && tmp.meta.Answer != nil {
		c.meta.Answer = tmp.meta.Answer
	}
	if !c.known && tmp.known {
		c.status, c.known = tmp.status, true
	}

	// Merge omitted targets from o so even earlier Prepends honor them.
	if len(omitted) > 0 {
		if c.omitted == nil {
			c.omitted = map[string]bool{}
		}
		for k, v := range omitted {
			if v {
				c.omitted[k] = true
			}
		}
	}

	if len(tmp.entries) == 0 {
		return
	}
	room := maxEntries - len(c.entries)
	if room <= 0 {
		c.trimmed = true
		return
	}
	take := tmp.entries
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
