package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	screenFallbackMaxBodyBytes = 8 << 10 // 8 KiB hard cap on request body
	screenFallbackMaxShapes    = 30      // max line-shape entries accepted
	screenFallbackMaxLineRunes = 80      // max runes per shape line
	screenFallbackRatePerMin   = 30      // per-user per-minute rate limit
	screenFallbackDedupWindow  = 10 * time.Minute
	screenFallbackMaxEntries   = 1024
)

var (
	screenFallbackSafeTokenRe = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
	screenFallbackSGRRe       = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
)

type screenFallbackReq struct {
	Agent     string   `json:"agent"`
	Lines     int      `json:"lines"`
	Rule      string   `json:"rule"`
	FailLine  int      `json:"fail_line"`
	FailShape string   `json:"fail_shape"`
	Shapes    []string `json:"shapes"`
}

type fallbackDedupEntry struct {
	lastLogged time.Time
	suppressed int64
}

type screenFallbackTracker struct {
	initOnce    sync.Once
	limiter     *tokenRateLimiter
	mu          sync.Mutex
	seen        map[string]*fallbackDedupEntry
	totalCount  atomic.Int64
	loggedCount atomic.Int64
	nowFn       func() time.Time // optional test clock override
}

func (t *screenFallbackTracker) init() {
	t.initOnce.Do(func() {
		t.limiter = newTokenRateLimiter(screenFallbackRatePerMin, time.Minute)
		t.seen = make(map[string]*fallbackDedupEntry)
	})
}

func (t *screenFallbackTracker) now() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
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
		// Evict expired entries first; if still full, evict oldest.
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

func isSafeFallbackGlyph(r rune) bool {
	if r >= 0x2500 && r <= 0x259f { // box drawing & block elements
		return true
	}
	switch r {
	case '❯', '›', '▶', '→', '←', '↑', '↓',
		'●', '•', '⏺', '◯', '☐', '☒', '☑', '✔', '✓', '✂', '⚠',
		'·', '…', '⏵', '⏸', '❭':
		return true
	}
	return r >= 0x21 && r <= 0x7e
}

// foldShapeLine enforces the privacy invariant server-side: every Unicode
// letter/ideograph is folded to 'A', every digit to '9', box-drawing/UI/ASCII
// punctuation is preserved, control characters are stripped, and output is
// truncated to at most 80 runes. No raw screen text can ever reach server logs.
func foldShapeLine(raw string) string {
	clean := screenFallbackSGRRe.ReplaceAllString(strings.ReplaceAll(raw, "\r", ""), "")
	var b strings.Builder
	b.Grow(min(len(clean), screenFallbackMaxLineRunes*3))
	count := 0
	for _, r := range clean {
		if count >= screenFallbackMaxLineRunes {
			break
		}
		switch {
		case r == ' ' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsLetter(r):
			b.WriteByte('A')
		case unicode.IsNumber(r):
			b.WriteByte('9')
		case isSafeFallbackGlyph(r):
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteByte('#')
		}
		count++
	}
	return strings.TrimRight(b.String(), " ")
}

func sanitizeFallbackToken(s, fallback string, maxLen int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	if screenFallbackSafeTokenRe.MatchString(s) {
		return s
	}
	return fallback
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

	agent := sanitizeFallbackToken(req.Agent, "unknown", 24)
	rule := sanitizeFallbackToken(req.Rule, "unknown", 64)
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

	h := sha256.New()
	h.Write([]byte(agent))
	h.Write([]byte{'\n'})
	h.Write([]byte(rule))
	h.Write([]byte{'\n'})
	h.Write([]byte(failShape))
	for _, sh := range shapes {
		h.Write([]byte{'\n'})
		h.Write([]byte(sh))
	}
	shapeHash := hex.EncodeToString(h.Sum(nil))[:16]

	shouldLog, total, suppressed := s.screenFallbacks.record(shapeHash, now)
	if shouldLog && s.log != nil {
		s.log.Info("screen_fallback",
			"agent", agent,
			"lines", lines,
			"rule", rule,
			"fail_line", failLine,
			"fail_shape", failShape,
			"shape_hash", shapeHash,
			"shapes", shapes,
			"user_id", u.ID,
			"count", total,
			"suppressed", suppressed,
		)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"deduped":    !shouldLog,
		"shape_hash": shapeHash,
	})
}
