package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

type sfTestClock struct {
	mu sync.Mutex
	t  time.Time
}

func newSFTestClock(t0 time.Time) *sfTestClock {
	return &sfTestClock{t: t0}
}

// clearOfMidnight gives a start for a test clock that moves on by minutes
// and then reads a count kept per day: t itself, or earlier when ten
// minutes later it would be another day, in UTC or in local time. (Not
// much earlier: a sign-in an hour old by the real clock has lapsed.)
func clearOfMidnight(t time.Time) time.Time {
	sameDay := func(a, b time.Time) bool { return a.Format(time.DateOnly) == b.Format(time.DateOnly) }
	for {
		later := t.Add(10 * time.Minute)
		if sameDay(t.UTC(), later.UTC()) && sameDay(t.Local(), later.Local()) {
			return t
		}
		t = t.Add(-10 * time.Minute)
	}
}

func (c *sfTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *sfTestClock) add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

func TestScreenFallbackEndpointAuthPrivacyDedupRateLimitAndSizeCap(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, noTimeLogOpts))

	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)

	admin := h.admin()
	member := h.member(admin, "bob")

	// 1. Unauthenticated request must be rejected with 401.
	anon := &client{h: h}
	r := anon.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent": "claude",
		"lines": 15,
		"rule":  "review_bad_tail",
	})
	mustStatus(t, r, 401, "unauthenticated screen-fallback")
	if logBuf.Len() != 0 {
		t.Fatalf("unauthenticated request must not write logs: %s", logBuf.String())
	}

	// 2. Signed-in request writes structured `screen_fallback` log and server-side
	// re-folds any raw text/secrets/CJK/digits to A/9 truncated to 80 runes.
	longRaw := "──── 秘密项目 SecretToken12345 " + strings.Repeat("文字abc999", 20) + " ─"
	r = admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      18,
		"rule":       "review_bad_tail",
		"fail_line":  17,
		"fail_index": 1,
		"fail_shape": "SecretPassword42 中文内容",
		"shapes": []string{
			"❯ 1. Submit answers",
			longRaw,
		},
	})
	mustStatus(t, r, 200, "first signed-in screen-fallback")
	body := r.json()
	if body["ok"] != true || body["deduped"] != false {
		t.Fatalf("unexpected first response: %+v", body)
	}
	hash1, _ := body["shape_hash"].(string)
	if len(hash1) != 16 {
		t.Fatalf("expected 16-char shape_hash, got %q", hash1)
	}
	log1 := logBuf.String()
	if !strings.Contains(log1, "msg=screen_fallback") || !strings.Contains(log1, "agent=claude") || !strings.Contains(log1, "rule=review_bad_tail") || !strings.Contains(log1, "shape_hash="+hash1) {
		t.Fatalf("missing structured fields in log: %s", log1)
	}
	for _, forbidden := range []string{"Secret", "Password", "42", "中文", "秘密", "Submit", "12345", "文字"} {
		if strings.Contains(log1, forbidden) {
			t.Fatalf("raw screen text %q leaked into screen_fallback log: %s", forbidden, log1)
		}
	}
	if !strings.Contains(log1, "AAAAAAAAAAAAAA99 AAAA") {
		t.Fatalf("expected folded fail_shape in log: %s", log1)
	}
	// Verify 80-rune truncation.
	if got := foldShapeLine(longRaw); len([]rune(got)) > 80 {
		t.Fatalf("foldShapeLine exceeded 80 runes: %d (%q)", len([]rune(got)), got)
	}

	// 3. Duplicate shape within 10 minutes is deduplicated (no second log line),
	// while total counter increments.
	logBuf.Reset()
	clk.add(5 * time.Minute)
	r = member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      18,
		"rule":       "review_bad_tail",
		"fail_line":  17,
		"fail_index": 1,
		"fail_shape": "OtherTestValue77 别的字啊",
		"shapes": []string{
			"❯ 1. Submit answers",
			longRaw,
		},
	})
	mustStatus(t, r, 200, "deduped screen-fallback")
	if r.json()["deduped"] != true {
		t.Fatalf("expected deduped=true within 10m window, got %+v", r.json())
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected no log output for deduped shape within 10m: %s", logBuf.String())
	}
	if got := h.srv.screenFallbacks.totalCount.Load(); got != 2 {
		t.Fatalf("totalCount = %d, want 2", got)
	}
	if got := h.srv.screenFallbacks.loggedCount.Load(); got != 1 {
		t.Fatalf("loggedCount = %d, want 1", got)
	}

	// 4. After 10 minutes elapse, same shape logs again with suppressed=1.
	clk.add(5*time.Minute + time.Second)
	r = member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      18,
		"rule":       "review_bad_tail",
		"fail_line":  17,
		"fail_index": 1,
		"fail_shape": "SecretPassword42 中文内容",
		"shapes": []string{
			"❯ 1. Submit answers",
			longRaw,
		},
	})
	mustStatus(t, r, 200, "post-window screen-fallback")
	if r.json()["deduped"] != false {
		t.Fatalf("expected deduped=false after 10m window, got %+v", r.json())
	}
	if !strings.Contains(logBuf.String(), "msg=screen_fallback") || !strings.Contains(logBuf.String(), "suppressed=1") {
		t.Fatalf("expected suppressed=1 after window expiry, got: %s", logBuf.String())
	}

	// 5. Oversized payload (> 8 KiB) must be rejected with 413 payload_too_large.
	hugeShapes := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		hugeShapes = append(hugeShapes, strings.Repeat("A", 80))
	}
	r = admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":  "claude",
		"lines":  200,
		"rule":   "no_matching_dialog",
		"shapes": hugeShapes,
	})
	mustStatus(t, r, 413, "oversized screen-fallback")
	if r.code() != "payload_too_large" {
		t.Fatalf("expected payload_too_large, got %q", r.code())
	}

	// 6. Per-user per-minute rate limit: 30 requests/min allowed, 31st -> 429;
	// another user is unaffected.
	clk.add(2 * time.Minute)
	for i := 0; i < screenFallbackRatePerMin; i++ {
		r = admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
			"agent": "claude",
			"lines": i + 1,
			"rule":  "no_matching_dialog",
		})
		mustStatus(t, r, 200, "within rate limit")
	}
	r = admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent": "claude",
		"lines": 99,
		"rule":  "no_matching_dialog",
	})
	mustStatus(t, r, 429, "exceeded per-user rate limit")
	if r.code() != "rate_limited" {
		t.Fatalf("expected rate_limited, got %q", r.code())
	}
	// Different user still succeeds.
	r = member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent": "codex",
		"lines": 10,
		"rule":  "no_matching_dialog",
	})
	mustStatus(t, r, 200, "other user unaffected by admin rate limit")
}

func TestScreenFallbackStrictWhitelistAndRuleDedupBypass(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, noTimeLogOpts))

	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)

	admin := h.admin()

	// Item 6a: punctuation-only secrets and path punctuation (./_) must be folded to '#'.
	if got := foldShapeLine("!@#$%^&*./_-+=?"); got != "###############" {
		t.Fatalf("foldShapeLine punctuation = %q, want %q", got, "###############")
	}
	if got := foldShapeLine("❯ 1. ./_secret/path"); got != "❯ 9# ###AAAAAA#AAAA" {
		t.Fatalf("foldShapeLine path = %q, want %q", got, "❯ 9# ###AAAAAA#AAAA")
	}

	// Item 6b: unknown agent and rule values must be coerced to "other" and never logged verbatim.
	r1 := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "secret-agent-x",
		"lines":      12,
		"rule":       "prod-api-key-1234",
		"fail_line":  11,
		"fail_shape": "!@#$%^&* ./_",
		"shapes":     []string{"❯ 1. !@#$%^&*"},
	})
	mustStatus(t, r1, 200, "first unknown-rule fallback")
	b1 := r1.json()
	if b1["deduped"] != false {
		t.Fatalf("expected deduped=false for first request, got %+v", b1)
	}
	log1 := logBuf.String()
	for _, forbidden := range []string{"prod-api-key-1234", "secret-agent-x", "!@#$%^&*", "./_"} {
		if strings.Contains(log1, forbidden) {
			t.Fatalf("forbidden raw value %q leaked into log: %s", forbidden, log1)
		}
	}
	if !strings.Contains(log1, "agent=other") || !strings.Contains(log1, "rule=other") {
		t.Fatalf("expected agent=other and rule=other in log, got: %s", log1)
	}

	// Item 7: changing arbitrary rule strings with the same shapes must NOT bypass deduplication.
	logBuf.Reset()
	r2 := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "another-arbitrary-agent",
		"lines":      12,
		"rule":       "bypass-rule-attempt-999",
		"fail_line":  11,
		"fail_shape": "!@#$%^&* ./_",
		"shapes":     []string{"❯ 1. !@#$%^&*"},
	})
	mustStatus(t, r2, 200, "second unknown-rule fallback")
	b2 := r2.json()
	if b2["shape_hash"] != b1["shape_hash"] {
		t.Fatalf("expected identical shape_hash for whitelisted-to-other fields: got %v vs %v", b2["shape_hash"], b1["shape_hash"])
	}
	if b2["deduped"] != true {
		t.Fatalf("expected deduped=true when only arbitrary rule/agent changed, got %+v", b2)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected zero additional log output on deduped request, got: %s", logBuf.String())
	}

	// Verify 1024-entry dedup table cap is still enforced.
	var tr screenFallbackTracker
	for i := 0; i < screenFallbackMaxEntries+50; i++ {
		tr.record(strings.Repeat("a", 8)+string(rune('0'+i%10))+string(rune('a'+(i/10)%26))+string(rune('A'+(i/260)%26)), clk.now())
	}
	tr.mu.Lock()
	gotLen := len(tr.seen)
	tr.mu.Unlock()
	if gotLen > screenFallbackMaxEntries {
		t.Fatalf("dedup map exceeded cap: %d > %d", gotLen, screenFallbackMaxEntries)
	}
}

// noTimeLogOpts drops the timestamp from captured logs: the leak checks above
// look for digit strings such as "42", which a time like 08:35:42 would match.
var noTimeLogOpts = &slog.HandlerOptions{
	Level: slog.LevelInfo,
	ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	},
}

// TestScreenFallbackCoarseSignatureSharedFixture verifies Go matches the exact
// shared fixture also tested by web/scripts/test-screen-fallback.mjs (TS).
func TestScreenFallbackCoarseSignatureSharedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "screen_fallback_coarse_cases.json"))
	if err != nil {
		t.Fatalf("read shared coarse fixture: %v", err)
	}
	var fx struct {
		Lines []struct {
			Name   string `json:"name"`
			Folded string `json:"folded"`
			Want   string `json:"want"`
		} `json:"lines"`
		Signatures []struct {
			Name          string   `json:"name"`
			Agent         string   `json:"agent"`
			Rule          string   `json:"rule"`
			FailShape     string   `json:"fail_shape"`
			Shapes        []string `json:"shapes"`
			WantSignature string   `json:"want_signature"`
		} `json:"signatures"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal shared coarse fixture: %v", err)
	}
	for _, tc := range fx.Lines {
		if got := coarsenShapeLine(tc.Folded); got != tc.Want {
			t.Errorf("coarsenShapeLine(%s: %q) = %q, want %q", tc.Name, tc.Folded, got, tc.Want)
		}
	}
	for _, tc := range fx.Signatures {
		if got := coarseFallbackSignature(tc.Agent, tc.Rule, tc.FailShape, tc.Shapes); got != tc.WantSignature {
			t.Errorf("coarseFallbackSignature(%s) =\n%q\nwant:\n%q", tc.Name, got, tc.WantSignature)
		}
	}
}

// foldNonBlankLines mirrors screenFallback.ts tail folding for real captured fixtures.
func foldNonBlankLines(screen string, maxLines int) []string {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n")
	nonBlank := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		if strings.TrimSpace(l) != "" {
			nonBlank = append(nonBlank, foldShapeLine(l))
		}
	}
	if len(nonBlank) > maxLines {
		nonBlank = nonBlank[len(nonBlank)-maxLines:]
	}
	return nonBlank
}

// TestScreenFallbackCoarseGroupingRealFixtures uses real terminal screen captures
// from internal/convo/testdata to verify that variations in wording, body line
// count, option count (2 vs 4), and terminal width (60 vs 120) collapse into one
// shape_hash with accumulating counts and coherent latest sample replacement,
// while distinct rules, failing line structures, and footer hints stay separate.
func TestScreenFallbackCoarseGroupingRealFixtures(t *testing.T) {
	askRealRaw, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "prompt-semantic", "real-2.1.341-askmulti-q1.txt"))
	if err != nil {
		t.Fatalf("read real-2.1.341-askmulti-q1.txt: %v", err)
	}
	reviewRealRaw, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "prompt-semantic", "real-2.1.340-longask-review-all.txt"))
	if err != nil {
		t.Fatalf("read real-2.1.340-longask-review-all.txt: %v", err)
	}
	wrap60Raw, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "prompt-wrap", "2.1.341-60x40-ask-two-visible.txt"))
	if err != nil {
		t.Fatalf("read 2.1.341-60x40-ask-two-visible.txt: %v", err)
	}
	wrap140Raw, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "prompt-wrap", "2.1.341-140x40-ask-two-visible.txt"))
	if err != nil {
		t.Fatalf("read 2.1.341-140x40-ask-two-visible.txt: %v", err)
	}

	// Slice from the horizontal dialog divider in the real capture so we inspect the
	// actual dialog lines (11 real non-empty lines + 1 trailing fail line = 12 tail lines).
	extractDialog := func(raw []byte) string {
		lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "────") {
				return strings.Join(lines[i:], "\n")
			}
		}
		return strings.TrimRight(string(raw), "\n")
	}

	h := newHarness(t)
	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)
	admin := h.admin()

	// Variant A: real 2.1.341 ask dialog (width 100, 4 options) with an unrecognized status tail.
	screenA := extractDialog(askRealRaw) + "\n  Unexpected trailing notice alpha 42"
	shapesA := foldNonBlankLines(screenA, 24)
	rA := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      len(strings.Split(screenA, "\n")),
		"rule":       "ask_bad_tail",
		"fail_line":  len(strings.Split(screenA, "\n")) - 1,
		"fail_index": len(shapesA) - 1,
		"fail_shape": foldShapeLine("  Unexpected trailing notice alpha 42"),
		"shapes":     shapesA,
	})
	mustStatus(t, rA, http.StatusOK, "variant A")
	hashA, _ := rA.json()["shape_hash"].(string)

	// Variant B: same dialog structure at width 60, different question wording,
	// 2 lines of question body instead of 1, and only 2 options (instead of 4).
	screenB := strings.Join([]string{
		strings.Repeat("─", 60),
		"  Ask  Storage   Region   Submit",
		"  Which storage backend should this cluster use",
		"  for regional replication?",
		"  ❯ 1. NVMe local",
		"       Fast, low latency",
		"    2. Object store",
		"       Durable, archived",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		"  Another completely different trailing status beta 9999",
	}, "\n")
	shapesB := foldNonBlankLines(screenB, 24)
	clk.add(time.Minute)
	rB := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      10,
		"rule":       "ask_bad_tail",
		"fail_line":  9,
		"fail_index": len(shapesB) - 1,
		"fail_shape": foldShapeLine("  Another completely different trailing status beta 9999"),
		"shapes":     shapesB,
	})
	mustStatus(t, rB, http.StatusOK, "variant B (width 60, 2 opts, 2 question lines)")
	hashB, _ := rB.json()["shape_hash"].(string)
	if hashB != hashA {
		t.Fatalf("width-60 2-option variant did not merge with real ask dialog:\nA sig:\n%s\nB sig:\n%s",
			coarseFallbackSignature("claude", "ask_bad_tail", foldShapeLine("  Unexpected trailing notice alpha 42"), shapesA),
			coarseFallbackSignature("claude", "ask_bad_tail", foldShapeLine("  Another completely different trailing status beta 9999"), shapesB))
	}
	if rB.json()["deduped"] != true {
		t.Fatalf("10m log dedup must use the same coarse shape_hash (got deduped=%v)", rB.json()["deduped"])
	}

	// Variant C: width 120, 4 options (still inside the 12-line tail window), different wording.
	screenC := strings.Join([]string{
		strings.Repeat("─", 120),
		"  Ask  Env   Rollout   Submit",
		"  Pick target deployment environment?",
		"  ❯ 1. Development",
		"       Local, ephemeral",
		"    2. Staging",
		"    3. Canary",
		"    4. Production",
		"  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel",
		"  Trailing banner gamma 7",
	}, "\n")
	shapesC := foldNonBlankLines(screenC, 24)
	clk.add(time.Minute)
	rC := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      10,
		"rule":       "ask_bad_tail",
		"fail_line":  9,
		"fail_index": len(shapesC) - 1,
		"fail_shape": foldShapeLine("  Trailing banner gamma 7"),
		"shapes":     shapesC,
	})
	mustStatus(t, rC, http.StatusOK, "variant C (width 120, 4 opts)")
	if got, _ := rC.json()["shape_hash"].(string); got != hashA {
		t.Fatalf("width-120 4-option variant hash = %q, want %q", got, hashA)
	}

	// Verify DB merged all 3 variants into 1 row with hit_count=3 and latest sample = variant C!
	h.srv.screenFallbacks.flushPendingForTest()
	rowA, _, err := h.store.GetScreenFallback(context.Background(), hashA, screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatalf("GetScreenFallback(%s): %v", hashA, err)
	}
	if rowA.HitCount != 3 {
		t.Fatalf("merged HitCount = %d, want 3", rowA.HitCount)
	}
	wantFailShapeC := foldShapeLine("  Trailing banner gamma 7")
	if rowA.FailShape != wantFailShapeC || rowA.FailIndex != len(shapesC)-1 || rowA.Lines != 10 {
		t.Fatalf("latest sample not updated coherently: fail_shape=%q (want %q) fail_index=%d lines=%d",
			rowA.FailShape, wantFailShapeC, rowA.FailIndex, rowA.Lines)
	}

	// Separation checks:
	// 1) Different rule -> must produce a different shape_hash.
	rDiffRule := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      10,
		"rule":       "plan_bad_tail",
		"fail_line":  9,
		"fail_index": len(shapesC) - 1,
		"fail_shape": wantFailShapeC,
		"shapes":     shapesC,
	})
	mustStatus(t, rDiffRule, http.StatusOK, "different rule")
	if got, _ := rDiffRule.json()["shape_hash"].(string); got == hashA {
		t.Fatalf("different rule must not merge with hashA (%s)", hashA)
	}

	// 2) Different failing line structure (box-drawn rule + punctuation vs plain text) -> must separate.
	rDiffFail := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      10,
		"rule":       "ask_bad_tail",
		"fail_line":  9,
		"fail_index": len(shapesC) - 1,
		"fail_shape": foldShapeLine("──── ⚠ Error: failed ────"),
		"shapes":     shapesC,
	})
	mustStatus(t, rDiffFail, http.StatusOK, "different fail_shape structure")
	if got, _ := rDiffFail.json()["shape_hash"].(string); got == hashA {
		t.Fatalf("different failing line structure must not merge with hashA (%s)", hashA)
	}

	// 3) Real prompt-wrap 60x40 vs 140x40 have DIFFERENT bottom key-hint structures
	// ("←/→ to switch · enter to select · esc to cancel" vs "↑/↓ to navigate · ←/→ to switch · ...") -> must separate!
	shapesWrap60 := foldNonBlankLines(strings.TrimRight(string(wrap60Raw), "\n")+"\n  extra tail", 24)
	shapesWrap140 := foldNonBlankLines(strings.TrimRight(string(wrap140Raw), "\n")+"\n  extra tail", 24)
	h60 := screenFallbackShapeHash("claude", "ask_bad_tail", foldShapeLine("  extra tail"), shapesWrap60)
	h140 := screenFallbackShapeHash("claude", "ask_bad_tail", foldShapeLine("  extra tail"), shapesWrap140)
	if h60 == h140 {
		t.Fatalf("different bottom key-hint structures (wrap60 vs wrap140) must remain separate (both %s)", h60)
	}

	// 4) Real review screen capture produces a distinct hash from ask screen.
	shapesReview := foldNonBlankLines(strings.TrimRight(string(reviewRealRaw), "\n")+"\n  extra tail", 24)
	hReview := screenFallbackShapeHash("claude", "review_bad_tail", foldShapeLine("  extra tail"), shapesReview)
	if hReview == hashA {
		t.Fatalf("review screen hash must differ from ask screen hash")
	}
}

func TestScreenFallbackPersistencePrivacyAndTenMinDedupCounts(t *testing.T) {
	h := newHarness(t)
	clk := newSFTestClock(clearOfMidnight(time.Now()).UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)

	admin := h.admin()
	member := h.member(admin, "bob")

	rawPayload := map[string]any{
		"agent":      "claude",
		"lines":      12,
		"rule":       "review_bad_tail",
		"fail_line":  11,
		"fail_index": 2,
		"fail_shape": "SecretApiKey_987654 机密信息",
		"shapes": []string{
			"❯ 1. Submit answers",
			"  2. Cancel",
			"SecretApiKey_987654 机密信息",
		},
	}

	// Report 3 times within the 10-minute log dedup window across two users.
	r1 := admin.do("POST", "/api/telemetry/screen-fallback", rawPayload)
	mustStatus(t, r1, http.StatusOK, "report 1")
	hash, _ := r1.json()["shape_hash"].(string)

	clk.add(2 * time.Minute)
	r2 := member.do("POST", "/api/telemetry/screen-fallback", rawPayload)
	mustStatus(t, r2, http.StatusOK, "report 2 deduped log")
	if r2.json()["deduped"] != true {
		t.Fatalf("expected second report within 10m to be log-deduped")
	}

	clk.add(2 * time.Minute)
	r3 := admin.do("POST", "/api/telemetry/screen-fallback", rawPayload)
	mustStatus(t, r3, http.StatusOK, "report 3 deduped log")

	h.srv.screenFallbacks.shutdown()

	// Verify DB row has exact count=3 (NOT 1!), user_count=2, fail_index=2, and ZERO raw text.
	row, daily, err := h.store.GetScreenFallback(context.Background(), hash, screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if row.HitCount != 3 || row.FailIndex != 2 {
		t.Fatalf("HitCount=%d FailIndex=%d, want 3 and 2", row.HitCount, row.FailIndex)
	}
	if row.UserCount != 2 {
		t.Fatalf("UserCount = %d, want 2", row.UserCount)
	}
	dbDump := row.FailShape + "\n" + row.ShapesJSON + "\n" + row.Agent + "\n" + row.Rule
	for _, secret := range []string{"Secret", "ApiKey", "987654", "机密信息", "Submit", "Cancel"} {
		if strings.Contains(dbDump, secret) {
			t.Fatalf("raw screen text %q leaked into SQLite screen_fallbacks row: %s", secret, dbDump)
		}
	}
	if len(daily) != 14 || daily[13].Count != 3 {
		t.Fatalf("expected 14 daily buckets with today=3, got %+v", daily)
	}
}

func TestScreenFallbackConcurrentCountingAndShutdownFlush(t *testing.T) {
	h := newHarness(t)
	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)

	admin := h.admin()
	clients := []*client{
		admin,
		h.member(admin, "u1"),
		h.member(admin, "u2"),
		h.member(admin, "u3"),
	}

	payload := map[string]any{
		"agent":      "codex",
		"lines":      8,
		"rule":       "codex_plan_bad_tail",
		"fail_line":  7,
		"fail_index": 2,
		"fail_shape": "enter to select",
		"shapes":     []string{"Implement this plan?", "› 1. Yes", "enter to select"},
	}

	var (
		wg        sync.WaitGroup
		hashMu    sync.Mutex
		shapeHash string
	)
	for _, cl := range clients {
		cl := cl
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp := cl.do("POST", "/api/telemetry/screen-fallback", payload)
				if resp.Status != http.StatusOK {
					t.Errorf("concurrent POST status = %d, body = %s", resp.Status, string(resp.Body))
					return
				}
				if hVal, _ := resp.json()["shape_hash"].(string); hVal != "" {
					hashMu.Lock()
					shapeHash = hVal
					hashMu.Unlock()
				}
			}()
		}
	}
	wg.Wait()

	h.srv.screenFallbacks.shutdown()

	row, daily, err := h.store.GetScreenFallback(context.Background(), shapeHash, screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatalf("GetScreenFallback after concurrent burst: %v", err)
	}
	if row.HitCount != 80 {
		t.Fatalf("concurrent HitCount = %d, want 80", row.HitCount)
	}
	if row.UserCount != 4 {
		t.Fatalf("concurrent UserCount = %d, want 4", row.UserCount)
	}
	if daily[13].Count != 80 {
		t.Fatalf("concurrent today daily count = %d, want 80", daily[13].Count)
	}
}

func TestScreenFallbackFirstSeenNotDroppedWhenBusyAndPruned(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Second)
	h.srv.screenFallbacks.shutdown()

	blockCh := make(chan struct{})
	inPersist := make(chan struct{}, 1)
	var once sync.Once
	h.srv.screenFallbacks = screenFallbackTracker{
		nowFn:        func() time.Time { return now },
		shutdownWait: 2 * time.Second,
		beforeFlush: func() {
			once.Do(func() {
				inPersist <- struct{}{}
				<-blockCh
			})
		},
	}
	h.srv.startScreenFallbackWorker()

	admin := h.admin()
	r1 := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent": "claude", "lines": 5, "rule": "ask_bad_tail", "fail_line": 4, "fail_index": 0, "fail_shape": "line-one", "shapes": []string{"line-one"},
	})
	mustStatus(t, r1, http.StatusOK, "first shape while worker blocks")
	<-inPersist

	// While DB write is blocked, send a brand-new second shape.
	r2 := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent": "claude", "lines": 6, "rule": "plan_bad_tail", "fail_line": 5, "fail_index": 0, "fail_shape": "brand new shape!", "shapes": []string{"brand new shape!"},
	})
	mustStatus(t, r2, http.StatusOK, "second shape during busy DB")
	hash2, _ := r2.json()["shape_hash"].(string)

	close(blockCh)
	h.srv.screenFallbacks.shutdown()

	row2, _, err := h.store.GetScreenFallback(context.Background(), hash2, screenFallbackMaxAge, 14, now)
	if err != nil {
		t.Fatalf("first-seen shape was lost while DB was busy: %v", err)
	}
	if row2.HitCount != 1 {
		t.Fatalf("row2.HitCount = %d, want 1", row2.HitCount)
	}

	// Verify startup prune removes >90d expired rows.
	oldTs := now.Add(-95 * 24 * time.Hour)
	_, err = h.store.RecordScreenFallbacks(context.Background(), []store.ScreenFallbackUpsert{{
		ShapeHash:     "eeee000000000001",
		Agent:         "claude",
		Rule:          "empty_screen",
		FailIndex:     -1,
		FirstSeenAtMs: oldTs.UnixMilli(),
		LastSeenAtMs:  oldTs.UnixMilli(),
		DeltaCount:    1,
		DailyDeltas:   map[string]int64{oldTs.Format("2006-01-02"): 1},
		Users:         map[int64]int64{1: oldTs.UnixMilli()},
	}})
	if err != nil {
		t.Fatalf("seed expired shape: %v", err)
	}
	pruneSrv := &Server{
		store: h.store,
		screenFallbacks: screenFallbackTracker{
			nowFn: func() time.Time { return now },
		},
	}
	pruneSrv.startScreenFallbackWorker()
	pruneSrv.screenFallbacks.shutdown()
	if _, _, err := h.store.GetScreenFallback(context.Background(), "eeee000000000001", 0, 14, now); err == nil {
		t.Fatalf("expected startup prune to delete >90d screen_fallback row")
	}
}

func TestScreenFallbackPendingQueueHardCapEviction(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, noTimeLogOpts))
	base := time.Now().UTC().Truncate(time.Second)

	h.srv.screenFallbacks.shutdown()
	blockCh := make(chan struct{})
	inFlush := make(chan struct{}, 1)
	var once sync.Once
	h.srv.screenFallbacks = screenFallbackTracker{
		pendingCap:   3,
		shutdownWait: 2 * time.Second,
		nowFn:        func() time.Time { return base },
		beforeFlush: func() {
			once.Do(func() {
				inFlush <- struct{}{}
				<-blockCh
			})
		},
	}
	h.srv.startScreenFallbackWorker()

	// Kick worker into blocked flush with a throwaway first event.
	h.srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "0000000000000000",
		agent:     "claude",
		rule:      "ask_bad_tail",
		failIndex: -1,
		at:        base,
	})
	<-inFlush

	// Now queue is empty while worker is blocked. Fill cap=3 with 3 distinct shapes:
	// S1: count 5 at base+1s; S2: count 2 at base+2s (oldest among lowest-count); S3: count 2 at base+3s.
	for i := 0; i < 5; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "1111000000000001", agent: "claude", rule: "ask_bad_tail", failIndex: -1, at: base.Add(time.Second)})
	}
	for i := 0; i < 2; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "2222000000000002", agent: "codex", rule: "codex_plan_bad_tail", failIndex: -1, at: base.Add(2 * time.Second)})
	}
	for i := 0; i < 2; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "3333000000000003", agent: "claude", rule: "plan_bad_tail", failIndex: -1, at: base.Add(3 * time.Second)})
	}

	// Enqueue 4th distinct shape -> hard cap MUST evict S2 (lowest count=2 & oldest lastSeen=base+2s).
	h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "4444000000000004", agent: "claude", rule: "review_bad_tail", failIndex: -1, at: base.Add(4 * time.Second)})

	h.srv.screenFallbacks.mu.Lock()
	pendingLen := len(h.srv.screenFallbacks.pending)
	_, hasS1 := h.srv.screenFallbacks.pending["1111000000000001"]
	_, hasS2 := h.srv.screenFallbacks.pending["2222000000000002"]
	_, hasS3 := h.srv.screenFallbacks.pending["3333000000000003"]
	_, hasS4 := h.srv.screenFallbacks.pending["4444000000000004"]
	h.srv.screenFallbacks.mu.Unlock()

	close(blockCh)
	h.srv.screenFallbacks.shutdown()

	if pendingLen != 3 {
		t.Fatalf("pending len = %d, want hard cap 3", pendingLen)
	}
	if !hasS1 || hasS2 || !hasS3 || !hasS4 {
		t.Fatalf("expected S2 evicted (S1=%v S2=%v S3=%v S4=%v)", hasS1, hasS2, hasS3, hasS4)
	}
	if got := h.srv.screenFallbacks.droppedCount(); got != 1 {
		t.Fatalf("droppedCount = %d, want 1", got)
	}
	logOut := logBuf.String()
	if !strings.Contains(logOut, "msg=screen_fallback_queue_evicted") || !strings.Contains(logOut, "evicted_shape_hash=2222000000000002") || !strings.Contains(logOut, "dropped_total=1") {
		t.Fatalf("expected eviction log line, got: %s", logOut)
	}
}

func TestScreenFallbackGlobalThrottleLatestCountEscalationAndRetry(t *testing.T) {
	h := newHarness(t)
	var nowMu sync.Mutex
	now := time.Now().UTC().Truncate(time.Second)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	admin := h.admin()
	_ = h.member(admin, "bob")

	var (
		mu   sync.Mutex
		sent []notify.Note
	)
	hook := func(_ int64, n notify.Note) {
		mu.Lock()
		sent = append(sent, n)
		mu.Unlock()
	}
	takeSent := func() []notify.Note {
		mu.Lock()
		defer mu.Unlock()
		out := append([]notify.Note(nil), sent...)
		sent = nil
		return out
	}

	var failMilestone atomic.Bool
	h.srv.screenFallbacks.shutdown()
	h.srv.screenFallbacks = screenFallbackTracker{
		nowFn:             getNow,
		notifyCoalesce:    5 * time.Second,
		notifyMinInterval: 30 * time.Minute,
		notifyHook:        hook,
		beforeMilestoneUpdate: func() error {
			if failMilestone.Swap(false) {
				return errors.New("simulated sqlite busy")
			}
			return nil
		},
	}
	h.srv.startScreenFallbackWorker()

	// 1. Shape A arrives at T=0 -> within 5s window (T+2s) nothing fires yet.
	payloadA := map[string]any{
		"agent": "claude", "lines": 10, "rule": "review_bad_tail", "fail_line": 9, "fail_index": 0, "fail_shape": "──── ⚠ A", "shapes": []string{"──── ⚠ A"},
	}
	respA1 := admin.do("POST", "/api/telemetry/screen-fallback", payloadA)
	mustStatus(t, respA1, http.StatusOK, "shape A #1")
	hashA, _ := respA1.json()["shape_hash"].(string)
	h.srv.screenFallbacks.flushPendingForTest()

	advance(2 * time.Second)
	h.srv.screenFallbacks.stepForTest()
	if got := takeSent(); len(got) != 0 {
		t.Fatalf("expected 0 alerts before 5s coalesce window, got %+v", got)
	}

	// Advance past 5s coalesce window -> 1 alert fires with agent, human-readable rule, and count 1.
	advance(4 * time.Second)
	h.srv.screenFallbacks.stepForTest()
	notes1 := takeSent()
	if len(notes1) != 1 {
		t.Fatalf("expected 1 alert after coalesce window, got %d: %+v", len(notes1), notes1)
	}
	if !strings.Contains(notes1[0].BodyZh, "累计 1 次") || !strings.Contains(notes1[0].Body, "1 hit") {
		t.Fatalf("first alert missing cumulative count 1: zh=%q en=%q", notes1[0].BodyZh, notes1[0].Body)
	}
	if notes1[0].URL != "/admin/audit?tab=fallbacks" {
		t.Fatalf("alert URL = %q, want /admin/audit?tab=fallbacks", notes1[0].URL)
	}
	if notes1[0].Kind != "diagnostic" {
		t.Fatalf("alert Kind = %q, want diagnostic (must not be failed/error-stop)", notes1[0].Kind)
	}
	if titleOnly := notify.ApplyTitleOnly(notes1[0]); strings.Contains(titleOnly.Title, "Stopped with an error") || strings.Contains(titleOnly.TitleZh, "出错停止") {
		t.Fatalf("title-only fallback alert rendered as error stop: %+v", titleOnly)
	}

	// 2. Within 30-minute global minimum interval:
	//    - Shape A gets hits 2..9 (never reaches milestone 10)
	//    - Shape B arrives at T+1m (new shape) and accumulates 5 total hits by T+15m
	//    - Shape C arrives at T+20m (new shape)
	//    NONE of them may fire before 30 minutes have elapsed since lastAlertSentAt!
	for i := 2; i <= 9; i++ {
		mustStatus(t, admin.do("POST", "/api/telemetry/screen-fallback", payloadA), http.StatusOK, fmt.Sprintf("shape A #%d", i))
	}
	h.srv.screenFallbacks.flushPendingForTest()
	advance(1 * time.Minute)
	payloadB := map[string]any{
		"agent": "codex", "lines": 6, "rule": "codex_plan_bad_tail", "fail_line": 5, "fail_index": 0, "fail_shape": "› 1. Yes", "shapes": []string{"› 1. Yes"},
	}
	mustStatus(t, admin.do("POST", "/api/telemetry/screen-fallback", payloadB), http.StatusOK, "shape B #1")
	h.srv.screenFallbacks.stepForTest()
	if got := takeSent(); len(got) != 0 {
		t.Fatalf("global 30m throttle violated at +1m: got %+v", got)
	}

	advance(14 * time.Minute) // +15m
	for i := 2; i <= 5; i++ {
		mustStatus(t, admin.do("POST", "/api/telemetry/screen-fallback", payloadB), http.StatusOK, fmt.Sprintf("shape B #%d", i))
	}
	h.srv.screenFallbacks.flushPendingForTest()
	advance(5 * time.Minute) // +20m
	payloadC := map[string]any{
		"agent": "claude", "lines": 7, "rule": "plan_bad_tail", "fail_line": 6, "fail_index": 0, "fail_shape": "● status", "shapes": []string{"● status"},
	}
	mustStatus(t, admin.do("POST", "/api/telemetry/screen-fallback", payloadC), http.StatusOK, "shape C #1")
	h.srv.screenFallbacks.flushPendingForTest()
	advance(9 * time.Minute) // +29m (still < 30m)
	h.srv.screenFallbacks.stepForTest()
	if got := takeSent(); len(got) != 0 {
		t.Fatalf("global 30m throttle violated at +29m: got %+v", got)
	}

	// 3. At +31m (> 30m): simulate UpdateScreenFallbackNotifiedMilestones failure first ->
	//    must NOT drop the alerts and must NOT send yet; next retry succeeds with ONE
	//    merged alert carrying Shape B's LATEST DB count (5) and Shape C (1)!
	advance(2 * time.Minute) // +31m
	failMilestone.Store(true)
	h.srv.screenFallbacks.stepForTest()
	if got := takeSent(); len(got) != 0 {
		t.Fatalf("expected 0 alerts when milestone DB update fails, got %+v", got)
	}

	// Retry succeeds -> 1 merged alert with latest DB counts!
	h.srv.screenFallbacks.stepForTest()
	merged := takeSent()
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged alert after retry, got %d: %+v", len(merged), merged)
	}
	if !strings.Contains(merged[0].TitleZh, "2") || !strings.Contains(merged[0].Title, "2") {
		t.Fatalf("merged alert title must mention 2 patterns: zh=%q en=%q", merged[0].TitleZh, merged[0].Title)
	}
	if !strings.Contains(merged[0].BodyZh, "累计 5 次") || !strings.Contains(merged[0].Body, "(5)") {
		t.Fatalf("merged alert must report Shape B's latest DB count 5: zh=%q en=%q", merged[0].BodyZh, merged[0].Body)
	}

	// 4. Escalation at hit 10 and hit 100 for Shape A (each >30m apart) carry distinct cumulative counts.
	advance(31 * time.Minute)
	h.srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: hashA, agent: "claude", rule: "review_bad_tail", failLine: 9, failIndex: 0, failShape: "─ ⚠ A", shapes: []string{"─ ⚠ A"}, lines: 10, userID: 1, at: getNow(),
	})
	h.srv.screenFallbacks.flushPendingForTest()
	advance(6 * time.Second)
	h.srv.screenFallbacks.stepForTest()
	notes10 := takeSent()
	if len(notes10) != 1 || !strings.Contains(notes10[0].BodyZh, "累计 10 次") || !strings.Contains(notes10[0].Body, "10 hits") {
		t.Fatalf("expected escalation alert at hit 10, got %+v", notes10)
	}
	if notes10[0].Body == notes1[0].Body || notes10[0].BodyZh == notes1[0].BodyZh {
		t.Fatalf("hit-10 alert must differ from hit-1 alert")
	}

	advance(31 * time.Minute)
	for i := 0; i < 90; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{
			shapeHash: hashA, agent: "claude", rule: "review_bad_tail", failLine: 9, failIndex: 0, failShape: "─ ⚠ A", shapes: []string{"─ ⚠ A"}, lines: 10, userID: 1, at: getNow(),
		})
	}
	h.srv.screenFallbacks.flushPendingForTest()
	advance(6 * time.Second)
	h.srv.screenFallbacks.stepForTest()
	notes100 := takeSent()
	if len(notes100) != 1 || !strings.Contains(notes100[0].BodyZh, "累计 100 次") || !strings.Contains(notes100[0].Body, "100 hits") {
		t.Fatalf("expected escalation alert at hit 100, got %+v", notes100)
	}
}

// TestScreenFallbackServerClosePreservesPendingAlertAcrossRestart verifies that
// calling real Server.Close() inside the alert coalesce window persists counts
// without falsely advancing notified_milestone; reopening the same DB delivers
// exactly 1 alert, and restarting again does NOT duplicate it.
func TestScreenFallbackServerClosePreservesPendingAlertAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	var nowMu sync.Mutex
	now := time.Now().UTC().Truncate(time.Second)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var mu sync.Mutex
	var alerts []notify.Note
	hook := func(_ int64, n notify.Note) {
		mu.Lock()
		alerts = append(alerts, n)
		mu.Unlock()
	}
	takeAlerts := func() []notify.Note {
		mu.Lock()
		defer mu.Unlock()
		out := append([]notify.Note(nil), alerts...)
		alerts = nil
		return out
	}

	newDiskServer := func(st *store.Store) (*Server, *term.Manager) {
		u, _ := url.Parse("http://127.0.0.1:8080")
		cfg := &config.Config{
			PublicURL:          u,
			MasterKey:          bytes.Repeat([]byte{7}, 32),
			AllowedNetworks:    []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			DeniedNetworks:     []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("0.0.0.0/8")},
			DetachTimeout:      time.Hour,
			LoginIdleTimeout:   time.Hour,
			LoginAbsoluteLimit: 24 * time.Hour,
			MaxSessionsPerUser: 5,
			UploadMaxBytes:     1 << 20,
		}
		v, _ := vault.New(cfg.MasterKey)
		authSvc := auth.NewService(st, cfg.LoginIdleTimeout, cfg.LoginAbsoluteLimit)
		tm := term.NewManager(cfg.DetachTimeout, cfg.MaxSessionsPerUser)
		srv := New(Deps{
			Config: cfg,
			Store:  st,
			Auth:   authSvc,
			Vault:  v,
			Guard:  netguard.New(cfg.AllowedNetworks, cfg.DeniedNetworks),
			Terms:  tm,
			Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		// Rebind screenFallbacks worker with deterministic test clock & notify hook.
		srv.screenFallbacks.shutdown()
		srv.screenFallbacks = screenFallbackTracker{
			nowFn:             getNow,
			notifyCoalesce:    5 * time.Second,
			notifyMinInterval: 30 * time.Minute,
			notifyHook:        hook,
		}
		srv.startScreenFallbackWorker()
		return srv, tm
	}

	// Boot 1: report a new shape, then call REAL Server.Close() while still inside
	// the 5-second coalesce window (alert has not fired yet).
	st1, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open 1: %v", err)
	}
	u1, err := st1.CreateUser(context.Background(), "admin", "Admin", "hash", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	srv1, tm1 := newDiskServer(st1)
	srv1.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "abcd1234abcd1234",
		agent:     "claude",
		rule:      "ask_bad_tail",
		failLine:  3,
		failIndex: 0,
		failShape: "AAAA",
		shapes:    []string{"AAAA"},
		lines:     4,
		userID:    u1.ID,
		at:        getNow(),
	})
	// Persist row while still inside the 5s coalesce window, then call real Close().
	srv1.screenFallbacks.flushPendingForTest()
	srv1.Close()
	tm1.Shutdown()
	if err := st1.Close(); err != nil {
		t.Fatalf("st1.Close: %v", err)
	}

	if got := takeAlerts(); len(got) != 0 {
		t.Fatalf("real Server.Close() inside coalesce window must not send alerts, got %+v", got)
	}

	// Boot 2: reopen the exact same SQLite DB -> startup loads unnotified row ->
	// after coalesce window, EXACTLY 1 alert is delivered and milestone is persisted!
	st2, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open 2: %v", err)
	}
	rowBefore, _, err := st2.GetScreenFallback(context.Background(), "abcd1234abcd1234", screenFallbackMaxAge, 14, getNow())
	if err != nil {
		t.Fatalf("GetScreenFallback before boot 2: %v", err)
	}
	if rowBefore.HitCount != 1 || rowBefore.NotifiedMilestone != 0 {
		t.Fatalf("after Close() inside coalesce window, want HitCount=1 NotifiedMilestone=0, got %+v", rowBefore)
	}

	srv2, tm2 := newDiskServer(st2)
	// Ensure startup loader has run before advancing the mock clock.
	srv2.screenFallbacks.flushPendingForTest()
	advance(6 * time.Second)
	srv2.screenFallbacks.stepForTest()
	gotBoot2 := takeAlerts()
	if len(gotBoot2) != 1 {
		t.Fatalf("boot 2 expected exactly 1 recovered alert, got %d: %+v", len(gotBoot2), gotBoot2)
	}
	srv2.Close()
	tm2.Shutdown()
	if err := st2.Close(); err != nil {
		t.Fatalf("st2.Close: %v", err)
	}

	// Boot 3: reopen the exact same SQLite DB again -> 0 duplicate alerts even after
	// receiving hit 2 (milestone still 1 <= 1)!
	st3, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open 3: %v", err)
	}
	defer st3.Close()
	srv3, tm3 := newDiskServer(st3)
	defer func() {
		srv3.Close()
		tm3.Shutdown()
	}()
	srv3.screenFallbacks.flushPendingForTest()
	advance(time.Minute)
	srv3.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "abcd1234abcd1234",
		agent:     "claude",
		rule:      "ask_bad_tail",
		failLine:  3,
		failIndex: 0,
		failShape: "AAAA",
		shapes:    []string{"AAAA"},
		lines:     4,
		userID:    u1.ID,
		at:        getNow(),
	})
	srv3.screenFallbacks.flushPendingForTest()
	advance(6 * time.Second)
	srv3.screenFallbacks.stepForTest()
	srv3.Close()

	if got := takeAlerts(); len(got) != 0 {
		t.Fatalf("boot 3 sent duplicate alert after already notified: %+v", got)
	}
	rowFinal, _, err := st3.GetScreenFallback(context.Background(), "abcd1234abcd1234", screenFallbackMaxAge, 14, getNow())
	if err != nil || rowFinal.HitCount != 2 || rowFinal.NotifiedMilestone != 1 {
		t.Fatalf("final row = (%+v, %v), want HitCount=2 NotifiedMilestone=1", rowFinal, err)
	}
}

func TestScreenFallbackAdminEndpointsAuthDetailExportClearAudit(t *testing.T) {
	h := newHarness(t)
	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	h.srv.screenFallbacks.setNowFn(clk.now)

	admin := h.admin()
	member := h.member(admin, "bob")
	anon := &client{h: h}

	// Seed two shapes across two agents/rules: one with valid fail_index=1, one with out-of-range fail_index=99 (-> -1).
	r1 := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      10,
		"rule":       "review_bad_tail",
		"fail_line":  9,
		"fail_index": 1,
		"fail_shape": "SecretRow42 机密",
		"shapes":     []string{"❯ 1. Submit answers", "SecretRow42 机密"},
	})
	mustStatus(t, r1, http.StatusOK, "seed shape 1")
	hash1, _ := r1.json()["shape_hash"].(string)

	r2 := member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "codex",
		"lines":      6,
		"rule":       "codex_plan_bad_tail",
		"fail_line":  5,
		"fail_index": 99,
		"fail_shape": "enter to select",
		"shapes":     []string{"Implement this plan?", "enter to select"},
	})
	mustStatus(t, r2, http.StatusOK, "seed shape 2")
	hash2, _ := r2.json()["shape_hash"].(string)

	h.srv.screenFallbacks.flushPendingForTest()

	// 1. Permission checks for ALL FOUR admin endpoints (anon=401, member=403).
	for _, tc := range []struct {
		method string
		path   string
	}{
		{"GET", "/api/admin/screen-fallbacks"},
		{"GET", "/api/admin/screen-fallbacks/" + hash1},
		{"GET", "/api/admin/screen-fallbacks/" + hash1 + "/export"},
		{"DELETE", "/api/admin/screen-fallbacks"},
	} {
		mustStatus(t, anon.do(tc.method, tc.path, nil), http.StatusUnauthorized, "anon "+tc.method+" "+tc.path)
		mustStatus(t, member.do(tc.method, tc.path, nil), http.StatusForbidden, "member "+tc.method+" "+tc.path)
	}

	// 2. Admin list + filter by agent & rule.
	listResp := admin.do("GET", "/api/admin/screen-fallbacks", nil)
	mustStatus(t, listResp, http.StatusOK, "admin list")
	var listBody struct {
		Records       []ScreenFallbackSummary `json:"records"`
		Total         int                     `json:"total"`
		RetentionDays int                     `json:"retention_days"`
		MaxRecords    int                     `json:"max_records"`
	}
	if err := json.Unmarshal(listResp.Body, &listBody); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listBody.Total != 2 || len(listBody.Records) != 2 || listBody.RetentionDays != 90 || listBody.MaxRecords != 1000 {
		t.Fatalf("unexpected list body: %+v", listBody)
	}

	filteredResp := admin.do("GET", "/api/admin/screen-fallbacks?agent=codex&rule=codex_plan_bad_tail", nil)
	mustStatus(t, filteredResp, http.StatusOK, "filtered list")
	var filteredBody struct {
		Records []ScreenFallbackSummary `json:"records"`
		Total   int                     `json:"total"`
	}
	_ = json.Unmarshal(filteredResp.Body, &filteredBody)
	if len(filteredBody.Records) != 1 || filteredBody.Records[0].ShapeHash != hash2 || filteredBody.Records[0].FailIndex != -1 {
		t.Fatalf("filtered records = %+v, want only %s with fail_index=-1", filteredBody.Records, hash2)
	}

	// 3. Admin detail: returns shapes, validated fail_index, and 14-day daily counts; invalid/missing hash returns 400/404.
	mustStatus(t, admin.do("GET", "/api/admin/screen-fallbacks/not-a-hex!", nil), http.StatusBadRequest, "invalid hash detail")
	mustStatus(t, admin.do("GET", "/api/admin/screen-fallbacks/0000000000000000", nil), http.StatusNotFound, "missing hash detail")

	detResp := admin.do("GET", "/api/admin/screen-fallbacks/"+hash1, nil)
	mustStatus(t, detResp, http.StatusOK, "admin detail")
	var detBody ScreenFallbackDetail
	if err := json.Unmarshal(detResp.Body, &detBody); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if detBody.ShapeHash != hash1 || detBody.FailIndex != 1 || len(detBody.Shapes) != 2 || len(detBody.Daily) != 14 {
		t.Fatalf("unexpected detail: %+v", detBody)
	}

	// 4. Admin export: returns downloadable JSON without raw text or user/host info.
	expResp := admin.do("GET", "/api/admin/screen-fallbacks/"+hash1+"/export", nil)
	mustStatus(t, expResp, http.StatusOK, "admin export")
	expStr := string(expResp.Body)
	for _, forbidden := range []string{"SecretRow", "机密", "Submit", "last_user_id", "last_host_name"} {
		if strings.Contains(expStr, forbidden) {
			t.Fatalf("export JSON leaked %q: %s", forbidden, expStr)
		}
	}
	// (The digits are looked for in the shapes only: the times in the export hold any.)
	var expBody struct {
		FailShape string   `json:"fail_shape"`
		Shapes    []string `json:"shapes"`
	}
	if err := json.Unmarshal(expResp.Body, &expBody); err != nil || len(expBody.Shapes) != 2 || expBody.FailShape == "" {
		t.Fatalf("export body = %+v, %v", expBody, err)
	}
	if got := strings.Join(append(expBody.Shapes, expBody.FailShape), "\n"); strings.ContainsAny(got, "012345678") {
		t.Fatalf("export shapes hold digits of the screen: %q", got)
	}

	// 5. Admin clear: deletes all records and writes admin.screen_fallbacks_clear audit log.
	clrResp := admin.do("DELETE", "/api/admin/screen-fallbacks", nil)
	mustStatus(t, clrResp, http.StatusOK, "admin clear")
	if clrResp.json()["deleted"] != float64(2) {
		t.Fatalf("clear deleted = %v, want 2", clrResp.json()["deleted"])
	}

	auditResp := admin.do("GET", "/api/admin/audit", nil)
	mustStatus(t, auditResp, http.StatusOK, "admin audit after clear")
	if !strings.Contains(string(auditResp.Body), "admin.screen_fallbacks_clear") {
		t.Fatalf("expected admin.screen_fallbacks_clear in audit log, got: %s", string(auditResp.Body))
	}
}

func TestScreenFallbackRuleDescriptionsCoverKnownRules(t *testing.T) {
	defaultZh, defaultEn := screenFallbackRuleDesc("other")
	if defaultZh == "" || defaultEn == "" {
		t.Fatalf("default rule description must be non-empty")
	}
	for rule := range knownFallbackRules {
		zh, en := screenFallbackRuleDesc(rule)
		if zh == "" || en == "" {
			t.Fatalf("rule %q has empty description: zh=%q en=%q", rule, zh, en)
		}
		if zh == defaultZh || en == defaultEn {
			t.Fatalf("rule %q fell back to default description: zh=%q en=%q", rule, zh, en)
		}
	}
}

func TestScreenFallbackClearIsExclusiveWithInFlightBatch(t *testing.T) {
	h := newHarness(t)
	h.srv.screenFallbacks.shutdown()

	blockCh := make(chan struct{})
	inFlush := make(chan struct{}, 1)
	var once sync.Once
	h.srv.screenFallbacks = screenFallbackTracker{
		shutdownWait: 5 * time.Second,
		beforeFlush: func() {
			once.Do(func() {
				inFlush <- struct{}{}
				<-blockCh
			})
		},
	}
	h.srv.startScreenFallbackWorker()
	h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "aaaa000000000001", agent: "claude", rule: "ask_bad_tail", failIndex: -1})
	<-inFlush

	cleared := make(chan error, 1)
	go func() {
		_, err := h.srv.clearScreenFallbacks(context.Background())
		cleared <- err
	}()
	select {
	case err := <-cleared:
		t.Fatalf("clear returned while a batch was still being written (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(blockCh)
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
	h.srv.screenFallbacks.shutdown()
	rows, err := h.srv.store.ListScreenFallbacks(context.Background(), store.ScreenFallbackFilter{}, 0, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("cleared rows came back from the in-flight batch: %+v", rows)
	}
}

func TestScreenFallbackFailedClearKeepsPendingCounts(t *testing.T) {
	h := newHarness(t)
	h.srv.screenFallbacks.shutdown()
	h.srv.screenFallbacks = screenFallbackTracker{}
	tr := &h.srv.screenFallbacks
	tr.init()
	tr.pending["bbbb000000000002"] = &pendingScreenFallback{shapeHash: "bbbb000000000002", deltaCount: 3}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.srv.clearScreenFallbacks(ctx); err == nil {
		t.Fatal("clear with a cancelled context should fail")
	}
	if got := len(tr.pending); got != 1 {
		t.Fatalf("failed clear dropped pending counts: %d left, want 1", got)
	}
}

func hasBlockElementRune(s string) bool {
	for _, r := range s {
		if r >= 0x2580 && r <= 0x259f {
			return true
		}
	}
	return false
}

// Item 1: Block elements (U+2580-U+259F, e.g. QR codes and bar charts) must never
// survive folding in logs, DB, detail API, or JSON export, and distinct QR codes
// must fold & hash identically while box-drawing lines (U+2500-U+257F) are preserved.
func TestScreenFallbackBlockCharsFoldedAndQRCodesIdentical(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "screen_fallback_coarse_cases.json"))
	if err != nil {
		t.Fatalf("read shared fixture: %v", err)
	}
	var fixture struct {
		FoldLines []struct {
			Name string `json:"name"`
			Raw  string `json:"raw"`
			Want string `json:"want"`
		} `json:"fold_lines"`
		QRScreens []struct {
			Name        string   `json:"name"`
			Agent       string   `json:"agent"`
			Rule        string   `json:"rule"`
			FailLineRaw string   `json:"fail_line_raw"`
			Lines       []string `json:"lines"`
		} `json:"qr_screens"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if len(fixture.FoldLines) == 0 || len(fixture.QRScreens) < 2 {
		t.Fatalf("fixture missing fold_lines or qr_screens")
	}

	for _, tc := range fixture.FoldLines {
		got := foldShapeLine(tc.Raw)
		if hasBlockElementRune(got) {
			t.Fatalf("foldShapeLine(%s) leaked block element: %q", tc.Name, got)
		}
		if got != tc.Want {
			t.Fatalf("foldShapeLine(%s: %q) = %q, want %q", tc.Name, tc.Raw, got, tc.Want)
		}
		// Idempotent re-folding.
		if again := foldShapeLine(got); again != got {
			t.Fatalf("foldShapeLine(%s) not idempotent: %q -> %q", tc.Name, got, again)
		}
	}

	// All 4 QR formats (##, **, ●●, █▀▄) × 2 distinct payloads must produce ZERO
	// block elements, collapse to the exact same single placeholder line, and produce
	// identical shapes, fail_shape, and shape_hash — even when sent RAW to the server.
	h := newHarness(t)
	var logMu sync.Mutex
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, noTimeLogOpts))
	admin := h.admin()

	var hashes []string
	var detBodies []ScreenFallbackDetail
	for _, qr := range fixture.QRScreens {
		midIdx := len(qr.Lines) / 2
		resp := admin.do("POST", "/api/telemetry/screen-fallback", map[string]any{
			"agent":      qr.Agent,
			"lines":      len(qr.Lines),
			"rule":       qr.Rule,
			"fail_line":  midIdx,
			"fail_index": midIdx,
			"fail_shape": qr.FailLineRaw,
			"shapes":     qr.Lines,
		})
		mustStatus(t, resp, http.StatusOK, "raw QR POST "+qr.Name)
		hash, _ := resp.json()["shape_hash"].(string)
		hashes = append(hashes, hash)
	}
	for i := 1; i < len(hashes); i++ {
		if hashes[i] != hashes[0] {
			t.Fatalf("QR %s hash=%s differs from %s hash=%s (all 4 formats & distinct QR payloads must collapse identically)",
				fixture.QRScreens[i].Name, hashes[i], fixture.QRScreens[0].Name, hashes[0])
		}
	}

	h.srv.screenFallbacks.flushPendingForTest()

	// Logs, DB, Detail API, and Export JSON must all have ZERO block elements and
	// ZERO uncollapsed QR matrix rows (shapes must be the 3 collapsed lines!).
	logMu.Lock()
	logStr := logBuf.String()
	logMu.Unlock()
	if hasBlockElementRune(logStr) || strings.Contains(logStr, "####") || strings.Contains(logStr, "●●") {
		t.Fatalf("server log leaked QR matrix: %s", logStr)
	}
	row, _, err := h.store.GetScreenFallback(context.Background(), hashes[0], screenFallbackMaxAge, 14, time.Now().UTC())
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if hasBlockElementRune(row.FailShape) || hasBlockElementRune(row.ShapesJSON) ||
		strings.Contains(row.FailShape, "##") || strings.Contains(row.ShapesJSON, "##") ||
		strings.Contains(row.FailShape, "●●") || strings.Contains(row.ShapesJSON, "●●") {
		t.Fatalf("SQLite row leaked QR matrix: fail=%q shapes=%q", row.FailShape, row.ShapesJSON)
	}
	detResp := admin.do("GET", "/api/admin/screen-fallbacks/"+hashes[0], nil)
	mustStatus(t, detResp, http.StatusOK, "QR detail")
	var det ScreenFallbackDetail
	if err := json.Unmarshal(detResp.Body, &det); err != nil {
		t.Fatalf("unmarshal QR detail: %v", err)
	}
	detBodies = append(detBodies, det)
	if len(det.Shapes) != 3 || det.Shapes[1] != "#" || det.FailShape != "#" || det.FailIndex != 1 {
		t.Fatalf("expected QR matrix collapsed into 3 lines with shapes[1]=# fail_shape=# fail_index=1, got %+v", detBodies[0])
	}
	expResp := admin.do("GET", "/api/admin/screen-fallbacks/"+hashes[0]+"/export", nil)
	mustStatus(t, expResp, http.StatusOK, "QR export")
	if hasBlockElementRune(string(expResp.Body)) || strings.Contains(string(expResp.Body), "##") || strings.Contains(string(expResp.Body), "●●") {
		t.Fatalf("export JSON leaked QR matrix: %s", string(expResp.Body))
	}

	// Real waiting-screen fixtures in internal/convo/testdata must NOT be altered by graphic collapsing.
	for _, glob := range []string{
		filepath.Join("..", "convo", "testdata", "prompt-semantic", "real-*.txt"),
		filepath.Join("..", "convo", "testdata", "prompt-wrap", "*-visible.txt"),
	} {
		matches, err := filepath.Glob(glob)
		if err != nil || len(matches) == 0 {
			t.Fatalf("glob %s failed (%v, %d matches)", glob, err, len(matches))
		}
		for _, path := range matches {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			folded := foldNonBlankLines(string(data), 24)
			gotShapes, _, _ := collapseGraphicRegions(folded, "", -1)
			if len(gotShapes) != len(folded) {
				t.Fatalf("real fixture %s line count changed by graphic collapse: %d -> %d", filepath.Base(path), len(folded), len(gotShapes))
			}
			for i := range folded {
				if gotShapes[i] != folded[i] {
					t.Fatalf("real fixture %s line %d altered by graphic collapse: %q -> %q", filepath.Base(path), i, folded[i], gotShapes[i])
				}
			}
		}
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (sw *syncWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}

// Item 2: Querying active admins failure must requeue alerts and NOT advance
// notified_milestone; when reply_refusal_notify is OFF, milestone still advances.
func TestScreenFallbackAdminQueryFailureDoesNotAdvanceMilestone(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	adminUser, err := st.CreateUser(context.Background(), "admin", "Admin", "hash", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "corral.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	var alertMu sync.Mutex
	var alerts []notify.Note
	hook := func(_ int64, n notify.Note) {
		alertMu.Lock()
		alerts = append(alerts, n)
		alertMu.Unlock()
	}

	srv := &Server{
		store: st,
		screenFallbacks: screenFallbackTracker{
			nowFn:             clk.now,
			notifyCoalesce:    5 * time.Second,
			notifyMinInterval: 30 * time.Minute,
			notifyHook:        hook,
		},
	}
	srv.startScreenFallbackWorker()
	defer srv.screenFallbacks.shutdown()

	srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "admqry0000000001",
		agent:     "claude",
		rule:      "ask_bad_tail",
		failIndex: 0,
		failShape: "AAA",
		shapes:    []string{"AAA"},
		lines:     1,
		userID:    adminUser.ID,
		at:        clk.now(),
	})
	srv.screenFallbacks.flushPendingForTest()

	// Temporarily break ListActiveAdminIDs by renaming users table.
	if _, err := rawDB.Exec(`PRAGMA foreign_keys = OFF; ALTER TABLE users RENAME TO users_bak;`); err != nil {
		t.Fatalf("rename users: %v", err)
	}

	clk.add(6 * time.Second)
	srv.screenFallbacks.stepForTest()

	// Restore users table before inspecting DB or retrying.
	if _, err := rawDB.Exec(`ALTER TABLE users_bak RENAME TO users; PRAGMA foreign_keys = ON;`); err != nil {
		t.Fatalf("restore users: %v", err)
	}

	row, _, err := st.GetScreenFallback(context.Background(), "admqry0000000001", screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatalf("GetScreenFallback: %v", err)
	}
	if row.NotifiedMilestone != 0 {
		t.Fatalf("notified_milestone = %d after ListActiveAdminIDs failure, want 0 (must not advance on failure)", row.NotifiedMilestone)
	}

	// Retry after DB recovers -> alert delivers and milestone advances to 1.
	srv.screenFallbacks.stepForTest()
	alertMu.Lock()
	gotCount := len(alerts)
	alertMu.Unlock()
	if gotCount != 1 {
		t.Fatalf("expected 1 alert on retry after admin query recovered, got %d", gotCount)
	}
	row2, _, err := st.GetScreenFallback(context.Background(), "admqry0000000001", screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatal(err)
	}
	if row2.NotifiedMilestone != 1 {
		t.Fatalf("notified_milestone = %d after successful retry, want 1", row2.NotifiedMilestone)
	}

	// When reply_refusal_notify is OFF, milestone still advances (row remains visible in console) and 0 alerts are sent.
	h := newHarness(t)
	admin := h.admin()
	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{"reply_refusal_notify": false},
	}), http.StatusOK, "disable reply_refusal_notify")
	clk2 := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	var disabledAlerts atomic.Int32
	h.srv.screenFallbacks.shutdown()
	h.srv.screenFallbacks = screenFallbackTracker{
		nowFn:             clk2.now,
		notifyCoalesce:    5 * time.Second,
		notifyMinInterval: 30 * time.Minute,
		notifyHook:        func(_ int64, _ notify.Note) { disabledAlerts.Add(1) },
	}
	h.srv.startScreenFallbackWorker()
	h.srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "off0000000000001", agent: "claude", rule: "ask_bad_tail", failIndex: 0, failShape: "AAA", shapes: []string{"AAA"}, lines: 1, userID: 1, at: clk2.now(),
	})
	h.srv.screenFallbacks.flushPendingForTest()
	clk2.add(6 * time.Second)
	h.srv.screenFallbacks.stepForTest()
	if disabledAlerts.Load() != 0 {
		t.Fatalf("expected 0 alerts when reply_refusal_notify is false, got %d", disabledAlerts.Load())
	}
	rowOff, _, err := h.store.GetScreenFallback(context.Background(), "off0000000000001", screenFallbackMaxAge, 14, clk2.now())
	if err != nil {
		t.Fatalf("GetScreenFallback when notify disabled: %v", err)
	}
	if rowOff.NotifiedMilestone != 1 {
		t.Fatalf("notified_milestone = %d when reply_refusal_notify is false, want 1", rowOff.NotifiedMilestone)
	}
}

// Item 3: If startup pending-alert load fails, hourly prune retries it until it succeeds once.
func TestScreenFallbackStartupLoadFailureRetriesOnPrune(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	adminUser, err := st.CreateUser(context.Background(), "admin", "Admin", "hash", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if _, err := st.RecordScreenFallbacks(context.Background(), []store.ScreenFallbackUpsert{{
		ShapeHash:     "stload0000000001",
		Agent:         "claude",
		Rule:          "ask_bad_tail",
		FailLine:      0,
		FailIndex:     0,
		FailShape:     "AAA",
		ShapesJSON:    `["AAA"]`,
		Lines:         1,
		FirstSeenAtMs: now.UnixMilli(),
		LastSeenAtMs:  now.UnixMilli(),
		DeltaCount:    1,
		DailyDeltas:   map[string]int64{now.Format("2006-01-02"): 1},
		Users:         map[int64]int64{adminUser.ID: now.UnixMilli()},
		LastUserID:    adminUser.ID,
	}}); err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "corral.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	// Make startup loadPendingAlertsAtStartup fail by temporarily renaming screen_fallbacks.
	if _, err := rawDB.Exec(`PRAGMA foreign_keys = OFF; ALTER TABLE screen_fallbacks RENAME TO screen_fallbacks_bak;`); err != nil {
		t.Fatalf("rename screen_fallbacks: %v", err)
	}

	clk := newSFTestClock(now)
	var alertMu sync.Mutex
	var alerts []notify.Note
	hook := func(_ int64, n notify.Note) {
		alertMu.Lock()
		alerts = append(alerts, n)
		alertMu.Unlock()
	}

	srv := &Server{
		store: st,
		screenFallbacks: screenFallbackTracker{
			nowFn:             clk.now,
			pruneInterval:     25 * time.Millisecond,
			notifyCoalesce:    5 * time.Second,
			notifyMinInterval: 30 * time.Minute,
			notifyHook:        hook,
		},
	}
	srv.startScreenFallbackWorker()
	defer srv.screenFallbacks.shutdown()

	// Ensure startup pass already ran while table was unavailable.
	srv.screenFallbacks.flushPendingForTest()

	// Restore table -> next prune tick must retry startup load and queue the pending alert!
	if _, err := rawDB.Exec(`ALTER TABLE screen_fallbacks_bak RENAME TO screen_fallbacks; PRAGMA foreign_keys = ON;`); err != nil {
		t.Fatalf("restore screen_fallbacks: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	loaded := false
	for time.Now().Before(deadline) {
		srv.screenFallbacks.mu.Lock()
		_, loaded = srv.screenFallbacks.pendingAlerts["stload0000000001"]
		srv.screenFallbacks.mu.Unlock()
		if loaded {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !loaded {
		t.Fatalf("startup pending alert was never retried on prune tick after initial startup failure")
	}

	clk.add(6 * time.Second)
	srv.screenFallbacks.stepForTest()
	alertMu.Lock()
	got := len(alerts)
	alertMu.Unlock()
	if got != 1 {
		t.Fatalf("expected 1 recovered alert after prune retry, got %d", got)
	}
}

// Item 4: If milestone UPDATE affects 0 rows (e.g. cleared/deleted), send NO alert
// and do NOT consume the 30-minute cooldown.
func TestScreenFallbackZeroRowMilestoneSkipsAlertAndCooldown(t *testing.T) {
	h := newHarness(t)
	_ = h.admin()
	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))

	var alertMu sync.Mutex
	var alerts []notify.Note
	hook := func(_ int64, n notify.Note) {
		alertMu.Lock()
		alerts = append(alerts, n)
		alertMu.Unlock()
	}

	var deleteBeforeUpdate atomic.Bool
	h.srv.screenFallbacks.shutdown()
	h.srv.screenFallbacks = screenFallbackTracker{
		nowFn:             clk.now,
		notifyCoalesce:    5 * time.Second,
		notifyMinInterval: 30 * time.Minute,
		notifyHook:        hook,
		beforeMilestoneUpdate: func() error {
			if deleteBeforeUpdate.Swap(false) {
				_, _ = h.store.ClearScreenFallbacks(context.Background())
			}
			return nil
		},
	}
	h.srv.startScreenFallbackWorker()

	// Enqueue Shape A, flush to DB, then delete it right before milestone update.
	h.srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "zero000000000001", agent: "claude", rule: "ask_bad_tail", failIndex: 0, failShape: "AAA", shapes: []string{"AAA"}, lines: 1, userID: 1, at: clk.now(),
	})
	h.srv.screenFallbacks.flushPendingForTest()
	deleteBeforeUpdate.Store(true)
	clk.add(6 * time.Second)
	h.srv.screenFallbacks.stepForTest()

	alertMu.Lock()
	gotAfterZero := len(alerts)
	alertMu.Unlock()
	if gotAfterZero != 0 {
		t.Fatalf("0-row milestone update must not send alert, got %d", gotAfterZero)
	}

	// Shape B arrives 1 minute later (well within 30m!) -> MUST fire after 5s because
	// the skipped 0-row alert did NOT consume the 30-minute cooldown!
	clk.add(1 * time.Minute)
	h.srv.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "zero000000000002", agent: "codex", rule: "codex_plan_bad_tail", failIndex: 0, failShape: "BBB", shapes: []string{"BBB"}, lines: 1, userID: 1, at: clk.now(),
	})
	h.srv.screenFallbacks.flushPendingForTest()
	clk.add(6 * time.Second)
	h.srv.screenFallbacks.stepForTest()

	alertMu.Lock()
	gotB := len(alerts)
	alertMu.Unlock()
	if gotB != 1 {
		t.Fatalf("Shape B should fire immediately (no cooldown consumed by 0-row update), got %d alerts", gotB)
	}
}

// Item 6: In-memory merge and failed-batch requeue must overwrite user, host, version,
// and sample atomically from the latest report (missing fields overwrite to empty/0).
func TestScreenFallbackMemoryMergeAndRequeueOverwriteMissingMetadata(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.UnixMilli()
	t2 := now.Add(time.Minute).UnixMilli()

	// 1. mergeEventIntoPending: newer event with empty host/version/user=2 overwrites earlier non-empty fields.
	p := &pendingScreenFallback{
		shapeHash:     "coh0000000000001",
		agent:         "claude",
		agentVersion:  "2.1.341",
		rule:          "review_bad_tail",
		failLine:      5,
		failIndex:     0,
		failShape:     "AAA",
		shapes:        []string{"AAA"},
		lines:         6,
		firstSeenAtMs: t1,
		lastSeenAtMs:  t1,
		deltaCount:    1,
		dailyDeltas:   map[string]int64{now.Format("2006-01-02"): 1},
		users:         map[int64]int64{10: t1},
		lastUserID:    10,
		lastHostID:    20,
		lastHostName:  "prod-1",
	}
	mergeEventIntoPending(p, screenFallbackEvent{
		shapeHash:    "coh0000000000001",
		agent:        "claude",
		agentVersion: "",
		rule:         "review_bad_tail",
		failLine:     2,
		failIndex:    0,
		failShape:    "BBB",
		shapes:       []string{"BBB"},
		lines:        3,
		userID:       11,
		hostID:       0,
		hostName:     "",
	}, t2, now.Format("2006-01-02"))
	if p.lastUserID != 11 || p.lastHostID != 0 || p.lastHostName != "" || p.agentVersion != "" || p.failShape != "BBB" {
		t.Fatalf("mergeEventIntoPending retained stale metadata: %+v", p)
	}

	// 2. mergePendingBatchBackLocked: failed batch that is newer (t2) with empty host/version
	//    overwrites older existing pending entry (t1) with non-empty host/version.
	srv := &Server{}
	srv.screenFallbacks.init()
	srv.screenFallbacks.pending["coh0000000000002"] = &pendingScreenFallback{
		shapeHash:     "coh0000000000002",
		agent:         "claude",
		agentVersion:  "2.1.341",
		rule:          "ask_bad_tail",
		failLine:      4,
		failIndex:     0,
		failShape:     "OLD",
		shapes:        []string{"OLD"},
		lines:         5,
		firstSeenAtMs: t1,
		lastSeenAtMs:  t1,
		deltaCount:    1,
		dailyDeltas:   map[string]int64{now.Format("2006-01-02"): 1},
		users:         map[int64]int64{10: t1},
		lastUserID:    10,
		lastHostID:    20,
		lastHostName:  "prod-1",
	}
	failedNewer := &pendingScreenFallback{
		shapeHash:     "coh0000000000002",
		agent:         "claude",
		agentVersion:  "",
		rule:          "ask_bad_tail",
		failLine:      1,
		failIndex:     0,
		failShape:     "NEW",
		shapes:        []string{"NEW"},
		lines:         2,
		firstSeenAtMs: t2,
		lastSeenAtMs:  t2,
		deltaCount:    2,
		dailyDeltas:   map[string]int64{now.Format("2006-01-02"): 2},
		users:         map[int64]int64{12: t2},
		lastUserID:    12,
		lastHostID:    0,
		lastHostName:  "",
	}
	srv.mergePendingBatchBackLocked([]*pendingScreenFallback{failedNewer})
	got := srv.screenFallbacks.pending["coh0000000000002"]
	if got.lastUserID != 12 || got.lastHostID != 0 || got.lastHostName != "" || got.agentVersion != "" || got.failShape != "NEW" {
		t.Fatalf("mergePendingBatchBackLocked retained stale metadata: %+v", got)
	}
}

// Item 7: Shutdown must emit a WARN log with remaining shape & hit counts when
// unflushed data remains on worker exit, and single write timeout <= shutdownWait.
func TestScreenFallbackShutdownLogsUnflushedWarnAndCapsWriteTimeout(t *testing.T) {
	h := newHarness(t)
	h.srv.screenFallbacks.shutdown()

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, noTimeLogOpts))

	// Close the underlying store so every flush attempt fails during shutdown drain.
	stBroken, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	_ = stBroken.Close()
	h.srv.store = stBroken

	h.srv.screenFallbacks = screenFallbackTracker{
		shutdownWait: 80 * time.Millisecond,
	}
	h.srv.startScreenFallbackWorker()

	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "unflushed0000001", agent: "claude", rule: "ask_bad_tail", failIndex: -1, at: now})
	}
	for i := 0; i < 2; i++ {
		h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "unflushed0000002", agent: "codex", rule: "codex_plan_bad_tail", failIndex: -1, at: now})
	}

	// Shutdown MUST have already written the WARN log BEFORE returning (no extra wait on <-done!).
	h.srv.screenFallbacks.shutdown()

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logs, "level=WARN") ||
		!strings.Contains(logs, "screen_fallback_shutdown_unflushed") ||
		!strings.Contains(logs, "shapes=2") ||
		!strings.Contains(logs, "hits=5") {
		t.Fatalf("expected WARN screen_fallback_shutdown_unflushed with shapes=2 hits=5 immediately on shutdown() return, got:\n%s", logs)
	}

	// Also verify caller-side WARN fallback when worker is completely wedged past the final grace deadline.
	var logMu2 sync.Mutex
	var logBuf2 bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu2, w: &logBuf2}, noTimeLogOpts))
	wedgeRelease := make(chan struct{})
	defer close(wedgeRelease)
	wedged := make(chan struct{}, 1)
	var wedgeOnce sync.Once
	h.srv.screenFallbacks = screenFallbackTracker{
		shutdownWait: 60 * time.Millisecond,
		beforeFlush: func() {
			wedgeOnce.Do(func() {
				wedged <- struct{}{}
				<-wedgeRelease
			})
		},
	}
	h.srv.startScreenFallbackWorker()
	h.srv.enqueueScreenFallback(screenFallbackEvent{shapeHash: "wedged0000000001", agent: "claude", rule: "ask_bad_tail", failIndex: -1, at: now})
	<-wedged
	h.srv.screenFallbacks.shutdown()
	logMu2.Lock()
	logs2 := logBuf2.String()
	logMu2.Unlock()
	if !strings.Contains(logs2, "level=WARN") ||
		!strings.Contains(logs2, "screen_fallback_shutdown_unflushed") ||
		!strings.Contains(logs2, "shapes=1") ||
		!strings.Contains(logs2, "hits=1") {
		t.Fatalf("expected caller-emitted WARN when worker wedged past final deadline, got:\n%s", logs2)
	}
}

// Round 4 Item 3: If Server.Close() begins while ListActiveAdminIDs is blocked/running,
// notified_milestone MUST NOT be updated so the alert is recovered after restart.
func TestScreenFallbackCloseDuringAdminQueryDoesNotAdvanceMilestone(t *testing.T) {
	dataDir := t.TempDir()
	st1, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := st1.CreateUser(context.Background(), "admin", "Admin", "hash", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}

	clk := newSFTestClock(time.Now().UTC().Truncate(time.Second))
	var alertMu sync.Mutex
	var alerts []notify.Note
	hook := func(_ int64, n notify.Note) {
		alertMu.Lock()
		alerts = append(alerts, n)
		alertMu.Unlock()
	}

	newDiskSrv := func(st *store.Store, afterAdmins func()) (*Server, *term.Manager) {
		u, _ := url.Parse("http://127.0.0.1:8080")
		cfg := &config.Config{
			PublicURL:          u,
			MasterKey:          bytes.Repeat([]byte{7}, 32),
			AllowedNetworks:    []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			DeniedNetworks:     []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("0.0.0.0/8")},
			DetachTimeout:      time.Hour,
			LoginIdleTimeout:   time.Hour,
			LoginAbsoluteLimit: 24 * time.Hour,
			MaxSessionsPerUser: 5,
			UploadMaxBytes:     1 << 20,
		}
		v, _ := vault.New(cfg.MasterKey)
		authSvc := auth.NewService(st, cfg.LoginIdleTimeout, cfg.LoginAbsoluteLimit)
		tm := term.NewManager(cfg.DetachTimeout, cfg.MaxSessionsPerUser)
		srv := New(Deps{
			Config: cfg,
			Store:  st,
			Auth:   authSvc,
			Vault:  v,
			Guard:  netguard.New(cfg.AllowedNetworks, cfg.DeniedNetworks),
			Terms:  tm,
			Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		srv.screenFallbacks.shutdown()
		srv.screenFallbacks = screenFallbackTracker{
			nowFn:             clk.now,
			notifyCoalesce:    5 * time.Second,
			notifyMinInterval: 30 * time.Minute,
			notifyHook:        hook,
			afterListAdmins:   afterAdmins,
		}
		srv.startScreenFallbackWorker()
		return srv, tm
	}

	inAdminQuery := make(chan struct{}, 1)
	releaseAdminQuery := make(chan struct{})
	srv1, tm1 := newDiskSrv(st1, func() {
		select {
		case inAdminQuery <- struct{}{}:
		default:
		}
		<-releaseAdminQuery
	})

	srv1.enqueueScreenFallback(screenFallbackEvent{
		shapeHash: "closeadm00000001",
		agent:     "claude",
		rule:      "ask_bad_tail",
		failIndex: 0,
		failShape: "AAA",
		shapes:    []string{"AAA"},
		lines:     1,
		userID:    adminUser.ID,
		at:        clk.now(),
	})
	srv1.screenFallbacks.flushPendingForTest()

	// Trigger alert flush in background; it blocks inside ListActiveAdminIDs.
	clk.add(6 * time.Second)
	stepDone := make(chan struct{})
	go func() {
		srv1.screenFallbacks.stepForTest()
		close(stepDone)
	}()
	<-inAdminQuery

	// Start real Server.Close() while admin query is blocked, wait for s.closed=true, then unblock!
	closeDone := make(chan struct{})
	go func() {
		srv1.Close()
		close(closeDone)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !srv1.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !srv1.closed.Load() {
		t.Fatalf("srv1.closed did not flip true")
	}
	close(releaseAdminQuery)
	<-closeDone
	<-stepDone
	tm1.Shutdown()

	row1, _, err := st1.GetScreenFallback(context.Background(), "closeadm00000001", screenFallbackMaxAge, 14, clk.now())
	if err != nil {
		t.Fatalf("GetScreenFallback after Close during admin query: %v", err)
	}
	if row1.NotifiedMilestone != 0 {
		t.Fatalf("Close() during ListActiveAdminIDs falsely advanced notified_milestone to %d (want 0)", row1.NotifiedMilestone)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}
	alertMu.Lock()
	sent1 := len(alerts)
	alertMu.Unlock()
	if sent1 != 0 {
		t.Fatalf("expected 0 alerts when Close() interrupted admin query, got %d", sent1)
	}

	// Reopen DB on restart -> unnotified milestone MUST be recovered and delivered once!
	st2, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	srv2, tm2 := newDiskSrv(st2, nil)
	defer func() {
		srv2.Close()
		tm2.Shutdown()
	}()
	srv2.screenFallbacks.flushPendingForTest()
	clk.add(6 * time.Second)
	srv2.screenFallbacks.stepForTest()

	alertMu.Lock()
	sent2 := len(alerts)
	alertMu.Unlock()
	if sent2 != 1 {
		t.Fatalf("restart must recover the alert interrupted during Close(), got %d alerts", sent2)
	}
}
