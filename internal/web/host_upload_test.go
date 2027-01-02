package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/store"
)

func hostUploadRequestWithQuery(t *testing.T, c *client, hostID int64, query, fieldName, fileName string, data []byte, origin string, includeOrigin bool) resp {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if fieldName != "" {
		fw, err := mw.CreateFormFile(fieldName, fileName)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("Write multipart: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart: %v", err)
	}
	target := fmt.Sprintf("%s/api/hosts/%d/upload", c.h.ts.URL, hostID)
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequest("POST", target, &buf)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if includeOrigin {
		req.Header.Set("Origin", origin)
	}
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: c.h.srv.cookieName(), Value: c.cookie})
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do upload: %v", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{Status: res.StatusCode, Body: b}
}

func hostUploadRequest(t *testing.T, c *client, hostID int64, fieldName, fileName string, data []byte, origin string, includeOrigin bool) resp {
	t.Helper()
	return hostUploadRequestWithQuery(t, c, hostID, "", fieldName, fileName, data, origin, includeOrigin)
}

func hostViewRaw(t *testing.T, c *client, hostID int64, remotePath, origin string) (*http.Response, []byte) {
	t.Helper()
	u := fmt.Sprintf("%s/api/hosts/%d/files/view?path=%s", c.h.ts.URL, hostID, url.QueryEscape(remotePath))
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if c.cookie != "" {
		req.AddCookie(&http.Cookie{Name: c.h.srv.cookieName(), Value: c.cookie})
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do view: %v", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func sampleLosslessWebP(w, h int) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WEBPVP8L\x00\x00\x00\x00\x2f")
	b = binary.LittleEndian.AppendUint32(b, uint32(w-1)|uint32(h-1)<<14)
	b = append(b, make([]byte, 8)...)
	return b
}

func TestHostUploadZeroSessionAndView(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := currentUserID(t, admin)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(admin, srv.Addr.Port)
	pinTestSSHServerKey(t, h, uid, hostID, srv)

	if running := h.terms.Running(uid, hostID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions, got %d", len(running))
	}

	pngBytes := pngOf(4, 3)
	webpBytes := sampleLosslessWebP(5, 4)
	txtBytes := []byte("hello from 0-session upload\n")

	cases := []struct {
		name     string
		fileName string
		data     []byte
		wantExt  string
		wantType string
	}{
		{"png", "shot.png", pngBytes, ".png", "image/png"},
		{"webp", "clip.webp", webpBytes, ".webp", "image/webp"},
		{"text", "note.txt", txtBytes, ".txt", "text/plain; charset=utf-8"},
	}

	uploadedPaths := map[string]string{}
	for _, tc := range cases {
		r := hostUploadRequest(t, admin, hostID, "file", tc.fileName, tc.data, h.cfg.Origin(), true)
		mustStatus(t, r, http.StatusCreated, "upload "+tc.name)
		j := r.json()
		p, _ := j["path"].(string)
		if !strings.HasPrefix(p, filepath.Join(root, ".cache", "corral", "uploads")+"/") || !strings.HasSuffix(p, tc.wantExt) {
			t.Fatalf("%s: unexpected upload path %q", tc.name, p)
		}
		if gotBytes := int64(j["bytes"].(float64)); gotBytes != int64(len(tc.data)) {
			t.Fatalf("%s: bytes = %d, want %d", tc.name, gotBytes, len(tc.data))
		}
		if gotType := j["type"]; gotType != tc.wantType {
			t.Fatalf("%s: type = %v, want %q", tc.name, gotType, tc.wantType)
		}
		if gotPrefix, ok := j["prefix"].(string); !ok || gotPrefix != "" {
			t.Fatalf("%s: prefix = %#v, want empty string", tc.name, j["prefix"])
		}

		// Verify remote permissions (0700 dirs, 0600 file) and content.
		for _, dir := range []string{
			filepath.Join(root, ".cache", "corral"),
			filepath.Join(root, ".cache", "corral", "uploads"),
		} {
			fi, err := os.Stat(dir)
			if err != nil {
				t.Fatalf("stat %s: %v", dir, err)
			}
			if fi.Mode().Perm() != 0o700 {
				t.Errorf("%s perm = %#o, want 0700", dir, fi.Mode().Perm())
			}
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat uploaded %s: %v", p, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s file perm = %#o, want 0600", tc.name, fi.Mode().Perm())
		}
		disk, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(disk, tc.data) {
			t.Fatalf("%s disk content mismatch: err=%v len=%d", tc.name, err, len(disk))
		}
		uploadedPaths[tc.name] = p
	}

	// View uploaded PNG via GET /api/hosts/{id}/files/view.
	res, body := hostViewRaw(t, admin, hostID, uploadedPaths["png"], "")
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, pngBytes) {
		t.Fatalf("view png: status=%d len=%d", res.StatusCode, len(body))
	}
	if got := res.Header.Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", got)
	}
	if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := res.Header.Get("Content-Security-Policy"); got != "sandbox; default-src 'none'" {
		t.Errorf("Content-Security-Policy = %q, want sandbox; default-src 'none'", got)
	}
	if got := res.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "inline; filename=") {
		t.Errorf("Content-Disposition = %q, want inline; filename=...", got)
	}

	// View uploaded WebP succeeds too.
	res, body = hostViewRaw(t, admin, hostID, uploadedPaths["webp"], "")
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, webpBytes) || res.Header.Get("Content-Type") != "image/webp" {
		t.Fatalf("view webp: status=%d type=%q len=%d", res.StatusCode, res.Header.Get("Content-Type"), len(body))
	}

	// View plain text file uploaded via host upload -> 415 not_an_image.
	res, body = hostViewRaw(t, admin, hostID, uploadedPaths["text"], "")
	if res.StatusCode != http.StatusUnsupportedMediaType || !bytes.Contains(body, []byte(`"not_an_image"`)) {
		t.Fatalf("view text: status=%d body=%s", res.StatusCode, body)
	}

	// SVG and HTML (even named .png) are rejected with 415 not_an_image.
	for name, content := range map[string][]byte{
		"vector.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"page.html":  []byte(`<html><body><script>alert(1)</script></body></html>`),
		"fake.png":   append([]byte("\x89PNG\r\n\x1a\n"), []byte("<html>not png</html>")...),
	} {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, content, 0o644); err != nil {
			t.Fatal(err)
		}
		res, body := hostViewRaw(t, admin, hostID, p, "")
		if res.StatusCode != http.StatusUnsupportedMediaType || !bytes.Contains(body, []byte(`"not_an_image"`)) {
			t.Errorf("view %s: status=%d body=%s, want 415 not_an_image", name, res.StatusCode, body)
		}
	}

	// Oversized pixel dimensions rejected with 413 too_large.
	hugePath := filepath.Join(root, "huge.png")
	if err := os.WriteFile(hugePath, pngOf(10000, 6000), 0o644); err != nil {
		t.Fatal(err)
	}
	res, body = hostViewRaw(t, admin, hostID, hugePath, "")
	if res.StatusCode != http.StatusRequestEntityTooLarge || !bytes.Contains(body, []byte(`"too_large"`)) {
		t.Errorf("view huge.png: status=%d body=%s, want 413 too_large", res.StatusCode, body)
	}

	// Bad paths and non-regular files.
	for _, bad := range []string{"", "/", "relative/a.png"} {
		res, body := hostViewRaw(t, admin, hostID, bad, "")
		if res.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte(`"bad_path"`)) {
			t.Errorf("view bad path %q: status=%d body=%s, want 400 bad_path", bad, res.StatusCode, body)
		}
	}
	dirPath := filepath.Join(root, "folder.png")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	res, body = hostViewRaw(t, admin, hostID, dirPath, "")
	if res.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte(`"not_a_file"`)) {
		t.Errorf("view dir: status=%d body=%s, want 400 not_a_file", res.StatusCode, body)
	}
	res, _ = hostViewRaw(t, admin, hostID, filepath.Join(root, "missing.png"), "")
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("view missing: status=%d, want 404", res.StatusCode)
	}

	// Verify file.upload and file.view audit events recorded.
	uploadsAudited, viewsAudited := 0, 0
	for _, a := range auditActions(t, h) {
		switch a {
		case "file.upload":
			uploadsAudited++
		case "file.view":
			viewsAudited++
		}
	}
	if uploadsAudited != 3 {
		t.Errorf("file.upload audited %d times, want 3", uploadsAudited)
	}
	if viewsAudited != 2 {
		t.Errorf("file.view audited %d times, want 2", viewsAudited)
	}

	// Still 0 running terminal sessions and 0 leaked hostSFTP slots.
	if running := h.terms.Running(uid, hostID); len(running) != 0 {
		t.Fatalf("expected 0 running sessions after host upload/view, got %d", len(running))
	}
	h.srv.hostSFTPs.mu.Lock()
	leaked := len(h.srv.hostSFTPs.active)
	h.srv.hostSFTPs.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("hostSFTPLimiter leaked %d entries", leaked)
	}
}

func TestHostUploadLimitRemovesPartialFile(t *testing.T) {
	const limit = 64 << 10
	h := newHarness(t, func(c *config.Config) { c.UploadMaxBytes = limit })
	admin := h.admin()
	uid := currentUserID(t, admin)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(admin, srv.Addr.Port)
	pinTestSSHServerKey(t, h, uid, hostID, srv)

	// Exactly at limit succeeds.
	exact := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, limit-8)...)
	r := hostUploadRequest(t, admin, hostID, "file", "ok.png", exact, h.cfg.Origin(), true)
	mustStatus(t, r, http.StatusCreated, "upload exactly at limit")
	okPath := r.json()["path"].(string)

	// One byte over limit returns 413 too_large and removes the partial file.
	over := append(append([]byte(nil), exact...), 0)
	r = hostUploadRequest(t, admin, hostID, "file", "big.png", over, h.cfg.Origin(), true)
	if r.Status != http.StatusRequestEntityTooLarge || r.code() != "too_large" {
		t.Fatalf("over-limit upload: status=%d body=%s, want 413 too_large", r.Status, r.Body)
	}

	entries, err := os.ReadDir(filepath.Join(root, ".cache", "corral", "uploads"))
	if err != nil {
		t.Fatalf("ReadDir uploads: %v", err)
	}
	if len(entries) != 1 || filepath.Join(root, ".cache", "corral", "uploads", entries[0].Name()) != okPath {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("partial file was not removed; uploads dir contains %v (want only %s)", names, filepath.Base(okPath))
	}
}

func TestHostUploadValidationAuthCSRFAndOwnership(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	bob := h.member(admin, "bob")
	aliceID := currentUserID(t, alice)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(alice, srv.Addr.Port)
	pinTestSSHServerKey(t, h, aliceID, hostID, srv)

	// Legacy auth=ask host with 0 open sessions.
	askHost, err := h.store.CreateHost(context.Background(), &store.Host{
		OwnerID:  aliceID,
		Name:     "ask-only",
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		Username: "alice",
		Auth:     store.AuthAsk,
	})
	if err != nil {
		t.Fatalf("CreateHost ask: %v", err)
	}
	pinTestSSHServerKey(t, h, aliceID, askHost.ID, srv)

	// Non-multipart, missing-boundary, and non-form-data multipart Content-Type
	// headers return 400 bad_request BEFORE dialing SSH (proved against askHost).
	r := alice.do("POST", fmt.Sprintf("/api/hosts/%d/upload", askHost.ID), map[string]any{"not": "multipart"})
	if r.Status != http.StatusBadRequest || r.code() != "bad_request" {
		t.Fatalf("non-multipart upload: status=%d body=%s, want 400 bad_request", r.Status, r.Body)
	}
	for _, ct := range []string{"multipart/form-data", "multipart/form-data; boundary=   ", "multipart/mixed; boundary=x"} {
		req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/hosts/%d/upload", h.ts.URL, askHost.ID), strings.NewReader("--x--\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Origin", h.cfg.Origin())
		req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: alice.cookie})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		rr := resp{Status: res.StatusCode, Body: b}
		if rr.Status != http.StatusBadRequest || rr.code() != "bad_request" {
			t.Fatalf("Content-Type %q on askHost: status=%d body=%s, want 400 bad_request", ct, rr.Status, rr.Body)
		}
	}

	// host_version validation & stale-version rejection BEFORE dialing SSH.
	for _, badVer := range []string{"abc", "0", "-1"} {
		r = hostUploadRequestWithQuery(t, alice, askHost.ID, "host_version="+badVer, "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
		if r.Status != http.StatusBadRequest || r.code() != "bad_request" {
			t.Fatalf("host_version=%s on askHost: status=%d body=%s, want 400 bad_request", badVer, r.Status, r.Body)
		}
	}
	r = hostUploadRequestWithQuery(t, alice, askHost.ID, fmt.Sprintf("host_version=%d", askHost.Version+1), "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusConflict || r.code() != "connection_revoked" {
		t.Fatalf("stale host_version on askHost: status=%d body=%s, want 409 connection_revoked", r.Status, r.Body)
	}

	// Matching host_version succeeds (201), and after editing the host (bumping Version)
	// the old host_version is rejected with 409 connection_revoked.
	curHost, err := h.store.Host(context.Background(), aliceID, hostID)
	if err != nil {
		t.Fatalf("Host: %v", err)
	}
	r = hostUploadRequestWithQuery(t, alice, hostID, fmt.Sprintf("host_version=%d", curHost.Version), "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	mustStatus(t, r, http.StatusCreated, "upload with matching host_version")

	mustStatus(t, alice.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name": "box-renamed", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	}), http.StatusOK, "edit host to bump Version")
	r = hostUploadRequestWithQuery(t, alice, hostID, fmt.Sprintf("host_version=%d", curHost.Version), "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusConflict || r.code() != "connection_revoked" {
		t.Fatalf("stale host_version after edit: status=%d body=%s, want 409 connection_revoked", r.Status, r.Body)
	}

	// Empty file / missing "file" part on a connected host return 400 bad_request.
	r = hostUploadRequest(t, alice, hostID, "file", "empty.png", nil, h.cfg.Origin(), true)
	if r.Status != http.StatusBadRequest || r.code() != "bad_request" {
		t.Fatalf("empty upload: status=%d body=%s, want 400 bad_request", r.Status, r.Body)
	}
	r = hostUploadRequest(t, alice, hostID, "other", "a.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusBadRequest || r.code() != "bad_request" {
		t.Fatalf("missing file part: status=%d body=%s, want 400 bad_request", r.Status, r.Body)
	}

	// Valid upload & view against auth=ask host with 0 open sessions -> 409 interactive_auth_required.
	r = hostUploadRequest(t, alice, askHost.ID, "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusConflict || r.code() != "interactive_auth_required" {
		t.Fatalf("ask host upload: status=%d body=%s, want 409 interactive_auth_required", r.Status, r.Body)
	}
	res, body := hostViewRaw(t, alice, askHost.ID, filepath.Join(root, "a.png"), "")
	if res.StatusCode != http.StatusConflict || !bytes.Contains(body, []byte(`"interactive_auth_required"`)) {
		t.Fatalf("ask host view: status=%d body=%s, want 409 interactive_auth_required", res.StatusCode, body)
	}

	// Unowned host (Bob accessing Alice's host) and nonexistent host -> 404 not_found.
	r = hostUploadRequest(t, bob, hostID, "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusNotFound || r.code() != "not_found" {
		t.Fatalf("bob upload alice host: status=%d body=%s, want 404 not_found", r.Status, r.Body)
	}
	r = hostUploadRequest(t, alice, 999999, "file", "ok.png", pngOf(2, 2), h.cfg.Origin(), true)
	if r.Status != http.StatusNotFound || r.code() != "not_found" {
		t.Fatalf("nonexistent host upload: status=%d body=%s, want 404 not_found", r.Status, r.Body)
	}
	res, body = hostViewRaw(t, bob, hostID, filepath.Join(root, "a.png"), "")
	if res.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(`"not_found"`)) {
		t.Fatalf("bob view alice host: status=%d body=%s, want 404 not_found", res.StatusCode, body)
	}

	// CSRF enforcement: missing Origin or cross-site Origin on POST -> 403; cross-site GET -> 403.
	r = hostUploadRequest(t, alice, hostID, "file", "ok.png", pngOf(2, 2), "", false)
	if r.Status != http.StatusForbidden {
		t.Fatalf("POST upload without Origin: status=%d body=%s, want 403", r.Status, r.Body)
	}
	r = hostUploadRequest(t, alice, hostID, "file", "ok.png", pngOf(2, 2), "https://evil.example", true)
	if r.Status != http.StatusForbidden {
		t.Fatalf("POST upload cross-origin: status=%d body=%s, want 403", r.Status, r.Body)
	}
	res, _ = hostViewRaw(t, alice, hostID, filepath.Join(root, "a.png"), "https://evil.example")
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("GET view cross-origin: status=%d, want 403", res.StatusCode)
	}
}

func TestHostUploadRevokedOnConcurrentHostEdit(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")
	aliceID := currentUserID(t, alice)

	root1 := t.TempDir()
	root2 := t.TempDir()
	srv1 := h.sshServer(root1)
	srv2 := h.sshServer(root2)

	hostID := h.hostFor(alice, srv1.Addr.Port)
	pinTestSSHServerKey(t, h, aliceID, hostID, srv1)

	// Start a slow streaming multipart upload that drips fewer than 512 bytes
	// so the handler is blocked inside readUploadHead while holding stream
	// revocation registration on hostID.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	ctype := mw.FormDataContentType()

	headDripped := make(chan struct{})
	stopWriter := make(chan struct{})
	defer close(stopWriter)
	go func() {
		defer pw.Close()
		fw, err := mw.CreateFormFile("file", "slow.png")
		if err != nil {
			return
		}
		// Write initial 16 bytes (< 512 bytes) and pause before sending more.
		if _, err := fw.Write(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 8)...)); err != nil {
			return
		}
		close(headDripped)
		select {
		case <-stopWriter:
			return
		case <-time.After(5 * time.Second):
		}
		_, _ = fw.Write(make([]byte, 1024))
		_ = mw.Close()
	}()

	req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/hosts/%d/upload", h.ts.URL, hostID), pr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: alice.cookie})

	type uploadResult struct {
		status int
		body   []byte
		err    error
	}
	resCh := make(chan uploadResult, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			resCh <- uploadResult{err: err}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		resCh <- uploadResult{status: res.StatusCode, body: b}
	}()

	select {
	case <-headDripped:
	case <-time.After(3 * time.Second):
		_ = pw.Close()
		t.Fatal("upload did not reach multipart head read")
	}

	// Ensure the stream is registered before editing the host to srv2.
	waitUntil(t, 2*time.Second, "upload stream registered", func() bool {
		h.srv.fwd.mu.Lock()
		n := len(h.srv.fwd.streams)
		h.srv.fwd.mu.Unlock()
		return n > 0
	})

	// Edit host to point to srv2 (different port & target) while multipart head
	// is still streaming, and pin srv2's key so a stale dial could have succeeded.
	mustStatus(t, alice.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name": "box", "address": "127.0.0.1", "port": srv2.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	}), http.StatusOK, "edit host to srv2 during upload")
	pinTestSSHServerKey(t, h, aliceID, hostID, srv2)

	select {
	case res := <-resCh:
		if res.err == nil && (res.status != http.StatusConflict || !bytes.Contains(res.body, []byte(`"connection_revoked"`))) {
			t.Fatalf("expected 409 connection_revoked for revoked upload, got %d: %s", res.status, res.body)
		}
	case <-time.After(3 * time.Second):
		_ = pw.Close()
		t.Fatal("in-flight upload was not promptly aborted when host was edited")
	}
	_ = pw.Close()

	// Neither srv1 nor srv2 should have received any uploaded file.
	for label, dir := range map[string]string{
		"srv1": filepath.Join(root1, ".cache", "corral", "uploads"),
		"srv2": filepath.Join(root2, ".cache", "corral", "uploads"),
	} {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) > 0 {
			t.Fatalf("revoked upload unexpectedly wrote %d file(s) to %s", len(entries), label)
		}
	}

	// Confirm a fresh upload after the edit reaches srv2 cleanly.
	fresh := hostUploadRequest(t, alice, hostID, "file", "after.png", pngOf(3, 3), h.cfg.Origin(), true)
	mustStatus(t, fresh, http.StatusCreated, "fresh upload after host edit")
	gotPath, _ := fresh.json()["path"].(string)
	if !strings.HasPrefix(gotPath, filepath.Join(root2, ".cache", "corral", "uploads")+"/") {
		t.Fatalf("fresh upload path = %q, want under srv2 root %s", gotPath, root2)
	}
}

func TestHostUploadPartialCleanupWhenAllSlotsBusy(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := currentUserID(t, admin)

	root := t.TempDir()
	srv := h.sshServer(root)
	hostID := h.hostFor(admin, srv.Addr.Port)
	pinTestSSHServerKey(t, h, uid, hostID, srv)

	key := [2]int64{uid, hostID}

	// Hold maxHostSFTPOps-1 slots on this host so only 1 slot remains free.
	releases := make([]func(), 0, maxHostSFTPOps-1)
	for i := 0; i < maxHostSFTPOps-1; i++ {
		rel, ok := h.srv.hostSFTPs.acquire(key)
		if !ok {
			t.Fatalf("failed to pre-acquire hostSFTP slot %d", i)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()

	// 1. Direct fallback test: all 4/4 slots are occupied when removeHostFileLater
	// is invoked on a broken upload SFTP channel; once the upload's own 4th slot
	// is released (as defer t.end() does), the background cleanup retries and
	// deletes the partial remote file despite the other 3 slots staying held.
	fc, err := h.srv.hostSSHConn(context.Background(), uid, hostID, false)
	if err != nil {
		t.Fatalf("hostSSHConn: %v", err)
	}
	defer h.srv.fwd.release(fc)

	rel4, ok := h.srv.hostSFTPs.acquire(key)
	if !ok {
		t.Fatal("failed to acquire 4th hostSFTP slot")
	}

	uploadDir := filepath.Join(root, ".cache", "corral", "uploads")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	partialPath := filepath.Join(uploadDir, "20270101-000000-deadbeef.png")
	if err := os.WriteFile(partialPath, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	brokenClient, closeBroken, err := openSFTP(context.Background(), fc.client)
	if err != nil {
		t.Fatalf("openSFTP: %v", err)
	}
	closeBroken() // force synchronous c.Remove to fail so fallback goroutine runs

	h.srv.removeHostFileLater(brokenClient, fc, key, partialPath)
	// Simulate defer t.end() releasing the upload's own slot shortly after.
	time.Sleep(25 * time.Millisecond)
	rel4()

	waitUntil(t, 3*time.Second, "partial file removed under maxHostSFTPOps-1 occupancy", func() bool {
		_, err := os.Stat(partialPath)
		return os.IsNotExist(err)
	})

	// 2. End-to-end canceled upload under maxHostSFTPOps-1 held slots: client
	// cancels mid-body after the remote file is created; partial file is removed.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	ctype := mw.FormDataContentType()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	go func() {
		defer pw.Close()
		fw, err := mw.CreateFormFile("file", "cancel.png")
		if err != nil {
			return
		}
		// Send > 512 bytes so readUploadHead completes and writeUploadToSFTP
		// creates the remote file and starts writing.
		payload := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte("A"), 4096)...)
		if _, err := fw.Write(payload); err != nil {
			return
		}
		<-reqCtx.Done()
	}()

	req, err := http.NewRequestWithContext(reqCtx, "POST", fmt.Sprintf("%s/api/hosts/%d/upload", h.ts.URL, hostID), pr)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})

	done := make(chan struct{})
	go func() {
		defer close(done)
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
		}
	}()

	waitUntil(t, 3*time.Second, "remote partial upload file created", func() bool {
		entries, err := os.ReadDir(uploadDir)
		return err == nil && len(entries) == 1
	})

	cancelReq()
	_ = pw.Close()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled upload request did not return")
	}

	waitUntil(t, 3*time.Second, "canceled upload partial file cleaned up while other slots stay held", func() bool {
		entries, err := os.ReadDir(uploadDir)
		return err == nil && len(entries) == 0
	})
}
