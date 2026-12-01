package web

import (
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
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Content-Security-Policy", htmlPreviewCSP)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}
