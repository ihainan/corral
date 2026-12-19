package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

const (
	exitPartialSent = 23

	replyRefusalMaxEntries     = 1000
	replyRefusalMaxAge         = 14 * 24 * time.Hour
	replyRefusalMaxRegionByte  = 4096
	replyRefusalMaxScreenBytes = 64 * 1024
	replyRefusalNotifyCooldown = time.Hour

	replyRefusalQueueCap      = 64
	replyRefusalPruneInterval = time.Hour
	replyRefusalShutdownWait  = 3 * time.Second

	replyRefusalScreenSourceCache = "gateway_cache"

	semScreenMaxEntries = 256
	semScreenTTL        = 15 * time.Minute
)

// ReplyRefusalLogExpected captures the log-side or structured-approval
// expectation observed during verification (e.g. a pending Claude Code
// tool_use call or a pending Codex approval item).
type ReplyRefusalLogExpected struct {
	Source     string          `json:"source,omitempty"`
	InstanceID string          `json:"instance_id,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Tool       string          `json:"tool,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Cwd        string          `json:"cwd,omitempty"`
	Version    string          `json:"version,omitempty"`
}

// ReplyRefusalRecord captures structured, secret-redacted evidence for a single
// answer-card refusal. Persisted solely to SQLite (up to 1000 records, 14-day
// retention, cleaned on startup and hourly) and exposed only to administrators.
type ReplyRefusalRecord struct {
	ID            int64                    `json:"id"`
	At            time.Time                `json:"at"`
	UserID        int64                    `json:"user_id,omitempty"`
	HostID        int64                    `json:"host_id"`
	HostName      string                   `json:"host_name"`
	Pane          string                   `json:"pane"`
	Agent         string                   `json:"agent"`
	AgentVersion  string                   `json:"agent_version,omitempty"`
	Cols          int                      `json:"cols,omitempty"`
	Rows          int                      `json:"rows,omitempty"`
	GateType      string                   `json:"gate_type"`
	Stage         string                   `json:"stage"`
	KeyIndex      int                      `json:"key_index,omitempty"`
	Reason        string                   `json:"reason"`
	ErrorCode     string                   `json:"error_code,omitempty"`
	ErrorMessage  string                   `json:"error_message,omitempty"`
	ParserVersion int                      `json:"parser_version"`
	KeysSent      int                      `json:"keys_sent"`
	PromptStruct  *convo.PromptSemantic    `json:"prompt_struct,omitempty"`
	PromptRegion  string                   `json:"prompt_region,omitempty"`
	ScreenText    string                   `json:"screen_text,omitempty"`
	ScreenSource  string                   `json:"screen_source,omitempty"`
	LogExpected   *ReplyRefusalLogExpected `json:"log_expected,omitempty"`
}

// ReplyRefusalTestFixture is the sanitized JSON fixture exported by
// GET /api/admin/reply-refusals/{id}/export. Its top-level tool/input/cols/
// rows/version/cwd/screen/expect fields align with
// internal/convo/testdata/prompt-wrap (*-input.json / wrapMatrixCase) so
// downloaded fixtures can be dropped into internal/convo/testdata/prompt-wrap
// and replayed directly by existing tests.
type ReplyRefusalTestFixture struct {
	Format       string                   `json:"format"`
	Expect       string                   `json:"expect"`
	Reason       string                   `json:"reason"`
	Tool         string                   `json:"tool,omitempty"`
	Input        json.RawMessage          `json:"input,omitempty"`
	Cols         int                      `json:"cols"`
	Rows         int                      `json:"rows"`
	Version      string                   `json:"version,omitempty"`
	Cwd          string                   `json:"cwd,omitempty"`
	Agent        string                   `json:"agent,omitempty"`
	Screen       string                   `json:"screen"`
	ScreenSource string                   `json:"screen_source,omitempty"`
	ScreenNote   string                   `json:"screen_note,omitempty"`
	LogExpected  *ReplyRefusalLogExpected `json:"log_expected,omitempty"`
	PromptStruct *convo.PromptSemantic    `json:"prompt_struct,omitempty"`
}

// replyRefusalStore manages the single bounded background worker that writes
// refusal diagnostics to SQLite and runs periodic retention cleanup.
type replyRefusalStore struct {
	mu            sync.Mutex
	started       bool
	closing       bool
	queue         chan ReplyRefusalRecord
	stopPrune     chan struct{}
	done          chan struct{}
	drainCancel   context.CancelFunc
	dropped       atomic.Int64
	queueCap      int                                  // <=0 defaults to replyRefusalQueueCap
	pruneInterval time.Duration                        // <=0 defaults to replyRefusalPruneInterval
	shutdownWait  time.Duration                        // <=0 defaults to replyRefusalShutdownWait
	nowFn         func() time.Time                     // test hook; nil uses time.Now
	notifyHook    func(userID int64, note notify.Note) // test hook; nil in production
	beforeInsert  func()                               // test hook; nil in production
	afterRedact   func()                               // test hook; nil in production
}

func (st *replyRefusalStore) now() time.Time {
	if st != nil && st.nowFn != nil {
		return st.nowFn()
	}
	return time.Now()
}

func (st *replyRefusalStore) cap() int {
	if st != nil && st.queueCap > 0 {
		return st.queueCap
	}
	return replyRefusalQueueCap
}

func (st *replyRefusalStore) pruneEvery() time.Duration {
	if st != nil && st.pruneInterval > 0 {
		return st.pruneInterval
	}
	return replyRefusalPruneInterval
}

func (st *replyRefusalStore) shutdownTimeout() time.Duration {
	if st != nil && st.shutdownWait > 0 {
		return st.shutdownWait
	}
	return replyRefusalShutdownWait
}

func (st *replyRefusalStore) droppedCount() int64 {
	if st == nil {
		return 0
	}
	return st.dropped.Load()
}

func (s *Server) startReplyRefusalWorker() {
	if s == nil || s.store == nil {
		return
	}
	s.replyRefusals.mu.Lock()
	defer s.replyRefusals.mu.Unlock()
	s.startReplyRefusalWorkerLocked()
}

func (s *Server) startReplyRefusalWorkerLocked() {
	if s.replyRefusals.started || s.replyRefusals.closing {
		return
	}
	drainCtx, drainCancel := context.WithCancel(context.Background())
	queue := make(chan ReplyRefusalRecord, s.replyRefusals.cap())
	stopPrune := make(chan struct{})
	done := make(chan struct{})
	interval := s.replyRefusals.pruneEvery()

	s.replyRefusals.queue = queue
	s.replyRefusals.stopPrune = stopPrune
	s.replyRefusals.done = done
	s.replyRefusals.drainCancel = drainCancel
	s.replyRefusals.started = true

	go s.runReplyRefusalWorker(drainCtx, queue, stopPrune, done, interval)
}

func (s *Server) runReplyRefusalWorker(
	drainCtx context.Context,
	queue <-chan ReplyRefusalRecord,
	stopPrune <-chan struct{},
	done chan<- struct{},
	pruneInterval time.Duration,
) {
	defer close(done)
	// Enforce retention once at startup regardless of incoming refusal traffic.
	s.pruneReplyRefusalsOnce(drainCtx)
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		select {
		case rec, ok := <-queue:
			if !ok {
				return
			}
			s.persistAndNotifyReplyRefusal(drainCtx, rec)
		case <-ticker.C:
			s.pruneReplyRefusalsOnce(drainCtx)
		case <-stopPrune:
			for rec := range queue {
				if drainCtx.Err() != nil {
					return
				}
				s.persistAndNotifyReplyRefusal(drainCtx, rec)
			}
			return
		}
	}
}

func (s *Server) pruneReplyRefusalsOnce(parent context.Context) {
	if s == nil || s.store == nil || parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if _, err := s.store.PruneReplyRefusals(ctx, s.replyRefusals.now(), replyRefusalMaxAge, replyRefusalMaxEntries); err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("prune reply refusals failed", "err", err)
		}
	}
	if _, err := s.store.PruneApprovalReceipts(ctx, s.replyRefusals.now(), approvalReceiptMaxAge); err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("prune approval receipts failed", "err", err)
		}
	}
	if err := s.store.PruneDevinApprovals(ctx, s.replyRefusals.now(), approvalReceiptMaxAge); err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("prune devin approval lifecycle failed", "err", err)
		}
	}
}

// shutdown stops accepting new refusal records, signals the single worker to
// drain queued items, and waits up to shutdownTimeout before cancelling any
// remaining drain work.
func (st *replyRefusalStore) shutdown() {
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.closing {
		done := st.done
		wait := st.shutdownTimeout()
		cancel := st.drainCancel
		st.mu.Unlock()
		st.waitDone(done, wait, cancel)
		return
	}
	st.closing = true
	if !st.started {
		st.mu.Unlock()
		return
	}
	close(st.stopPrune)
	close(st.queue)
	done := st.done
	wait := st.shutdownTimeout()
	cancel := st.drainCancel
	st.mu.Unlock()
	st.waitDone(done, wait, cancel)
}

// waitWorkerDone waits up to wait for done to close, reserving up to 500ms (or
// 25% of shorter test budgets) after calling cancel so the worker can finish
// exiting and emit any shutdown warnings before the caller returns. Returns
// true if the worker exited cleanly before the final deadline.
func waitWorkerDone(done <-chan struct{}, wait time.Duration, cancel context.CancelFunc) bool {
	if done == nil {
		return true
	}
	grace := min(500*time.Millisecond, wait/4)
	drainWait := wait - grace
	if drainWait < 0 {
		drainWait = 0
	}
	timer := time.NewTimer(drainWait)
	defer timer.Stop()
	select {
	case <-done:
		if cancel != nil {
			cancel()
		}
		return true
	case <-timer.C:
		if cancel != nil {
			cancel()
		}
	}
	if grace <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	graceTimer := time.NewTimer(grace)
	defer graceTimer.Stop()
	select {
	case <-done:
		return true
	case <-graceTimer.C:
		return false
	}
}

func (st *replyRefusalStore) waitDone(done <-chan struct{}, wait time.Duration, cancel context.CancelFunc) {
	_ = waitWorkerDone(done, wait, cancel)
}

func refusalHostKey(hostID int64, hostName string) string {
	if hostID > 0 {
		return strconv.FormatInt(hostID, 10)
	}
	return strings.TrimSpace(hostName)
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
	// Do not truncate before redaction; normalizeAndRedactRefusal redacts first
	// and then caps PromptRegion to replyRefusalMaxRegionByte.
	return strings.TrimSpace(sem.RegionText), sem
}

func logExpectedFromClaudeCheck(c convo.ClaudeInstanceCheck) *ReplyRefusalLogExpected {
	id := strings.TrimSpace(c.CurrentID)
	if id == "" {
		id = strings.TrimSpace(c.WantID)
	}
	if c.ToolName == "" && len(c.ToolInput) == 0 && id == "" {
		return nil
	}
	return &ReplyRefusalLogExpected{
		Source:     "claude_log",
		InstanceID: id,
		Kind:       "tool_use",
		Tool:       strings.TrimSpace(c.ToolName),
		Input:      append(json.RawMessage(nil), c.ToolInput...),
		Cwd:        strings.TrimSpace(c.CWD),
		Version:    strings.TrimSpace(c.Version),
	}
}

func logExpectedFromClaudeMatch(m convo.ClaudeInstanceMatch) *ReplyRefusalLogExpected {
	if m.ToolName == "" && len(m.ToolInput) == 0 && m.ID == "" {
		return nil
	}
	return &ReplyRefusalLogExpected{
		Source:     "claude_log",
		InstanceID: strings.TrimSpace(m.ID),
		Kind:       "tool_use",
		Tool:       strings.TrimSpace(m.ToolName),
		Input:      append(json.RawMessage(nil), m.ToolInput...),
		Cwd:        strings.TrimSpace(m.CWD),
		Version:    strings.TrimSpace(m.Version),
	}
}

func logExpectedFromSemEntry(e semScreenEntry) *ReplyRefusalLogExpected {
	if e.toolName == "" && len(e.toolInput) == 0 && e.instanceID == "" {
		return nil
	}
	return &ReplyRefusalLogExpected{
		Source:     "claude_log",
		InstanceID: strings.TrimSpace(e.instanceID),
		Kind:       "tool_use",
		Tool:       strings.TrimSpace(e.toolName),
		Input:      append(json.RawMessage(nil), e.toolInput...),
		Cwd:        strings.TrimSpace(e.toolCWD),
		Version:    strings.TrimSpace(e.toolVersion),
	}
}

func logExpectedFromPaneSend(p *proto.PaneSendLogExpected) *ReplyRefusalLogExpected {
	if p == nil || (p.Tool == "" && len(p.Input) == 0 && p.InstanceID == "") {
		return nil
	}
	return &ReplyRefusalLogExpected{
		Source:     "claude_log",
		InstanceID: strings.TrimSpace(p.InstanceID),
		Kind:       "tool_use",
		Tool:       strings.TrimSpace(p.Tool),
		Input:      append(json.RawMessage(nil), p.Input...),
		Cwd:        strings.TrimSpace(p.Cwd),
		Version:    strings.TrimSpace(p.Version),
	}
}

func redactLogExpected(exp *ReplyRefusalLogExpected, r *refusalRedactor) *ReplyRefusalLogExpected {
	if exp == nil {
		return nil
	}
	cp := *exp
	cp.Source = truncateUTF8Bytes(strings.TrimSpace(cp.Source), 64)
	cp.InstanceID = truncateUTF8Bytes(strings.TrimSpace(cp.InstanceID), 128)
	cp.Kind = truncateUTF8Bytes(strings.TrimSpace(cp.Kind), 64)
	cp.Tool = truncateUTF8Bytes(strings.TrimSpace(cp.Tool), 128)
	cp.Cwd = truncateUTF8Bytes(r.redactText(strings.TrimSpace(cp.Cwd)), 512)
	cp.Version = truncateUTF8Bytes(strings.TrimSpace(cp.Version), 64)
	if len(cp.Input) > 0 {
		redacted := r.redactJSON(cp.Input)
		if len(redacted) > replyRefusalMaxScreenBytes {
			// Fall back to truncated redacted string wrapped as JSON so JSON stays valid.
			b, _ := json.Marshal(truncateUTF8Bytes(string(redacted), replyRefusalMaxScreenBytes))
			redacted = b
		}
		cp.Input = redacted
	}
	return &cp
}

func cloneReplyRefusalRecord(rec ReplyRefusalRecord) ReplyRefusalRecord {
	if rec.PromptStruct != nil {
		p := *rec.PromptStruct
		p.Tabs = append([]convo.PromptTab(nil), p.Tabs...)
		p.ReviewSummary = append([]string(nil), p.ReviewSummary...)
		if len(p.Options) > 0 {
			opts := make([]convo.PromptOption, len(p.Options))
			for i, o := range p.Options {
				o.Rows = nil
				o.RowIndents = nil
				opts[i] = o
			}
			p.Options = opts
		} else {
			p.Options = nil
		}
		p.CheckedSet = append([]int(nil), p.CheckedSet...)
		// Drop non-serialized backing slices so the queued copy never shares
		// mutable slices with request/cache state.
		p.RegionText = ""
		p.SubjectBody = ""
		p.RawSubjectLines = nil
		p.RawSubjectBody = ""
		p.RawQuestion = ""
		p.QuestionLines = nil
		p.QuestionScreenRows = nil
		p.RawReviewSummary = nil
		p.ReviewEntries = nil
		p.BoxLines = nil
		p.SubjectScreenLines = nil
		p.SubjectRuleRows = nil
		rec.PromptStruct = &p
	}
	if rec.LogExpected != nil {
		exp := *rec.LogExpected
		if len(exp.Input) > 0 {
			exp.Input = append(json.RawMessage(nil), exp.Input...)
		} else {
			exp.Input = nil
		}
		rec.LogExpected = &exp
	}
	return rec
}

func normalizeAndRedactRefusal(rec ReplyRefusalRecord, now time.Time) ReplyRefusalRecord {
	if rec.At.IsZero() {
		rec.At = now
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
	if rec.ScreenText != "" && (rec.PromptStruct == nil || rec.PromptRegion == "") {
		region, pstruct := promptRegionOnlyFromScreen([]byte(rec.ScreenText))
		if rec.PromptStruct == nil && pstruct != nil {
			rec.PromptStruct = pstruct
		}
		if rec.PromptRegion == "" && region != "" {
			rec.PromptRegion = region
		}
	}
	if rec.PromptStruct != nil && rec.PromptStruct.ScreenCols > 0 {
		rec.Cols = rec.PromptStruct.ScreenCols
	}
	if rec.AgentVersion == "" && rec.LogExpected != nil && rec.LogExpected.Version != "" {
		rec.AgentVersion = rec.LogExpected.Version
	}
	if rec.Agent == "" {
		switch rec.GateType {
		case "sem", "reply", "replycd":
			if rec.PromptStruct != nil {
				rec.Agent = "claude"
			}
		case "creply", "preply":
			rec.Agent = "codex"
		case "areply":
			rec.Agent = "agy"
		case "dreply":
			rec.Agent = "devin"
		}
	}
	r := newRefusalRedactor()
	if rec.ScreenText != "" {
		rec.ScreenText = truncateUTF8Bytes(r.redactTextWithCols(rec.ScreenText, rec.Cols), replyRefusalMaxScreenBytes)
	}
	if rec.PromptRegion != "" {
		rec.PromptRegion = truncateUTF8Bytes(r.redactTextWithCols(rec.PromptRegion, rec.Cols), replyRefusalMaxRegionByte)
	}
	rec.PromptStruct = boundedPromptStruct(rec.PromptStruct, r)
	rec.LogExpected = redactLogExpected(rec.LogExpected, r)
	if rec.ErrorMessage != "" {
		rec.ErrorMessage = truncateUTF8Bytes(r.redactText(rec.ErrorMessage), 1024)
	}
	rec.ErrorCode = truncateUTF8Bytes(strings.TrimSpace(rec.ErrorCode), 128)
	rec.Agent = truncateUTF8Bytes(strings.TrimSpace(rec.Agent), 64)
	rec.AgentVersion = truncateUTF8Bytes(strings.TrimSpace(rec.AgentVersion), 64)
	rec.HostName = truncateUTF8Bytes(r.redactText(strings.TrimSpace(rec.HostName)), 255)
	rec.Pane = truncateUTF8Bytes(strings.TrimSpace(rec.Pane), 128)
	rec.ScreenSource = truncateUTF8Bytes(strings.TrimSpace(rec.ScreenSource), 32)
	return rec
}

func refusalRecordToRow(rec ReplyRefusalRecord) store.ReplyRefusalRow {
	var psJSON, logJSON string
	if rec.PromptStruct != nil {
		if b, err := json.Marshal(rec.PromptStruct); err == nil {
			psJSON = string(b)
		}
	}
	if rec.LogExpected != nil {
		if b, err := json.Marshal(rec.LogExpected); err == nil {
			logJSON = string(b)
		}
	}
	return store.ReplyRefusalRow{
		CreatedAtMs:   rec.At.UnixMilli(),
		UserID:        rec.UserID,
		HostID:        rec.HostID,
		HostName:      rec.HostName,
		Pane:          rec.Pane,
		Agent:         rec.Agent,
		AgentVersion:  rec.AgentVersion,
		Cols:          rec.Cols,
		Rows:          rec.Rows,
		GateType:      rec.GateType,
		Stage:         rec.Stage,
		KeyIndex:      rec.KeyIndex,
		Reason:        rec.Reason,
		ErrorCode:     rec.ErrorCode,
		ErrorMessage:  rec.ErrorMessage,
		ParserVersion: rec.ParserVersion,
		KeysSent:      rec.KeysSent,
		PromptStruct:  psJSON,
		PromptRegion:  rec.PromptRegion,
		ScreenText:    rec.ScreenText,
		ScreenSource:  rec.ScreenSource,
		LogExpected:   logJSON,
	}
}

func refusalRecordFromRow(row store.ReplyRefusalRow) ReplyRefusalRecord {
	rec := ReplyRefusalRecord{
		ID:            row.ID,
		At:            time.UnixMilli(row.CreatedAtMs).UTC(),
		UserID:        row.UserID,
		HostID:        row.HostID,
		HostName:      row.HostName,
		Pane:          row.Pane,
		Agent:         row.Agent,
		AgentVersion:  row.AgentVersion,
		Cols:          row.Cols,
		Rows:          row.Rows,
		GateType:      row.GateType,
		Stage:         row.Stage,
		KeyIndex:      row.KeyIndex,
		Reason:        row.Reason,
		ErrorCode:     row.ErrorCode,
		ErrorMessage:  row.ErrorMessage,
		ParserVersion: row.ParserVersion,
		KeysSent:      row.KeysSent,
		PromptRegion:  row.PromptRegion,
		ScreenText:    row.ScreenText,
		ScreenSource:  row.ScreenSource,
	}
	if strings.TrimSpace(row.PromptStruct) != "" {
		var ps convo.PromptSemantic
		if json.Unmarshal([]byte(row.PromptStruct), &ps) == nil {
			rec.PromptStruct = &ps
		}
	}
	if strings.TrimSpace(row.LogExpected) != "" {
		var exp ReplyRefusalLogExpected
		if json.Unmarshal([]byte(row.LogExpected), &exp) == nil {
			rec.LogExpected = &exp
		}
	}
	return rec
}

func fixtureExpectForReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case "prompt_content_mismatch":
		return "mismatch"
	case "menu_unreadable", "prompt_unverifiable":
		return "unreadable"
	default:
		return "refused"
	}
}

// buildReplyRefusalFixture builds a redacted JSON test fixture aligned with
// internal/convo/testdata/prompt-wrap (*-input.json / wrapMatrixCase).
func buildReplyRefusalFixture(rec ReplyRefusalRecord) ReplyRefusalTestFixture {
	sanitized := normalizeAndRedactRefusal(rec, rec.At)
	fix := ReplyRefusalTestFixture{
		Format:       "corral-prompt-wrap-v1",
		Expect:       fixtureExpectForReason(sanitized.Reason),
		Reason:       sanitized.Reason,
		Cols:         sanitized.Cols,
		Rows:         sanitized.Rows,
		Version:      sanitized.AgentVersion,
		Agent:        sanitized.Agent,
		Screen:       sanitized.ScreenText,
		ScreenSource: sanitized.ScreenSource,
		LogExpected:  sanitized.LogExpected,
		PromptStruct: sanitized.PromptStruct,
	}
	if sanitized.ScreenSource == replyRefusalScreenSourceCache {
		fix.ScreenNote = "Screen came from gateway cache and may predate the refusal moment."
	}
	if sanitized.LogExpected != nil {
		fix.Tool = sanitized.LogExpected.Tool
		fix.Input = sanitized.LogExpected.Input
		fix.Cwd = sanitized.LogExpected.Cwd
		if fix.Version == "" {
			fix.Version = sanitized.LogExpected.Version
		}
	}
	if fix.Screen == "" && sanitized.PromptRegion != "" {
		fix.Screen = sanitized.PromptRegion
	}
	return fix
}

// permSessionCtxNoConvoLock builds a permSessionCtx strictly from session and
// herdr in-memory maps, NEVER acquiring convoState.mu (which can be held across
// remote SSH locate calls).
func (s *Server) permSessionCtxNoConvoLock(sess *term.Session, pane string) permSessionCtx {
	ctx := permSessionCtxFromSession(sess, pane)
	if s == nil || sess == nil {
		return ctx
	}
	if acct := s.herdrSocks.accountOf(sess.ID); acct.fingerprint != "" || acct.username != "" {
		ctx.HostFingerprint = acct.fingerprint
		ctx.SSHUser = acct.username
	}
	if bid := s.herdrSocks.bootIDOf(sess.ID); bid != "" {
		ctx.BootID = bid
	}
	if ctx.Persistence == store.PersistHerdr {
		if sock := s.herdrSocks.get(sess.ID); sock != "" {
			ctx.HerdrSocket = sock
		}
		if pane != "" {
			if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok && hp.WorkspaceID != "" {
				ctx.HerdrWorkspace = hp.WorkspaceID
			}
		}
	}
	return ctx
}

// enrichReplyRefusalFromSession fills missing host metadata, cols, rows,
// agent hints, and Codex approval expectations strictly from already-obtained
// request/session data without acquiring convoState.mu or running screen
// parsing/redaction on the request path.
func (s *Server) enrichReplyRefusalFromSession(sess *term.Session, pane string, rec *ReplyRefusalRecord) {
	if s == nil || rec == nil {
		return
	}
	if sess != nil {
		if rec.HostID == 0 {
			rec.HostID = sess.HostID
		}
		if rec.HostName == "" {
			rec.HostName = sess.HostName
		}
		if info := sess.Info(); info.Cols > 0 || info.Rows > 0 {
			if rec.Cols <= 0 {
				rec.Cols = info.Cols
			}
			if rec.Rows <= 0 {
				rec.Rows = info.Rows
			}
		}
	}
	if rec.PromptStruct != nil && rec.PromptStruct.ScreenCols > 0 {
		rec.Cols = rec.PromptStruct.ScreenCols
	}
	if rec.AgentVersion == "" && rec.LogExpected != nil && rec.LogExpected.Version != "" {
		rec.AgentVersion = rec.LogExpected.Version
	}
	if rec.Agent == "" {
		switch rec.GateType {
		case "sem", "reply", "replycd":
			if rec.PromptStruct != nil {
				rec.Agent = "claude"
			}
		case "creply", "preply":
			rec.Agent = "codex"
		case "areply":
			rec.Agent = "agy"
		case "dreply":
			rec.Agent = "devin"
		}
	}
	// Populate Codex pending approval expectation from in-memory permHooks
	// without acquiring convoState.mu (zero remote calls or remote-held locks).
	if rec.LogExpected == nil && rec.Agent == "codex" && sess != nil && pane != "" {
		if req, _ := s.permHooks.matchForConversation(s.permSessionCtxNoConvoLock(sess, pane), "codex"); req != nil {
			cwd := ""
			if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok {
				cwd = hp.WorkCwd()
			}
			rec.LogExpected = &ReplyRefusalLogExpected{
				Source:     "codex_approval",
				InstanceID: req.ID,
				Kind:       req.Kind,
				Tool:       req.ToolName,
				Input:      append(json.RawMessage(nil), req.ToolInput...),
				Cwd:        cwd,
			}
		}
	}
}

func (s *Server) persistAndNotifyReplyRefusal(parentCtx context.Context, rec ReplyRefusalRecord) bool {
	if s == nil || s.store == nil {
		return false
	}
	s.replyRefusals.mu.Lock()
	beforeInsert := s.replyRefusals.beforeInsert
	afterRedact := s.replyRefusals.afterRedact
	s.replyRefusals.mu.Unlock()
	if beforeInsert != nil {
		beforeInsert()
	}
	if parentCtx.Err() != nil {
		return false
	}
	rec = normalizeAndRedactRefusal(rec, s.replyRefusals.now())
	if afterRedact != nil {
		afterRedact()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()

	// Backfill installed agent version from local SQLite host capabilities if
	// still unknown (local DB lookup only, inside background worker).
	if rec.AgentVersion == "" {
		rec.AgentVersion = s.lookupHostAgentVersion(ctx, rec.UserID, rec.HostID, rec.Agent)
	}

	id, err := s.store.InsertReplyRefusal(ctx, refusalRecordToRow(rec))
	if err != nil {
		if s.log != nil {
			// Log failure reason without any screen/prompt/input content.
			s.log.Warn("persist reply refusal failed", "reason", rec.Reason, "host_id", rec.HostID, "err", err)
		}
		return false
	}

	// Notification decision and occurrence count are strictly derived from the DB:
	// notify only when the inserted row is retained within (14d, 1000 rows) AND
	// there are 0 other rows for the same host+reason in the past 1 hour.
	now := s.replyRefusals.now()
	retained, recentOthers, totalCount, err := s.store.ReplyRefusalNotifyCheck(
		ctx,
		id,
		rec.HostID,
		rec.HostName,
		rec.Reason,
		now,
		replyRefusalMaxAge,
		replyRefusalMaxEntries,
		replyRefusalNotifyCooldown,
	)
	if err != nil {
		if s.log != nil {
			s.log.Warn("check reply refusal notification eligibility failed", "reason", rec.Reason, "host_id", rec.HostID, "err", err)
		}
		return true
	}
	if retained && recentOthers == 0 {
		if totalCount <= 0 {
			totalCount = 1
		}
		s.maybeNotifyAdminsReplyRefusal(ctx, rec, totalCount)
	}
	return true
}

func replyRefusalReasonDesc(reason string) (zh, en string) {
	switch reason {
	case "prompt_content_mismatch":
		return "卡片内容与智能体实际要执行的命令不一致", "Card content did not match the pending command"
	case "menu_unreadable":
		return "未能识别终端中的审批或选择菜单", "Could not read the terminal approval or choice menu"
	case "menu_changed":
		return "终端中的审批菜单已变化", "The terminal approval menu changed"
	case "screen_changed":
		return "终端屏幕内容已变化", "The terminal screen changed"
	case "prompt_changed":
		return "终端中的提示内容已变化", "The terminal prompt changed"
	case "state_changed":
		return "卡片选项状态已变化", "The selection state changed"
	case "instance_changed":
		return "出现了新的待审批请求", "A newer approval prompt appeared"
	case "instance_not_found":
		return "会话日志中未找到对应的待审批调用", "No matching pending tool call found in session log"
	case "instance_ambiguous", "multiple_candidates":
		return "存在多个冲突的待审批调用", "Multiple conflicting pending tool calls found"
	case "already_answered":
		return "该提示已被回复", "This prompt was already answered"
	case "no_claude_process":
		return "未检测到前台 Claude Code 进程", "No foreground Claude Code process found"
	case "agent_changed":
		return "窗格中的智能体进程或会话已变化", "The agent process or session in this pane changed"
	case "check_failed":
		return "未能确认窗格中的智能体状态", "Could not verify the agent in this pane"
	case "typed_check_failed":
		return "内容已输入但提交前未能确认智能体状态", "Input was typed, but the agent could not be verified before submitting"
	case "not_waiting":
		return "智能体不再等待回复", "The agent is no longer waiting for an answer"
	case "not_in_front":
		return "智能体当前不在窗格前台", "The agent is not in the foreground"
	case "clipped_unverifiable":
		return "审批提示顶部被截断，无法完整核对", "The approval prompt was clipped and could not be verified"
	case "prompt_unverifiable":
		return "无法识别并核对当前屏幕上的提示", "Could not identify and verify the prompt on screen"
	case "log_unavailable":
		return "无法定位智能体会话日志", "Session log could not be located"
	case "log_unreadable":
		return "无法读取智能体会话日志", "Session log could not be read"
	case "locate_unreadable":
		return "无法定位窗格中的智能体进程", "Could not locate the live agent process"
	case "agent_unverified":
		return "无法确认窗格中运行的智能体类型", "Could not verify which agent is running in the pane"
	case "missing_instance_id":
		return "请求缺少待审批实例编号", "Missing approval instance ID"
	case "screen_cache_expired":
		return "屏幕校验缓存已过期", "Screen verification cache expired"
	case "semantic_unavailable":
		return "无法使用语义校验路径", "Semantic verification path unavailable"
	case "subagent_instance_not_found":
		return "未找到对应的子智能体待审批请求", "No matching pending subagent approval found"
	case "subagent_instance_ambiguous":
		return "存在多个匹配的子智能体待审批请求", "Multiple matching subagent approvals found"
	case "partial_sent":
		return "已发送部分按键后屏幕发生变化", "Screen changed after sending partial keys"
	case "typed_not_sent":
		return "内容已输入但未提交", "Input was typed but not submitted"
	case "pane_moved", "pane_not_in_session":
		return "目标窗格不再属于当前会话", "Target pane no longer belongs to this session"
	case "alert_gone":
		return "原通知对应的等待状态已结束", "The original alert is no longer active"
	case "busy", "herdr_busy", "ssh_channels_busy":
		return "当前通道或窗格正忙", "Pane or SSH channel is busy"
	case "no_screen":
		return "无法读取窗格屏幕", "Could not read the pane screen"
	case "corrald_unknown_result":
		return "辅助进程执行结果未知", "Helper daemon returned an unknown result"
	case "cannot_verify":
		return "无法核对当前提示状态", "Could not verify current prompt state"
	case "send_failed":
		return "按键发送失败", "Failed to send keys"
	default:
		return "回复校验未通过", "Reply verification failed"
	}
}

// lookupHostAgentVersion reads a host's cached agent version from local SQLite
// capabilities without issuing any remote SSH/corrald command.
func (s *Server) lookupHostAgentVersion(ctx context.Context, userID, hostID int64, agent string) string {
	if s == nil || s.store == nil || userID <= 0 || hostID <= 0 || agent == "" {
		return ""
	}
	h, err := s.store.Host(ctx, userID, hostID)
	if err != nil || h == nil || h.Capabilities == nil {
		return ""
	}
	if v := strings.TrimSpace(h.Capabilities.AgentVersions[agent]); v != "" {
		return truncateUTF8Bytes(v, 64)
	}
	if agent == "antigravity" {
		if v := strings.TrimSpace(h.Capabilities.AgentVersions["agy"]); v != "" {
			return truncateUTF8Bytes(v, 64)
		}
	}
	return ""
}

// deliverDiagnosticNoteToAdmins sends a prepared diagnostic alert to a pre-fetched
// slice of active admin IDs (callers MUST NOT hold locks during delivery).
func (s *Server) deliverDiagnosticNoteToAdmins(ctx context.Context, adminIDs []int64, note notify.Note, hook func(userID int64, note notify.Note)) {
	if s == nil || s.closed.Load() || len(adminIDs) == 0 {
		return
	}
	for _, adminID := range adminIDs {
		if hook != nil {
			hook(adminID, note)
		}
		if s.notifier != nil {
			s.notifier.Send(ctx, adminID, note)
		}
	}
}

// sendAdminDiagnosticNote delivers an administrator diagnostic alert via the
// shared notifier channel (gated on the reply_refusal_notify system setting).
func (s *Server) sendAdminDiagnosticNote(ctx context.Context, note notify.Note, hook func(userID int64, note notify.Note)) {
	if s == nil || s.closed.Load() {
		return
	}
	if s.sysSettings != nil && !s.sysSettings.ReplyRefusalNotify() {
		return
	}
	if s.notifier == nil && hook == nil {
		return
	}
	var adminIDs []int64
	if s.store != nil {
		ids, err := s.store.ListActiveAdminIDs(ctx)
		if err != nil {
			if s.log != nil {
				s.log.Warn("list active admins for diagnostic notification failed", "err", err)
			}
			return
		}
		adminIDs = ids
	}
	s.deliverDiagnosticNoteToAdmins(ctx, adminIDs, note, hook)
}

func (s *Server) maybeNotifyAdminsReplyRefusal(ctx context.Context, rec ReplyRefusalRecord, count int) {
	if s == nil || s.closed.Load() {
		return
	}
	s.replyRefusals.mu.Lock()
	hook := s.replyRefusals.notifyHook
	s.replyRefusals.mu.Unlock()
	hostLabel := truncateUTF8Bytes(redactRefusalText(strings.TrimSpace(rec.HostName)), 255)
	if hostLabel == "" {
		if rec.HostID > 0 {
			hostLabel = fmt.Sprintf("#%d", rec.HostID)
		} else {
			hostLabel = "unknown"
		}
	}
	hostKey := refusalHostKey(rec.HostID, hostLabel)
	descZh, descEn := replyRefusalReasonDesc(rec.Reason)
	note := notify.Note{
		Title:    fmt.Sprintf("Answer card refused (%s)", hostLabel),
		TitleZh:  fmt.Sprintf("回答卡片被拒（%s）", hostLabel),
		Body:     fmt.Sprintf("#%d: %s (%s)", count, descEn, rec.Reason),
		BodyZh:   fmt.Sprintf("第 %d 次：%s（%s）", count, descZh, rec.Reason),
		Host:     hostLabel,
		Agent:    rec.Agent,
		URL:      "/admin/audit?tab=refusals",
		Tag:      fmt.Sprintf("reply-refusal:%s:%s", hostKey, rec.Reason),
		Kind:     "diagnostic",
		At:       rec.At.UnixMilli(),
		Distinct: true,
	}
	s.sendAdminDiagnosticNote(ctx, note, hook)
}

// recordReplyRefusal sanitizes and persists a refusal record synchronously to
// SQLite (used by direct callers and unit tests).
func (s *Server) recordReplyRefusal(rec ReplyRefusalRecord) bool {
	if s == nil || s.store == nil || s.closed.Load() {
		return false
	}
	if rec.At.IsZero() {
		rec.At = s.replyRefusals.now()
	}
	if rec.Reason == "" {
		rec.Reason = "refused"
	}
	if s.perf != nil {
		s.perf.Count("reply.refused", rec.Reason, rec.HostID)
	}
	return s.persistAndNotifyReplyRefusal(context.Background(), cloneReplyRefusalRecord(rec))
}

// enqueueReplyRefusal copies raw refusal fields and submits rec to the single
// bounded background worker without blocking. Normalization, redaction, and
// truncation all execute in the background worker rather than on the HTTP
// request path. Returns true only when capture is active and the record was
// accepted into the queue; returns false when the DB store is unavailable, the
// server is shutting down, or the queue is full (in which case the dropped
// counter is incremented).
func (s *Server) enqueueReplyRefusal(rec ReplyRefusalRecord) bool {
	if s == nil || s.store == nil || s.closed.Load() {
		return false
	}
	if rec.At.IsZero() {
		rec.At = s.replyRefusals.now()
	}
	if rec.Reason == "" {
		rec.Reason = "refused"
	}
	if s.perf != nil {
		s.perf.Count("reply.refused", rec.Reason, rec.HostID)
	}
	rec = cloneReplyRefusalRecord(rec)
	s.replyRefusals.mu.Lock()
	if s.replyRefusals.closing || s.closed.Load() {
		s.replyRefusals.mu.Unlock()
		return false
	}
	if !s.replyRefusals.started {
		s.startReplyRefusalWorkerLocked()
	}
	select {
	case s.replyRefusals.queue <- rec:
		s.replyRefusals.mu.Unlock()
		return true
	default:
		s.replyRefusals.dropped.Add(1)
		s.replyRefusals.mu.Unlock()
		return false
	}
}

// listAllReplyRefusals reads retained refusal records directly from SQLite
// ordered newest-first without waiting on queued background writes.
func (s *Server) listAllReplyRefusals(ctx context.Context) ([]ReplyRefusalRecord, error) {
	if s == nil || s.store == nil {
		return []ReplyRefusalRecord{}, nil
	}
	rows, err := s.store.ListReplyRefusals(ctx, store.ReplyRefusalFilter{Limit: replyRefusalMaxEntries}, replyRefusalMaxAge)
	if err != nil {
		return nil, err
	}
	out := make([]ReplyRefusalRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, refusalRecordFromRow(row))
	}
	return out, nil
}

// GET /api/admin/reply-refusals: returns retained answer-card refusal evidence
// records from SQLite (max 1000, 14-day retention) with optional
// reason/host/agent filters, facet lists, and dropped queue count (admin only).
func (s *Server) apiAdminReplyRefusals(w http.ResponseWriter, r *http.Request) {
	all, err := s.listAllReplyRefusals(r.Context())
	if err != nil {
		if s.log != nil {
			s.log.Warn("list reply refusals from db failed", "err", err)
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load refusal records")
		return
	}

	q := r.URL.Query()
	filterReason := strings.TrimSpace(q.Get("reason"))
	filterHost := strings.TrimSpace(q.Get("host"))
	filterAgent := strings.TrimSpace(q.Get("agent"))
	var filterHostID int64
	if raw := strings.TrimSpace(q.Get("host_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			filterHostID = id
		}
	}

	byReason := make(map[string]int)
	hostSet := make(map[string]struct{})
	agentSet := make(map[string]struct{})
	filtered := make([]ReplyRefusalRecord, 0, len(all))
	for _, rec := range all {
		if rec.Reason != "" {
			byReason[rec.Reason]++
		}
		if rec.HostName != "" {
			hostSet[rec.HostName] = struct{}{}
		}
		if rec.Agent != "" {
			agentSet[rec.Agent] = struct{}{}
		}
		if filterReason != "" && rec.Reason != filterReason {
			continue
		}
		if filterHostID > 0 && rec.HostID != filterHostID {
			continue
		}
		if filterHost != "" && rec.HostName != filterHost {
			continue
		}
		if filterAgent != "" && rec.Agent != filterAgent {
			continue
		}
		filtered = append(filtered, rec)
	}
	hosts := make([]string, 0, len(hostSet))
	for h := range hostSet {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	agents := make([]string, 0, len(agentSet))
	for a := range agentSet {
		agents = append(agents, a)
	}
	sort.Strings(agents)

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"records":         filtered,
		"total":           len(all),
		"dropped":         s.replyRefusals.droppedCount(),
		"by_reason":       byReason,
		"hosts":           hosts,
		"agents":          agents,
		"retention_days":  int(replyRefusalMaxAge / (24 * time.Hour)),
		"retention_hours": int(replyRefusalMaxAge / time.Hour),
		"max_records":     replyRefusalMaxEntries,
	})
}

// DELETE /api/admin/reply-refusals: clears all persisted refusal records from
// SQLite without waiting on queued background writes (admin only).
func (s *Server) apiAdminClearReplyRefusals(w http.ResponseWriter, r *http.Request) {
	var deleted int64
	if s.store != nil {
		n, err := s.store.ClearReplyRefusals(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "failed to clear refusal records")
			return
		}
		deleted = n
	}
	s.audit(r, "admin.reply_refusals_clear", "reply_refusals", map[string]any{"deleted": deleted})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

// GET /api/admin/reply-refusals/{id}/export: exports a single persisted refusal
// record from SQLite as a replayable JSON test fixture aligned with
// internal/convo/testdata/prompt-wrap (admin only).
func (s *Server) apiAdminExportReplyRefusal(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid refusal id")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusNotFound, "not_found", "refusal record not found")
		return
	}
	row, err := s.store.GetReplyRefusal(r.Context(), id, replyRefusalMaxAge)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "refusal record not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load refusal record")
		return
	}
	rec := refusalRecordFromRow(*row)

	fixture := buildReplyRefusalFixture(rec)
	payload, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to encode test fixture")
		return
	}
	payload = append(payload, '\n')

	filename := replyRefusalFixtureFilename(rec)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func sanitizeFilenameToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "unknown"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

func replyRefusalFixtureFilename(rec ReplyRefusalRecord) string {
	ver := sanitizeFilenameToken(rec.AgentVersion)
	if ver == "unknown" {
		ver = sanitizeFilenameToken(rec.Agent)
	}
	dims := fmt.Sprintf("%dx%d", max(rec.Cols, 0), max(rec.Rows, 0))
	reason := sanitizeFilenameToken(rec.Reason)
	return fmt.Sprintf("%s-%s-refusal-%d-%s-input.json", ver, dims, rec.ID, reason)
}

// replyRefusalResponseWriter buffers a single reply handler's JSON response so
// the unified defer can inspect the final error code/message, inject
// extra.refusal_recorded=true only when the refusal is actually enqueued, and
// write the complete response normally without premature chunked flushing.
type replyRefusalResponseWriter struct {
	orig        http.ResponseWriter
	header      http.Header
	status      int
	buf         bytes.Buffer
	wroteHeader bool
	committed   bool
}

func newReplyRefusalWriter(w http.ResponseWriter) *replyRefusalResponseWriter {
	return &replyRefusalResponseWriter{
		orig:   w,
		header: make(http.Header),
	}
}

func (rw *replyRefusalResponseWriter) Header() http.Header { return rw.header }

func (rw *replyRefusalResponseWriter) WriteHeader(code int) {
	if rw.wroteHeader {
		return
	}
	rw.status = code
	rw.wroteHeader = true
}

func (rw *replyRefusalResponseWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		rw.WriteHeader(http.StatusOK)
	}
	return rw.buf.Write(p)
}

func (rw *replyRefusalResponseWriter) parsedError() (status int, code, msg, detail string) {
	status = rw.status
	if !rw.wroteHeader || rw.buf.Len() == 0 {
		return status, "", "", ""
	}
	var body struct {
		Error   string         `json:"error"`
		Message string         `json:"message"`
		Extra   map[string]any `json:"extra"`
	}
	if json.Unmarshal(rw.buf.Bytes(), &body) != nil {
		return status, "", "", ""
	}
	if body.Extra != nil {
		if d, ok := body.Extra["detail"].(string); ok {
			detail = d
		}
	}
	return status, body.Error, body.Message, detail
}

func (rw *replyRefusalResponseWriter) markRefusalRecorded() {
	if !rw.wroteHeader || rw.committed || rw.buf.Len() == 0 {
		return
	}
	var body map[string]any
	if json.Unmarshal(rw.buf.Bytes(), &body) != nil {
		return
	}
	if _, hasErr := body["error"].(string); !hasErr {
		return
	}
	var extra map[string]any
	if existing, ok := body["extra"].(map[string]any); ok && existing != nil {
		extra = existing
	} else {
		extra = map[string]any{}
	}
	extra["refusal_recorded"] = true
	body["extra"] = extra
	b, err := json.Marshal(body)
	if err != nil {
		return
	}
	b = append(b, '\n')
	rw.buf.Reset()
	_, _ = rw.buf.Write(b)
}

func (rw *replyRefusalResponseWriter) writeResponse() {
	if rw.committed {
		return
	}
	rw.committed = true
	dst := rw.orig.Header()
	for k, vals := range rw.header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
	if rw.wroteHeader {
		rw.orig.WriteHeader(rw.status)
		_, _ = rw.orig.Write(rw.buf.Bytes())
	}
}

// semScreenEntry caches the parsed semantic prompt, redacted screen text, and
// resolved Claude tool_use instance observed when /conversation/screen served a
// digest.
type semScreenEntry struct {
	sem                *convo.PromptSemantic
	screenText         string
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
	if entry.screenText != "" {
		// Redact BEFORE truncating to 64 KiB so secrets near the boundary
		// cannot be split before pattern matching.
		entry.screenText = truncateUTF8Bytes(
			redactRefusalTextWithCols(entry.screenText, entry.sem.ScreenCols),
			replyRefusalMaxScreenBytes,
		)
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
// pane.send RPCs or SSH fallback back through runGated so callers can record
// exact stage, reason, keys sent, screen text, prompt region, and log
// expectation without changing runGated's signature for non-reply callers.
type gatedRefusalMeta struct {
	Stage         string
	KeyIndex      int
	Reason        string
	KeysSent      int
	PromptRegion  string
	ScreenText    string
	ParserVersion int
	PromptSummary string
	LogExpected   *ReplyRefusalLogExpected
	Retried       bool
}

func refusalMetaFromPaneSend(res *proto.PaneSendResult) *gatedRefusalMeta {
	if res == nil || (res.Stage == "" && res.Reason == "" && res.KeysSent == 0 && res.PromptRegion == "" && res.ScreenText == "" && res.PromptSummary == "" && res.LogExpected == nil && !res.Retried) {
		return nil
	}
	return &gatedRefusalMeta{
		Stage:         res.Stage,
		KeyIndex:      res.KeyIndex,
		Reason:        res.Reason,
		KeysSent:      res.KeysSent,
		PromptRegion:  res.PromptRegion,
		ScreenText:    res.ScreenText,
		ParserVersion: res.ParserVersion,
		PromptSummary: res.PromptSummary,
		LogExpected:   logExpectedFromPaneSend(res.LogExpected),
		Retried:       res.Retried,
	}
}

// replyRefusalMaxField caps each text of a recorded prompt (a long command,
// an option's description), so a record stays near the region's own cap.
const replyRefusalMaxField = 512

// boundedPromptStruct is a redacted copy of p with every text cut to
// replyRefusalMaxField bytes and at most 16 options, tabs and review lines.
func boundedPromptStruct(p *convo.PromptSemantic, r *refusalRedactor) *convo.PromptSemantic {
	if p == nil {
		return nil
	}
	cut := func(v string) string {
		v = r.redactTextWithCols(v, p.ScreenCols)
		if len(v) > replyRefusalMaxField {
			return truncateUTF8Bytes(v, replyRefusalMaxField)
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
