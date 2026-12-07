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

// TestFilesSVG verifies the sandboxed SVG preview endpoint:
//   - only .svg regular files up to 1 MiB are served
//   - every security header enforces a scriptless opaque-origin sandbox
//     (sandbox without allow-scripts/allow-same-origin, default-src 'none',
//     style-src 'unsafe-inline', img-src data:, frame-ancestors 'none',
//     X-Frame-Options: DENY, nosniff, no-store, no-referrer)
//   - unauthorized / cross-user / must-change-password / ended-session / invalid
//     path / directory / FIFO responses match /files/text
//   - each served SVG is audited as file.svg
func TestFilesSVG(t *testing.T) {
	e := newFileEnv(t)

	valid := map[string]string{
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg" onload="fetch('/api/me')"><script>alert(1)</script><style>rect{fill:red}</style><rect width="10" height="10"/></svg>`,
		"UPPER.SVG":   `<svg xmlns="http://www.w3.org/2000/svg"><circle r="5"/></svg>`,
		"empty.svg":   "",
	}
	for name, content := range valid {
		os.WriteFile(filepath.Join(e.root, name), []byte(content), 0o644)
		res, body := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/" + name}}), nil, "")
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, body=%q", name, res.StatusCode, body)
		}
		if string(body) != content {
			t.Errorf("%s: body mismatch", name)
		}
		assertSVGPreviewHeaders(t, name, res.Header)
	}

	// Exact 1 MiB boundary is accepted.
	exact := strings.Repeat("a", svgMaxBytes)
	os.WriteFile(filepath.Join(e.root, "exact.svg"), []byte(exact), 0o644)
	if res, body := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/exact.svg"}}), nil, ""); res.StatusCode != http.StatusOK || len(body) != svgMaxBytes {
		t.Errorf("exact 1MB: status=%d len=%d", res.StatusCode, len(body))
	} else {
		assertSVGPreviewHeaders(t, "exact.svg", res.Header)
	}

	// Over 1 MiB is rejected with 413 too_large.
	over := strings.Repeat("a", svgMaxBytes+1)
	os.WriteFile(filepath.Join(e.root, "over.svg"), []byte(over), 0o644)
	if res, body := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/over.svg"}}), nil, ""); res.StatusCode != http.StatusRequestEntityTooLarge || !bytes.Contains(body, []byte(`"too_large"`)) {
		t.Errorf("over 1MB: status=%d body=%q", res.StatusCode, body)
	}

	// Non-SVG extensions are rejected with 415 not_svg.
	for _, name := range []string{"note.txt", "page.html", "pic.png", "icon.svgz", "fake.svg.txt", "svg"} {
		os.WriteFile(filepath.Join(e.root, name), []byte("<svg></svg>"), 0o644)
		res, body := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/" + name}}), nil, "")
		if res.StatusCode != http.StatusUnsupportedMediaType || !bytes.Contains(body, []byte(`"not_svg"`)) {
			t.Errorf("non-svg %s: status=%d body=%q", name, res.StatusCode, body)
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("non-svg %s nosniff=%q", name, got)
		}
		if got := res.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("non-svg %s content-type=%q", name, got)
		}
	}

	// Directory, FIFO, missing file, relative path, and root match /files/text.
	os.Mkdir(filepath.Join(e.root, "dir.svg"), 0o755)
	if res, _ := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/dir.svg"}}), nil, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("folder: %d", res.StatusCode)
	}
	if err := syscall.Mkfifo(filepath.Join(e.root, "pipe.svg"), 0o644); err == nil {
		done := make(chan int, 1)
		go func() {
			res, _ := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/pipe.svg"}}), nil, "")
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
	if res, _ := e.raw("GET", e.url("svg", url.Values{"path": {e.root + "/missing.svg"}}), nil, ""); res.StatusCode != http.StatusNotFound {
		t.Errorf("missing: %d", res.StatusCode)
	}
	if res, _ := e.raw("GET", e.url("svg", url.Values{"path": {"relative.svg"}}), nil, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("relative: %d", res.StatusCode)
	}
	if res, _ := e.raw("GET", e.url("svg", url.Values{"path": {"/"}}), nil, ""); res.StatusCode != http.StatusBadRequest {
		t.Errorf("root: %d", res.StatusCode)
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
	textPath := e.url("text", url.Values{"path": {e.root + "/diagram.svg"}})
	svgPath := e.url("svg", url.Values{"path": {e.root + "/diagram.svg"}})
	bobTextRes, _ := rawAs(bob, textPath)
	bobSVGRes, _ := rawAs(bob, svgPath)
	if bobSVGRes.StatusCode != http.StatusNotFound || bobSVGRes.StatusCode != bobTextRes.StatusCode {
		t.Errorf("cross-user: svg=%d text=%d, want both 404", bobSVGRes.StatusCode, bobTextRes.StatusCode)
	}

	// Must-change-password user matches /files/text (403 password_change_required).
	r := e.c.do("POST", "/api/admin/users", map[string]any{"username": "carol", "role": "member", "password": "carol-temp-password"})
	mustStatus(t, r, 201, "create carol")
	carol := &client{h: e.h}
	mustStatus(t, carol.do("POST", "/api/login", map[string]string{"username": "carol", "password": "carol-temp-password"}), 200, "carol login")
	carolTextRes, _ := rawAs(carol, textPath)
	carolSVGRes, _ := rawAs(carol, svgPath)
	if carolSVGRes.StatusCode != http.StatusForbidden || carolSVGRes.StatusCode != carolTextRes.StatusCode {
		t.Errorf("must-change-password: svg=%d text=%d, want both 403", carolSVGRes.StatusCode, carolTextRes.StatusCode)
	}

	// Audit log recorded file.svg for the 4 successful previews (3 valid + exact 1MB).
	n := 0
	for _, a := range auditActions(t, e.h) {
		if a == "file.svg" {
			n++
		}
	}
	if n != 4 {
		t.Errorf("file.svg audited %d times, want 4", n)
	}

	// Ended session -> 409 session_ended.
	sessObj, err := e.h.terms.Get(1, e.sess)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	sessObj.Close("ended")
	if res, body := e.raw("GET", svgPath, nil, ""); res.StatusCode != http.StatusConflict || !bytes.Contains(body, []byte(`"session_ended"`)) {
		t.Errorf("ended session: status=%d body=%q", res.StatusCode, body)
	}

	// Signed out -> 401.
	e.c.do("POST", "/api/logout", nil)
	if res, _ := e.raw("GET", svgPath, nil, ""); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d", res.StatusCode)
	}
}

func assertSVGPreviewHeaders(t *testing.T, name string, h http.Header) {
	t.Helper()
	if got := h.Get("Content-Type"); got != "image/svg+xml" {
		t.Errorf("%s Content-Type = %q, want image/svg+xml", name, got)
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
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("%s X-Frame-Options = %q, want DENY", name, got)
	}
	if got := h.Get("Content-Disposition"); got != "inline; filename="+name {
		t.Errorf("%s Content-Disposition = %q, want inline; filename=%s", name, got, name)
	}
	csp := h.Get("Content-Security-Policy")
	if csp != svgPreviewCSP {
		t.Errorf("%s CSP = %q, want %q", name, csp, svgPreviewCSP)
	}
	for _, want := range []string{
		"sandbox;",
		"default-src 'none'",
		"style-src 'unsafe-inline'",
		"img-src data:",
		"frame-ancestors 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("%s CSP missing %q: %q", name, want, csp)
		}
	}
	for _, forbid := range []string{
		"allow-scripts",
		"allow-same-origin",
		"allow-popups",
		"allow-top-navigation",
		"allow-forms",
		"script-src",
		"connect-src",
	} {
		if strings.Contains(csp, forbid) {
			t.Errorf("%s CSP must not contain %q: %q", name, forbid, csp)
		}
	}
}
