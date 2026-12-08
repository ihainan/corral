package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/speech"
)

func setTestBodyReadTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := requestBodyReadTimeout
	requestBodyReadTimeout = d
	t.Cleanup(func() { requestBodyReadTimeout = prev })
}

// assertSlowBodyCutoff sends a raw HTTP/1.1 request containing incomplete body
// bytes over a real TCP connection and verifies that after the body read
// deadline expires: (1) the server replies with 4xx, (2) the TCP connection is
// closed, and (3) the handler goroutine exits.
func assertSlowBodyCutoff(t *testing.T, hostPort, rawReq string, handlerDone <-chan struct{}, maxWait time.Duration) {
	t.Helper()
	assertSlowBodyCutoffStatus(t, hostPort, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
		return code >= 400 && code < 500
	})
}

func assertSlowBodyCutoffStatus(t *testing.T, hostPort, method, rawReq string, handlerDone <-chan struct{}, maxWait time.Duration, okStatus func(int) bool) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", hostPort, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", hostPort, err)
	}
	defer conn.Close()

	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatalf("write request: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(maxWait))
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, &http.Request{Method: method})
	if err != nil {
		t.Fatalf("expected HTTP response after slow body timeout, got read error: %v", err)
	}
	defer res.Body.Close()
	_, _ = io.ReadAll(res.Body)
	if !okStatus(res.StatusCode) {
		t.Fatalf("unexpected status %d", res.StatusCode)
	}

	// Confirm the server closed the TCP connection.
	_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
	var one [1]byte
	if n, rerr := br.Read(one[:]); rerr != io.EOF || n != 0 {
		t.Fatalf("expected connection to be closed (EOF), got n=%d err=%v", n, rerr)
	}

	// Confirm the server handler goroutine exited.
	select {
	case <-handlerDone:
	case <-time.After(1 * time.Second):
		t.Fatal("handler goroutine did not exit after slow body timeout")
	}
}

func TestBodyReadDeadlineSlowBody(t *testing.T) {
	const testDeadline = 120 * time.Millisecond
	const maxWait = 1500 * time.Millisecond

	t.Run("screen_fallback_cookie_content_length", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		admin := h.admin()

		handlerDone := make(chan struct{}, 1)
		baseHandler := h.srv.Handler()
		h.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				select {
				case handlerDone <- struct{}{}:
				default:
				}
			}()
			baseHandler.ServeHTTP(w, r)
		}))

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/telemetry/screen-fallback HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Origin: %s\r\n"+
				"Cookie: %s=%s\r\n"+
				"Content-Type: application/json\r\n"+
				"Content-Length: 120\r\n"+
				"\r\n"+
				`{"agent":"claude","lines":12`,
			u.Host, h.cfg.Origin(), h.srv.cookieName(), admin.cookie,
		)
		assertSlowBodyCutoff(t, u.Host, rawReq, handlerDone, maxWait)
	})

	t.Run("screen_fallback_cookie_chunked", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		admin := h.admin()

		handlerDone := make(chan struct{}, 1)
		baseHandler := h.srv.Handler()
		h.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				select {
				case handlerDone <- struct{}{}:
				default:
				}
			}()
			baseHandler.ServeHTTP(w, r)
		}))

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/telemetry/screen-fallback HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Origin: %s\r\n"+
				"Cookie: %s=%s\r\n"+
				"Content-Type: application/json\r\n"+
				"Transfer-Encoding: chunked\r\n"+
				"\r\n"+
				"a\r\n"+
				`{"agent":"`+"\r\n",
			u.Host, h.cfg.Origin(), h.srv.cookieName(), admin.cookie,
		)
		assertSlowBodyCutoff(t, u.Host, rawReq, handlerDone, maxWait)
	})

	t.Run("token_write_bearer", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		admin := h.admin()
		srv := h.sshServer(t.TempDir())
		openResp := admin.do("POST", "/api/sessions", map[string]any{"host_id": h.hostFor(admin, srv.Addr.Port)})
		mustStatus(t, openResp, http.StatusCreated, "open session")
		sessID := openResp.json()["id"].(string)

		tokResp := admin.do("POST", "/api/me/tokens", map[string]any{
			"name":            "slow-body-test",
			"scope":           "write",
			"expires_in_days": 30,
		})
		mustStatus(t, tokResp, http.StatusCreated, "create write token")
		rawToken := tokResp.json()["token"].(string)

		handlerDone := make(chan struct{}, 1)
		baseHandler := h.srv.Handler()
		h.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				select {
				case handlerDone <- struct{}{}:
				default:
				}
			}()
			baseHandler.ServeHTTP(w, r)
		}))

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/v1/sessions/%s/send HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Authorization: Bearer %s\r\n"+
				"Content-Type: application/json\r\n"+
				"Content-Length: 100\r\n"+
				"\r\n"+
				`{"text":"hello`,
			sessID, u.Host, rawToken,
		)
		assertSlowBodyCutoff(t, u.Host, rawReq, handlerDone, maxWait)
	})

	t.Run("external_branch", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)

		handlerDone := make(chan struct{}, 1)
		h.srv.handle("POST /api/test/external-slow", External, func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				select {
				case handlerDone <- struct{}{}:
				default:
				}
			}()
			if err := r.ParseForm(); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", "could not read form")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		})

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/test/external-slow HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Type: application/x-www-form-urlencoded\r\n"+
				"Content-Length: 100\r\n"+
				"\r\n"+
				"logout_token=partial",
			u.Host,
		)
		assertSlowBodyCutoff(t, u.Host, rawReq, handlerDone, maxWait)
	})
}

func TestBodyReadDeadlineEarlyRejectSlowBody(t *testing.T) {
	setTestBodyReadTimeout(t, 120*time.Millisecond)
	h := newHarness(t)

	handlerDone := make(chan struct{}, 1)
	baseHandler := h.srv.Handler()
	h.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			select {
			case handlerDone <- struct{}{}:
			default:
			}
		}()
		baseHandler.ServeHTTP(w, r)
	}))

	u, _ := url.Parse(h.ts.URL)
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Unauthenticated POST with stalled partial body -> guardRequest writes 401
	// without reading r.Body. Cleanup must close the unread body under the
	// deadline so net/http does not block forever draining it.
	rawReq := fmt.Sprintf(
		"POST /api/telemetry/screen-fallback HTTP/1.1\r\n"+
			"Host: %s\r\n"+
			"Origin: %s\r\n"+
			"Content-Type: application/json\r\n"+
			"Content-Length: 120\r\n"+
			"\r\n"+
			`{"agent":"claude"`,
		u.Host, h.cfg.Origin(),
	)
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("expected 401 response, got: %v", err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", res.StatusCode)
	}
	select {
	case <-handlerDone:
	case <-time.After(1 * time.Second):
		t.Fatal("handler goroutine did not exit")
	}
	_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
	var one [1]byte
	if n, rerr := br.Read(one[:]); rerr != io.EOF || n != 0 {
		t.Fatalf("expected connection to be closed (EOF) after early 401 on stalled body, got n=%d err=%v", n, rerr)
	}
}

func TestBodyReadDeadlineLongHandlerNotCancelled(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	h := newHarness(t)
	admin := h.admin()

	// Handler 1: reads full JSON body via readJSON (reaches io.EOF), then runs
	// for 3x the body read deadline. Its request context must stay alive.
	h.srv.handle("POST /api/test/long-after-eof", SignedIn, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Msg string `json:"msg"`
		}
		if err := readJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		select {
		case <-r.Context().Done():
			writeError(w, http.StatusInternalServerError, "cancelled", r.Context().Err().Error())
			return
		case <-time.After(3 * testDeadline):
		}
		writeJSON(w, http.StatusOK, map[string]any{"msg": body.Msg, "ctx_err": ""})
	})

	// Handler 2: reads exact Content-Length bytes without a trailing read to
	// io.EOF, then runs for 3x the body read deadline.
	h.srv.handle("POST /api/test/long-exact-len", SignedIn, func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		select {
		case <-r.Context().Done():
			writeError(w, http.StatusInternalServerError, "cancelled", r.Context().Err().Error())
			return
		case <-time.After(3 * testDeadline):
		}
		writeJSON(w, http.StatusOK, map[string]any{"len": len(buf)})
	})

	// Reuse a single HTTP/1.1 keep-alive connection across multiple requests to
	// also confirm keep-alive is preserved after clearing the deadline.
	tr := &http.Transport{MaxIdleConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr}

	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"read_to_eof_first", "/api/test/long-after-eof", `{"msg":"hello"}`},
		{"read_to_eof_keepalive_second", "/api/test/long-after-eof", `{"msg":"again"}`},
		{"exact_content_length", "/api/test/long-exact-len", `{"msg":"exact"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, h.ts.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", h.cfg.Origin())
			req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: admin.cookie})
			res, err := hc.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("expected 200 OK, got %d: %s", res.StatusCode, string(b))
			}
		})
	}
}

func TestBodyReadDeadlineUploadExempt(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	e := newFileEnv(t)
	payload := []byte("slow-upload-part-1-" + strings.Repeat("x", 1024) + "-slow-upload-part-2")

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	ctype := mw.FormDataContentType()

	writeErr := make(chan error, 1)
	go func() {
		fw, err := mw.CreateFormFile("file", "slow.bin")
		if err != nil {
			_ = pw.CloseWithError(err)
			writeErr <- err
			return
		}
		mid := len(payload) / 2
		if _, err := fw.Write(payload[:mid]); err != nil {
			_ = pw.CloseWithError(err)
			writeErr <- err
			return
		}
		// Pause longer than requestBodyReadTimeout; /upload must remain unaffected.
		time.Sleep(3 * testDeadline)
		if _, err := fw.Write(payload[mid:]); err != nil {
			_ = pw.CloseWithError(err)
			writeErr <- err
			return
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			writeErr <- err
			return
		}
		writeErr <- pw.Close()
	}()

	q := url.Values{"dir": {e.root}, "name": {"slow.bin"}}
	res, body := e.raw(http.MethodPost, e.url("upload", q), pr, ctype)
	if err := <-writeErr; err != nil {
		t.Fatalf("upload pipe write error: %v", err)
	}
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created for slow upload, got %d: %s", res.StatusCode, string(body))
	}
	got, err := os.ReadFile(filepath.Join(e.root, "slow.bin"))
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("uploaded content mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}
}

func TestBodyReadDeadlineSpeechTranscribeExempt(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	h := newHarness(t)
	admin := h.admin()
	member := h.member(admin, "alice")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"hello slow speech"}`))
	}))
	defer upstream.Close()
	h.srv.speechAdminClient = upstream.Client()
	h.srv.speechUserClient = upstream.Client()

	mustStatus(t, admin.do("PUT", "/api/admin/settings", map[string]any{
		"values": map[string]any{
			SettingSpeechBaseURL: upstream.URL + "/v1",
			SettingSpeechModel:   "gpt-transcribe",
			SettingSpeechAPIKey:  "sk-org-slow-speech",
		},
	}), http.StatusOK, "configure org speech")

	wav := speech.BuildSilentWAV(500)
	pr, pw := io.Pipe()
	go func() {
		mid := len(wav) / 2
		_, _ = pw.Write(wav[:mid])
		time.Sleep(3 * testDeadline)
		_, _ = pw.Write(wav[mid:])
		_ = pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/api/speech/transcribe", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "audio/wav")
	req.Header.Set("Origin", h.cfg.Origin())
	req.AddCookie(&http.Cookie{Name: h.srv.cookieName(), Value: member.cookie})

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("speech transcribe failed: %v", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for slow speech body under speechBodyReadTimeout, got %d: %s", res.StatusCode, string(b))
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out["text"] != "hello slow speech" {
		t.Fatalf("unexpected speech response: %s", string(b))
	}
}

func TestBodyReadDeadlineWebSocketExempt(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	h := newHarness(t)
	admin := h.admin()

	ws, _, err := dialEventsWS(t, h, admin, h.cfg.Origin())
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v", err)
	}
	defer ws.CloseNow()

	// coder/websocket requires an active reader to process incoming Pong frames.
	r := startPushReader(ws)

	// Stay idle past requestBodyReadTimeout; the WebSocket must remain alive.
	select {
	case <-r.closed:
		t.Fatalf("websocket closed unexpectedly before %v", 3*testDeadline)
	case <-time.After(3 * testDeadline):
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ws.Ping(ctx); err != nil {
		t.Fatalf("websocket ping failed after %v: %v", 3*testDeadline, err)
	}
}

func TestBodyReadDeadlineBodylessRequestsExempt(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	// Unit matrix for shouldLimitBodyReadTime.
	newReq := func(method, path string, cl int64, te []string, upgrade string, body io.ReadCloser) *http.Request {
		r := httptest.NewRequest(method, "http://example.com"+path, nil)
		r.ContentLength = cl
		r.TransferEncoding = te
		if upgrade != "" {
			r.Header.Set("Upgrade", upgrade)
		}
		r.Body = body
		return r
	}
	dummyBody := io.NopCloser(strings.NewReader("x"))

	cases := []struct {
		name string
		req  *http.Request
		want bool
	}{
		{"get_no_body", newReq(http.MethodGet, "/api/me", 0, nil, "", http.NoBody), false},
		{"get_with_len", newReq(http.MethodGet, "/api/me", 10, nil, "", dummyBody), true},
		{"head_no_body", newReq(http.MethodHead, "/api/me", 0, nil, "", http.NoBody), false},
		{"head_with_len", newReq(http.MethodHead, "/api/me", 10, nil, "", dummyBody), true},
		{"ws_upgrade", newReq(http.MethodPost, "/api/sessions/1/ws", 10, nil, "websocket", dummyBody), false},
		{"session_upload", newReq(http.MethodPost, "/api/sessions/abc/upload", 1024, nil, "", dummyBody), true},
		{"files_upload", newReq(http.MethodPost, "/api/sessions/abc/files/upload", 1024, nil, "", dummyBody), true},
		{"speech_transcribe", newReq(http.MethodPost, "/api/speech/transcribe", 1024, nil, "", dummyBody), true},
		{"post_empty_cl0", newReq(http.MethodPost, "/api/logout", 0, nil, "", dummyBody), false},
		{"post_nobody", newReq(http.MethodPost, "/api/logout", -1, nil, "", http.NoBody), false},
		{"post_nil_body", newReq(http.MethodPost, "/api/logout", 10, nil, "", nil), false},
		{"post_json_cl", newReq(http.MethodPost, "/api/telemetry/screen-fallback", 42, nil, "", dummyBody), true},
		{"post_chunked", newReq(http.MethodPost, "/api/telemetry/screen-fallback", -1, []string{"chunked"}, "", dummyBody), true},
		{"post_h2_unknown_len", newReq(http.MethodPost, "/api/telemetry/screen-fallback", -1, nil, "", dummyBody), true},
		{"delete_with_body", newReq(http.MethodDelete, "/api/push/subscriptions", 42, nil, "", dummyBody), true},
		{"delete_without_body", newReq(http.MethodDelete, "/api/sessions/abc", 0, nil, "", http.NoBody), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldLimitBodyReadTime(tc.req); got != tc.want {
				t.Fatalf("shouldLimitBodyReadTime(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	// Live TCP check: GET and empty POST running past requestBodyReadTimeout are not cancelled.
	h := newHarness(t)
	admin := h.admin()
	slowNoBody := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			writeError(w, http.StatusInternalServerError, "cancelled", r.Context().Err().Error())
			return
		case <-time.After(3 * testDeadline):
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
	h.srv.handle("GET /api/test/slow-get", SignedIn, slowNoBody)
	h.srv.handle("POST /api/test/slow-empty-post", SignedIn, slowNoBody)

	mustStatus(t, admin.do(http.MethodGet, "/api/test/slow-get", nil), http.StatusOK, "slow GET")
	mustStatus(t, admin.do(http.MethodPost, "/api/test/slow-empty-post", nil), http.StatusOK, "slow empty POST")
}

func TestBodyReadDeadlineOuterEarlyReject(t *testing.T) {
	const testDeadline = 300 * time.Millisecond
	const maxWait = 1500 * time.Millisecond

	wrapDone := func(h *harness) <-chan struct{} {
		handlerDone := make(chan struct{}, 1)
		baseHandler := h.srv.Handler()
		h.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				select {
				case handlerDone <- struct{}{}:
				default:
				}
			}()
			baseHandler.ServeHTTP(w, r)
		}))
		return handlerDone
	}

	t.Run("post_setup_no_origin", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/setup HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Type: application/json\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				`{"username":"a`,
			u.Host,
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusForbidden
		})
	})

	t.Run("post_unknown_path_404", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/does-not-exist-bodydl HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Type: application/json\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				`{"partial":true`,
			u.Host,
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusNotFound
		})
	})

	t.Run("wrong_method_known_path", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"DELETE /api/setup HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				`partial-body14`,
			u.Host,
		)
		// Server registers a method-less "/api/" fallback, so ServeMux routes
		// wrong-method requests on /api/* there (404) instead of 405 — either
		// way guardRequest is bypassed and the outer handler deadline must fire.
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodDelete, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusNotFound || code == http.StatusMethodNotAllowed
		})
	})

	t.Run("wrong_method_healthz_static_fallback", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /healthz HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				`partial-body14`,
			u.Host,
		)
		// Wrong method on GET /healthz falls through to the method-less "/"
		// static handler (200) without entering guardRequest.
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusOK || code == http.StatusMethodNotAllowed
		})
	})

	t.Run("get_with_body_public_route", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"GET /api/bootstrap HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				`partial-body14`,
			u.Host,
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodGet, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusOK
		})
	})

	t.Run("post_session_upload_unauthenticated", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/sessions/nonexistent/upload HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Origin: %s\r\n"+
				"Content-Type: multipart/form-data; boundary=abc\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				"--abc\r\npartial",
			u.Host, h.cfg.Origin(),
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusUnauthorized
		})
	})

	t.Run("post_files_upload_unauthenticated", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/sessions/nonexistent/files/upload?dir=/tmp&name=x.txt HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Origin: %s\r\n"+
				"Content-Type: multipart/form-data; boundary=abc\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				"--abc\r\npartial",
			u.Host, h.cfg.Origin(),
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusUnauthorized
		})
	})

	t.Run("post_speech_transcribe_unauthenticated", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t)
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := fmt.Sprintf(
			"POST /api/speech/transcribe HTTP/1.1\r\n"+
				"Host: %s\r\n"+
				"Origin: %s\r\n"+
				"Content-Type: audio/wav\r\n"+
				"Content-Length: 200\r\n"+
				"\r\n"+
				"RIFFpartialwav",
			u.Host, h.cfg.Origin(),
		)
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusUnauthorized
		})
	})

	t.Run("forwarded_port_no_auth", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t, func(c *config.Config) { c.ForwardDomain = "fwd.test" })
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := "POST /upload HTTP/1.1\r\n" +
			"Host: 8080-abcd.fwd.test\r\n" +
			"Content-Length: 200\r\n" +
			"\r\n" +
			"partial-body14"
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusUnauthorized
		})
	})

	t.Run("forwarded_port_bad_origin", func(t *testing.T) {
		setTestBodyReadTimeout(t, testDeadline)
		h := newHarness(t, func(c *config.Config) { c.ForwardDomain = "fwd.test" })
		handlerDone := wrapDone(h)

		u, _ := url.Parse(h.ts.URL)
		rawReq := "POST /upload HTTP/1.1\r\n" +
			"Host: 8080-abcd.fwd.test\r\n" +
			"Origin: http://evil.example\r\n" +
			"Content-Length: 200\r\n" +
			"\r\n" +
			"partial-body14"
		assertSlowBodyCutoffStatus(t, u.Host, http.MethodPost, rawReq, handlerDone, maxWait, func(code int) bool {
			return code == http.StatusForbidden
		})
	})
}

func TestBodyReadDeadlineForwardProxyHandOff(t *testing.T) {
	const testDeadline = 100 * time.Millisecond
	setTestBodyReadTimeout(t, testDeadline)

	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	}))
	defer app.Close()
	appPort := app.Listener.Addr().(*net.TCPAddr).Port

	h := newHarness(t, func(c *config.Config) { c.ForwardDomain = "fwd.test" })
	admin := h.admin()
	srv := h.sshServer(t.TempDir())
	hostID := h.hostFor(admin, srv.Addr.Port)
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), http.StatusCreated, "open session")

	r := admin.do("POST", "/api/forwards", map[string]any{"host_id": hostID, "port": appPort})
	mustStatus(t, r, http.StatusOK, "create forward")
	id := r.json()["id"].(string)

	f, st := h.openForward(admin, id)
	if st != http.StatusFound {
		t.Fatalf("open forward: %d", st)
	}

	payload := []byte("slow-forward-part-1-" + strings.Repeat("z", 1024) + "-slow-forward-part-2")
	pr, pw := io.Pipe()
	writeErr := make(chan error, 1)
	go func() {
		mid := len(payload) / 2
		if _, err := pw.Write(payload[:mid]); err != nil {
			writeErr <- err
			return
		}
		// Pause longer than requestBodyReadTimeout; accepted forwarded proxy
		// requests hand off and clear the outer body read deadline.
		time.Sleep(3 * testDeadline)
		if _, err := pw.Write(payload[mid:]); err != nil {
			writeErr <- err
			return
		}
		writeErr <- pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/echo", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = f.host
	req.Header.Set("Origin", "http://"+f.host)
	req.AddCookie(&http.Cookie{Name: "corral_fwd", Value: f.cookie})

	res, err := noRedirect.Do(req)
	if err != nil {
		t.Fatalf("forwarded slow POST failed: %v", err)
	}
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	if err := <-writeErr; err != nil {
		t.Fatalf("pipe write error: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for slow forwarded POST, got %d: %s", res.StatusCode, string(got))
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("forwarded body mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}
}
