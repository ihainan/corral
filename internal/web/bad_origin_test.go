package web

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBadOriginWarningLog(t *testing.T) {
	h := newHarness(t)
	var logBuf bytes.Buffer
	h.srv.log = slog.New(slog.NewTextHandler(&logBuf, noTimeLogOpts))

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	h.srv.badOrigins.nowFn = func() time.Time { return now }

	postWithOrigin := func(origin string) resp {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/api/login", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp{Status: res.StatusCode, Body: b}
	}

	const wantMsg = `msg="request origin does not match CORRAL_PUBLIC_URL; set CORRAL_PUBLIC_URL (or CORRAL_EXTRA_URLS) to the address users open"`

	bad1 := "http://127.0.0.1:8080"
	if h.cfg.Origin() == bad1 {
		bad1 = "http://127.0.0.1:8081"
	}

	// 1. Mismatched Origin returns 403 bad_origin without leaking public_url in the
	// response body, and logs one WARN with origin and public_url.
	r := postWithOrigin(bad1)
	mustStatus(t, r, http.StatusForbidden, "mismatched origin POST")
	if r.code() != "bad_origin" {
		t.Fatalf("error code = %q, want bad_origin", r.code())
	}
	if strings.Contains(string(r.Body), h.cfg.Origin()) {
		t.Fatalf("response body must not expose configured public URL %q: %s", h.cfg.Origin(), string(r.Body))
	}
	got := logBuf.String()
	if !strings.Contains(got, "level=WARN") || !strings.Contains(got, wantMsg) ||
		!strings.Contains(got, "origin="+bad1) || !strings.Contains(got, "public_url="+h.cfg.Origin()) {
		t.Fatalf("unexpected first bad_origin WARN log: %s", got)
	}

	// 2. Same Origin within 10 minutes is rate-limited (no second log line).
	logBuf.Reset()
	now = now.Add(9 * time.Minute)
	r = postWithOrigin(bad1)
	mustStatus(t, r, http.StatusForbidden, "repeat mismatched origin POST")
	if r.code() != "bad_origin" {
		t.Fatalf("error code = %q, want bad_origin", r.code())
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected rate-limited silence for repeat origin, got: %s", logBuf.String())
	}

	// 3. A different Origin logs its own WARN.
	bad2 := "https://other.example"
	r = postWithOrigin(bad2)
	mustStatus(t, r, http.StatusForbidden, "second distinct mismatched origin POST")
	if r.code() != "bad_origin" {
		t.Fatalf("error code = %q, want bad_origin", r.code())
	}
	if got := logBuf.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "origin="+bad2) || !strings.Contains(got, "public_url="+h.cfg.Origin()) {
		t.Fatalf("unexpected second origin WARN log: %s", got)
	}

	// 4. After 10 minutes pass, the first Origin logs again.
	logBuf.Reset()
	now = now.Add(2 * time.Minute)
	r = postWithOrigin(bad1)
	mustStatus(t, r, http.StatusForbidden, "post-window mismatched origin POST")
	if got := logBuf.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "origin="+bad1) {
		t.Fatalf("expected WARN after 10m window expiry, got: %s", got)
	}

	// 5. Empty Origin (non-browser client) returns 403 bad_origin and does NOT log.
	logBuf.Reset()
	r = postWithOrigin("")
	mustStatus(t, r, http.StatusForbidden, "empty origin POST")
	if r.code() != "bad_origin" {
		t.Fatalf("error code = %q, want bad_origin", r.code())
	}
	if logBuf.Len() != 0 {
		t.Fatalf("expected no WARN for empty Origin, got: %s", logBuf.String())
	}

	// 6. Overly long Origin is truncated to 200 bytes before logging.
	logBuf.Reset()
	longOrigin := "https://" + strings.Repeat("a", 250) + ".example"
	wantTrunc := longOrigin[:badOriginMaxBytes]
	r = postWithOrigin(longOrigin)
	mustStatus(t, r, http.StatusForbidden, "long origin POST")
	if r.code() != "bad_origin" {
		t.Fatalf("error code = %q, want bad_origin", r.code())
	}
	got = logBuf.String()
	if !strings.Contains(got, "origin="+wantTrunc) {
		t.Fatalf("expected truncated origin (%d bytes) in log, got: %s", badOriginMaxBytes, got)
	}
	if strings.Contains(got, ".example") || strings.Contains(got, longOrigin[:badOriginMaxBytes+1]) {
		t.Fatalf("untruncated origin leaked into log: %s", got)
	}
}

func TestBadOriginWarningCapAndConcurrency(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	b := &badOriginLog{nowFn: func() time.Time { return now }}

	for i := 0; i < badOriginLogCap; i++ {
		o := fmt.Sprintf("https://host-%02d.example", i)
		if !b.allow(o) {
			t.Fatalf("origin %d (%s) should be allowed", i, o)
		}
	}
	if b.allow("https://host-00.example") {
		t.Fatal("host-00 should still be suppressed within window")
	}

	// The 65th distinct origin resets the map so it never exceeds 64 entries.
	if !b.allow("https://host-overflow.example") {
		t.Fatal("overflow origin should be allowed after map reset")
	}
	b.mu.Lock()
	gotLen := len(b.seen)
	b.mu.Unlock()
	if gotLen != 1 {
		t.Fatalf("seen map len after reset = %d, want 1", gotLen)
	}
	if !b.allow("https://host-00.example") {
		t.Fatal("host-00 should be allowed again after map reset")
	}

	// Concurrent callers must be race-free and keep map size bounded.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				b.allow(fmt.Sprintf("https://g%d-%d.example", id, i))
			}
		}(g)
	}
	wg.Wait()

	b.mu.Lock()
	finalLen := len(b.seen)
	b.mu.Unlock()
	if finalLen > badOriginLogCap {
		t.Fatalf("seen map len = %d, exceeds cap %d", finalLen, badOriginLogCap)
	}
}
