package main

import (
	"bytes"
	"encoding/json"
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
