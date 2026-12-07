package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCorralctlLoginAndPermissions(t *testing.T) {
	const wantToken = "crl_testtoken1234567890abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me" || r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","message":"bad token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"username":"alice","display_name":"Alice","role":"member","token":{"id":7,"name":"cli","prefix":"crl_test","scope":"write"}}`))
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "corral", "cli.json")
	var out, errBuf bytes.Buffer
	code := run([]string{"login", "--config", cfgPath, "--url", srv.URL, "--token", wantToken}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code != exitOK {
		t.Fatalf("login exited %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "alice") {
		t.Fatalf("unexpected login output: %s", out.String())
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config file mode = %04o, want 0600", perm)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg cliConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if cfg.URL != srv.URL || cfg.Token != wantToken {
		t.Fatalf("unexpected saved config: %+v", cfg)
	}

	// Verify login via CORRAL_URL and CORRAL_TOKEN env vars.
	cfgPath2 := filepath.Join(t.TempDir(), "env-cli.json")
	t.Setenv("CORRAL_URL", srv.URL)
	t.Setenv("CORRAL_TOKEN", wantToken)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"login", "--config", cfgPath2}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code != exitOK {
		t.Fatalf("env login exited %d, stderr=%s", code, errBuf.String())
	}
	info2, err := os.Stat(cfgPath2)
	if err != nil || info2.Mode().Perm() != 0o600 {
		t.Fatalf("env config mode = %v, err = %v, want 0600", info2, err)
	}
}

func TestCorralctlHostsSessionsReadAndSend(t *testing.T) {
	const tok = "crl_testtoken1234567890abcdef"
	var lastSend struct {
		Pane string `json:"pane"`
		Text string `json:"text"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hosts":
			_, _ = w.Write([]byte(`[{"id":1,"name":"devbox","address":"10.0.0.5","port":2222,"username":"ubuntu","persistence":"herdr"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
			_, _ = w.Write([]byte(`[{"id":"s1","host_id":1,"host_name":"devbox","state":"running","persistence":"herdr","panes":[{"pane_id":"w1:p1","agent":"claude","status":"idle","title":"Fix bug"}]}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/s1/conversation":
			if r.URL.Query().Get("pane") != "w1:p1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"session_id":"s1","pane":"w1:p1","available":true,"agent":"claude","entries":[{"seq":1,"role":"user","parts":[{"kind":"text","text":"ping"}]},{"seq":2,"role":"assistant","parts":[{"kind":"text","text":"pong"}]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions/s1/send":
			if err := json.NewDecoder(r.Body).Decode(&lastSend); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.json")
	if err := saveConfigFile(cfgPath, cliConfig{URL: srv.URL, Token: tok}); err != nil {
		t.Fatal(err)
	}

	// hosts (table)
	var out, errBuf bytes.Buffer
	if code := run([]string{"--config", cfgPath, "hosts"}, strings.NewReader(""), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("hosts exited %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "devbox") || !strings.Contains(out.String(), "10.0.0.5:2222") {
		t.Fatalf("unexpected hosts table: %s", out.String())
	}

	// sessions (table + --json)
	out.Reset()
	if code := run([]string{"--config", cfgPath, "sessions"}, strings.NewReader(""), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("sessions exited %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "w1:p1") || !strings.Contains(out.String(), "claude") {
		t.Fatalf("unexpected sessions table: %s", out.String())
	}

	out.Reset()
	if code := run([]string{"--config", cfgPath, "--json", "sessions"}, strings.NewReader(""), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("sessions --json exited %d: %s", code, errBuf.String())
	}
	var decoded []v1Session
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || len(decoded) != 1 || decoded[0].ID != "s1" {
		t.Fatalf("invalid raw json output: %s", out.String())
	}

	// read
	out.Reset()
	if code := run([]string{"--config", cfgPath, "read", "s1", "--pane", "w1:p1"}, strings.NewReader(""), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("read exited %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "ping") || !strings.Contains(out.String(), "pong") {
		t.Fatalf("unexpected read output: %s", out.String())
	}

	// send (arg)
	out.Reset()
	if code := run([]string{"--config", cfgPath, "send", "s1", "--pane", "w1:p1", "run tests"}, strings.NewReader(""), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("send exited %d: %s", code, errBuf.String())
	}
	if lastSend.Pane != "w1:p1" || lastSend.Text != "run tests" {
		t.Fatalf("unexpected send payload: %+v", lastSend)
	}

	// send (stdin "-")
	out.Reset()
	if code := run([]string{"--config", cfgPath, "send", "s1", "--pane", "w1:p1", "-"}, strings.NewReader("from stdin\n"), &out, &errBuf, srv.Client()); code != exitOK {
		t.Fatalf("send stdin exited %d: %s", code, errBuf.String())
	}
	if lastSend.Text != "from stdin" {
		t.Fatalf("unexpected stdin payload: %+v", lastSend)
	}
}

func TestCorralctlWaitExitCodes(t *testing.T) {
	const tok = "crl_testtoken1234567890abcdef"
	cases := []struct {
		name     string
		statuses []string // empty string means pane disappeared
		timeout  string
		wantExit int
	}{
		{name: "working_to_idle", statuses: []string{"working", "idle"}, timeout: "5s", wantExit: exitOK},
		{name: "working_to_blocked", statuses: []string{"working", "blocked"}, timeout: "5s", wantExit: exitBlocked},
		{name: "working_to_exited", statuses: []string{"working", "exited"}, timeout: "5s", wantExit: exitExited},
		{name: "pane_gone", statuses: []string{"working", ""}, timeout: "5s", wantExit: exitExited},
		{name: "timeout", statuses: []string{"working", "working", "working"}, timeout: "60ms", wantExit: exitTimeout},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				idx := int(calls.Add(1)) - 1
				if idx >= len(tc.statuses) {
					idx = len(tc.statuses) - 1
				}
				st := tc.statuses[idx]
				w.Header().Set("Content-Type", "application/json")
				if st == "" {
					_, _ = w.Write([]byte(`[{"id":"s1","host_id":1,"host_name":"dev","state":"running","panes":[]}]`))
					return
				}
				_, _ = w.Write([]byte(`[{"id":"s1","host_id":1,"host_name":"dev","state":"running","panes":[{"pane_id":"w1:p1","agent":"claude","status":"` + st + `"}]}]`))
			}))
			defer srv.Close()

			var out, errBuf bytes.Buffer
			code := run([]string{
				"--url", srv.URL,
				"--token", tok,
				"wait", "s1", "--pane", "w1:p1", "--timeout", tc.timeout, "--interval", "15ms",
			}, strings.NewReader(""), &out, &errBuf, srv.Client())
			if code != tc.wantExit {
				t.Fatalf("wait (%s) exited %d, want %d; stdout=%q stderr=%q", tc.name, code, tc.wantExit, out.String(), errBuf.String())
			}
		})
	}
}

// Item 2: Never register token as flag default; redact token plaintext and crl_... in errors/help.
func TestCorralctlNeverPrintsToken(t *testing.T) {
	const patTok = "crl_SecretTokenValue1234567890abcdef"
	const rawTok = "custom-raw-secret-token-98765"

	for _, sub := range []string{"login", "hosts", "sessions", "read", "send", "wait"} {
		for _, tok := range []string{patTok, rawTok} {
			for _, trigger := range []string{"-h", "--no-such-flag"} {
				var out, errBuf bytes.Buffer
				_ = run([]string{"--token", tok, sub, trigger}, strings.NewReader(""), &out, &errBuf, nil)
				combined := out.String() + "\n" + errBuf.String()
				if strings.Contains(combined, tok) {
					t.Fatalf("sub=%s trigger=%s leaked token %q in output:\n%s", sub, trigger, tok, combined)
				}
			}
		}
	}

	// Server error responses echoing both the caller's token and another crl_ token must be redacted.
	const otherPAT = "crl_AnotherLeakedToken9876543210XYZ"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"echo","message":"bad bearer ` + patTok + ` and ` + otherPAT + `"}`))
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	code := run([]string{"--url", srv.URL, "--token", patTok, "hosts"}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code == exitOK {
		t.Fatal("expected non-zero exit on 500 error")
	}
	combined := out.String() + "\n" + errBuf.String()
	if strings.Contains(combined, patTok) || strings.Contains(combined, otherPAT) {
		t.Fatalf("echoed token leaked in error output:\n%s", combined)
	}
	if !strings.Contains(combined, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] placeholder in error output:\n%s", combined)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Item 3: Token bound to saved URL, reject plaintext http:// except loopback/--insecure-http,
// and refuse HTTP 3xx redirects without following.
func TestCorralctlURLBindingHTTPAndRedirects(t *testing.T) {
	const tokA = "crl_TokenForServerA1234567890abcdef"
	const tokB = "crl_TokenForServerB1234567890abcdef"

	var srvBHits atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvBHits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+tokB {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srvB.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.json")
	if err := saveConfigFile(cfgPath, cliConfig{URL: srvA.URL, Token: tokA}); err != nil {
		t.Fatal(err)
	}

	// 1. Overriding --url to a different server without --token/CORRAL_TOKEN MUST fail and NOT send a request.
	var out, errBuf bytes.Buffer
	code := run([]string{"--config", cfgPath, "--url", srvB.URL, "hosts"}, strings.NewReader(""), &out, &errBuf, srvB.Client())
	if code == exitOK {
		t.Fatalf("expected failure when overriding --url without token; stdout=%s stderr=%s", out.String(), errBuf.String())
	}
	if srvBHits.Load() != 0 {
		t.Fatalf("server B received %d requests with server A's token, want 0", srvBHits.Load())
	}

	// 2. Overriding CORRAL_URL without CORRAL_TOKEN MUST also fail and NOT send a request.
	t.Setenv("CORRAL_URL", srvB.URL)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", cfgPath, "hosts"}, strings.NewReader(""), &out, &errBuf, srvB.Client())
	if code == exitOK {
		t.Fatalf("expected failure when overriding CORRAL_URL without token; stderr=%s", errBuf.String())
	}
	if srvBHits.Load() != 0 {
		t.Fatalf("server B received %d requests via CORRAL_URL override, want 0", srvBHits.Load())
	}

	// 3. Providing explicit --token with the different --url IS allowed.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", cfgPath, "--url", srvB.URL, "--token", tokB, "hosts"}, strings.NewReader(""), &out, &errBuf, srvB.Client())
	if code != exitOK {
		t.Fatalf("expected success when both --url and --token provided: code=%d stderr=%s", code, errBuf.String())
	}
	if srvBHits.Load() != 1 {
		t.Fatalf("server B hits = %d, want 1", srvBHits.Load())
	}

	// 3b. Normalized equivalent scheme+host+port (case + default port + trailing slash) matches saved config.
	httpsCfg := filepath.Join(t.TempDir(), "https.json")
	if err := saveConfigFile(httpsCfg, cliConfig{URL: "https://EXAMPLE.COM:443/", Token: tokA}); err != nil {
		t.Fatal(err)
	}
	var normHits atomic.Int32
	normClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			normHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`[]`)),
			}, nil
		}),
	}
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", httpsCfg, "--url", "https://example.com", "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code != exitOK || normHits.Load() != 1 {
		t.Fatalf("normalized matching origin should succeed: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}

	// 3c. Path comparison (normalized, trailing '/' stripped) prevents sending saved token
	// to a different path on the same origin.
	pathCfg := filepath.Join(t.TempDir(), "path.json")
	if err := saveConfigFile(pathCfg, cliConfig{URL: "https://example.com/corral/", Token: tokA}); err != nil {
		t.Fatal(err)
	}
	// Matching path with different case, default port, and no trailing slash succeeds.
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", pathCfg, "--url", "https://EXAMPLE.COM:443/corral", "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code != exitOK || normHits.Load() != 1 {
		t.Fatalf("normalized matching path should succeed: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	// Different path on same origin via --url MUST fail and send 0 requests.
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", pathCfg, "--url", "https://example.com/other", "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code == exitOK || normHits.Load() != 0 {
		t.Fatalf("different path on same origin should be rejected: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	// Path traversal normalizing to another path MUST also fail and send 0 requests.
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", pathCfg, "--url", "https://example.com/corral/../other", "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code == exitOK || normHits.Load() != 0 {
		t.Fatalf("traversal path to different target should be rejected: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	// Different path via CORRAL_URL without CORRAL_TOKEN MUST also fail and send 0 requests.
	t.Setenv("CORRAL_URL", "https://example.com/other")
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", pathCfg, "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code == exitOK || normHits.Load() != 0 {
		t.Fatalf("different path via CORRAL_URL should be rejected: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	// Root saved config vs non-root override path MUST fail.
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", httpsCfg, "--url", "https://example.com/other", "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code == exitOK || normHits.Load() != 0 {
		t.Fatalf("root config vs /other override should be rejected: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	// Explicit --token allows switching to a different path on the same origin.
	normHits.Store(0)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--config", pathCfg, "--url", "https://example.com/other", "--token", tokB, "hosts"}, strings.NewReader(""), &out, &errBuf, normClient)
	if code != exitOK || normHits.Load() != 1 {
		t.Fatalf("explicit --token with different path should succeed: code=%d hits=%d stderr=%s", code, normHits.Load(), errBuf.String())
	}
	t.Setenv("CORRAL_URL", "")

	// 4. Reject non-loopback http:// unless --insecure-http is explicitly set.
	var httpHits atomic.Int32
	fakeClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			httpHits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`[]`)),
			}, nil
		}),
	}
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--url", "http://corral.example.com", "--token", tokA, "hosts"}, strings.NewReader(""), &out, &errBuf, fakeClient)
	if code == exitOK {
		t.Fatalf("expected non-loopback http:// to be rejected without --insecure-http")
	}
	if httpHits.Load() != 0 {
		t.Fatalf("non-loopback http:// sent %d requests, want 0", httpHits.Load())
	}

	// With --insecure-http it is allowed.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--insecure-http", "--url", "http://corral.example.com", "--token", tokA, "hosts"}, strings.NewReader(""), &out, &errBuf, fakeClient)
	if code != exitOK {
		t.Fatalf("expected --insecure-http to allow http://, got code=%d stderr=%s", code, errBuf.String())
	}
	if httpHits.Load() != 1 {
		t.Fatalf("expected 1 request with --insecure-http, got %d", httpHits.Load())
	}

	// Loopback http:// (localhost, 127.0.0.1, [::1]) is allowed without --insecure-http.
	for _, u := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080"} {
		out.Reset()
		errBuf.Reset()
		code = run([]string{"--url", u, "--token", tokA, "hosts"}, strings.NewReader(""), &out, &errBuf, fakeClient)
		if code != exitOK {
			t.Fatalf("loopback %s should be allowed without --insecure-http, got code=%d stderr=%s", u, code, errBuf.String())
		}
	}

	// 5. HTTP 3xx redirect MUST NOT be followed and MUST error explaining target changed.
	var redirectTargetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHits.Add(1)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/api/v1/hosts", http.StatusFound)
	}))
	defer redirSrv.Close()

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--url", redirSrv.URL, "--token", tokA, "hosts"}, strings.NewReader(""), &out, &errBuf, redirSrv.Client())
	if code == exitOK {
		t.Fatalf("expected 302 redirect to fail, stdout=%s stderr=%s", out.String(), errBuf.String())
	}
	if redirectTargetHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests, want 0", redirectTargetHits.Load())
	}
	if !strings.Contains(strings.ToLower(errBuf.String()), "redirect") {
		t.Fatalf("expected redirect explanation in stderr, got: %s", errBuf.String())
	}
}

// Item 4 & Round 3 Item 3: Atomic CreateTemp config write (ignores fixed .tmp symlink, 0700 dir, 0600 file)
// and refuse reading config files with permissions wider than 0600 with chmod 600 guidance.
func TestCorralctlConfigAtomicWriteAndPermRejection(t *testing.T) {
	const tok = "crl_ConfigPermTestToken1234567890"
	dir := filepath.Join(t.TempDir(), "nested-corral")
	cfgPath := filepath.Join(dir, "cli.json")

	// Pre-create directory and a symlink at the old fixed "<path>.tmp" name pointing to a canary file.
	canary := filepath.Join(t.TempDir(), "canary.txt")
	if err := os.WriteFile(canary, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(canary, cfgPath+".tmp"); err != nil {
		t.Fatal(err)
	}

	if err := saveConfigFile(cfgPath, cliConfig{URL: "https://corral.example.com", Token: tok}); err != nil {
		t.Fatalf("saveConfigFile: %v", err)
	}
	gotCanary, err := os.ReadFile(canary)
	if err != nil || string(gotCanary) != "untouched" {
		t.Fatalf("fixed .tmp symlink was followed! canary=%q err=%v", string(gotCanary), err)
	}
	info, err := os.Stat(cfgPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config perm = %v err=%v, want 0600", info, err)
	}

	// Creating a brand-new config directory sets mode 0700.
	newDir := filepath.Join(t.TempDir(), "brand-new-dir")
	newCfg := filepath.Join(newDir, "cli.json")
	if err := saveConfigFile(newCfg, cliConfig{URL: "https://corral.example.com", Token: tok}); err != nil {
		t.Fatalf("saveConfigFile newDir: %v", err)
	}
	dirInfo, err := os.Stat(newDir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("created config dir mode = %04o err=%v, want 0700", dirInfo.Mode().Perm(), err)
	}

	// Reading a config file with permissions wider than 0600 MUST refuse to use it,
	// send zero HTTP requests, and suggest "chmod 600 <path>".
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	wideCfg := filepath.Join(t.TempDir(), "wide.json")
	if err := saveConfigFile(wideCfg, cliConfig{URL: srv.URL, Token: tok}); err != nil {
		t.Fatal(err)
	}
	for _, perm := range []os.FileMode{0o644, 0o640, 0o604} {
		if err := os.Chmod(wideCfg, perm); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := run([]string{"--config", wideCfg, "hosts"}, strings.NewReader(""), &out, &errBuf, srv.Client())
		if code == exitOK {
			t.Fatalf("perm %04o: expected refusal, got exitOK; stdout=%q stderr=%q", perm, out.String(), errBuf.String())
		}
		if hits.Load() != 0 {
			t.Fatalf("perm %04o: server received %d requests, want 0", perm, hits.Load())
		}
		wantHint := "chmod 600 " + wideCfg
		if !strings.Contains(errBuf.String(), wantHint) {
			t.Fatalf("perm %04o: stderr missing %q, got %q", perm, wantHint, errBuf.String())
		}
	}

	// Tightening permissions back to 0600 (or 0400) allows reading again.
	for _, perm := range []os.FileMode{0o600, 0o400} {
		if err := os.Chmod(wideCfg, perm); err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := run([]string{"--config", wideCfg, "hosts"}, strings.NewReader(""), &out, &errBuf, srv.Client())
		if code != exitOK {
			t.Fatalf("perm %04o: expected exitOK, got %d stderr=%q", perm, code, errBuf.String())
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 requests after tightening permissions, got %d", hits.Load())
	}
}

// Item 6 (CLI): read --json includes target; send --expect sends target in body.
func TestCorralctlReadTargetAndSendExpect(t *testing.T) {
	const tok = "crl_TargetTestToken1234567890abcdef"
	const wantTarget = "t1_AbCdEf0123456789"
	var gotPayload map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/s1/conversation":
			_, _ = w.Write([]byte(`{"session_id":"s1","pane":"w1:p1","available":true,"agent":"claude","conversation":"11111111-1111-1111-1111-111111111111","target":"` + wantTarget + `","entries":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions/s1/send":
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			if gotPayload["target"] != wantTarget {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"agent_changed","message":"that pane no longer runs this agent"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. read --json outputs target.
	var out, errBuf bytes.Buffer
	code := run([]string{"--url", srv.URL, "--token", tok, "read", "s1", "--pane", "w1:p1", "--json"}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code != exitOK {
		t.Fatalf("read --json exited %d: %s", code, errBuf.String())
	}
	var conv v1Conversation
	if err := json.Unmarshal(out.Bytes(), &conv); err != nil {
		t.Fatalf("unmarshal read --json: %v", err)
	}
	if conv.Target != wantTarget {
		t.Fatalf("read --json target = %q, want %q", conv.Target, wantTarget)
	}

	// 2. send --expect <target> forwards target in JSON body.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--url", srv.URL, "--token", tok, "send", "s1", "--pane", "w1:p1", "--expect", wantTarget, "hello"}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code != exitOK {
		t.Fatalf("send --expect exited %d: %s", code, errBuf.String())
	}
	if gotPayload["target"] != wantTarget || gotPayload["pane"] != "w1:p1" || gotPayload["text"] != "hello" {
		t.Fatalf("unexpected send payload: %+v", gotPayload)
	}

	// 3. send --expect <wrong> returns non-zero on 409 agent_changed.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--url", srv.URL, "--token", tok, "send", "s1", "--pane", "w1:p1", "--expect", "t1_stale", "hello"}, strings.NewReader(""), &out, &errBuf, srv.Client())
	if code == exitOK {
		t.Fatal("expected non-zero exit on 409 agent_changed")
	}
	if !strings.Contains(errBuf.String(), "agent_changed") {
		t.Fatalf("expected agent_changed in stderr, got: %s", errBuf.String())
	}

	// 4. Round 3 Item 5: explicitly passing empty --expect "" / --expect= / whitespace errors out without sending.
	var emptyExpectHits atomic.Int32
	strictSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		emptyExpectHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer strictSrv.Close()

	for _, args := range [][]string{
		{"--url", strictSrv.URL, "--token", tok, "send", "s1", "--pane", "w1:p1", "--expect", "", "hello"},
		{"--url", strictSrv.URL, "--token", tok, "send", "s1", "--pane", "w1:p1", "--expect=", "hello"},
		{"--url", strictSrv.URL, "--token", tok, "send", "s1", "--pane", "w1:p1", "--expect", "   ", "hello"},
	} {
		out.Reset()
		errBuf.Reset()
		code = run(args, strings.NewReader(""), &out, &errBuf, strictSrv.Client())
		if code == exitOK {
			t.Fatalf("args %v: expected non-zero exit for empty --expect", args)
		}
		if !strings.Contains(errBuf.String(), "--expect") {
			t.Fatalf("args %v: expected --expect error in stderr, got %q", args, errBuf.String())
		}
	}
	if emptyExpectHits.Load() != 0 {
		t.Fatalf("empty --expect sent %d HTTP requests, want 0", emptyExpectHits.Load())
	}
}
