package web

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestScreenFallbackEndpointAuthPrivacyDedupRateLimitAndSizeCap(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, noTimeLogOpts))

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	h.srv.screenFallbacks.nowFn = func() time.Time { return now }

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
	now = now.Add(5 * time.Minute)
	r = member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      18,
		"rule":       "review_bad_tail",
		"fail_line":  17,
		"fail_shape": "OtherTestValue77 别的字啊", // same structural shape as "SecretPassword42 中文内容"!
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
	now = now.Add(5*time.Minute + time.Second)
	r = member.do("POST", "/api/telemetry/screen-fallback", map[string]any{
		"agent":      "claude",
		"lines":      18,
		"rule":       "review_bad_tail",
		"fail_line":  17,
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
	now = now.Add(2 * time.Minute)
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

	now := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	h.srv.screenFallbacks.nowFn = func() time.Time { return now }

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
		tr.record(strings.Repeat("a", 8)+string(rune('0'+i%10))+string(rune('a'+(i/10)%26))+string(rune('A'+(i/260)%26)), now)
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
