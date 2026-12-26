package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
)

const (
	screenFallbackMaxBodyBytes      = 8 << 10 // 8 KiB hard cap on request body
	screenFallbackMaxShapes         = 30      // max line-shape entries accepted
	screenFallbackCoarseTailLines   = 12      // tail non-blank lines hashed into coarse shape_hash
	screenFallbackMaxLineRunes      = 80      // max runes per shape line
	screenFallbackRatePerMin        = 30      // per-user per-minute rate limit
	screenFallbackDedupWindow       = 10 * time.Minute
	screenFallbackMaxEntries        = 1024
	screenFallbackMaxAge            = 90 * 24 * time.Hour
	screenFallbackMaxPersisted      = 1000
	screenFallbackMaxPending        = 1024
	screenFallbackPruneInterval     = time.Hour
	screenFallbackShutdownWait      = 3 * time.Second
	screenFallbackNotifyCoalesce    = 5 * time.Second
	screenFallbackNotifyMinInterval = 30 * time.Minute
	screenFallbackRetryDelay        = 250 * time.Millisecond
	screenFallbackDailyDays         = 14
)

var (
	screenFallbackSGRRe = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

	// Strict server-side whitelists for metadata fields written into
	// screen_fallback logs, SQLite, and hashed into deduplication keys. Any value
	// outside these fixed sets is coerced to "other" so untrusted clients can
	// neither smuggle raw text into logs/DB nor vary rule/agent strings to bypass dedup.
	knownFallbackAgents = map[string]struct{}{
		"claude":      {},
		"codex":       {},
		"opencode":    {},
		"gemini":      {},
		"agy":         {},
		"antigravity": {},
		"devin":       {},
		"pi":          {},
		"unknown":     {},
	}
	knownFallbackRules = map[string]struct{}{
		"empty_screen":                             {},
		"no_matching_dialog":                       {},
		"review_no_options":                        {},
		"review_rule_before_menu":                  {},
		"review_unexpected_between_ready_and_menu": {},
		"review_bad_options":                       {},
		"review_bad_tail":                          {},
		"review_not_submit_menu":                   {},
		"review_non_summary_line":                  {},
		"review_empty_summary":                     {},
		"ask_bad_tail":                             {},
		"ask_no_options":                           {},
		"ask_multiple_menus":                       {},
		"ask_non_contiguous_options":               {},
		"ask_submit_menu_without_review":           {},
		"ask_unexpected_after_options":             {},
		"ask_empty_question":                       {},
		"codex_plan_bad_tail":                      {},
		"plan_bad_options":                         {},
		"plan_bad_tail":                            {},
		"missing_call_id":                          {},
		"ambiguous_call_id":                        {},
	}
)

func screenFallbackRuleDesc(rule string) (zh, en string) {
	switch rule {
	case "empty_screen":
		return "终端屏幕为空", "Terminal screen is empty"
	case "no_matching_dialog":
		return "未匹配到已知的提问、确认或计划界面", "No recognized question, review, or plan dialog matched"
	case "review_no_options":
		return "回答确认页未找到提交选项菜单", "Review screen has no submit option menu"
	case "review_rule_before_menu":
		return "回答确认页与选项菜单之间出现分隔线或新弹窗", "A divider or newer dialog appeared between the review summary and its menu"
	case "review_unexpected_between_ready_and_menu":
		return "提交确认提示与选项菜单之间存在异常内容", "Unexpected text appeared between the submit prompt and option menu"
	case "review_bad_options":
		return "回答确认页的编号选项不完整或格式异常", "Review screen options are incomplete or malformed"
	case "review_bad_tail":
		return "回答确认页底部出现无法识别的内容", "Unexpected content appeared below the review option menu"
	case "review_not_submit_menu":
		return "回答确认页下方不是标准的提交/取消菜单", "Menu below the review summary is not the expected Submit/Cancel menu"
	case "review_non_summary_line":
		return "回答确认页摘要区域包含无法识别的行", "Unrecognized line inside the review answer summary"
	case "review_empty_summary":
		return "精简回答确认页未解析出任何已答摘要", "Compact review screen contained no parsed answer summary"
	case "ask_bad_tail":
		return "提问卡片底部按键提示下方出现无法识别的内容", "Unexpected content appeared below the question key hints"
	case "ask_no_options":
		return "提问界面未找到有效的编号选项列表", "No valid numbered option list found in the question dialog"
	case "ask_multiple_menus":
		return "提问界面上方存在多个带光标的选项菜单", "Multiple cursor-highlighted option menus appeared in the question view"
	case "ask_non_contiguous_options":
		return "提问界面的选项编号不连续或缺少当前光标", "Question option numbers are non-contiguous or lack a cursor"
	case "ask_submit_menu_without_review":
		return "检测到提交/取消菜单但缺少有效的回答确认页", "Submit/Cancel menu appeared without a valid review summary"
	case "ask_unexpected_after_options":
		return "滚屏提问卡片的选项列表后出现异常正文行", "Unexpected non-indented text appeared after options in a scrolled question"
	case "ask_empty_question":
		return "提问界面缺少可识别的问题正文", "Question dialog is missing readable question text"
	case "codex_plan_bad_tail":
		return "Codex 计划确认界面的选项或底部按键提示不匹配", "Codex plan confirmation options or footer key hints did not match"
	case "plan_bad_options":
		return "计划确认界面的编号选项不完整或格式异常", "Plan confirmation options are incomplete or malformed"
	case "plan_bad_tail":
		return "计划确认界面底部出现无法识别的内容", "Unexpected content appeared below the plan confirmation menu"
	case "missing_call_id":
		return "屏幕出现交互提示但日志中无匹配调用编号，已降级为终端处理", "Ready dialog has no matching pending call ID in session log; degraded to terminal-only"
	case "ambiguous_call_id":
		return "日志中存在多个并发待决调用且无法唯一区分，已降级为终端处理", "Multiple concurrent pending calls in session log could not be uniquely disambiguated; degraded to terminal-only"
	default:
		return "其他未归类的识别失败原因", "Other unrecognized parser failure"
	}
}

// recordV2ScreenFallback records a redacted, structural-shape-only diagnostic
// in screen_fallbacks whenever v2 call-ID binding degrades a ready dialog to
// read-only terminal-only mode (missing_call_id / ambiguous_call_id). Raw
// screen text is never stored or logged.
func (s *Server) recordV2ScreenFallback(userID, hostID int64, hostName, agent, rule, rawScreen string) {
	if s == nil || s.store == nil || s.closed.Load() {
		return
	}
	ag := strings.ToLower(strings.TrimSpace(agent))
	if _, ok := knownFallbackAgents[ag]; !ok {
		ag = "unknown"
	}
	if _, ok := knownFallbackRules[rule]; !ok {
		rule = "other"
	}
	plain := screenFallbackSGRRe.ReplaceAllString(strings.ReplaceAll(rawScreen, "\r", ""), "")
	rawLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	linesCount := len(rawLines)
	if linesCount > 10000 {
		linesCount = 10000
	}
	start := 0
	if len(rawLines) > screenFallbackMaxShapes {
		start = len(rawLines) - screenFallbackMaxShapes
	}
	shapes := make([]string, 0, len(rawLines)-start)
	for _, l := range rawLines[start:] {
		shapes = append(shapes, foldShapeLine(l))
	}
	shapes, failShape, failIndex := collapseGraphicRegions(shapes, "", -1)
	shapeHash := screenFallbackShapeHash(ag, rule, failShape, shapes)
	now := s.screenFallbacks.now()
	if hostName != "" {
		hostName = truncateUTF8Bytes(redactRefusalText(strings.TrimSpace(hostName)), 255)
	}
	s.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: shapeHash,
		agent:     ag,
		rule:      rule,
		failLine:  -1,
		failIndex: failIndex,
		failShape: failShape,
		shapes:    shapes,
		lines:     linesCount,
		userID:    userID,
		hostID:    hostID,
		hostName:  hostName,
		at:        now,
	})
}

type screenFallbackReq struct {
	Agent     string   `json:"agent"`
	Lines     int      `json:"lines"`
	Rule      string   `json:"rule"`
	FailLine  int      `json:"fail_line"`
	FailIndex *int     `json:"fail_index,omitempty"`
	FailShape string   `json:"fail_shape"`
	Shapes    []string `json:"shapes"`
	SessionID string   `json:"session_id,omitempty"`
}

// ScreenFallbackSummary is one row returned by GET /api/admin/screen-fallbacks.
type ScreenFallbackSummary struct {
	ShapeHash    string    `json:"shape_hash"`
	Agent        string    `json:"agent"`
	AgentVersion string    `json:"agent_version,omitempty"`
	Rule         string    `json:"rule"`
	FailLine     int       `json:"fail_line"`
	FailIndex    int       `json:"fail_index"`
	FailShape    string    `json:"fail_shape"`
	Lines        int       `json:"lines"`
	FirstSeenAt  time.Time `json:"first_seen_at"`
	LastSeenAt   time.Time `json:"last_seen_at"`
	HitCount     int64     `json:"hit_count"`
	UserCount    int       `json:"user_count"`
	LastUserID   int64     `json:"last_user_id,omitempty"`
	LastHostID   int64     `json:"last_host_id,omitempty"`
	LastHostName string    `json:"last_host_name,omitempty"`
}

// ScreenFallbackDetail is returned by GET /api/admin/screen-fallbacks/{hash}.
type ScreenFallbackDetail struct {
	ScreenFallbackSummary
	Shapes []string                         `json:"shapes"`
	Daily  []store.ScreenFallbackDailyCount `json:"daily"`
}

// ScreenFallbackExport is the privacy-safe JSON fixture returned by
// GET /api/admin/screen-fallbacks/{hash}/export (never includes user/host info).
type ScreenFallbackExport struct {
	Format       string                           `json:"format"`
	ShapeHash    string                           `json:"shape_hash"`
	Agent        string                           `json:"agent"`
	AgentVersion string                           `json:"agent_version,omitempty"`
	Rule         string                           `json:"rule"`
	Lines        int                              `json:"lines"`
	FailLine     int                              `json:"fail_line"`
	FailIndex    int                              `json:"fail_index"`
	FailShape    string                           `json:"fail_shape"`
	Shapes       []string                         `json:"shapes"`
	FirstSeenAt  time.Time                        `json:"first_seen_at"`
	LastSeenAt   time.Time                        `json:"last_seen_at"`
	HitCount     int64                            `json:"hit_count"`
	Daily        []store.ScreenFallbackDailyCount `json:"daily"`
}

type fallbackDedupEntry struct {
	lastLogged time.Time
	suppressed int64
}

type screenFallbackEvent struct {
	shapeHash    string
	agent        string
	agentVersion string
	rule         string
	failLine     int
	failIndex    int
	failShape    string
	shapes       []string
	lines        int
	userID       int64
	hostID       int64
	hostName     string
	at           time.Time
}

type pendingScreenFallback struct {
	shapeHash     string
	agent         string
	agentVersion  string
	rule          string
	failLine      int
	failIndex     int
	failShape     string
	shapes        []string
	lines         int
	firstSeenAtMs int64
	lastSeenAtMs  int64
	deltaCount    int64
	dailyDeltas   map[string]int64
	users         map[int64]int64
	lastUserID    int64
	lastHostID    int64
	lastHostName  string
}

type screenFallbackAlert struct {
	shapeHash       string
	agent           string
	rule            string
	hitCount        int64
	targetMilestone int64
	at              time.Time
}

type screenFallbackStepReq struct {
	flushAlerts bool
	reply       chan struct{}
}

type screenFallbackTracker struct {
	initOnce              sync.Once
	writeMu               sync.Mutex // held across a whole DB flush or clear; taken before mu
	limiter               *tokenRateLimiter
	mu                    sync.Mutex
	seen                  map[string]*fallbackDedupEntry
	pending               map[string]*pendingScreenFallback
	pendingAlerts         map[string]screenFallbackAlert
	lastAlertSentAt       time.Time
	nextAlertDue          time.Time
	started               bool
	closing               bool
	inFlightShapes        int
	inFlightHits          int64
	unflushedLogged       atomic.Bool
	logFn                 func() *slog.Logger
	wakeCh                chan struct{}
	stopCh                chan struct{}
	done                  chan struct{}
	stepCh                chan screenFallbackStepReq
	drainCancel           context.CancelFunc
	totalCount            atomic.Int64
	loggedCount           atomic.Int64
	dropped               atomic.Int64
	pendingCap            int           // <=0 defaults to screenFallbackMaxPending
	pruneInterval         time.Duration // <=0 defaults to screenFallbackPruneInterval
	shutdownWait          time.Duration // <=0 defaults to screenFallbackShutdownWait
	notifyCoalesce        time.Duration // <=0 defaults to screenFallbackNotifyCoalesce
	notifyMinInterval     time.Duration // <=0 defaults to screenFallbackNotifyMinInterval
	clockMu               sync.RWMutex
	nowFn                 func() time.Time                     // optional test clock override
	notifyHook            func(userID int64, note notify.Note) // optional test hook
	beforeFlush           func()                               // optional test hook
	afterListAdmins       func()                               // optional test hook
	beforeMilestoneUpdate func() error                         // optional test hook
}

func (t *screenFallbackTracker) init() {
	t.initOnce.Do(func() {
		t.limiter = newTokenRateLimiter(screenFallbackRatePerMin, time.Minute)
		t.mu.Lock()
		if t.seen == nil {
			t.seen = make(map[string]*fallbackDedupEntry)
		}
		if t.pending == nil {
			t.pending = make(map[string]*pendingScreenFallback)
		}
		if t.pendingAlerts == nil {
			t.pendingAlerts = make(map[string]screenFallbackAlert)
		}
		t.mu.Unlock()
	})
}

func (t *screenFallbackTracker) now() time.Time {
	if t != nil {
		t.clockMu.RLock()
		fn := t.nowFn
		t.clockMu.RUnlock()
		if fn != nil {
			return fn()
		}
	}
	return time.Now()
}

func (t *screenFallbackTracker) setNowFn(fn func() time.Time) {
	if t == nil {
		return
	}
	t.clockMu.Lock()
	t.nowFn = fn
	t.clockMu.Unlock()
}

func (t *screenFallbackTracker) maxPending() int {
	if t != nil && t.pendingCap > 0 {
		return t.pendingCap
	}
	return screenFallbackMaxPending
}

func (t *screenFallbackTracker) droppedCount() int64 {
	if t == nil {
		return 0
	}
	return t.dropped.Load()
}

func (t *screenFallbackTracker) pruneEvery() time.Duration {
	if t != nil && t.pruneInterval > 0 {
		return t.pruneInterval
	}
	return screenFallbackPruneInterval
}

func (t *screenFallbackTracker) shutdownTimeout() time.Duration {
	if t != nil && t.shutdownWait > 0 {
		return t.shutdownWait
	}
	return screenFallbackShutdownWait
}

func (t *screenFallbackTracker) coalesceWindow() time.Duration {
	if t != nil && t.notifyCoalesce > 0 {
		return t.notifyCoalesce
	}
	return screenFallbackNotifyCoalesce
}

func (t *screenFallbackTracker) minAlertInterval() time.Duration {
	if t != nil && t.notifyMinInterval > 0 {
		return t.notifyMinInterval
	}
	return screenFallbackNotifyMinInterval
}

// record checks the 10-minute per-shape deduplication window, updates counters,
// and reports whether this event should emit a structured log line along with
// the total count and previously suppressed count for this shape.
func (t *screenFallbackTracker) record(shapeHash string, now time.Time) (shouldLog bool, total int64, suppressed int64) {
	t.init()
	total = t.totalCount.Add(1)

	t.mu.Lock()
	defer t.mu.Unlock()

	if ent, ok := t.seen[shapeHash]; ok {
		if now.Sub(ent.lastLogged) < screenFallbackDedupWindow {
			ent.suppressed++
			return false, total, ent.suppressed
		}
		suppressed = ent.suppressed
		ent.suppressed = 0
		ent.lastLogged = now
		t.loggedCount.Add(1)
		return true, total, suppressed
	}

	if len(t.seen) >= screenFallbackMaxEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range t.seen {
			if now.Sub(v.lastLogged) >= screenFallbackDedupWindow {
				delete(t.seen, k)
				continue
			}
			if oldestKey == "" || v.lastLogged.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.lastLogged
			}
		}
		if len(t.seen) >= screenFallbackMaxEntries && oldestKey != "" {
			delete(t.seen, oldestKey)
		}
	}

	t.seen[shapeHash] = &fallbackDedupEntry{lastLogged: now}
	t.loggedCount.Add(1)
	return true, total, 0
}

func (s *Server) startScreenFallbackWorker() {
	if s == nil || s.store == nil {
		return
	}
	s.screenFallbacks.init()
	s.screenFallbacks.mu.Lock()
	defer s.screenFallbacks.mu.Unlock()
	s.startScreenFallbackWorkerLocked()
}

func (s *Server) startScreenFallbackWorkerLocked() {
	t := &s.screenFallbacks
	if t.started || t.closing {
		return
	}
	drainCtx, drainCancel := context.WithCancel(context.Background())
	wakeCh := make(chan struct{}, 1)
	stopCh := make(chan struct{})
	done := make(chan struct{})
	stepCh := make(chan screenFallbackStepReq)
	interval := t.pruneEvery()

	t.wakeCh = wakeCh
	t.stopCh = stopCh
	t.done = done
	t.stepCh = stepCh
	t.drainCancel = drainCancel
	t.logFn = func() *slog.Logger { return s.log }
	t.unflushedLogged.Store(false)
	t.started = true

	go s.runScreenFallbackWorker(drainCtx, wakeCh, stopCh, stepCh, done, interval)
}

func (t *screenFallbackTracker) logUnflushedIfNeeded(log *slog.Logger) {
	if t == nil {
		return
	}
	t.mu.Lock()
	remShapes := len(t.pending) + t.inFlightShapes
	remHits := t.inFlightHits
	for _, p := range t.pending {
		remHits += p.deltaCount
	}
	if log == nil && t.logFn != nil {
		log = t.logFn()
	}
	t.mu.Unlock()
	if remShapes > 0 && log != nil && t.unflushedLogged.CompareAndSwap(false, true) {
		log.Warn("screen_fallback_shutdown_unflushed",
			"shapes", remShapes,
			"hits", remHits,
		)
	}
}

func (t *screenFallbackTracker) shutdown() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.closing {
		done := t.done
		wait := t.shutdownTimeout()
		cancel := t.drainCancel
		t.mu.Unlock()
		if !waitWorkerDone(done, wait, cancel) {
			t.logUnflushedIfNeeded(nil)
		}
		return
	}
	t.closing = true
	if !t.started {
		t.mu.Unlock()
		t.logUnflushedIfNeeded(nil)
		return
	}
	close(t.stopCh)
	done := t.done
	wait := t.shutdownTimeout()
	cancel := t.drainCancel
	t.mu.Unlock()
	if !waitWorkerDone(done, wait, cancel) {
		t.logUnflushedIfNeeded(nil)
	}
}

// stepForTest flushes pending DB writes and, if the virtual clock has reached
// nextAlertDue, flushes pending alerts (used by tests to avoid sleeping).
func (t *screenFallbackTracker) stepForTest() {
	t.runStepForTest(true)
}

// flushPendingForTest flushes pending DB writes without flushing pending alerts.
func (t *screenFallbackTracker) flushPendingForTest() {
	t.runStepForTest(false)
}

func (t *screenFallbackTracker) runStepForTest(flushAlerts bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	started := t.started
	closing := t.closing
	stepCh := t.stepCh
	stopCh := t.stopCh
	t.mu.Unlock()
	if !started || closing || stepCh == nil {
		return
	}
	reply := make(chan struct{})
	select {
	case stepCh <- screenFallbackStepReq{flushAlerts: flushAlerts, reply: reply}:
		select {
		case <-reply:
		case <-stopCh:
		}
	case <-stopCh:
	}
}

func evictOnePendingLocked(m map[string]*pendingScreenFallback) *pendingScreenFallback {
	var victimKey string
	var victim *pendingScreenFallback
	for k, p := range m {
		if victim == nil ||
			p.deltaCount < victim.deltaCount ||
			(p.deltaCount == victim.deltaCount && p.lastSeenAtMs < victim.lastSeenAtMs) ||
			(p.deltaCount == victim.deltaCount && p.lastSeenAtMs == victim.lastSeenAtMs && k < victimKey) {
			victimKey = k
			victim = p
		}
	}
	if victimKey != "" {
		delete(m, victimKey)
	}
	return victim
}

func (s *Server) enqueueScreenFallback(ev screenFallbackEvent) bool {
	if s == nil || s.store == nil || s.closed.Load() || ev.shapeHash == "" {
		return false
	}
	t := &s.screenFallbacks
	t.init()
	if ev.at.IsZero() {
		ev.at = t.now()
	}
	atMs := ev.at.UnixMilli()
	day := ev.at.UTC().Format("2006-01-02")

	var evicted *pendingScreenFallback
	var droppedTotal int64

	t.mu.Lock()
	if t.closing || s.closed.Load() {
		t.mu.Unlock()
		return false
	}
	if !t.started {
		s.startScreenFallbackWorkerLocked()
	}
	if existing, ok := t.pending[ev.shapeHash]; ok {
		mergeEventIntoPending(existing, ev, atMs, day)
	} else {
		capLimit := t.maxPending()
		for len(t.pending) >= capLimit {
			if v := evictOnePendingLocked(t.pending); v != nil {
				evicted = v
				droppedTotal = t.dropped.Add(1)
			} else {
				break
			}
		}
		p := &pendingScreenFallback{
			shapeHash:     ev.shapeHash,
			agent:         ev.agent,
			agentVersion:  ev.agentVersion,
			rule:          ev.rule,
			failLine:      ev.failLine,
			failIndex:     ev.failIndex,
			failShape:     ev.failShape,
			shapes:        append([]string(nil), ev.shapes...),
			lines:         ev.lines,
			firstSeenAtMs: atMs,
			lastSeenAtMs:  atMs,
			deltaCount:    1,
			dailyDeltas:   map[string]int64{day: 1},
			users:         make(map[int64]int64),
			lastUserID:    ev.userID,
			lastHostID:    ev.hostID,
			lastHostName:  ev.hostName,
		}
		if ev.userID > 0 {
			p.users[ev.userID] = atMs
		}
		t.pending[ev.shapeHash] = p
	}
	wakeCh := t.wakeCh
	t.mu.Unlock()

	if evicted != nil && s.log != nil {
		s.log.Warn("screen_fallback_queue_evicted",
			"evicted_shape_hash", evicted.shapeHash,
			"evicted_count", evicted.deltaCount,
			"agent", evicted.agent,
			"rule", evicted.rule,
			"dropped_total", droppedTotal,
		)
	}

	if wakeCh != nil {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	}
	return true
}

func mergeEventIntoPending(p *pendingScreenFallback, ev screenFallbackEvent, atMs int64, day string) {
	p.deltaCount++
	if p.dailyDeltas == nil {
		p.dailyDeltas = make(map[string]int64)
	}
	p.dailyDeltas[day]++
	if atMs < p.firstSeenAtMs {
		p.firstSeenAtMs = atMs
	}
	if atMs >= p.lastSeenAtMs {
		p.lastSeenAtMs = atMs
		p.failLine = ev.failLine
		p.failIndex = ev.failIndex
		p.failShape = ev.failShape
		p.shapes = append([]string(nil), ev.shapes...)
		p.lines = ev.lines
		p.lastUserID = ev.userID
		p.lastHostID = ev.hostID
		p.lastHostName = ev.hostName
		p.agentVersion = ev.agentVersion
	}
	if ev.userID > 0 {
		if p.users == nil {
			p.users = make(map[int64]int64)
		}
		if prev, ok := p.users[ev.userID]; !ok || atMs > prev {
			p.users[ev.userID] = atMs
		}
	}
}

func (s *Server) mergePendingBatchBackLocked(failed []*pendingScreenFallback) (evicted []*pendingScreenFallback) {
	t := &s.screenFallbacks
	for _, f := range failed {
		if existing, ok := t.pending[f.shapeHash]; ok {
			existing.deltaCount += f.deltaCount
			if f.firstSeenAtMs < existing.firstSeenAtMs {
				existing.firstSeenAtMs = f.firstSeenAtMs
			}
			if f.lastSeenAtMs > existing.lastSeenAtMs {
				existing.lastSeenAtMs = f.lastSeenAtMs
				existing.failLine = f.failLine
				existing.failIndex = f.failIndex
				existing.failShape = f.failShape
				existing.shapes = append([]string(nil), f.shapes...)
				existing.lines = f.lines
				existing.lastUserID = f.lastUserID
				existing.lastHostID = f.lastHostID
				existing.lastHostName = f.lastHostName
				existing.agentVersion = f.agentVersion
			}
			for day, d := range f.dailyDeltas {
				existing.dailyDeltas[day] += d
			}
			for uid, ts := range f.users {
				if prev, ok := existing.users[uid]; !ok || ts > prev {
					existing.users[uid] = ts
				}
			}
		} else {
			t.pending[f.shapeHash] = f
		}
	}
	capLimit := t.maxPending()
	for len(t.pending) > capLimit {
		if v := evictOnePendingLocked(t.pending); v != nil {
			t.dropped.Add(1)
			evicted = append(evicted, v)
		} else {
			break
		}
	}
	return evicted
}

func (t *screenFallbackTracker) scheduleAlertDelayLocked(now time.Time) (delay time.Duration, ok bool) {
	if len(t.pendingAlerts) == 0 {
		t.nextAlertDue = time.Time{}
		return 0, false
	}
	if t.nextAlertDue.IsZero() {
		due := now.Add(t.coalesceWindow())
		if !t.lastAlertSentAt.IsZero() {
			earliest := t.lastAlertSentAt.Add(t.minAlertInterval())
			if earliest.After(due) {
				due = earliest
			}
		}
		t.nextAlertDue = due
	}
	d := t.nextAlertDue.Sub(now)
	if d < 0 {
		d = 0
	}
	return d, true
}

func (s *Server) runScreenFallbackWorker(
	drainCtx context.Context,
	wakeCh <-chan struct{},
	stopCh <-chan struct{},
	stepCh <-chan screenFallbackStepReq,
	done chan<- struct{},
	pruneInterval time.Duration,
) {
	defer close(done)

	var alertTimer *time.Timer
	var alertC <-chan time.Time
	stopAlertTimer := func() {
		if alertTimer != nil {
			alertTimer.Stop()
			alertTimer = nil
			alertC = nil
		}
	}
	defer stopAlertTimer()

	syncAlertTimer := func() {
		s.screenFallbacks.mu.Lock()
		delay, want := s.screenFallbacks.scheduleAlertDelayLocked(s.screenFallbacks.now())
		s.screenFallbacks.mu.Unlock()
		if !want {
			stopAlertTimer()
			return
		}
		if alertTimer != nil {
			return
		}
		alertTimer = time.NewTimer(delay)
		alertC = alertTimer.C
	}

	var retryTimer *time.Timer
	var retryC <-chan time.Time
	armRetryTimer := func() {
		if retryTimer != nil {
			return
		}
		retryTimer = time.NewTimer(screenFallbackRetryDelay)
		retryC = retryTimer.C
	}
	stopRetryTimer := func() {
		if retryTimer != nil {
			retryTimer.Stop()
			retryTimer = nil
			retryC = nil
		}
	}
	defer stopRetryTimer()

	// Enforce retention on startup, then load any retained shapes whose hit_count
	// reached a higher milestone than notified_milestone (e.g. persisted during a
	// previous shutdown) so they are merged into one notification and never lost.
	// If startup loading fails transiently, hourly prunes retry until it succeeds once.
	s.pruneScreenFallbacksOnce(drainCtx)
	startupAlertsLoaded := s.loadPendingAlertsAtStartup(drainCtx)
	syncAlertTimer()

	pruneTicker := time.NewTicker(pruneInterval)
	defer pruneTicker.Stop()

	for {
		select {
		case <-wakeCh:
			ok := s.flushPendingScreenFallbacks(drainCtx)
			if !ok {
				armRetryTimer()
			} else {
				stopRetryTimer()
			}
			syncAlertTimer()
		case <-retryC:
			stopRetryTimer()
			ok := s.flushPendingScreenFallbacks(drainCtx)
			retryAlerts := false
			s.screenFallbacks.mu.Lock()
			due := !s.screenFallbacks.nextAlertDue.IsZero() && !s.screenFallbacks.now().Before(s.screenFallbacks.nextAlertDue)
			hasAlerts := len(s.screenFallbacks.pendingAlerts) > 0
			s.screenFallbacks.mu.Unlock()
			if hasAlerts && due {
				stopAlertTimer()
				retryAlerts = s.flushScreenFallbackAlerts(drainCtx)
			}
			if !ok || retryAlerts {
				armRetryTimer()
			} else {
				syncAlertTimer()
			}
		case <-alertC:
			stopAlertTimer()
			s.screenFallbacks.mu.Lock()
			due := !s.screenFallbacks.nextAlertDue.IsZero() && !s.screenFallbacks.now().Before(s.screenFallbacks.nextAlertDue)
			s.screenFallbacks.mu.Unlock()
			if due {
				if retry := s.flushScreenFallbackAlerts(drainCtx); retry {
					armRetryTimer()
				} else {
					syncAlertTimer()
				}
			} else {
				syncAlertTimer()
			}
		case <-pruneTicker.C:
			s.pruneScreenFallbacksOnce(drainCtx)
			if !startupAlertsLoaded {
				startupAlertsLoaded = s.loadPendingAlertsAtStartup(drainCtx)
				syncAlertTimer()
			}
		case req := <-stepCh:
			stopRetryTimer()
			ok := s.flushPendingScreenFallbacks(drainCtx)
			retryAlerts := false
			if req.flushAlerts {
				s.screenFallbacks.mu.Lock()
				_, want := s.screenFallbacks.scheduleAlertDelayLocked(s.screenFallbacks.now())
				due := want && !s.screenFallbacks.now().Before(s.screenFallbacks.nextAlertDue)
				s.screenFallbacks.mu.Unlock()
				if due {
					stopAlertTimer()
					retryAlerts = s.flushScreenFallbackAlerts(drainCtx)
				}
			}
			if !ok || retryAlerts {
				armRetryTimer()
			} else {
				syncAlertTimer()
			}
			close(req.reply)
		case <-stopCh:
			// Shutdown drains pending counts/samples to SQLite ONLY.
			// Never send alerts or advance notified_milestone during shutdown:
			// unnotified milestones stay persisted as pending and will be merged
			// and delivered on the next startup.
			stopRetryTimer()
			stopAlertTimer()
			for drainCtx.Err() == nil {
				s.flushPendingScreenFallbacks(drainCtx)
				s.screenFallbacks.mu.Lock()
				rem := len(s.screenFallbacks.pending)
				s.screenFallbacks.mu.Unlock()
				if rem == 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			s.screenFallbacks.logUnflushedIfNeeded(s.log)
			return
		}
	}
}

func (s *Server) loadPendingAlertsAtStartup(parent context.Context) bool {
	if s == nil || s.store == nil || parent.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	now := s.screenFallbacks.now()
	rows, err := s.store.ListPendingScreenFallbackAlerts(ctx, now, screenFallbackMaxAge)
	if err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("load pending screen fallback alerts failed", "err", err)
		}
		return false
	}
	if len(rows) == 0 {
		return true
	}
	s.screenFallbacks.mu.Lock()
	for _, r := range rows {
		target := store.ScreenFallbackMilestone(r.HitCount)
		if target <= r.NotifiedMilestone {
			continue
		}
		if existing, ok := s.screenFallbacks.pendingAlerts[r.ShapeHash]; ok && existing.targetMilestone >= target && existing.hitCount >= r.HitCount {
			continue
		}
		s.screenFallbacks.pendingAlerts[r.ShapeHash] = screenFallbackAlert{
			shapeHash:       r.ShapeHash,
			agent:           r.Agent,
			rule:            r.Rule,
			hitCount:        r.HitCount,
			targetMilestone: target,
			at:              time.UnixMilli(r.LastSeenAtMs).UTC(),
		}
	}
	s.screenFallbacks.mu.Unlock()
	return true
}

func (s *Server) pruneScreenFallbacksOnce(parent context.Context) {
	if s == nil || s.store == nil || parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if _, err := s.store.PruneScreenFallbacks(ctx, s.screenFallbacks.now(), screenFallbackMaxAge, screenFallbackMaxPersisted); err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("prune screen fallbacks failed", "err", err)
		}
	}
}

func (s *Server) flushPendingScreenFallbacks(parent context.Context) bool {
	if s == nil || s.store == nil || parent.Err() != nil {
		return true
	}
	t := &s.screenFallbacks
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	t.mu.Lock()
	if len(t.pending) == 0 {
		t.mu.Unlock()
		return true
	}
	batch := make([]*pendingScreenFallback, 0, len(t.pending))
	var batchHits int64
	for _, p := range t.pending {
		batch = append(batch, p)
		batchHits += p.deltaCount
	}
	t.pending = make(map[string]*pendingScreenFallback)
	t.inFlightShapes = len(batch)
	t.inFlightHits = batchHits
	beforeFlush := t.beforeFlush
	t.mu.Unlock()

	if beforeFlush != nil {
		beforeFlush()
	}
	if parent.Err() != nil {
		t.mu.Lock()
		t.inFlightShapes = 0
		t.inFlightHits = 0
		evicted := s.mergePendingBatchBackLocked(batch)
		droppedTotal := t.dropped.Load()
		t.mu.Unlock()
		s.logEvictedPending(evicted, droppedTotal)
		return false
	}

	wait := t.shutdownTimeout()
	drainBudget := max(10*time.Millisecond, wait-min(500*time.Millisecond, wait/4))
	writeTimeout := min(5*time.Second, drainBudget)
	ctx, cancel := context.WithTimeout(parent, writeTimeout)
	defer cancel()

	upserts := make([]store.ScreenFallbackUpsert, 0, len(batch))
	metaByHash := make(map[string]*pendingScreenFallback, len(batch))
	for _, p := range batch {
		// Backfill agent version from local SQLite host capabilities only (never remote SSH).
		if p.agentVersion == "" && p.lastUserID > 0 && p.lastHostID > 0 && p.agent != "" && p.agent != "unknown" && p.agent != "other" {
			p.agentVersion = s.lookupHostAgentVersion(ctx, p.lastUserID, p.lastHostID, p.agent)
		}
		shapesBytes, _ := json.Marshal(p.shapes)
		upserts = append(upserts, store.ScreenFallbackUpsert{
			ShapeHash:     p.shapeHash,
			Agent:         p.agent,
			AgentVersion:  p.agentVersion,
			Rule:          p.rule,
			FailLine:      p.failLine,
			FailIndex:     p.failIndex,
			FailShape:     p.failShape,
			ShapesJSON:    string(shapesBytes),
			Lines:         p.lines,
			FirstSeenAtMs: p.firstSeenAtMs,
			LastSeenAtMs:  p.lastSeenAtMs,
			DeltaCount:    p.deltaCount,
			DailyDeltas:   p.dailyDeltas,
			Users:         p.users,
			LastUserID:    p.lastUserID,
			LastHostID:    p.lastHostID,
			LastHostName:  p.lastHostName,
		})
		metaByHash[p.shapeHash] = p
	}

	results, err := s.store.RecordScreenFallbacks(ctx, upserts)
	if err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("persist screen fallbacks failed", "count", len(batch), "err", err)
		}
		t.mu.Lock()
		t.inFlightShapes = 0
		t.inFlightHits = 0
		evicted := s.mergePendingBatchBackLocked(batch)
		droppedTotal := t.dropped.Load()
		t.mu.Unlock()
		s.logEvictedPending(evicted, droppedTotal)
		return false
	}

	now := t.now()
	t.mu.Lock()
	t.inFlightShapes = 0
	t.inFlightHits = 0
	for _, r := range results {
		target := store.ScreenFallbackMilestone(r.HitCount)
		if target > r.NotifiedMilestone {
			p := metaByHash[r.ShapeHash]
			if p == nil {
				continue
			}
			t.pendingAlerts[r.ShapeHash] = screenFallbackAlert{
				shapeHash:       r.ShapeHash,
				agent:           p.agent,
				rule:            p.rule,
				hitCount:        r.HitCount,
				targetMilestone: target,
				at:              now,
			}
		}
	}
	t.mu.Unlock()
	return true
}

func (s *Server) logEvictedPending(evicted []*pendingScreenFallback, droppedTotal int64) {
	if s == nil || s.log == nil || len(evicted) == 0 {
		return
	}
	for _, v := range evicted {
		s.log.Warn("screen_fallback_queue_evicted",
			"evicted_shape_hash", v.shapeHash,
			"evicted_count", v.deltaCount,
			"agent", v.agent,
			"rule", v.rule,
			"dropped_total", droppedTotal,
		)
	}
}

func (s *Server) requeueAlertsLocked(items []screenFallbackAlert) {
	t := &s.screenFallbacks
	for _, it := range items {
		if cur, ok := t.pendingAlerts[it.shapeHash]; ok {
			if it.hitCount > cur.hitCount {
				cur.hitCount = it.hitCount
			}
			if it.targetMilestone > cur.targetMilestone {
				cur.targetMilestone = it.targetMilestone
			}
			t.pendingAlerts[it.shapeHash] = cur
		} else {
			t.pendingAlerts[it.shapeHash] = it
		}
	}
	// Retry promptly on next retry tick.
	t.nextAlertDue = t.now()
}

// flushScreenFallbackAlerts refreshes live counts from SQLite, fetches recipient
// admins (when notifications are enabled), persists notified_milestone under writeMu,
// and delivers one merged notification outside all locks.
// Returns true if a transient DB failure occurred and the batch was re-queued
// for retry. Never advances notified_milestone while the server is closing or
// when recipient admin lookup fails.
func (s *Server) flushScreenFallbackAlerts(parent context.Context) (retry bool) {
	if s == nil || s.store == nil || s.closed.Load() || parent.Err() != nil {
		return false
	}
	t := &s.screenFallbacks

	// Lock order invariant: ALWAYS acquire writeMu before mu, and NEVER hold
	// either lock while delivering notifications.
	t.writeMu.Lock()
	t.mu.Lock()
	if len(t.pendingAlerts) == 0 {
		t.nextAlertDue = time.Time{}
		t.mu.Unlock()
		t.writeMu.Unlock()
		return false
	}
	items := make([]screenFallbackAlert, 0, len(t.pendingAlerts))
	hashes := make([]string, 0, len(t.pendingAlerts))
	for hash, a := range t.pendingAlerts {
		items = append(items, a)
		hashes = append(hashes, hash)
	}
	t.pendingAlerts = make(map[string]screenFallbackAlert)
	t.nextAlertDue = time.Time{}
	hook := t.notifyHook
	afterAdmins := t.afterListAdmins
	beforeMilestone := t.beforeMilestoneUpdate
	t.mu.Unlock()

	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	// Refresh latest cumulative hit counts from SQLite at send time so alerts
	// held back during the 30-minute throttle always report current DB counts.
	counts, err := s.store.GetScreenFallbackCounts(ctx, hashes)
	if err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("load latest screen fallback counts for alert failed", "err", err)
		}
		t.mu.Lock()
		s.requeueAlertsLocked(items)
		t.mu.Unlock()
		t.writeMu.Unlock()
		return true
	}

	liveItems := make([]screenFallbackAlert, 0, len(items))
	milestones := make(map[string]int64, len(items))
	for _, it := range items {
		st, exists := counts[it.shapeHash]
		if !exists {
			continue // cleared or pruned before delivery
		}
		target := store.ScreenFallbackMilestone(st.HitCount)
		if target <= st.NotifiedMilestone {
			continue
		}
		it.hitCount = st.HitCount
		it.targetMilestone = target
		liveItems = append(liveItems, it)
		milestones[it.shapeHash] = target
	}
	if len(liveItems) == 0 {
		t.writeMu.Unlock()
		return false
	}

	// Never advance notified_milestone if shutdown started before delivery.
	if s.closed.Load() || parent.Err() != nil {
		t.mu.Lock()
		s.requeueAlertsLocked(liveItems)
		t.mu.Unlock()
		t.writeMu.Unlock()
		return false
	}

	// Fetch recipient admins BEFORE advancing milestones so a transient admin-query
	// error requeues the alert instead of falsely marking it notified. When the
	// notification toggle is OFF, still advance milestones without delivering.
	notifyEnabled := s.sysSettings == nil || s.sysSettings.ReplyRefusalNotify()
	wantDeliver := notifyEnabled && (s.notifier != nil || hook != nil)
	var adminIDs []int64
	if wantDeliver {
		ids, err := s.store.ListActiveAdminIDs(ctx)
		if err != nil {
			if parent.Err() == nil && s.log != nil {
				s.log.Warn("list active admins for screen fallback alert failed", "err", err)
			}
			t.mu.Lock()
			s.requeueAlertsLocked(liveItems)
			t.mu.Unlock()
			t.writeMu.Unlock()
			return true
		}
		if afterAdmins != nil {
			afterAdmins()
		}
		adminIDs = ids
	}

	// Re-check shutdown right after admin lookup and before updating milestones
	// so Server.Close() starting while ListActiveAdminIDs was waiting cannot
	// advance notified_milestone without delivering the alert.
	t.mu.Lock()
	if t.closing || s.closed.Load() || parent.Err() != nil {
		s.requeueAlertsLocked(liveItems)
		t.mu.Unlock()
		t.writeMu.Unlock()
		return false
	}
	t.mu.Unlock()

	if beforeMilestone != nil {
		if err := beforeMilestone(); err != nil {
			t.mu.Lock()
			s.requeueAlertsLocked(liveItems)
			t.mu.Unlock()
			t.writeMu.Unlock()
			return true
		}
	}
	updatedHashes, err := s.store.UpdateScreenFallbackNotifiedMilestones(ctx, milestones)
	if err != nil {
		if parent.Err() == nil && s.log != nil {
			s.log.Warn("update screen fallback notified milestones failed", "err", err)
		}
		t.mu.Lock()
		s.requeueAlertsLocked(liveItems)
		t.mu.Unlock()
		t.writeMu.Unlock()
		return true
	}

	// Only notify for shapes whose milestone UPDATE affected > 0 rows.
	// If all updates affected 0 rows (e.g. cleared/pruned), skip delivery and do
	// NOT consume the 30-minute cooldown.
	deliverItems := make([]screenFallbackAlert, 0, len(liveItems))
	for _, it := range liveItems {
		if updatedHashes[it.shapeHash] {
			deliverItems = append(deliverItems, it)
		}
	}
	if len(deliverItems) == 0 {
		t.writeMu.Unlock()
		return false
	}

	now := t.now()
	shouldSend := wantDeliver && len(adminIDs) > 0
	if shouldSend {
		t.mu.Lock()
		t.lastAlertSentAt = now
		t.mu.Unlock()
	}
	t.writeMu.Unlock()

	if !shouldSend {
		return false
	}

	sort.Slice(deliverItems, func(i, j int) bool {
		if deliverItems[i].hitCount != deliverItems[j].hitCount {
			return deliverItems[i].hitCount > deliverItems[j].hitCount
		}
		return deliverItems[i].shapeHash < deliverItems[j].shapeHash
	})

	note := buildScreenFallbackAdminNote(deliverItems, now)
	s.deliverDiagnosticNoteToAdmins(ctx, adminIDs, note, hook)
	return false
}

func buildScreenFallbackAdminNote(items []screenFallbackAlert, now time.Time) notify.Note {
	if len(items) == 1 {
		it := items[0]
		descZh, descEn := screenFallbackRuleDesc(it.rule)
		hitWord := "hits"
		if it.hitCount == 1 {
			hitWord = "hit"
		}
		return notify.Note{
			Title:    fmt.Sprintf("Terminal fallback (%s)", it.agent),
			TitleZh:  fmt.Sprintf("对话页退回终端（%s）", it.agent),
			Body:     fmt.Sprintf("%s · %d %s (%s)", descEn, it.hitCount, hitWord, it.rule),
			BodyZh:   fmt.Sprintf("%s · 累计 %d 次（%s）", descZh, it.hitCount, it.rule),
			Agent:    it.agent,
			URL:      "/admin/audit?tab=fallbacks",
			Tag:      fmt.Sprintf("screen-fallback:%s", it.shapeHash),
			Kind:     "diagnostic",
			At:       now.UnixMilli(),
			Distinct: true,
		}
	}

	const maxShown = 3
	var partsZh, partsEn []string
	var totalHits int64
	for i, it := range items {
		totalHits += it.hitCount
		if i >= maxShown {
			continue
		}
		descZh, descEn := screenFallbackRuleDesc(it.rule)
		partsZh = append(partsZh, fmt.Sprintf("%s：%s（累计 %d 次）", it.agent, descZh, it.hitCount))
		partsEn = append(partsEn, fmt.Sprintf("%s: %s (%d)", it.agent, descEn, it.hitCount))
	}
	bodyZh := strings.Join(partsZh, "；")
	bodyEn := strings.Join(partsEn, "; ")
	if len(items) > maxShown {
		rem := len(items) - maxShown
		bodyZh += fmt.Sprintf("；另有 %d 种形状（共累计 %d 次）", rem, totalHits)
		bodyEn += fmt.Sprintf("; +%d more (%d total hits)", rem, totalHits)
	}
	return notify.Note{
		Title:    fmt.Sprintf("Terminal fallbacks (%d patterns)", len(items)),
		TitleZh:  fmt.Sprintf("对话页退回终端（%d 种形状）", len(items)),
		Body:     bodyEn,
		BodyZh:   bodyZh,
		URL:      "/admin/audit?tab=fallbacks",
		Tag:      "screen-fallback:batch",
		Kind:     "diagnostic",
		At:       now.UnixMilli(),
		Distinct: true,
	}
}

func isBoxDrawingRune(r rune) bool {
	return r >= 0x2500 && r <= 0x257f
}

func isBlockElementRune(r rune) bool {
	return r >= 0x2580 && r <= 0x259f
}

func isShapeSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\u00a0'
}

func isSafeFallbackGlyph(r rune) bool {
	if isBoxDrawingRune(r) { // box drawing ONLY (U+2500..U+257F); block elements fold away
		return true
	}
	switch r {
	case '❯', '›', '▶', '→', '←', '↑', '↓',
		'●', '•', '⏺', '◯', '☐', '☒', '☑', '✔', '✓', '✂', '⚠',
		'·', '…', '⏵', '⏸', '❭':
		return true
	}
	return false
}

func isMenuLeadGlyph(r rune) bool {
	switch r {
	case '❯', '›', '▶', '↑', '↓':
		return true
	}
	return false
}

// foldShapeLine enforces the privacy invariant server-side: every Unicode
// letter/ideograph is folded to 'A', every digit to '9', any contiguous run of
// block elements (U+2580..U+259F, with optional spaces between them) collapses
// into a single '#' without preserving length or internal spaces so QR codes
// and bar charts are never stored, only box-drawing characters (U+2500..U+257F)
// and a fixed UI-symbol whitelist are preserved, all other punctuation folds to
// '#', control characters are stripped, and output is truncated to at most 80
// runes. No raw screen text can ever reach server logs or SQLite.
func foldShapeLine(raw string) string {
	clean := screenFallbackSGRRe.ReplaceAllString(strings.ReplaceAll(raw, "\r", ""), "")
	rs := []rune(clean)
	var b strings.Builder
	b.Grow(min(len(clean), screenFallbackMaxLineRunes*3))
	count := 0
	for i := 0; i < len(rs) && count < screenFallbackMaxLineRunes; {
		r := rs[i]
		switch {
		case isBlockElementRune(r):
			end := i + 1
			for {
				k := end
				for k < len(rs) && (isShapeSpace(rs[k]) || rs[k] < 0x20 || rs[k] == 0x7f) {
					k++
				}
				if k < len(rs) && isBlockElementRune(rs[k]) {
					end = k + 1
					continue
				}
				break
			}
			b.WriteByte('#')
			count++
			i = end
		case isShapeSpace(r):
			b.WriteByte(' ')
			count++
			i++
		case unicode.IsLetter(r):
			b.WriteByte('A')
			count++
			i++
		case unicode.IsNumber(r):
			b.WriteByte('9')
			count++
			i++
		case isSafeFallbackGlyph(r):
			b.WriteRune(r)
			count++
			i++
		case r < 0x20 || r == 0x7f:
			i++
		default:
			b.WriteByte('#')
			count++
			i++
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// isGraphicSymbolOnlyLine reports whether a folded shape line consists solely
// of non-alphanumeric graphic/punctuation symbols (no letters, digits, CJK, or
// their 'A'/'9' placeholders), returning whether it is a graphic-region
// candidate and its whitespace-separated segment count. Pure box-drawing lines
// (U+2500..U+257F) with fewer than 6 segments (horizontal rules, box borders)
// are excluded so standard terminal dialog chrome is never collapsed.
// Matches web/src/terminal/screenFallback.ts isGraphicSymbolOnlyLine exactly.
func isGraphicSymbolOnlyLine(folded string) (candidate bool, segCount int) {
	inSeg := false
	allBoxDrawing := true
	for _, r := range folded {
		if isShapeSpace(r) {
			inSeg = false
			continue
		}
		if r == 'A' || r == '9' || unicode.IsLetter(r) || unicode.IsNumber(r) {
			return false, 0
		}
		if !isBoxDrawingRune(r) {
			allBoxDrawing = false
		}
		if !inSeg {
			segCount++
			inSeg = true
		}
	}
	if segCount == 0 {
		return false, 0
	}
	if allBoxDrawing && segCount < 6 {
		return false, segCount
	}
	return true, segCount
}

// collapseGraphicRegions replaces any graphic-matrix line (a symbol-only
// candidate with >= 6 whitespace-separated segments) or any contiguous run of
// >= 5 symbol-only candidate lines with a single fixed "#" placeholder line,
// discarding width, segment count, and row count so ASCII ('##', '**'), UI-dot
// ('●●'), and Unicode-block ('█▀▄') QR codes or charts can never be
// reconstructed. Also remaps failIndex and collapses failShape consistently.
// Matches web/src/terminal/screenFallback.ts collapseGraphicRegions exactly.
func collapseGraphicRegions(shapes []string, failShape string, failIndex int) ([]string, string, int) {
	n := len(shapes)
	cands := make([]bool, n)
	segs := make([]int, n)
	for i, line := range shapes {
		cands[i], segs[i] = isGraphicSymbolOnlyLine(line)
	}
	trigger := make([]bool, n)
	for i := 0; i < n; {
		if !cands[i] {
			i++
			continue
		}
		j := i + 1
		for j < n && cands[j] {
			j++
		}
		if j-i >= 5 {
			for k := i; k < j; k++ {
				trigger[k] = true
			}
		} else {
			for k := i; k < j; k++ {
				if segs[k] >= 6 {
					trigger[k] = true
				}
			}
		}
		i = j
	}

	out := make([]string, 0, n)
	newFailIndex := -1
	newFailShape := failShape
	for i := 0; i < n; {
		if trigger[i] {
			j := i + 1
			for j < n && trigger[j] {
				j++
			}
			outIdx := len(out)
			out = append(out, "#")
			if failIndex >= i && failIndex < j {
				newFailIndex = outIdx
				newFailShape = "#"
			}
			i = j
			continue
		}
		if failIndex == i {
			newFailIndex = len(out)
		}
		out = append(out, shapes[i])
		i++
	}
	if cand, sc := isGraphicSymbolOnlyLine(newFailShape); cand && sc >= 6 {
		newFailShape = "#"
	}
	return out, newFailShape, newFailIndex
}

// coarsenShapeLine reduces a folded shape line to a layout-level signature
// matching web/src/terminal/screenFallback.ts coarsenShapeLine byte-for-byte:
//   - leading indentation collapses to presence (" ") vs absence ("")
//   - leading menu number prefix (optional cursor/arrow glyphs + 1-2 digits + '#')
//     is preserved as "9#" so option rows stay recognizable
//   - runs of 'A'/'9' with spaces between them merge into a single 'A'
//   - runs of identical box-drawing/block characters (U+2500..U+259F) merge into one
//   - runs of '#' merge into a single '#'
//   - remaining internal whitespace collapses to a single space
func coarsenShapeLine(folded string) string {
	trimmedEnd := strings.TrimRight(folded, " ")
	if trimmedEnd == "" {
		return ""
	}
	hasIndent := strings.HasPrefix(trimmedEnd, " ")
	rest := strings.TrimLeft(trimmedEnd, " ")
	if rest == "" {
		return ""
	}

	rs := []rune(rest)
	var b strings.Builder
	b.Grow(len(rest) + 1)
	if hasIndent {
		b.WriteByte(' ')
	}
	i := 0

	// Check for optional leading menu cursor/arrow glyphs followed by 1-2 digits + '#'.
	probe := 0
	var leadGlyphs []rune
	for probe < len(rs) && isMenuLeadGlyph(rs[probe]) {
		g := rs[probe]
		next := probe + 1
		for next < len(rs) && rs[next] == ' ' {
			next++
		}
		if next == probe+1 {
			break
		}
		leadGlyphs = append(leadGlyphs, g)
		probe = next
	}
	digits := 0
	for probe+digits < len(rs) && rs[probe+digits] == '9' {
		digits++
	}
	if digits >= 1 && digits <= 2 &&
		probe+digits < len(rs) &&
		rs[probe+digits] == '#' &&
		(probe+digits+1 == len(rs) || rs[probe+digits+1] == ' ') {
		for _, g := range leadGlyphs {
			b.WriteRune(g)
			b.WriteByte(' ')
		}
		b.WriteString("9#")
		i = probe + digits + 1
		if i < len(rs) && rs[i] == ' ' {
			for i < len(rs) && rs[i] == ' ' {
				i++
			}
			if i < len(rs) {
				b.WriteByte(' ')
			}
		}
	}

	for i < len(rs) {
		r := rs[i]
		switch {
		case r == 'A' || r == '9':
			end := i + 1
			for {
				k := end
				for k < len(rs) && rs[k] == ' ' {
					k++
				}
				if k < len(rs) && (rs[k] == 'A' || rs[k] == '9') {
					end = k + 1
					continue
				}
				break
			}
			b.WriteByte('A')
			i = end
		case isBoxDrawingRune(r):
			b.WriteRune(r)
			i++
			for i < len(rs) && rs[i] == r {
				i++
			}
		case r == '#':
			b.WriteByte('#')
			i++
			for i < len(rs) && rs[i] == '#' {
				i++
			}
		case r == ' ':
			for i < len(rs) && rs[i] == ' ' {
				i++
			}
			if i < len(rs) {
				b.WriteByte(' ')
			}
		default:
			b.WriteRune(r)
			i++
		}
	}
	return b.String()
}

// coarseFallbackSignature builds the canonical coarse grouping signature
// matching web/src/terminal/screenFallback.ts coarseFallbackSignature:
// agent + rule + coarsened fail_shape + first-appearance-deduplicated coarsened
// last 12 non-blank screen shape lines.
func coarseFallbackSignature(agent, rule, failShape string, shapes []string) string {
	nonBlank := make([]string, 0, len(shapes))
	for _, s := range shapes {
		if strings.TrimSpace(s) != "" {
			nonBlank = append(nonBlank, s)
		}
	}
	start := 0
	if len(nonBlank) > screenFallbackCoarseTailLines {
		start = len(nonBlank) - screenFallbackCoarseTailLines
	}
	tail := nonBlank[start:]

	seen := make(map[string]struct{}, len(tail))
	deduped := make([]string, 0, len(tail))
	for _, line := range tail {
		c := coarsenShapeLine(line)
		if c == "" {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		deduped = append(deduped, c)
	}

	var b strings.Builder
	b.WriteString(agent)
	b.WriteByte('\n')
	b.WriteString(rule)
	b.WriteByte('\n')
	b.WriteString(coarsenShapeLine(failShape))
	for _, line := range deduped {
		b.WriteByte('\n')
		b.WriteString(line)
	}
	return b.String()
}

func screenFallbackShapeHash(agent, rule, failShape string, shapes []string) string {
	sig := coarseFallbackSignature(agent, rule, failShape, shapes)
	sum := sha256.Sum256([]byte(sig))
	return hex.EncodeToString(sum[:])[:16]
}

func whitelistFallbackToken(s string, allowed map[string]struct{}) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if _, ok := allowed[s]; ok {
		return s
	}
	return "other"
}

func isValidShapeHash(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func screenFallbackSummaryFromRow(r store.ScreenFallbackRow) ScreenFallbackSummary {
	failShape := foldShapeLine(r.FailShape)
	if cand, sc := isGraphicSymbolOnlyLine(failShape); cand && sc >= 6 {
		failShape = "#"
	}
	return ScreenFallbackSummary{
		ShapeHash:    r.ShapeHash,
		Agent:        r.Agent,
		AgentVersion: r.AgentVersion,
		Rule:         r.Rule,
		FailLine:     r.FailLine,
		FailIndex:    r.FailIndex,
		FailShape:    failShape,
		Lines:        r.Lines,
		FirstSeenAt:  time.UnixMilli(r.FirstSeenAtMs).UTC(),
		LastSeenAt:   time.UnixMilli(r.LastSeenAtMs).UTC(),
		HitCount:     r.HitCount,
		UserCount:    r.UserCount,
		LastUserID:   r.LastUserID,
		LastHostID:   r.LastHostID,
		LastHostName: r.LastHostName,
	}
}

func decodeFoldedShapes(shapesJSON string) []string {
	var raw []string
	if strings.TrimSpace(shapesJSON) != "" {
		_ = json.Unmarshal([]byte(shapesJSON), &raw)
	}
	maxN := min(len(raw), screenFallbackMaxShapes)
	out := make([]string, 0, maxN)
	for _, line := range raw[:maxN] {
		out = append(out, foldShapeLine(line))
	}
	return out
}

func (s *Server) apiScreenFallback(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in required")
		return
	}
	s.screenFallbacks.init()
	now := s.screenFallbacks.now()
	if ok, retry := s.screenFallbacks.limiter.allow(u.ID, now); !ok {
		secs := max(1, int(retry.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many screen fallback reports; try again later")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, screenFallbackMaxBodyBytes)
	dec := json.NewDecoder(r.Body)
	var req screenFallbackReq
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "fallback report exceeds size limit")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	// Reject trailing garbage beyond the JSON object.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}

	agent := whitelistFallbackToken(req.Agent, knownFallbackAgents)
	rule := whitelistFallbackToken(req.Rule, knownFallbackRules)
	lines := req.Lines
	if lines < 0 {
		lines = 0
	} else if lines > 10000 {
		lines = 10000
	}
	failLine := req.FailLine
	if failLine < -1 {
		failLine = -1
	} else if failLine > 10000 {
		failLine = 10000
	}
	failShape := foldShapeLine(req.FailShape)

	maxShapes := min(len(req.Shapes), screenFallbackMaxShapes)
	shapes := make([]string, 0, maxShapes)
	for _, sh := range req.Shapes[:maxShapes] {
		shapes = append(shapes, foldShapeLine(sh))
	}

	failIndex := -1
	if req.FailIndex != nil && *req.FailIndex >= 0 && *req.FailIndex < len(shapes) {
		failIndex = *req.FailIndex
	}
	shapes, failShape, failIndex = collapseGraphicRegions(shapes, failShape, failIndex)

	shapeHash := screenFallbackShapeHash(agent, rule, failShape, shapes)

	// Resolve host metadata strictly from in-memory owned session (never remote commands).
	var hostID int64
	var hostName string
	if sid := strings.TrimSpace(req.SessionID); sid != "" && s.terms != nil {
		if sess, err := s.resolveWorkSession(u.ID, sid); err == nil && sess != nil {
			hostID = sess.HostID
			hostName = truncateUTF8Bytes(redactRefusalText(strings.TrimSpace(sess.HostName)), 255)
		}
	}

	shouldLog, total, suppressed := s.screenFallbacks.record(shapeHash, now)
	if shouldLog && s.log != nil {
		s.log.Info("screen_fallback",
			"agent", agent,
			"lines", lines,
			"rule", rule,
			"fail_line", failLine,
			"fail_index", failIndex,
			"fail_shape", failShape,
			"shape_hash", shapeHash,
			"shapes", shapes,
			"user_id", u.ID,
			"count", total,
			"suppressed", suppressed,
		)
	}

	// Always enqueue for DB hit counting regardless of 10-minute log deduplication.
	s.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: shapeHash,
		agent:     agent,
		rule:      rule,
		failLine:  failLine,
		failIndex: failIndex,
		failShape: failShape,
		shapes:    shapes,
		lines:     lines,
		userID:    u.ID,
		hostID:    hostID,
		hostName:  hostName,
		at:        now,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"deduped":    !shouldLog,
		"shape_hash": shapeHash,
	})
}

// GET /api/admin/screen-fallbacks: returns retained screen fallback shape
// summaries from SQLite (90-day retention, max 1000 shapes) with optional
// agent/rule filters and facet counts (admin only).
func (s *Server) apiAdminScreenFallbacks(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"records":        []ScreenFallbackSummary{},
			"total":          0,
			"total_hits":     int64(0),
			"dropped":        s.screenFallbacks.droppedCount(),
			"by_rule":        map[string]int{},
			"by_agent":       map[string]int{},
			"agents":         []string{},
			"rules":          []string{},
			"retention_days": int(screenFallbackMaxAge / (24 * time.Hour)),
			"max_records":    screenFallbackMaxPersisted,
		})
		return
	}
	rows, err := s.store.ListScreenFallbacks(r.Context(), store.ScreenFallbackFilter{Limit: screenFallbackMaxPersisted}, screenFallbackMaxAge, s.screenFallbacks.now())
	if err != nil {
		if s.log != nil {
			s.log.Warn("list screen fallbacks from db failed", "err", err)
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load screen fallback records")
		return
	}

	q := r.URL.Query()
	filterAgent := strings.TrimSpace(q.Get("agent"))
	filterRule := strings.TrimSpace(q.Get("rule"))

	byRule := make(map[string]int)
	byAgent := make(map[string]int)
	var totalHits int64
	filtered := make([]ScreenFallbackSummary, 0, len(rows))
	for _, row := range rows {
		sum := screenFallbackSummaryFromRow(row)
		totalHits += sum.HitCount
		if sum.Rule != "" {
			byRule[sum.Rule]++
		}
		if sum.Agent != "" {
			byAgent[sum.Agent]++
		}
		if filterAgent != "" && sum.Agent != filterAgent {
			continue
		}
		if filterRule != "" && sum.Rule != filterRule {
			continue
		}
		filtered = append(filtered, sum)
	}

	agents := make([]string, 0, len(byAgent))
	for a := range byAgent {
		agents = append(agents, a)
	}
	sort.Strings(agents)
	rules := make([]string, 0, len(byRule))
	for rl := range byRule {
		rules = append(rules, rl)
	}
	sort.Strings(rules)

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"records":        filtered,
		"total":          len(rows),
		"total_hits":     totalHits,
		"dropped":        s.screenFallbacks.droppedCount(),
		"by_rule":        byRule,
		"by_agent":       byAgent,
		"agents":         agents,
		"rules":          rules,
		"retention_days": int(screenFallbackMaxAge / (24 * time.Hour)),
		"max_records":    screenFallbackMaxPersisted,
	})
}

// GET /api/admin/screen-fallbacks/{hash}: returns one retained fallback shape
// including full-screen folded shapes and 14-day daily counts (admin only).
func (s *Server) apiAdminScreenFallbackDetail(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	if !isValidShapeHash(hash) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid shape hash")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusNotFound, "not_found", "screen fallback record not found")
		return
	}
	row, daily, err := s.store.GetScreenFallback(r.Context(), hash, screenFallbackMaxAge, screenFallbackDailyDays, s.screenFallbacks.now())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "screen fallback record not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load screen fallback record")
		return
	}
	shapes := decodeFoldedShapes(row.ShapesJSON)
	sum := screenFallbackSummaryFromRow(*row)
	if sum.FailIndex < 0 || sum.FailIndex >= len(shapes) {
		sum.FailIndex = -1
	}
	shapes, sum.FailShape, sum.FailIndex = collapseGraphicRegions(shapes, sum.FailShape, sum.FailIndex)
	detail := ScreenFallbackDetail{
		ScreenFallbackSummary: sum,
		Shapes:                shapes,
		Daily:                 daily,
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, detail)
}

// GET /api/admin/screen-fallbacks/{hash}/export: exports one fallback shape as
// a privacy-safe JSON test case fixture (admin only).
func (s *Server) apiAdminExportScreenFallback(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	if !isValidShapeHash(hash) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid shape hash")
		return
	}
	if s.store == nil {
		writeError(w, http.StatusNotFound, "not_found", "screen fallback record not found")
		return
	}
	row, daily, err := s.store.GetScreenFallback(r.Context(), hash, screenFallbackMaxAge, screenFallbackDailyDays, s.screenFallbacks.now())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "screen fallback record not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load screen fallback record")
		return
	}
	shapes := decodeFoldedShapes(row.ShapesJSON)
	failIndex := row.FailIndex
	if failIndex < 0 || failIndex >= len(shapes) {
		failIndex = -1
	}
	failShape := foldShapeLine(row.FailShape)
	shapes, failShape, failIndex = collapseGraphicRegions(shapes, failShape, failIndex)
	exp := ScreenFallbackExport{
		Format:       "corral-screen-fallback-v1",
		ShapeHash:    row.ShapeHash,
		Agent:        row.Agent,
		AgentVersion: row.AgentVersion,
		Rule:         row.Rule,
		Lines:        row.Lines,
		FailLine:     row.FailLine,
		FailIndex:    failIndex,
		FailShape:    failShape,
		Shapes:       shapes,
		FirstSeenAt:  time.UnixMilli(row.FirstSeenAtMs).UTC(),
		LastSeenAt:   time.UnixMilli(row.LastSeenAtMs).UTC(),
		HitCount:     row.HitCount,
		Daily:        daily,
	}
	payload, err := json.MarshalIndent(exp, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to encode fallback fixture")
		return
	}
	payload = append(payload, '\n')
	filename := fmt.Sprintf("screen-fallback-%s-%s-%s.json",
		sanitizeFilenameToken(row.Agent),
		sanitizeFilenameToken(row.Rule),
		sanitizeFilenameToken(row.ShapeHash),
	)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

// DELETE /api/admin/screen-fallbacks: clears all persisted screen fallback
// shapes and pending writes, recording an audit log entry (admin only).
func (s *Server) apiAdminClearScreenFallbacks(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.clearScreenFallbacks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to clear screen fallback records")
		return
	}
	s.audit(r, "admin.screen_fallbacks_clear", "screen_fallbacks", map[string]any{"deleted": deleted})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

// clearScreenFallbacks waits for any in-flight batch, so it cannot re-insert
// cleared rows, and drops in-memory state only once the DB clear succeeded.
func (s *Server) clearScreenFallbacks(ctx context.Context) (int64, error) {
	t := &s.screenFallbacks
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	var deleted int64
	if s.store != nil {
		n, err := s.store.ClearScreenFallbacks(ctx)
		if err != nil {
			return 0, err
		}
		deleted = n
	}
	t.mu.Lock()
	clear(t.pending)
	clear(t.pendingAlerts)
	clear(t.seen)
	t.nextAlertDue = time.Time{}
	t.mu.Unlock()
	return deleted, nil
}
