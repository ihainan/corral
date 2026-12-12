package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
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
				if !strings.Contains(gotCmd, `"$sidwant:$gwin"`) || !strings.Contains(gotCmd, `"$sidwant:$gwin.$pane"`) {
					t.Fatalf("expected session-scoped select targets, got %q", gotCmd)
				}
				if strings.Contains(gotCmd, "list-sessions") {
					t.Fatalf("focus-pane command must not fall back to list-sessions by name: %q", gotCmd)
				}
			} else if gotCmd != "" {
				t.Fatalf("expected no remote exec, got %q", gotCmd)
			}
		})
	}
}

// TestUX12TmuxFocusPaneSessionScopedAndBinding verifies Item 6:
//   - focus-pane refuses with 409 tmux_unbound when binding probe fails or server PID is empty (no name fallback).
//   - select-window and select-pane use session-scoped targets ($sid:@win and $sid:@win.%pane),
//     cannot switch a pane in another session, and work with windows linked across sessions.
func TestUX12TmuxFocusPaneSessionScopedAndBinding(t *testing.T) {
	t.Run("endpoint rejects missing binding or empty server pid without exec", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			bindReply string
			bindRC    uint32
		}{
			{name: "binding probe fails", bindReply: "", bindRC: 1},
			{name: "empty server pid rejected", bindReply: "$5\n", bindRC: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				admin := h.admin()
				srv := h.sshServer(t.TempDir())
				var (
					mu          sync.Mutex
					ranFocusCmd bool
				)
				srv.HandleExec(func(cmd string) func(ssh.Channel) {
					switch {
					case strings.Contains(cmd, "select-pane"):
						mu.Lock()
						ranFocusCmd = true
						mu.Unlock()
						return sshExecReply("ok\n", 0)
					case strings.Contains(cmd, "list-sessions") && strings.Contains(cmd, "session_id"):
						return sshExecReply(tc.bindReply, tc.bindRC)
					case strings.Contains(cmd, "display-message") && strings.Contains(cmd, "#{pid}"):
						return sshExecReply(tc.bindReply, tc.bindRC)
					}
					return nil
				})
				hr := admin.do("POST", "/api/hosts", map[string]any{
					"name":     "unbound-host",
					"address":  "127.0.0.1",
					"port":     srv.Addr.Port,
					"username": "alice",
					"auth":     "password",
					"password": "alice-pass",
				})
				mustStatus(t, hr, 201, "create host")
				r := admin.do("POST", "/api/sessions", map[string]any{
					"host_id": hr.json()["id"],
					"open":    map[string]any{"kind": "tmux", "name": "work"},
				})
				mustStatus(t, r, 201, "open tmux")
				sid := r.json()["id"].(string)

				res := admin.do("POST", "/api/sessions/"+sid+"/tmux/focus-pane", map[string]any{"pane": "%3"})
				mustStatus(t, res, http.StatusConflict, tc.name)
				if got := res.json()["error"]; got != "tmux_unbound" {
					t.Fatalf("error = %v, want tmux_unbound (body=%s)", got, res.Body)
				}
				mu.Lock()
				ran := ranFocusCmd
				mu.Unlock()
				if ran {
					t.Fatal("focus-pane executed remote select command despite missing binding/pid")
				}
			})
		}
	})

	t.Run("real tmux enforces session-scoped selection and server pid", func(t *testing.T) {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux not installed")
		}
		// Short directory under os.TempDir() so the Unix socket stays well under 108 bytes.
		sockDir, err := os.MkdirTemp("", "txf")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := filepath.Join(sockDir, "s")
		runTmux := func(args ...string) string {
			t.Helper()
			full := append([]string{"-S", sock}, args...)
			out, err := exec.Command("tmux", full...).CombinedOutput()
			if err != nil {
				t.Fatalf("tmux %v failed: %v (%s)", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		t.Cleanup(func() {
			_ = exec.Command("tmux", "-S", sock, "kill-server").Run()
		})

		runTmux("new-session", "-d", "-s", "s1")
		runTmux("new-window", "-t", "s1")
		runTmux("split-window", "-t", "s1")
		runTmux("new-session", "-d", "-s", "s2")
		runTmux("new-window", "-t", "s2")

		s1Info := strings.Fields(runTmux("display-message", "-p", "-t", "s1", "#{session_id} #{pid}"))
		s2Info := strings.Fields(runTmux("display-message", "-p", "-t", "s2", "#{session_id} #{pid}"))
		if len(s1Info) != 2 || len(s2Info) != 2 {
			t.Fatalf("unexpected session info: s1=%v s2=%v", s1Info, s2Info)
		}
		s1ID, srvPID := s1Info[0], s1Info[1]
		s2ID := s2Info[0]

		s1Panes := strings.Split(runTmux("list-panes", "-s", "-t", s1ID, "-F", "#{window_id} #{pane_id}"), "\n")
		s2Panes := strings.Split(runTmux("list-panes", "-s", "-t", s2ID, "-F", "#{window_id} #{pane_id}"), "\n")
		if len(s1Panes) < 2 || len(s2Panes) < 2 {
			t.Fatalf("unexpected panes: s1=%v s2=%v", s1Panes, s2Panes)
		}
		s1First := strings.Fields(s1Panes[0])
		s2First := strings.Fields(s2Panes[0])
		s2Second := strings.Fields(s2Panes[1])
		// Make s2Second active in s2 so we can prove focusing s2First from s1 does not mutate s2.
		runTmux("select-window", "-t", s2ID+":"+s2Second[0])

		runFocus := func(boundID, pid, pane string) (string, int) {
			cmd := tmuxFocusPaneCommand(sock, boundID, pid, pane)
			c := exec.Command("sh", "-c", cmd)
			out, err := c.CombinedOutput()
			rc := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					rc = ee.ExitCode()
				} else {
					t.Fatalf("exec focus failed: %v", err)
				}
			}
			return strings.TrimSpace(string(out)), rc
		}

		// 1. Valid pane in s1 succeeds and selects window + pane.
		if out, rc := runFocus(s1ID, srvPID, s1First[1]); rc != 0 || out != "ok" {
			t.Fatalf("valid s1 focus: rc=%d out=%q, want 0/ok", rc, out)
		}
		if got := runTmux("display-message", "-p", "-t", s1ID, "#{window_id} #{pane_id}"); got != s1First[0]+" "+s1First[1] {
			t.Fatalf("s1 active = %q, want %s %s", got, s1First[0], s1First[1])
		}

		// 2. Pane in s2 is rejected when targeting s1, and s2's active window is untouched.
		if out, rc := runFocus(s1ID, srvPID, s2First[1]); rc != 12 || out != "other" {
			t.Fatalf("cross-session focus: rc=%d out=%q, want 12/other", rc, out)
		}
		if got := runTmux("display-message", "-p", "-t", s2ID, "#{window_id}"); got != s2Second[0] {
			t.Fatalf("s2 active window changed to %q, want %q", got, s2Second[0])
		}

		// 3. Wrong or empty server PID / empty bound session ID rejected.
		if out, rc := runFocus(s1ID, "99999999", s1First[1]); rc != 12 || out != "other" {
			t.Fatalf("wrong pid focus: rc=%d out=%q, want 12/other", rc, out)
		}
		if out, rc := runFocus(s1ID, "", s1First[1]); rc != 12 || out != "other" {
			t.Fatalf("empty pid focus: rc=%d out=%q, want 12/other", rc, out)
		}
		if out, rc := runFocus("", srvPID, s1First[1]); rc != 12 || out != "other" {
			t.Fatalf("empty session id focus: rc=%d out=%q, want 12/other", rc, out)
		}

		// 4. Linked window shared across s1 and s2 succeeds when focusing from s1.
		runTmux("link-window", "-s", s2ID+":"+s2First[0], "-t", s1ID)
		if out, rc := runFocus(s1ID, srvPID, s2First[1]); rc != 0 || out != "ok" {
			t.Fatalf("linked-window focus: rc=%d out=%q, want 0/ok", rc, out)
		}
		if got := runTmux("display-message", "-p", "-t", s1ID, "#{window_id} #{pane_id}"); got != s2First[0]+" "+s2First[1] {
			t.Fatalf("s1 active after linked focus = %q, want %s %s", got, s2First[0], s2First[1])
		}
	})
}

// TestUX12CodexQueueIfBusy verifies Item 1:
//   - When queue_if_busy=true is sent to Codex, backend inspects Codex's live
//     screen right before sending keys: busy -> Tab queue ("~", queued:true);
//     idle -> Enter direct send (no "~", not queued).
//   - Other agents (e.g. Claude) are unaffected by queue_if_busy=true.
func TestUX12CodexQueueIfBusy(t *testing.T) {
	t.Run("codexScreenWorking classification", func(t *testing.T) {
		busyScreens := []string{
			"• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n\n  GPT-6 high · ~/p · Working\n",
			"◦ Compacting context (4s • esc to interrupt)\n\n› Ask Codex to do anything\n",
			"› Ask Codex to do anything\n\n  GPT-6 high · ~/p · Working · Context 95% left\n  tab to queue message\n",
			"› Ask Codex to do anything\n\n  GPT-6 high · ~/p · Working · Context 95% left\n  ← for agents · ? for shortcuts\n",
		}
		for _, scr := range busyScreens {
			if !codexScreenWorking(scr) {
				t.Errorf("codexScreenWorking = false for busy screen %q", scr)
			}
		}
		idleScreens := []string{
			"• Done.\n  Worked for 14s • 4:20 PM\n\n› Ask Codex to do anything\n\n  GPT-6 high · ~/p · Ready · Context 95% left\n  ← for agents · ? for shortcuts\n",
			"› Ask Codex to do anything\n\n  gpt-5.1-codex default · ~/p\n  ? for shortcuts\n",
		}
		for _, scr := range idleScreens {
			if codexScreenWorking(scr) {
				t.Errorf("codexScreenWorking = true for idle screen %q", scr)
			}
		}
	})

	runSend := func(t *testing.T, agent, liveScreen string, queueIfBusy bool) (int, map[string]any, proto.PaneSendParams) {
		t.Helper()
		sid := "55555555-5555-4555-8555-555555555555"
		logPath := "/home/u/.codex/sessions/2026/12/12/rollout-2026-12-12T00-00-00-" + sid + ".jsonl"
		if agent == "claude" {
			logPath = "/home/u/.claude/projects/-repo/" + sid + ".jsonl"
		}
		locateOut := "tmux=%0 99 /dev/pts/1\x00" +
			"panetty=/dev/pts/1\x00" +
			"pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\nagent=" + agent + "\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

		var (
			mu       sync.Mutex
			lastSend proto.PaneSendParams
		)
		env := newFakeGatedEnvWithFeatures(t, proto.DefaultFeatures(), func(conn net.Conn, req proto.Request) {
			switch req.Method {
			case proto.MethodAgentLocate:
				resBytes, _ := json.Marshal(proto.AgentLocateResult{Out: []byte(locateOut)})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			case proto.MethodPaneSend:
				var p proto.PaneSendParams
				_ = json.Unmarshal(req.Params, &p)
				mu.Lock()
				lastSend = p
				mu.Unlock()
				resBytes, _ := json.Marshal(proto.PaneSendResult{Exit: 0, KeysSent: 1, ParserVersion: convo.PromptSemanticVersion})
				_ = proto.WriteJSON(conn, proto.Response{ID: req.ID, Result: resBytes})
			}
		})
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "capture-pane") {
				return sshExecReply(liveScreen, 0)
			}
			return sshExecReply(locateOut, 0)
		})
		env.sess.Persistence = "tmux"
		env.sess.TmuxSession = "s1"
		env.sess.SetTmuxIdentity("$0", "99", "")
		env.srv.cfg = &config.Config{}
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
		env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)
		_, loginHash, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
			t.Fatal(err)
		}

		bodyMap := map[string]any{
			"pane":          "%0",
			"pid":           100,
			"start":         200,
			"session":       sid,
			"text":          "please check this",
			"queue_if_busy": queueIfBusy,
		}
		rawBody, _ := json.Marshal(bodyMap)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+env.sess.ID+"/conversation/send", bytes.NewReader(rawBody))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", env.sess.ID)
		ctx := context.WithValue(req.Context(), userKey, &store.User{ID: env.userID, Username: "alice"})
		ctx = context.WithValue(ctx, loginKey, loginHash)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, "send")
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		mu.Lock()
		got := lastSend
		mu.Unlock()
		return rec.Code, out, got
	}

	t.Run("codex busy queues via Tab", func(t *testing.T) {
		busyScreen := "• Working (4s • esc to interrupt)\n\n\x1b[0m\x1b[1m›\x1b[0m \x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6 high · ~/p · Working\n  ← for agents · ? for shortcuts\n"
		code, resp, sent := runSend(t, "codex", busyScreen, true)
		if code != http.StatusOK {
			t.Fatalf("status = %d, resp = %v", code, resp)
		}
		if !strings.HasSuffix(sent.LenSpec, "~") {
			t.Fatalf("expected Tab queue LenSpec ending in ~, got %q", sent.LenSpec)
		}
		if resp["queued"] != true {
			t.Fatalf("expected queued=true in response, got %v", resp)
		}
	})

	t.Run("codex idle sends directly via Enter", func(t *testing.T) {
		idleScreen := "• Done.\n  Worked for 6s\n\n\x1b[0m\x1b[1m›\x1b[0m \x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\n\n  GPT-6 high · ~/p · Ready\n  ← for agents · ? for shortcuts\n"
		code, resp, sent := runSend(t, "codex", idleScreen, true)
		if code != http.StatusOK {
			t.Fatalf("status = %d, resp = %v", code, resp)
		}
		if strings.HasSuffix(sent.LenSpec, "~") {
			t.Fatalf("expected direct Enter LenSpec without ~, got %q", sent.LenSpec)
		}
		if _, hasQueued := resp["queued"]; hasQueued {
			t.Fatalf("expected no queued flag when Codex is idle, got %v", resp)
		}
	})

	t.Run("claude ignores queue_if_busy", func(t *testing.T) {
		claudeScreen := "✻ Working… (4s · esc to interrupt)\n──────────\n❯ \n──────────\n"
		code, resp, sent := runSend(t, "claude", claudeScreen, true)
		if code != http.StatusOK {
			t.Fatalf("status = %d, resp = %v", code, resp)
		}
		if strings.HasSuffix(sent.LenSpec, "~") {
			t.Fatalf("claude must not use Codex Tab queue LenSpec, got %q", sent.LenSpec)
		}
		if _, hasQueued := resp["queued"]; hasQueued {
			t.Fatalf("claude response must not set codex queued flag, got %v", resp)
		}
	})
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
