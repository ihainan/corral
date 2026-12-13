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
// answer-card refusal. Persisted to SQLite (up to 1000 records, 14-day
// retention, with an in-memory fallback when DB persistence fails) and exposed
// only to administrators.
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
	LogExpected   *ReplyRefusalLogExpected `json:"log_expected,omitempty"`
}

// ReplyRefusalTestFixture is the sanitized JSON fixture exported by
// GET /api/admin/reply-refusals/{id}/export. Its top-level tool/input/cols/
// rows/version/cwd/screen fields align with internal/convo/testdata/prompt-wrap
// (*-input.json / wrapMatrixCase) so downloaded fixtures can be dropped into
// internal/convo/testdata/prompt-wrap and replayed directly by existing tests.
type ReplyRefusalTestFixture struct {
	Format       string                   `json:"format"`
	Tool         string                   `json:"tool,omitempty"`
	Input        json.RawMessage          `json:"input,omitempty"`
	Cols         int                      `json:"cols"`
	Rows         int                      `json:"rows"`
	Version      string                   `json:"version,omitempty"`
	Cwd          string                   `json:"cwd,omitempty"`
	Agent        string                   `json:"agent,omitempty"`
	Reason       string                   `json:"reason"`
	Screen       string                   `json:"screen"`
	LogExpected  *ReplyRefusalLogExpected `json:"log_expected,omitempty"`
	PromptStruct *convo.PromptSemantic    `json:"prompt_struct,omitempty"`
}

type replyRefusalStore struct {
	mu           sync.Mutex
	nextID       int64
	entries      []ReplyRefusalRecord // in-memory fallback when DB is unavailable or write fails
	lastNotified map[string]time.Time // hostKey + "\x00" + reason -> last admin notification time
	nowFn        func() time.Time
	notifyHook   func(userID int64, note notify.Note) // test hook; nil in production
	wg           sync.WaitGroup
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

func (st *replyRefusalStore) record(rec ReplyRefusalRecord) int {
	if st == nil {
		return 0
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
	rec = normalizeAndRedactRefusal(rec, now)
	st.entries = append(st.entries, rec)
	if len(st.entries) > replyRefusalMaxEntries {
		drop := len(st.entries) - replyRefusalMaxEntries
		copy(st.entries, st.entries[drop:])
		for i := len(st.entries) - drop; i < len(st.entries); i++ {
			st.entries[i] = ReplyRefusalRecord{}
		}
		st.entries = st.entries[:replyRefusalMaxEntries]
	}
	hostKey := refusalHostKey(rec.HostID, rec.HostName)
	count := 0
	for _, e := range st.entries {
		if refusalHostKey(e.HostID, e.HostName) == hostKey && e.Reason == rec.Reason {
			count++
		}
	}
	return count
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

func (st *replyRefusalStore) clear() {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.entries = nil
	st.lastNotified = nil
}

func (st *replyRefusalStore) claimNotifySlot(hostKey, reason string, now time.Time) bool {
	if st == nil || reason == "" {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lastNotified == nil {
		st.lastNotified = make(map[string]time.Time)
	}
	// Prune stale cooldown entries when map grows.
	if len(st.lastNotified) > 512 {
		for k, at := range st.lastNotified {
			if now.Sub(at) >= replyRefusalNotifyCooldown {
				delete(st.lastNotified, k)
			}
		}
	}
	key := hostKey + "\x00" + reason
	if prev, ok := st.lastNotified[key]; ok && now.Sub(prev) < replyRefusalNotifyCooldown {
		return false
	}
	st.lastNotified[key] = now
	return true
}

func (st *replyRefusalStore) waitPending() {
	if st == nil {
		return
	}
	st.wg.Wait()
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
	region := strings.TrimSpace(sem.RegionText)
	if len(region) > replyRefusalMaxRegionByte {
		region = truncateUTF8Bytes(region, replyRefusalMaxRegionByte)
	}
	return region, sem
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

func redactLogExpected(exp *ReplyRefusalLogExpected) *ReplyRefusalLogExpected {
	if exp == nil {
		return nil
	}
	cp := *exp
	cp.Source = truncateUTF8Bytes(strings.TrimSpace(cp.Source), 64)
	cp.InstanceID = truncateUTF8Bytes(strings.TrimSpace(cp.InstanceID), 128)
	cp.Kind = truncateUTF8Bytes(strings.TrimSpace(cp.Kind), 64)
	cp.Tool = truncateUTF8Bytes(strings.TrimSpace(cp.Tool), 128)
	cp.Cwd = truncateUTF8Bytes(redactRefusalText(strings.TrimSpace(cp.Cwd)), 512)
	cp.Version = truncateUTF8Bytes(strings.TrimSpace(cp.Version), 64)
	if len(cp.Input) > 0 {
		redacted := redactRefusalJSON(cp.Input)
		if len(redacted) > replyRefusalMaxScreenBytes {
			// Fall back to truncated redacted string wrapped as JSON so JSON stays valid.
			b, _ := json.Marshal(truncateUTF8Bytes(string(redacted), replyRefusalMaxScreenBytes))
			redacted = b
		}
		cp.Input = redacted
	}
	return &cp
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
	if rec.ScreenText != "" {
		rec.ScreenText = truncateUTF8Bytes(redactRefusalText(rec.ScreenText), replyRefusalMaxScreenBytes)
	}
	if rec.PromptRegion != "" {
		rec.PromptRegion = truncateUTF8Bytes(redactRefusalText(rec.PromptRegion), replyRefusalMaxRegionByte)
	}
	rec.PromptStruct = boundedPromptStruct(rec.PromptStruct)
	rec.LogExpected = redactLogExpected(rec.LogExpected)
	if rec.ErrorMessage != "" {
		rec.ErrorMessage = truncateUTF8Bytes(redactRefusalText(rec.ErrorMessage), 1024)
	}
	rec.ErrorCode = truncateUTF8Bytes(strings.TrimSpace(rec.ErrorCode), 128)
	rec.Agent = truncateUTF8Bytes(strings.TrimSpace(rec.Agent), 64)
	rec.AgentVersion = truncateUTF8Bytes(strings.TrimSpace(rec.AgentVersion), 64)
	rec.HostName = truncateUTF8Bytes(strings.TrimSpace(rec.HostName), 255)
	rec.Pane = truncateUTF8Bytes(strings.TrimSpace(rec.Pane), 128)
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

// buildReplyRefusalFixture builds a redacted JSON test fixture aligned with
// internal/convo/testdata/prompt-wrap (*-input.json / wrapMatrixCase).
func buildReplyRefusalFixture(rec ReplyRefusalRecord) ReplyRefusalTestFixture {
	sanitized := normalizeAndRedactRefusal(rec, rec.At)
	fix := ReplyRefusalTestFixture{
		Format:       "corral-prompt-wrap-v1",
		Cols:         sanitized.Cols,
		Rows:         sanitized.Rows,
		Version:      sanitized.AgentVersion,
		Agent:        sanitized.Agent,
		Reason:       sanitized.Reason,
		Screen:       sanitized.ScreenText,
		LogExpected:  sanitized.LogExpected,
		PromptStruct: sanitized.PromptStruct,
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

// enrichReplyRefusalFromSession fills missing agent, agent_version, cols, rows,
// prompt_struct, prompt_region, and Codex approval expectations strictly from
// already-held in-memory session/conversation state (zero remote calls, zero
// extra screen reads).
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
	if sess != nil && pane != "" {
		if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
			st.mu.Lock()
			if rec.Agent == "" && st.agent != "" {
				rec.Agent = st.agent
			}
			if rec.AgentVersion == "" && st.parser != nil {
				rec.AgentVersion = strings.TrimSpace(st.parser.Meta().Version)
			}
			st.mu.Unlock()
		}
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
	// Populate Codex pending approval expectation from in-memory permHooks when
	// present (zero remote calls).
	if rec.LogExpected == nil && rec.Agent == "codex" && sess != nil && pane != "" {
		if req, _ := s.permHooks.matchForConversation(s.permSessionCtx(sess, pane), "codex"); req != nil {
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

func (s *Server) persistAndNotifyReplyRefusal(rec ReplyRefusalRecord) {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Backfill installed agent version from local SQLite host capabilities if
	// still unknown (local DB lookup only, after HTTP response was sent).
	if rec.AgentVersion == "" && s.store != nil && rec.UserID > 0 && rec.HostID > 0 && rec.Agent != "" {
		if h, err := s.store.Host(ctx, rec.UserID, rec.HostID); err == nil && h != nil && h.Capabilities != nil {
			if v := strings.TrimSpace(h.Capabilities.AgentVersions[rec.Agent]); v != "" {
				rec.AgentVersion = truncateUTF8Bytes(v, 64)
			}
		}
	}

	var count int
	if s.store != nil {
		_, c, err := s.store.InsertReplyRefusal(ctx, refusalRecordToRow(rec), replyRefusalMaxAge, replyRefusalMaxEntries)
		if err != nil {
			if s.log != nil {
				s.log.Warn("persist reply refusal failed; using memory fallback", "reason", rec.Reason, "host_id", rec.HostID, "err", err)
			}
			count = s.replyRefusals.record(rec)
		} else {
			count = c
		}
	} else {
		count = s.replyRefusals.record(rec)
	}
	if count <= 0 {
		count = 1
	}
	s.maybeNotifyAdminsReplyRefusal(ctx, rec, count)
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

func (s *Server) maybeNotifyAdminsReplyRefusal(ctx context.Context, rec ReplyRefusalRecord, count int) {
	if s == nil || s.closed.Load() {
		return
	}
	if s.sysSettings != nil && !s.sysSettings.ReplyRefusalNotify() {
		return
	}
	s.replyRefusals.mu.Lock()
	hook := s.replyRefusals.notifyHook
	s.replyRefusals.mu.Unlock()
	if s.notifier == nil && hook == nil {
		return
	}
	hostKey := refusalHostKey(rec.HostID, rec.HostName)
	now := s.replyRefusals.now()
	if !s.replyRefusals.claimNotifySlot(hostKey, rec.Reason, now) {
		return
	}
	var adminIDs []int64
	if s.store != nil {
		ids, err := s.store.ListActiveAdminIDs(ctx)
		if err != nil {
			if s.log != nil {
				s.log.Warn("list active admins for refusal notification failed", "err", err)
			}
			return
		}
		adminIDs = ids
	}
	if len(adminIDs) == 0 {
		return
	}
	hostLabel := rec.HostName
	if hostLabel == "" {
		if rec.HostID > 0 {
			hostLabel = fmt.Sprintf("#%d", rec.HostID)
		} else {
			hostLabel = "unknown"
		}
	}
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
		Kind:     "failed",
		At:       rec.At.UnixMilli(),
		Distinct: true,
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

// recordReplyRefusal sanitizes and persists a refusal record synchronously
// (used by direct callers and unit tests).
func (s *Server) recordReplyRefusal(rec ReplyRefusalRecord) bool {
	if s == nil || s.closed.Load() {
		return false
	}
	rec = normalizeAndRedactRefusal(rec, s.replyRefusals.now())
	if s.perf != nil {
		s.perf.Count("reply.refused", rec.Reason, rec.HostID)
	}
	s.persistAndNotifyReplyRefusal(rec)
	return true
}

// recordReplyRefusalAsync sanitizes rec synchronously and schedules DB
// persistence + admin notification on a tracked background goroutine so HTTP
// 409 responses return immediately without waiting on SQLite I/O.
func (s *Server) recordReplyRefusalAsync(rec ReplyRefusalRecord) bool {
	if s == nil || s.closed.Load() {
		return false
	}
	rec = normalizeAndRedactRefusal(rec, s.replyRefusals.now())
	if s.perf != nil {
		s.perf.Count("reply.refused", rec.Reason, rec.HostID)
	}
	s.replyRefusals.wg.Add(1)
	go func() {
		defer s.replyRefusals.wg.Done()
		s.persistAndNotifyReplyRefusal(rec)
	}()
	return true
}

// listAllReplyRefusals returns all retained refusal records from SQLite (plus
// any in-memory fallback records from failed DB writes), ordered newest-first.
func (s *Server) listAllReplyRefusals(ctx context.Context) []ReplyRefusalRecord {
	s.replyRefusals.waitPending()
	var out []ReplyRefusalRecord
	if s.store != nil {
		rows, err := s.store.ListReplyRefusals(ctx, store.ReplyRefusalFilter{}, replyRefusalMaxAge)
		if err != nil {
			if s.log != nil {
				s.log.Warn("list reply refusals from db failed", "err", err)
			}
		} else {
			out = make([]ReplyRefusalRecord, 0, len(rows))
			for _, row := range rows {
				out = append(out, refusalRecordFromRow(row))
			}
		}
	}
	memRecs, _ := s.replyRefusals.list()
	if len(memRecs) > 0 {
		if len(out) == 0 {
			return memRecs
		}
		// Keep negative IDs for fallback rows only when combined with DB rows so
		// IDs never collide in the UI list.
		for _, mr := range memRecs {
			mr.ID = -mr.ID
			out = append(out, mr)
		}
		sort.SliceStable(out, func(i, j int) bool {
			if !out[i].At.Equal(out[j].At) {
				return out[i].At.After(out[j].At)
			}
			return out[i].ID > out[j].ID
		})
	}
	if out == nil {
		out = []ReplyRefusalRecord{}
	}
	return out
}

// GET /api/admin/reply-refusals: returns retained answer-card refusal evidence
// records (max 1000, 14-day retention) with optional reason/host/agent filters
// and facet lists (admin only).
func (s *Server) apiAdminReplyRefusals(w http.ResponseWriter, r *http.Request) {
	all := s.listAllReplyRefusals(r.Context())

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
		"by_reason":       byReason,
		"hosts":           hosts,
		"agents":          agents,
		"retention_days":  int(replyRefusalMaxAge / (24 * time.Hour)),
		"retention_hours": int(replyRefusalMaxAge / time.Hour),
		"max_records":     replyRefusalMaxEntries,
	})
}

// DELETE /api/admin/reply-refusals: clears all persisted and fallback refusal
// records (admin only).
func (s *Server) apiAdminClearReplyRefusals(w http.ResponseWriter, r *http.Request) {
	s.replyRefusals.waitPending()
	var deleted int64
	if s.store != nil {
		n, err := s.store.ClearReplyRefusals(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "failed to clear refusal records")
			return
		}
		deleted = n
	}
	memBefore, _ := s.replyRefusals.list()
	s.replyRefusals.clear()
	deleted += int64(len(memBefore))
	s.audit(r, "admin.reply_refusals_clear", "reply_refusals", map[string]any{"deleted": deleted})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

// GET /api/admin/reply-refusals/{id}/export: exports a single sanitized refusal
// record as a replayable JSON test fixture aligned with
// internal/convo/testdata/prompt-wrap (admin only).
func (s *Server) apiAdminExportReplyRefusal(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid refusal id")
		return
	}
	s.replyRefusals.waitPending()

	var rec *ReplyRefusalRecord
	if id > 0 && s.store != nil {
		row, err := s.store.GetReplyRefusal(r.Context(), id, replyRefusalMaxAge)
		if err == nil && row != nil {
			r0 := refusalRecordFromRow(*row)
			rec = &r0
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusInternalServerError, "internal", "failed to load refusal record")
			return
		}
	}
	if rec == nil {
		wantMemID := id
		if wantMemID < 0 {
			wantMemID = -wantMemID
		}
		memRecs, _ := s.replyRefusals.list()
		for i := range memRecs {
			if memRecs[i].ID == wantMemID {
				r0 := memRecs[i]
				rec = &r0
				break
			}
		}
	}
	if rec == nil {
		writeError(w, http.StatusNotFound, "not_found", "refusal record not found")
		return
	}

	fixture := buildReplyRefusalFixture(*rec)
	payload, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to encode test fixture")
		return
	}
	payload = append(payload, '\n')

	filename := replyRefusalFixtureFilename(*rec)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func replyRefusalFixtureFilename(rec ReplyRefusalRecord) string {
	clean := func(s string) string {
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
	ver := clean(rec.AgentVersion)
	if ver == "unknown" {
		ver = clean(rec.Agent)
	}
	dims := fmt.Sprintf("%dx%d", max(rec.Cols, 0), max(rec.Rows, 0))
	reason := clean(rec.Reason)
	id := rec.ID
	if id < 0 {
		id = -id
	}
	return fmt.Sprintf("%s-%s-refusal-%d-%s-input.json", ver, dims, id, reason)
}

// replyRefusalResponseWriter buffers a single reply handler's JSON response so
// the unified defer can inspect the final error code/message, inject
// extra.refusal_recorded=true when the refusal is captured, flush the HTTP
// response immediately, and persist to SQLite asynchronously afterwards.
type replyRefusalResponseWriter struct {
	orig        http.ResponseWriter
	header      http.Header
	status      int
	buf         bytes.Buffer
	wroteHeader bool
	flushed     bool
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
	if !rw.wroteHeader || rw.flushed || rw.buf.Len() == 0 {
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

func (rw *replyRefusalResponseWriter) flush() {
	if rw.flushed {
		return
	}
	rw.flushed = true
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
	if f, ok := rw.orig.(http.Flusher); ok {
		f.Flush()
	}
}

// semScreenEntry caches the parsed semantic prompt, raw screen text, and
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
	if len(entry.screenText) > replyRefusalMaxScreenBytes {
		entry.screenText = truncateUTF8Bytes(entry.screenText, replyRefusalMaxScreenBytes)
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
// exact stage, reason, keys sent, screen text, and prompt region without
// changing runGated's existing signature for non-reply callers.
type gatedRefusalMeta struct {
	Stage         string
	KeyIndex      int
	Reason        string
	KeysSent      int
	PromptRegion  string
	ScreenText    string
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

// boundedPromptStruct is a redacted copy of p with every text cut to
// replyRefusalMaxField bytes and at most 16 options, tabs and review lines.
func boundedPromptStruct(p *convo.PromptSemantic) *convo.PromptSemantic {
	if p == nil {
		return nil
	}
	cut := func(v string) string {
		v = redactRefusalText(v)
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
