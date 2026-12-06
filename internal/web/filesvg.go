package web

import (
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/pkg/sftp"

	"github.com/ihainan/corral/internal/term"
)

// An SVG file of the session's host served for <img> preview in the files panel.
// Only .svg regular files up to svgMaxBytes are served. Unlike an in-page
// same-origin blob: URL (which runs scripts under the gateway origin if opened
// in a new tab), this endpoint enforces a scriptless opaque-origin sandbox CSP
// and nosniff so even a top-level navigation cannot execute scripts or access
// Corral's origin, cookies, or APIs.
const (
	svgMaxBytes   = textMaxBytes // 1 MiB, matches /files/text and preview.svgTooLarge
	svgPreviewCSP = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'"
)

func isSVGPath(p string) bool {
	return strings.ToLower(path.Ext(p)) == ".svg"
}

func (s *Server) apiFilesSVG(w http.ResponseWriter, r *http.Request) {
	checkExt := func(p string) bool {
		if !isSVGPath(p) {
			writeError(w, http.StatusUnsupportedMediaType, "not_svg", "only SVG files can be previewed")
			return false
		}
		return true
	}
	s.withReadableFile(w, r, checkExt, func(sess *term.Session, p string, f *sftp.File, fi os.FileInfo, t *transfer) {
		if fi.Size() > svgMaxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the SVG file is too large to preview")
			return
		}
		data, tooLarge, err := readFileLimit(f, t, svgMaxBytes)
		if err != nil {
			writeFileError(w, err)
			return
		}
		if tooLarge { // (it grew since)
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the SVG file is too large to preview")
			return
		}
		s.audit(r, "file.svg", sess.HostName, map[string]any{"session": sess.ID, "path": p, "bytes": len(data)})
		disp := mime.FormatMediaType("inline", map[string]string{"filename": path.Base(p)})
		if disp == "" {
			disp = "inline"
		}
		h := w.Header()
		h.Set("Content-Type", "image/svg+xml")
		h.Set("Content-Disposition", disp)
		h.Set("Content-Length", strconv.Itoa(len(data)))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", svgPreviewCSP)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}
