package web

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

// TestUX12TmuxFocusPaneCommand verifies C18: POST /api/sessions/{id}/tmux/focus-pane
// checks auth, ownership, pane grammar, tmux persistence, session state, and
// runs select-window + select-pane on the validated tmux session.
func TestUX12TmuxFocusPaneEndpoint(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	bob := h.member(admin, "bob")

	dir := t.TempDir()
	srv := h.sshServer(dir)

	var (
		mu       sync.Mutex
		focusCmd string
		replyOut        = "ok\n"
		replyRC  uint32 = 0
	)
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case strings.Contains(cmd, "list-sessions") && strings.Contains(cmd, "session_id") && !strings.Contains(cmd, "select-pane"):
			return sshExecReply("$5 777 /tmp/tmux-test/default\n", 0)
		case strings.Contains(cmd, "select-pane"):
			mu.Lock()
			focusCmd = cmd
			out := replyOut
			rc := replyRC
			mu.Unlock()
			return sshExecReply(out, rc)
		}
		return nil
	})

	hr := admin.do("POST", "/api/hosts", map[string]any{
		"name":     "focus-host",
		"address":  "127.0.0.1",
		"port":     srv.Addr.Port,
		"username": "alice",
		"auth":     "password",
		"password": "alice-pass",
	})
	mustStatus(t, hr, 201, "create host")
	hostID := hr.json()["id"]

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	tmuxID := r.json()["id"].(string)

	r = admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "shell"},
	})
	mustStatus(t, r, 201, "open shell")
	shellID := r.json()["id"].(string)

	cases := []struct {
		name       string
		client     *client
		sid        string
		body       map[string]any
		replyOut   string
		replyRC    uint32
		wantStatus int
		wantErr    string
		wantExec   bool
	}{
		{
			name:       "valid pane focuses window and pane",
			client:     admin,
			sid:        tmuxID,
			body:       map[string]any{"pane": "%3"},
			replyOut:   "ok\n",
			wantStatus: http.StatusOK,
			wantExec:   true,
		},
		{
			name:       "invalid pane id rejected",
			client:     admin,
			sid:        tmuxID,
			body:       map[string]any{"pane": "w1:p1"},
			wantStatus: http.StatusBadRequest,
			wantErr:    "bad_request",
		},
		{
			name:       "shell injection pane rejected",
			client:     admin,
			sid:        tmuxID,
			body:       map[string]any{"pane": "%1;id"},
			wantStatus: http.StatusBadRequest,
			wantErr:    "bad_request",
		},
		{
			name:       "non-owner gets 404",
			client:     bob,
			sid:        tmuxID,
			body:       map[string]any{"pane": "%3"},
			wantStatus: http.StatusNotFound,
			wantErr:    "not_found",
		},
		{
			name:       "plain shell session gets 400",
			client:     admin,
			sid:        shellID,
			body:       map[string]any{"pane": "%3"},
			wantStatus: http.StatusBadRequest,
			wantErr:    "not_tmux",
		},
		{
			name:       "missing pane returns 404 pane_missing",
			client:     admin,
			sid:        tmuxID,
			body:       map[string]any{"pane": "%99"},
			replyOut:   "missing\n",
			replyRC:    11,
			wantStatus: http.StatusNotFound,
			wantErr:    "pane_missing",
			wantExec:   true,
		},
		{
			name:       "pane in another session returns 409 pane_other_session",
			client:     admin,
			sid:        tmuxID,
			body:       map[string]any{"pane": "%7"},
			replyOut:   "other\n",
			replyRC:    12,
			wantStatus: http.StatusConflict,
			wantErr:    "pane_other_session",
			wantExec:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			focusCmd = ""
			if tc.replyOut != "" {
				replyOut = tc.replyOut
			} else {
				replyOut = "ok\n"
			}
			replyRC = tc.replyRC
			mu.Unlock()

			res := tc.client.do("POST", "/api/sessions/"+tc.sid+"/tmux/focus-pane", tc.body)
			mustStatus(t, res, tc.wantStatus, tc.name)
			if tc.wantErr != "" {
				if got := res.json()["error"]; got != tc.wantErr {
					t.Fatalf("error = %v, want %q (body=%s)", got, tc.wantErr, res.Body)
				}
			}
			mu.Lock()
			gotCmd := focusCmd
			mu.Unlock()
			if tc.wantExec {
				if !strings.Contains(gotCmd, "select-window") || !strings.Contains(gotCmd, "select-pane") {
					t.Fatalf("expected select-window + select-pane command, got %q", gotCmd)
				}
			} else if gotCmd != "" {
				t.Fatalf("expected no remote exec, got %q", gotCmd)
			}
		})
	}
}

// TestUX12ReconnectingSessionErrorCodes verifies C53 & C47:
// - runningSession() endpoints return 409 session_reconnecting while a session is reconnecting (not session_ended).
// - POST /api/alerts/answer distinguishes 409 session_reconnecting vs 410 session_ended.
func TestUX12ReconnectingSessionErrorCodes(t *testing.T) {
	h := newHarness(t)
	setFastReconnect(h, []time.Duration{30 * time.Second})
	admin := h.admin()
	srv, hostID := reconnectHost(t, h, admin, "password")

	r := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"open":    map[string]any{"kind": "tmux", "name": "work"},
	})
	mustStatus(t, r, 201, "open tmux")
	sid := r.json()["id"].(string)
	uid := h.userID(admin)

	srv.SetRejectDials(true)
	srv.DropConnections()
	waitSessionState(t, admin, sid, term.StateReconnecting, 3*time.Second)

	// C53: conversation/send & tmux/focus-pane while reconnecting return 409 session_reconnecting (not session_ended).
	sendRes := admin.do("POST", "/api/sessions/"+sid+"/conversation/send", map[string]any{
		"pane":    "%0",
		"pid":     1,
		"start":   1,
		"session": "00000000-0000-0000-0000-000000000000",
		"text":    "hello",
	})
	mustStatus(t, sendRes, http.StatusConflict, "conversation/send while reconnecting")
	if got := sendRes.json()["error"]; got != "session_reconnecting" {
		t.Fatalf("conversation/send error = %v, want session_reconnecting (body=%s)", got, sendRes.Body)
	}

	focusRes := admin.do("POST", "/api/sessions/"+sid+"/tmux/focus-pane", map[string]any{"pane": "%0"})
	mustStatus(t, focusRes, http.StatusConflict, "tmux/focus-pane while reconnecting")
	if got := focusRes.json()["error"]; got != "session_reconnecting" {
		t.Fatalf("tmux/focus-pane error = %v, want session_reconnecting (body=%s)", got, focusRes.Body)
	}

	// C47: POST /api/alerts/answer while reconnecting returns 409 session_reconnecting.
	wReconn := h.srv.waitAlerts.begin("ux12-reconn")
	if !h.srv.waitAlerts.send(&waitAlert{
		tag:     "ux12-reconn",
		wait:    wReconn,
		user:    uid,
		session: sid,
		pane:    "%0",
		keys:    map[string]bool{"1": true},
		token:   "tok-ux12-reconn",
	}, func() bool { return true }) {
		t.Fatal("failed to register reconnecting waitAlert")
	}
	ansReconn := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-ux12-reconn", "key": "1"})
	mustStatus(t, ansReconn, http.StatusConflict, "alerts/answer while reconnecting")
	if got := ansReconn.json()["error"]; got != "session_reconnecting" {
		t.Fatalf("alerts/answer reconnecting error = %v, want session_reconnecting (body=%s)", got, ansReconn.Body)
	}

	// C47: POST /api/alerts/answer after session removed returns 410 session_ended.
	wEnded := h.srv.waitAlerts.begin("ux12-ended")
	if !h.srv.waitAlerts.send(&waitAlert{
		tag:     "ux12-ended",
		wait:    wEnded,
		user:    uid,
		session: "nonexistent-session-id",
		pane:    "%0",
		keys:    map[string]bool{"1": true},
		token:   "tok-ux12-ended",
	}, func() bool { return true }) {
		t.Fatal("failed to register ended waitAlert")
	}
	ansEnded := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-ux12-ended", "key": "1"})
	mustStatus(t, ansEnded, http.StatusGone, "alerts/answer for ended session")
	if got := ansEnded.json()["error"]; got != "session_ended" {
		t.Fatalf("alerts/answer ended error = %v, want session_ended (body=%s)", got, ansEnded.Body)
	}
}
