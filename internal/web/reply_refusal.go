package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
)

const (
	exitPartialSent = 23

	replyRefusalMaxEntries    = 200
	replyRefusalMaxAge        = 24 * time.Hour
	replyRefusalMaxRegionByte = 4096

	semScreenMaxEntries = 256
	semScreenTTL        = 15 * time.Minute
)

// ReplyRefusalRecord captures structured evidence for a single answer-card
// refusal. Kept strictly in memory (up to 200 records, 24h retention, never
// persisted to disk) and exposed only to administrators.
type ReplyRefusalRecord struct {
	ID            int64                 `json:"id"`
	At            time.Time             `json:"at"`
	HostID        int64                 `json:"host_id"`
	HostName      string                `json:"host_name"`
	Pane          string                `json:"pane"`
	Agent         string                `json:"agent"`
	GateType      string                `json:"gate_type"`
	Stage         string                `json:"stage"`
	KeyIndex      int                   `json:"key_index,omitempty"`
	Reason        string                `json:"reason"`
	ParserVersion int                   `json:"parser_version"`
	KeysSent      int                   `json:"keys_sent"`
	PromptStruct  *convo.PromptSemantic `json:"prompt_struct,omitempty"`
	PromptRegion  string                `json:"prompt_region,omitempty"`
}

type replyRefusalStore struct {
	mu      sync.Mutex
	nextID  int64
	entries []ReplyRefusalRecord
	nowFn   func() time.Time
}

func (st *replyRefusalStore) now() time.Time {
	if st != nil && st.nowFn != nil {
		return st.nowFn()
	}
	return time.Now()
}

func (st *replyRefusalStore) pruneLocked(now time.Time) {
	cutoff := now.Add(-replyRefusalMaxAge)
	keep := 0
	for _, e := range st.entries {
		if !e.At.Before(cutoff) {
			st.entries[keep] = e
			keep++
		}
	}
	for i := keep; i < len(st.entries); i++ {
		st.entries[i] = ReplyRefusalRecord{}
	}
	st.entries = st.entries[:keep]
}

func (st *replyRefusalStore) record(rec ReplyRefusalRecord) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	st.pruneLocked(now)
	st.nextID++
	rec.ID = st.nextID
	if rec.At.IsZero() {
		rec.At = now
	}
	if rec.Stage == "" {
		rec.Stage = "pre_submit"
	}
	if rec.ParserVersion <= 0 {
		rec.ParserVersion = convo.PromptSemanticVersion
	}
	if len(rec.PromptRegion) > replyRefusalMaxRegionByte {
		rec.PromptRegion = rec.PromptRegion[:replyRefusalMaxRegionByte]
	}
	rec.PromptStruct = boundedPromptStruct(rec.PromptStruct)
	st.entries = append(st.entries, rec)
	if len(st.entries) > replyRefusalMaxEntries {
		drop := len(st.entries) - replyRefusalMaxEntries
		copy(st.entries, st.entries[drop:])
		for i := len(st.entries) - drop; i < len(st.entries); i++ {
			st.entries[i] = ReplyRefusalRecord{}
		}
		st.entries = st.entries[:replyRefusalMaxEntries]
	}
}

func (st *replyRefusalStore) list() ([]ReplyRefusalRecord, map[string]int) {
	if st == nil {
		return []ReplyRefusalRecord{}, map[string]int{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked(st.now())
	n := len(st.entries)
	out := make([]ReplyRefusalRecord, n)
	byReason := make(map[string]int)
	for i := 0; i < n; i++ {
		rec := st.entries[n-1-i]
		out[i] = rec
		if rec.Reason != "" {
			byReason[rec.Reason]++
		}
	}
	return out, byReason
}

func gateTypeOf(gate string) string {
	if gate == "" {
		return "none"
	}
	if prefix, _, ok := strings.Cut(gate, ":"); ok && prefix != "" {
		return prefix
	}
	return gate
}

func parsePromptStructFromSummary(summary string) *convo.PromptSemantic {
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	var sem convo.PromptSemantic
	if json.Unmarshal([]byte(summary), &sem) != nil {
		return nil
	}
	return &sem
}

func promptRegionOnlyFromScreen(raw []byte) (string, *convo.PromptSemantic) {
	if len(raw) == 0 {
		return "", nil
	}
	sem, ok := convo.ParseClaudePromptSemantic(string(raw))
	if !ok {
		return "", nil
	}
	region := strings.TrimSpace(sem.RegionText)
	if len(region) > replyRefusalMaxRegionByte {
		region = region[:replyRefusalMaxRegionByte]
	}
	return region, sem
}

func (s *Server) recordReplyRefusal(rec ReplyRefusalRecord) {
	if s == nil {
		return
	}
	if rec.Reason == "" {
		rec.Reason = "refused"
	}
	if rec.GateType == "" {
		rec.GateType = "none"
	}
	if rec.Stage == "" {
		rec.Stage = "pre_submit"
	}
	if rec.ParserVersion <= 0 {
		rec.ParserVersion = convo.PromptSemanticVersion
	}
	s.replyRefusals.record(rec)
	if s.perf != nil {
		s.perf.Count("reply.refused", rec.Reason, rec.HostID)
	}
}

// GET /api/admin/reply-refusals: returns recent in-memory answer-card refusal
// evidence records (max 200, max 24h) and counts by reason (admin only).
func (s *Server) apiAdminReplyRefusals(w http.ResponseWriter, r *http.Request) {
	records, byReason := s.replyRefusals.list()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"records":         records,
		"by_reason":       byReason,
		"retention_hours": int(replyRefusalMaxAge / time.Hour),
		"max_records":     replyRefusalMaxEntries,
	})
}

// semScreenEntry caches the parsed semantic prompt and resolved Claude
// tool_use instance observed when /conversation/screen served a digest.
type semScreenEntry struct {
	sem                *convo.PromptSemantic
	instanceID         string
	instanceStatus     convo.InstanceStatus
	toolName           string
	toolInput          json.RawMessage
	toolCWD            string
	toolVersion        string // Claude Code version on the tool_use row
	contentMismatch    bool
	releasedSubagentID string
	logPath            string
	at                 time.Time
}

type semScreenStore struct {
	mu      sync.Mutex
	entries map[string]semScreenEntry
}

func (st *semScreenStore) remember(digest string, entry semScreenEntry) {
	if st == nil || digest == "" || entry.sem == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()
	if st.entries == nil {
		st.entries = make(map[string]semScreenEntry)
	}
	if len(st.entries) >= semScreenMaxEntries {
		cutoff := now.Add(-semScreenTTL)
		for k, v := range st.entries {
			if v.at.Before(cutoff) {
				delete(st.entries, k)
			}
		}
		if len(st.entries) >= semScreenMaxEntries {
			// Evict oldest entry.
			var oldestK string
			var oldestAt time.Time
			first := true
			for k, v := range st.entries {
				if first || v.at.Before(oldestAt) {
					oldestK, oldestAt, first = k, v.at, false
				}
			}
			if oldestK != "" {
				delete(st.entries, oldestK)
			}
		}
	}
	entry.at = now
	st.entries[digest] = entry
}

func (st *semScreenStore) get(digest string) (semScreenEntry, bool) {
	if st == nil || digest == "" {
		return semScreenEntry{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	e, ok := st.entries[digest]
	if !ok {
		return semScreenEntry{}, false
	}
	if time.Since(e.at) > semScreenTTL {
		delete(st.entries, digest)
		return semScreenEntry{}, false
	}
	return e, true
}

// gatedRefusalMeta carries structured refusal evidence returned by corrald
// pane.send RPCs back through runGated so callers can record exact stage,
// reason, keys sent, and prompt region without changing runGated's existing
// signature for non-reply callers.
type gatedRefusalMeta struct {
	Stage         string
	KeyIndex      int
	Reason        string
	KeysSent      int
	PromptRegion  string
	ParserVersion int
	PromptSummary string
	Retried       bool
}

func refusalMetaFromPaneSend(res *proto.PaneSendResult) *gatedRefusalMeta {
	if res == nil || (res.Stage == "" && res.Reason == "" && res.KeysSent == 0 && res.PromptRegion == "" && res.PromptSummary == "" && !res.Retried) {
		return nil
	}
	return &gatedRefusalMeta{
		Stage:         res.Stage,
		KeyIndex:      res.KeyIndex,
		Reason:        res.Reason,
		KeysSent:      res.KeysSent,
		PromptRegion:  res.PromptRegion,
		ParserVersion: res.ParserVersion,
		PromptSummary: res.PromptSummary,
		Retried:       res.Retried,
	}
}

// replyRefusalMaxField caps each text of a recorded prompt (a long command,
// an option's description), so a record stays near the region's own cap.
const replyRefusalMaxField = 512

// boundedPromptStruct is a copy of p with every text cut to
// replyRefusalMaxField bytes and at most 16 options, tabs and review lines.
func boundedPromptStruct(p *convo.PromptSemantic) *convo.PromptSemantic {
	if p == nil {
		return nil
	}
	cut := func(v string) string {
		if len(v) > replyRefusalMaxField {
			return v[:replyRefusalMaxField]
		}
		return v
	}
	const maxItems = 16
	c := *p
	c.ToolName, c.AgentType, c.Subject, c.Question = cut(c.ToolName), cut(c.AgentType), cut(c.Subject), cut(c.Question)
	c.Tabs = append([]convo.PromptTab(nil), c.Tabs[:min(len(c.Tabs), maxItems)]...)
	for i := range c.Tabs {
		c.Tabs[i].Label = cut(c.Tabs[i].Label)
	}
	c.ReviewSummary = append([]string(nil), c.ReviewSummary[:min(len(c.ReviewSummary), maxItems)]...)
	for i := range c.ReviewSummary {
		c.ReviewSummary[i] = cut(c.ReviewSummary[i])
	}
	c.Options = append([]convo.PromptOption(nil), c.Options[:min(len(c.Options), maxItems)]...)
	for i := range c.Options {
		o := &c.Options[i]
		o.Label, o.Description, o.Scope, o.Target = cut(o.Label), cut(o.Description), cut(o.Scope), cut(o.Target)
	}
	c.CheckedSet = append([]int(nil), c.CheckedSet...)
	return &c
}
