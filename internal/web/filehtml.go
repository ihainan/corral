package web

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/pkg/sftp"

	"github.com/ihainan/corral/internal/term"
)

// An HTML file of the session's host served strictly for sandboxed iframe
// preview in the files panel. Only .html/.htm regular files up to htmlMaxBytes
// are served. The response overrides the global frame-ancestors 'none' /
// X-Frame-Options: DENY headers solely for this endpoint so Corral's own page
// can embed it, while enforcing an opaque-origin sandbox (no allow-same-origin,
// no connect-src, no popups/top-navigation/forms) so nothing in the document
// can reach Corral's DOM, cookies, storage, or APIs.
const (
	htmlMaxBytes   = 2 << 20
	htmlPreviewCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; frame-ancestors 'self'"
)

func isHTMLPath(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".html" || ext == ".htm"
}

func setHTMLPreviewHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", htmlPreviewCSP)
}

func wantsHTMLPreviewError(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Sec-Fetch-Dest"), "iframe") ||
		strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func safeErrorCode(code string) string {
	if code == "" {
		return "internal"
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return "internal"
		}
	}
	return code
}

// htmlErrorWriter intercepts >=400 error responses on GET /api/sessions/{id}/files/html
// (including auth/guard errors) so they remain embeddable by Corral itself under the
// same strict sandbox CSP and, for iframe navigations, return a minimal static HTML
// page (never containing any host file content) that reports the error code to the
// parent window for localized in-app feedback and retry.
type htmlErrorWriter struct {
	w      http.ResponseWriter
	r      *http.Request
	status int
	buf    bytes.Buffer
}

func (hw *htmlErrorWriter) Header() http.Header { return hw.w.Header() }

func (hw *htmlErrorWriter) Unwrap() http.ResponseWriter { return hw.w }

func (hw *htmlErrorWriter) WriteHeader(code int) {
	if hw.status != 0 {
		return
	}
	hw.status = code
	if code < http.StatusBadRequest {
		hw.w.WriteHeader(code)
	}
}

func (hw *htmlErrorWriter) Write(b []byte) (int, error) {
	if hw.status == 0 {
		hw.WriteHeader(http.StatusOK)
	}
	if hw.status >= http.StatusBadRequest {
		return hw.buf.Write(b)
	}
	return hw.w.Write(b)
}

func (hw *htmlErrorWriter) finish() {
	if hw.status < http.StatusBadRequest {
		return
	}
	h := hw.w.Header()
	setHTMLPreviewHeaders(h)
	if !wantsHTMLPreviewError(hw.r) {
		h.Set("Content-Length", strconv.Itoa(hw.buf.Len()))
		hw.w.WriteHeader(hw.status)
		_, _ = hw.w.Write(hw.buf.Bytes())
		return
	}
	var errBody struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(hw.buf.Bytes(), &errBody)
	code := safeErrorCode(errBody.Error)
	msg := errBody.Message
	if msg == "" {
		msg = http.StatusText(hw.status)
	}
	payload, _ := json.Marshal(struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
		Code   string `json:"code"`
	}{
		Type:   "corral-html-preview-error",
		Status: hw.status,
		Code:   code,
	})
	page := "<!doctype html><meta charset=\"utf-8\">" +
		"<style>body{margin:0;padding:24px;font:14px/1.5 system-ui,sans-serif;color:#5a606c;background:transparent}</style>" +
		"<p>" + html.EscapeString(msg) + "</p>" +
		"<script>try{parent.postMessage(" + string(payload) + ",'*')}catch(e){}</script>"
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(page)))
	hw.w.WriteHeader(hw.status)
	_, _ = hw.w.Write([]byte(page))
}

func (s *Server) htmlPreviewErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hw := &htmlErrorWriter{w: w, r: r}
		next.ServeHTTP(hw, r)
		hw.finish()
	})
}

func (s *Server) apiFilesHTML(w http.ResponseWriter, r *http.Request) {
	checkExt := func(p string) bool {
		if !isHTMLPath(p) {
			writeError(w, http.StatusUnsupportedMediaType, "not_html", "only HTML files can be previewed")
			return false
		}
		return true
	}
	s.withReadableFile(w, r, checkExt, func(sess *term.Session, p string, f *sftp.File, fi os.FileInfo, t *transfer) {
		if fi.Size() > htmlMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the HTML file is too large to preview")
			return
		}
		data, tooLarge, err := readFileLimit(f, t, htmlMaxBytes)
		if err != nil {
			writeFileError(w, err)
			return
		}
		if tooLarge { // (it grew since)
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the HTML file is too large to preview")
			return
		}
		s.audit(r, "file.html", sess.HostName, map[string]any{"session": sess.ID, "path": p, "bytes": len(data)})
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Length", strconv.Itoa(len(data)))
		setHTMLPreviewHeaders(h)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}
