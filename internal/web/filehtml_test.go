package web

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestFilesHTML verifies the sandboxed HTML preview endpoint:
//   - only .html/.htm regular files up to 2 MB are served
//   - unauthorized / cross-user / ended-session responses match /files/text
//   - every security header matches the isolation contract (opaque-origin sandbox,
//     no connect-src, frame-ancestors 'self', SAMEORIGIN, nosniff, no-store, no-referrer)
//   - other endpoints keep frame-ancestors 'none' and X-Frame-Options: DENY
//   - each served preview is audited as file.html
func TestFilesHTML(t *testing.T) {
	e := newFileEnv(t)

	// Valid .html and .htm (case-insensitive) files.
	valid := map[string]string{
		"candidates-1201.html": "<!doctype html><meta charset=\"utf-8\"><h1>首批归档名单</h1><script>document.title='ok'</script>",
		"report.htm":           "<html><body><p>ok</p></body></html>",
		"UPPER.HTML":           "<html><body>upper</body></html>",
		"empty.html":           "",
	}
	for name, content := range valid {
		os.WriteFile(filepath.Join(e.root, name), []byte(content), 0o644)
		res, body := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/" + name}}), nil, "")
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, body=%q", name, res.StatusCode, body)
		}
		if string(body) != content {
			t.Errorf("%s: body mismatch", name)
		}
		assertHTMLPreviewHeaders(t, name, res.Header)
	}

	// Exact 2 MB boundary is accepted.
	exact := strings.Repeat("a", htmlMaxBytes)
	os.WriteFile(filepath.Join(e.root, "exact.html"), []byte(exact), 0o644)
	if res, body := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/exact.html"}}), nil, ""); res.StatusCode != http.StatusOK || len(body) != htmlMaxBytes {
		t.Errorf("exact 2MB: status=%d len=%d", res.StatusCode, len(body))
	} else {
		assertHTMLPreviewHeaders(t, "exact.html", res.Header)
	}

	// Over 2 MB is rejected with 413 too_large.
	over := strings.Repeat("a", htmlMaxBytes+1)
	os.WriteFile(filepath.Join(e.root, "over.html"), []byte(over), 0o644)
	if res, body := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/over.html"}}), nil, ""); res.StatusCode != http.StatusRequestEntityTooLarge || !bytes.Contains(body, []byte(`"too_large"`)) {
		t.Errorf("over 2MB: status=%d body=%q", res.StatusCode, body)
	}

	// Non-HTML extensions are rejected with 415 not_html (and error headers remain embeddable).
	for _, name := range []string{"note.txt", "icon.svg", "app.js", "page.xhtml", "fake.html.txt", "html"} {
		os.WriteFile(filepath.Join(e.root, name), []byte("<html>SECRET_FILE_MARKER</html>"), 0o644)
		res, body := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/" + name}}), nil, "")
		if res.StatusCode != http.StatusUnsupportedMediaType || !bytes.Contains(body, []byte(`"not_html"`)) {
			t.Errorf("non-html %s: status=%d body=%q", name, res.StatusCode, body)
		}
		assertHTMLPreviewErrorHeaders(t, "non-html-json:"+name, res.Header, "application/json")
	}

	// Iframe navigation error responses (404, 413, 415, 429 busy, 409 ended, 401 signed out)
	// must be embeddable under htmlPreviewCSP, report the error code via postMessage,
	// and never include any remote file content or file path.
	rawIframe := func(u string, withCookie bool) (*http.Response, []byte) {
		req, _ := http.NewRequest("GET", e.h.ts.URL+u, nil)
		req.Header.Set("Origin", e.h.cfg.Origin())
		req.Header.Set("Sec-Fetch-Dest", "iframe")
		req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
		if withCookie && e.c.cookie != "" {
			req.AddCookie(&http.Cookie{Name: e.h.srv.cookieName(), Value: e.c.cookie})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var buf bytes.Buffer
		buf.ReadFrom(res.Body)
		return res, buf.Bytes()
	}
	assertIframeErr := func(label, u string, withCookie bool, wantStatus int, wantCode string, forbidden ...string) {
		t.Helper()
		res, body := rawIframe(u, withCookie)
		if res.StatusCode != wantStatus {
			t.Fatalf("%s: status=%d want %d body=%q", label, res.StatusCode, wantStatus, body)
		}
		assertHTMLPreviewErrorHeaders(t, label, res.Header, "text/html; charset=utf-8")
		if !bytes.Contains(body, []byte(`"type":"corral-html-preview-error"`)) || !bytes.Contains(body, []byte(`"code":"`+wantCode+`"`)) {
			t.Errorf("%s: missing postMessage payload for %q in %q", label, wantCode, body)
		}
		for _, bad := range forbidden {
			if bad != "" && bytes.Contains(body, []byte(bad)) {
				t.Errorf("%s: error page leaked %q", label, bad)
			}
		}
	}
	os.WriteFile(filepath.Join(e.root, "big-secret.html"), append([]byte("LEAK_OVER_2MB_CONTENT"), bytes.Repeat([]byte("x"), htmlMaxBytes)...), 0o644)
	assertIframeErr("iframe-404", e.url("html", url.Values{"path": {e.root + "/missing-secret-name.html"}}), true, http.StatusNotFound, "file_not_found", "missing-secret-name.html")
	assertIframeErr("iframe-413", e.url("html", url.Values{"path": {e.root + "/big-secret.html"}}), true, http.StatusRequestEntityTooLarge, "too_large", "LEAK_OVER_2MB_CONTENT", "big-secret.html")
	assertIframeErr("iframe-415", e.url("html", url.Values{"path": {e.root + "/note.txt"}}), true, http.StatusUnsupportedMediaType, "not_html", "SECRET_FILE_MARKER", "note.txt")
	assertIframeErr("iframe-401", e.url("html", url.Values{"path": {e.root + "/candidates-1201.html"}}), false, http.StatusUnauthorized, "unauthorized", "candidates-1201.html")

	// Occupy all upload/transfer slots on the session -> /files/html returns embeddable 429 busy.
	sessObj, err := e.h.terms.Get(1, e.sess)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	var releases []func()
	for {
		rel, ok := sessObj.UploadSlot()
		if !ok {
			break
		}
		releases = append(releases, rel)
	}
	assertIframeErr("iframe-429-busy", e.url("html", url.Values{"path": {e.root + "/candidates-1201.html"}}), true, http.StatusTooManyRequests, "busy", "candidates-1201.html")
	for _, rel := range releases {
		rel()
	}

	// Other endpoints' error responses MUST keep global frame-ancestors 'none' and X-Frame-Options: DENY.
	for _, u := range []string{
		e.url("text", url.Values{"path": {e.root + "/missing.html"}}),
		e.url("view", url.Values{"path": {e.root + "/missing.png"}}),
	} {
		res, _ := rawIframe(u, true)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status=%d, want 404", u, res.StatusCode)
		}
		if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s error X-Frame-Options = %q, want DENY", u, got)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s error CSP = %q, want frame-ancestors 'none'", u, csp)
		}
	}
	if res, _ := rawIframe("/api/me", false); res.StatusCode != http.StatusUnauthorized || res.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("/api/me 401 headers mutated: status=%d xfo=%q csp=%q", res.StatusCode, res.Header.Get("X-Frame-Options"), res.Header.Get("Content-Security-Policy"))
	}

	// Directory, FIFO, missing file, and relative path match /files/text.
	os.Mkdir(filepath.Join(e.root, "dir.html"), 0o755)
	if res, _ := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/dir.html"}}), nil, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("folder: %d", res.StatusCode)
	}
	if err := syscall.Mkfifo(filepath.Join(e.root, "pipe.html"), 0o644); err == nil {
		done := make(chan int, 1)
		go func() {
			res, _ := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/pipe.html"}}), nil, "")
			done <- res.StatusCode
		}()
		select {
		case st := <-done:
			if st != http.StatusBadRequest {
				t.Errorf("fifo: %d", st)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("fifo: blocked")
		}
	}
	if res, _ := e.raw("GET", e.url("html", url.Values{"path": {e.root + "/missing.html"}}), nil, ""); res.StatusCode != http.StatusNotFound {
		t.Errorf("missing: %d", res.StatusCode)
	}
	if res, _ := e.raw("GET", e.url("html", url.Values{"path": {"relative.html"}}), nil, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("relative: %d", res.StatusCode)
	}

	// Other endpoints MUST retain global frame-ancestors 'none' and X-Frame-Options: DENY.
	for _, u := range []string{
		e.url("text", url.Values{"path": {e.root + "/candidates-1201.html"}}),
		"/api/me",
		"/",
	} {
		res, _ := e.raw("GET", u, nil, "")
		if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s X-Frame-Options = %q, want DENY", u, got)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s CSP = %q, want frame-ancestors 'none'", u, csp)
		}
	}

	// Cross-user access matches /files/text (404 not_found).
	bob := e.h.member(e.c, "bob")
	rawAs := func(c *client, u string) (*http.Response, []byte) {
		req, _ := http.NewRequest("GET", e.h.ts.URL+u, nil)
		req.Header.Set("Origin", e.h.cfg.Origin())
		if c.cookie != "" {
			req.AddCookie(&http.Cookie{Name: e.h.srv.cookieName(), Value: c.cookie})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var buf bytes.Buffer
		buf.ReadFrom(res.Body)
		return res, buf.Bytes()
	}
	textPath := e.url("text", url.Values{"path": {e.root + "/candidates-1201.html"}})
	htmlPath := e.url("html", url.Values{"path": {e.root + "/candidates-1201.html"}})
	bobTextRes, _ := rawAs(bob, textPath)
	bobHTMLRes, _ := rawAs(bob, htmlPath)
	if bobHTMLRes.StatusCode != http.StatusNotFound || bobHTMLRes.StatusCode != bobTextRes.StatusCode {
		t.Errorf("cross-user: html=%d text=%d, want both 404", bobHTMLRes.StatusCode, bobTextRes.StatusCode)
	}

	// Must-change-password user matches /files/text (403 password_change_required).
	r := e.c.do("POST", "/api/admin/users", map[string]any{"username": "carol", "role": "member", "password": "carol-temp-password"})
	mustStatus(t, r, 201, "create carol")
	carol := &client{h: e.h}
	mustStatus(t, carol.do("POST", "/api/login", map[string]string{"username": "carol", "password": "carol-temp-password"}), 200, "carol login")
	carolTextRes, _ := rawAs(carol, textPath)
	carolHTMLRes, _ := rawAs(carol, htmlPath)
	if carolHTMLRes.StatusCode != http.StatusForbidden || carolHTMLRes.StatusCode != carolTextRes.StatusCode {
		t.Errorf("must-change-password: html=%d text=%d, want both 403", carolHTMLRes.StatusCode, carolTextRes.StatusCode)
	}

	// Audit log recorded file.html for the 5 successful previews (4 valid + exact 2MB).
	n := 0
	for _, a := range auditActions(t, e.h) {
		if a == "file.html" {
			n++
		}
	}
	if n != 5 {
		t.Errorf("file.html audited %d times, want 5", n)
	}

	// Ended session (still in manager) -> embeddable 409 session_ended.
	sessObj.Close("ended")
	assertIframeErr("iframe-409-ended", htmlPath, true, http.StatusConflict, "session_ended", "candidates-1201.html")

	// Signed out -> 401.
	e.c.do("POST", "/api/logout", nil)
	if res, _ := e.raw("GET", htmlPath, nil, ""); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d", res.StatusCode)
	}
}

func assertHTMLPreviewErrorHeaders(t *testing.T, name string, h http.Header, wantCTPrefix string) {
	t.Helper()
	if got := h.Get("Content-Type"); !strings.HasPrefix(got, wantCTPrefix) {
		t.Errorf("%s Content-Type = %q, want prefix %q", name, got, wantCTPrefix)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s X-Content-Type-Options = %q, want nosniff", name, got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s Cache-Control = %q, want no-store", name, got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("%s Referrer-Policy = %q, want no-referrer", name, got)
	}
	if got := h.Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("%s X-Frame-Options = %q, want SAMEORIGIN", name, got)
	}
	if got := h.Get("Content-Security-Policy"); got != htmlPreviewCSP {
		t.Errorf("%s CSP = %q, want %q", name, got, htmlPreviewCSP)
	}
}

func assertHTMLPreviewHeaders(t *testing.T, name string, h http.Header) {
	t.Helper()
	if got := h.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("%s Content-Type = %q, want text/html; charset=utf-8", name, got)
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("%s X-Content-Type-Options = %q, want nosniff", name, got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s Cache-Control = %q, want no-store", name, got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("%s Referrer-Policy = %q, want no-referrer", name, got)
	}
	if got := h.Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("%s X-Frame-Options = %q, want SAMEORIGIN", name, got)
	}
	csp := h.Get("Content-Security-Policy")
	if csp != htmlPreviewCSP {
		t.Errorf("%s CSP = %q, want %q", name, csp, htmlPreviewCSP)
	}
	for _, want := range []string{
		"sandbox allow-scripts",
		"default-src 'none'",
		"script-src 'unsafe-inline'",
		"style-src 'unsafe-inline'",
		"img-src data: blob:",
		"font-src data:",
		"media-src data: blob:",
		"frame-ancestors 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("%s CSP missing %q: %q", name, want, csp)
		}
	}
	for _, forbid := range []string{
		"allow-same-origin",
		"allow-popups",
		"allow-top-navigation",
		"allow-forms",
		"connect-src",
	} {
		if strings.Contains(csp, forbid) {
			t.Errorf("%s CSP must not contain %q: %q", name, forbid, csp)
		}
	}
}
