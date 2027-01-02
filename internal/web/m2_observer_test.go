package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func TestHostObserverAdmissionBackoffAndCadence(t *testing.T) {
	keyID := int64(10)
	readyJump := &store.Host{
		ID: 1, Auth: store.AuthKey, CredentialID: &keyID,
		HostKeyTrusted: true, AccessState: store.AccessReady, AutoDiscoverAgents: true,
	}
	brokenJump := &store.Host{
		ID: 2, Auth: store.AuthAsk, AccessReason: store.AccessReasonPasswordPolicy,
		AccessState: store.AccessNeedsCredential, AutoDiscoverAgents: true,
	}

	cases := []struct {
		name    string
		host    *store.Host
		jump    *store.Host
		wantOK  bool
		wantWhy string
	}{
		{
			name:   "auto_discover_agents=false skipped",
			host:   &store.Host{ID: 11, Auth: store.AuthKey, CredentialID: &keyID, HostKeyTrusted: true, AutoDiscoverAgents: false},
			wantOK: false, wantWhy: "auto_discover_disabled",
		},
		{
			name:   "needs_credential skipped",
			host:   &store.Host{ID: 12, Auth: store.AuthAsk, AccessReason: store.AccessReasonPasswordPolicy, AutoDiscoverAgents: true},
			wantOK: false, wantWhy: store.AccessNeedsCredential,
		},
		{
			name:   "legacy_ask skipped",
			host:   &store.Host{ID: 13, Auth: store.AuthAsk, AutoDiscoverAgents: true},
			wantOK: false, wantWhy: store.AccessLegacyAsk,
		},
		{
			name:   "credential_unreadable skipped",
			host:   &store.Host{ID: 14, Auth: store.AuthKey, CredentialID: &keyID, CredentialUnreadable: true, HostKeyTrusted: true, AutoDiscoverAgents: true},
			wantOK: false, wantWhy: store.AccessCredentialUnreadable,
		},
		{
			name:   "host_key_unverified skipped",
			host:   &store.Host{ID: 15, Auth: store.AuthKey, CredentialID: &keyID, HostKeyTrusted: false, AutoDiscoverAgents: true},
			wantOK: false, wantWhy: store.AccessHostKeyUnverified,
		},
		{
			name:   "jump_unavailable skipped",
			host:   &store.Host{ID: 16, Auth: store.AuthKey, CredentialID: &keyID, JumpHostID: &brokenJump.ID, HostKeyTrusted: true, AutoDiscoverAgents: true},
			jump:   brokenJump,
			wantOK: false, wantWhy: store.AccessJumpUnavailable,
		},
		{
			name:   "ready direct host admitted",
			host:   &store.Host{ID: 17, Auth: store.AuthKey, CredentialID: &keyID, HostKeyTrusted: true, AutoDiscoverAgents: true},
			wantOK: true, wantWhy: store.AccessReady,
		},
		{
			name:   "ready jump downstream host admitted",
			host:   &store.Host{ID: 18, Auth: store.AuthKey, CredentialID: &keyID, JumpHostID: &readyJump.ID, HostKeyTrusted: true, AutoDiscoverAgents: true},
			jump:   readyJump,
			wantOK: true, wantWhy: store.AccessReady,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := observerHostEligible(tc.host, tc.jump)
			if ok != tc.wantOK || why != tc.wantWhy {
				t.Fatalf("observerHostEligible = (%v, %q), want (%v, %q)", ok, why, tc.wantOK, tc.wantWhy)
			}
		})
	}

	// Backoff schedule: 15s -> 1m -> 5m (capped at 5m).
	if got := observerBackoffDelay(0); got != 0 {
		t.Fatalf("backoff(0) = %v, want 0", got)
	}
	if got := observerBackoffDelay(1); got != 15*time.Second {
		t.Fatalf("backoff(1) = %v, want 15s", got)
	}
	if got := observerBackoffDelay(2); got != time.Minute {
		t.Fatalf("backoff(2) = %v, want 1m", got)
	}
	if got := observerBackoffDelay(3); got != 5*time.Minute {
		t.Fatalf("backoff(3) = %v, want 5m", got)
	}
	if got := observerBackoffDelay(8); got != 5*time.Minute {
		t.Fatalf("backoff(8) = %v, want 5m cap", got)
	}

	// Three-tier cadence: 5s / 15s / 60s.
	if got := observerPollInterval(true, true); got != 5*time.Second {
		t.Fatalf("interval(viewer, active) = %v, want 5s", got)
	}
	if got := observerPollInterval(true, false); got != 15*time.Second {
		t.Fatalf("interval(viewer, idle) = %v, want 15s", got)
	}
	if got := observerPollInterval(false, true); got != 60*time.Second {
		t.Fatalf("interval(noViewer, active) = %v, want 60s", got)
	}
}

func TestHostObserverMultiMuxPureShellDiversionDedupAndWSDelta(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	// Seed a ready host with auto_discover_agents=true and pinned host key, plus
	// an ineligible host (auto_discover_agents=false) to confirm zero dials on it.
	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "obs-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "dev-obs", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create ready host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:obs1"}); err != nil {
		t.Fatal(err)
	}

	rNoDisc := alice.do("POST", "/api/hosts", map[string]any{
		"name": "ops-nodisc", "address": "127.0.0.1", "port": 2223, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": false,
	})
	mustStatus(t, rNoDisc, http.StatusCreated, "create nodisc host")
	noDiscID := int64(rNoDisc.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, noDiscID, &store.HostKey{KeyType: "ssh-ed25519", KeyData: []byte("k2"), Fingerprint: "SHA256:obs2"}); err != nil {
		t.Fatal(err)
	}

	var dialedHosts sync.Map
	nowVal := time.Unix(1700000100, 0)
	h.srv.observer.nowFn = func() time.Time { return nowVal }
	h.srv.observer.dialFn = func(_ context.Context, _ int64, hid int64, _ *store.Host) (*ssh.Client, error) {
		dialedHosts.Store(hid, true)
		return nil, nil
	}

	// Build a merged probe response containing:
	// - 2 herdr instances: "default" (has 1 Claude agent) + "ops-shell" (0 agents -> pure shell!)
	// - 3 tmux sessions across 2 DIFFERENT sockets:
	//   * socket A (/tmp/tmux-1000/default): $0 "main" (has 1 Codex agent) + $1 "ops-pure" (0 agents -> pure shell!)
	//   * socket B (/tmp/tmux-1000/custom):  $0 "main" (same name & $0 as socket A, has 1 Claude agent -> must NOT collide!)
	us := "\x1f"
	paneLine := func(sock, srvPID, sid, sname, wid, widx, wname, pid, pcmd, cwd, ptitle string) string {
		return strings.Join([]string{
			sock, srvPID, sid, sname, "1",
			wid, widx, wname, "1", "0", "0",
			pid, "0", "900", "/dev/pts/1", pcmd, cwd, "1", "0", "0", "dev-obs", "1700000000", ptitle,
		}, us)
	}
	tmuxPanesRaw := strings.Join([]string{
		paneLine("/tmp/tmux-1000/default", "1001", "$0", "main", "@1", "0", "code", "%1", "codex", "/repo/a", "Fix parser"),
		paneLine("/tmp/tmux-1000/default", "1001", "$1", "ops-pure", "@2", "0", "bash", "%2", "bash", "/home/alice", "bash"),
		paneLine("/tmp/tmux-1000/custom", "2002", "$0", "main", "@1", "0", "work", "%1", "claude", "/repo/b", "Refactor API"),
	}, "\n")
	herdrJSON := `{"sessions":[` +
		`{"name":"default","default":true,"running":true,"socket_path":"/run/herdr/default.sock","session_dir":"/run/herdr/default"},` +
		`{"name":"ops-shell","default":false,"running":true,"socket_path":"/run/herdr/ops.sock","session_dir":"/run/herdr/ops"}` +
		`]}`
	procRec := func(pid int, tmuxSrv, tmuxPane, agent, cwd, sid string) string {
		return fmt.Sprintf("pid=%d\nstart=100\nbtime=1700000000\nhz=100\nfg=1\nprocstart=100\nsid=%s\nlog=/tmp/%s.jsonl\nlogmtime=1700000090\nlogts=0\ntty=/dev/pts/1\ncwd=%s\nanc=\nagent=%s\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nlogstate=\nTMUX=/tmp/tmux,%s,0\nTMUX_PANE=%s",
			pid, sid, agent, cwd, agent, tmuxSrv, tmuxPane)
	}
	probePayload := strings.Join([]string{
		"obsherdr=" + herdrJSON,
		"tmuxpanes_v2=" + tmuxPanesRaw,
		"hostnow=1700000100",
		procRec(301, "1001", "%1", "codex", "/repo/a", "11111111-1111-1111-1111-111111111111"),
		procRec(302, "2002", "%1", "claude", "/repo/b", "22222222-2222-2222-2222-222222222222"),
	}, "\x00") + "\x00"

	h.srv.observer.probeFn = func(_ context.Context, _ *ssh.Client, _ string) ([]byte, error) {
		return []byte(probePayload), nil
	}
	h.srv.observer.herdrSnapFn = func(_ context.Context, _ *ssh.Client, sock string) (*herdr.Snapshot, error) {
		if sock == "/run/herdr/default.sock" {
			return &herdr.Snapshot{
				Version:    "0.9.5",
				ServerID:   "srv-herdr-1",
				Workspaces: []herdr.Workspace{{ID: "w1", Label: "web", Number: 1, AgentStatus: herdr.StatusWorking, Focused: true}},
				Panes:      []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Cwd: "/repo/a", Title: "Claude task", TerminalID: "t1"}},
				Agents:     []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Cwd: "/repo/a", Title: "Claude task", TerminalID: "t1"}},
			}, nil
		}
		// Pure-shell herdr instance: 0 agents, 1 shell pane.
		return &herdr.Snapshot{
			Version:    "0.9.5",
			ServerID:   "srv-herdr-ops",
			Workspaces: []herdr.Workspace{{ID: "w9", Label: "ops", Number: 1, Focused: true}},
			Panes:      []herdr.Pane{{ID: "p9", WorkspaceID: "w9", Cwd: "/etc", Title: "zsh"}},
		}, nil
	}
	h.srv.observer.gitLandedFn = func(_ context.Context, _ *ssh.Client, dirs []string, now time.Time) (map[string]*GitLandedInfo, error) {
		out := map[string]*GitLandedInfo{}
		for _, d := range dirs {
			if d == "/repo/a" {
				out[d] = &GitLandedInfo{State: GitLandedAhead, Branch: "feat/x", BaseBranch: "main", Ahead: 2, CheckedAt: now.Unix()}
			} else {
				out[d] = &GitLandedInfo{State: GitLandedDirty, Branch: "feat/y", BaseBranch: "main", DirtyCount: 3, CheckedAt: now.Unix()}
			}
		}
		return out, nil
	}

	// Connect an /api/events/ws viewer AFTER installing test hooks so we capture the initial host_agents_delta frame!
	ws, _, err := dialEventsWS(t, h, alice, h.ts.URL)
	if err != nil {
		t.Fatalf("dial /api/events/ws: %v", err)
	}
	defer ws.Close(websocket.StatusNormalClosure, "")

	type deltaFrame struct {
		T          string      `json:"t"`
		Host       int64       `json:"host"`
		Upserts    []term.Info `json:"upserts"`
		Removed    []string    `json:"removed"`
		ShellCount int         `json:"shell_count"`
	}
	var df deltaFrame
	gotDelta := false
	for i := 0; i < 3 && !gotDelta; i++ {
		rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
		_, rawFrame, rerr := ws.Read(rctx)
		rcancel()
		if rerr != nil {
			t.Fatalf("read ws frame %d: %v", i, rerr)
		}
		var probe struct {
			T string `json:"t"`
		}
		_ = json.Unmarshal(rawFrame, &probe)
		if probe.T == "host_agents_delta" {
			if err := json.Unmarshal(rawFrame, &df); err != nil {
				t.Fatalf("unmarshal delta: %v (%s)", err, rawFrame)
			}
			gotDelta = true
		}
	}
	if !gotDelta {
		if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
			t.Fatalf("ObserveHostOnce: %v", err)
		}
		rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
		_, rawFrame, rerr := ws.Read(rctx)
		rcancel()
		if rerr != nil {
			t.Fatalf("read host_agents_delta: %v", rerr)
		}
		if err := json.Unmarshal(rawFrame, &df); err != nil {
			t.Fatalf("unmarshal delta: %v (%s)", err, rawFrame)
		}
	}

	// Verify ineligible auto_discover_agents=false host was NEVER dialed.
	if _, dialed := dialedHosts.Load(noDiscID); dialed {
		t.Fatal("auto_discover_agents=false host must never be dialed")
	}
	if df.T != "host_agents_delta" || df.Host != hostID || len(df.Upserts) != 3 || len(df.Removed) != 0 || df.ShellCount != 2 {
		t.Fatalf("unexpected delta frame: %+v", df)
	}

	// Unchanged second poll must emit ZERO WebSocket frames!
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("second ObserveHostOnce: %v", err)
	}
	qctx, qcancel := context.WithTimeout(ctx, 150*time.Millisecond)
	_, extraFrame, qerr := ws.Read(qctx)
	qcancel()
	if qerr == nil {
		t.Fatalf("unchanged poll must emit zero WS frames, got: %s", extraFrame)
	}

	// GET /api/sessions returns all 3 observed agent sessions (and ZERO pure-shell sessions!).
	sr := alice.do("GET", "/api/sessions", nil)
	mustStatus(t, sr, http.StatusOK, "GET /api/sessions")
	var sessions []term.Info
	if err := json.Unmarshal([]byte(sr.Body), &sessions); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("expected 3 observed agent sessions, got %d: %s", len(sessions), sr.Body)
	}
	var herdrObsID string
	tmuxMainIDs := map[string]bool{}
	for _, s := range sessions {
		if !s.Observed || !strings.HasPrefix(s.ID, fmt.Sprintf("obs_%d_", hostID)) {
			t.Fatalf("expected obs_ session, got %+v", s)
		}
		if s.Persistence == store.PersistHerdr {
			herdrObsID = s.ID
			if s.SourceLabel != "herdr:default" {
				t.Fatalf("unexpected herdr source_label: %q", s.SourceLabel)
			}
			// Verify herdrSocks registered for PaneTerminal & actions.
			if sock := h.srv.herdrSocks.get(s.ID); sock != "/run/herdr/default.sock" {
				t.Fatalf("herdrSocks not registered for obs session: %q", sock)
			}
			if hp, ok := h.srv.herdrSocks.paneOf(s.ID, "p1"); !ok || hp.TerminalID != "t1" {
				t.Fatalf("herdrSocks paneOf missing terminal_id for obs session: %+v ok=%v", hp, ok)
			}
		} else if s.Persistence == store.PersistTmux {
			if s.SourceLabel != "tmux:main" {
				t.Fatalf("unexpected tmux source_label: %q", s.SourceLabel)
			}
			tmuxMainIDs[s.ID] = true
		}
		// Verify git_landed metadata attached inside Meta!
		if !strings.Contains(string(s.Meta), `"git_landed"`) {
			t.Fatalf("expected git_landed inside Meta for %s, got %s", s.ID, s.Meta)
		}
	}
	if len(tmuxMainIDs) != 2 {
		t.Fatalf("expected 2 non-colliding tmux:main obs sessions, got %v", tmuxMainIDs)
	}

	// DELETE /api/sessions/obs_... returns 409 observed_session.
	dr := alice.do("DELETE", "/api/sessions/"+herdrObsID, nil)
	mustStatus(t, dr, http.StatusConflict, "DELETE observed session")
	if dr.code() != "observed_session" {
		t.Fatalf("DELETE obs code = %q, want observed_session", dr.code())
	}

	// Pure-shell sessions are diverted to GET /api/discovered-shells and GET /api/hosts/{id}/discovered-sessions.
	shResp := alice.do("GET", "/api/discovered-shells", nil)
	mustStatus(t, shResp, http.StatusOK, "GET /api/discovered-shells")
	var shBody struct {
		Shells []DiscoveredShell `json:"shells"`
	}
	if err := json.Unmarshal([]byte(shResp.Body), &shBody); err != nil {
		t.Fatalf("unmarshal discovered shells: %v", err)
	}
	if len(shBody.Shells) != 2 {
		t.Fatalf("expected 2 diverted pure-shell sessions (herdr:ops-shell + tmux:ops-pure), got %d: %s", len(shBody.Shells), shResp.Body)
	}
	hdResp := alice.do("GET", fmt.Sprintf("/api/hosts/%d/discovered-sessions", hostID), nil)
	mustStatus(t, hdResp, http.StatusOK, "GET /api/hosts/{id}/discovered-sessions")
	var hdBody struct {
		AgentSessions []term.Info       `json:"agent_sessions"`
		ShellSessions []DiscoveredShell `json:"shell_sessions"`
	}
	if err := json.Unmarshal([]byte(hdResp.Body), &hdBody); err != nil {
		t.Fatalf("unmarshal host discovered sessions: %v", err)
	}
	if len(hdBody.AgentSessions) != 3 || len(hdBody.ShellSessions) != 2 {
		t.Fatalf("unexpected host discovered sessions: agents=%d shells=%d", len(hdBody.AgentSessions), len(hdBody.ShellSessions))
	}

	// Simulate attaching a real *term.Session for herdr:default -> deduplication hides obs_* shadow
	// and emits host_agents_delta with Removed=[herdrObsID]!
	// Re-create a real *term.Session via test SSH server and POST /api/sessions/{herdrObsID}/attach.
	home := t.TempDir()
	srv := h.sshServer(home)
	srv.AcceptKeysFrom(filepath.Join(home, ".ssh", "authorized_keys"))
	// Update host to point at local fake SSH server with password auth + pinned key for real attach test.
	srvFP := ssh.FingerprintSHA256(srv.HostKey)
	up := alice.do("PUT", fmt.Sprintf("/api/hosts/%d", hostID), map[string]any{
		"name": "dev-obs", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice",
		"auth": "password", "password": "alice-pass", "auto_discover_agents": true,
	})
	mustStatus(t, up, http.StatusOK, "update host to local ssh server")
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: srv.HostKey.Type(), KeyData: srv.HostKey.Marshal(), Fingerprint: srvFP,
	}); err != nil {
		t.Fatal(err)
	}
	// Re-run ObserveHostOnce after InvalidateHost from PUT.
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("re-observe after update: %v", err)
	}
	// Call POST /api/sessions/{herdrObsID}/attach — our fake SSH server runs a shell for PTY start.
	attResp := alice.do("POST", "/api/sessions/"+herdrObsID+"/attach", map[string]any{"cols": 100, "rows": 30})
	mustStatus(t, attResp, http.StatusCreated, "POST /api/sessions/obs_.../attach")
	var attachedInfo term.Info
	if err := json.Unmarshal([]byte(attResp.Body), &attachedInfo); err != nil {
		t.Fatalf("unmarshal attached info: %v", err)
	}
	if attachedInfo.Observed || attachedInfo.ID == herdrObsID || attachedInfo.Persistence != store.PersistHerdr {
		t.Fatalf("expected real attached herdr session, got %+v", attachedInfo)
	}
	// Verify GET /api/sessions now deduplicates herdrObsID (3 total: 1 real herdr + 2 obs tmux:main).
	sr2 := alice.do("GET", "/api/sessions", nil)
	mustStatus(t, sr2, http.StatusOK, "GET /api/sessions after attach")
	var sessions2 []term.Info
	if err := json.Unmarshal([]byte(sr2.Body), &sessions2); err != nil {
		t.Fatalf("unmarshal sessions2: %v", err)
	}
	if len(sessions2) != 3 {
		t.Fatalf("expected 3 deduplicated sessions after attach, got %d: %s", len(sessions2), sr2.Body)
	}
	for _, s := range sessions2 {
		if s.ID == herdrObsID {
			t.Fatalf("observed shadow %s should have been deduplicated once real session %s attached", herdrObsID, attachedInfo.ID)
		}
	}
	// Calling POST /api/sessions/{herdrObsID}/attach again returns the already-attached real session idempotently!
	attResp2 := alice.do("POST", "/api/sessions/"+herdrObsID+"/attach", map[string]any{"cols": 100, "rows": 30})
	mustStatus(t, attResp2, http.StatusOK, "idempotent second attach")
	if attResp2.json()["id"] != attachedInfo.ID || attResp2.json()["reused"] != true {
		t.Fatalf("expected reused=%v id=%s, got %s", true, attachedInfo.ID, attResp2.Body)
	}
}

func TestObservedSession2TierConversationReadWithoutPTY(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	home := t.TempDir()
	// 1. Seed a real Claude Code JSONL log on the fake SSH host (read via SFTP!).
	claudeSID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	claudeLog := filepath.Join(home, ".claude", "projects", "-tmp-proj", claudeSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(claudeLog), 0o755); err != nil {
		t.Fatal(err)
	}
	jsonl := `{"type":"user","uuid":"u1","timestamp":"2026-12-26T10:00:00Z","message":{"role":"user","content":"Hello observed Claude"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","timestamp":"2026-12-26T10:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"Hi from SFTP without PTY!"}]}}` + "\n"
	if err := os.WriteFile(claudeLog, []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Seed a real OpenCode SQLite database on the fake SSH host (read via python3+sqlite3 over SSH!).
	ocDB := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(ocDB), 0o755); err != nil {
		t.Fatal(err)
	}
	ocSID := "ses_1234567890abcdef"
	initSQL := fmt.Sprintf(`
import sqlite3, json
c = sqlite3.connect(%q)
c.execute("create table session (id text primary key, parent_id text, directory text, title text, time_created int, time_updated int, revert text)")
c.execute("create table message (id text primary key, session_id text, time_created int, time_updated int, data text)")
c.execute("create table part (id text primary key, message_id text, session_id text, time_created int, time_updated int, data text)")
c.execute("insert into session values (?, NULL, '/repo/oc', 'OC Observed Task', 1700000001000, 1700000005000, NULL)", (%q,))
c.execute("insert into message values ('m1', ?, 1700000002000, 1700000002000, ?)", (%q, json.dumps({"role":"user"})))
c.execute("insert into part values ('p1', 'm1', ?, 1700000002000, 1700000002000, ?)", (%q, json.dumps({"type":"text","text":"Hello observed OpenCode"})))
c.execute("insert into message values ('m2', ?, 1700000004000, 1700000004000, ?)", (%q, json.dumps({"role":"assistant","time":{"completed":1700000005000}})))
c.execute("insert into part values ('p2', 'm2', ?, 1700000004000, 1700000004000, ?)", (%q, json.dumps({"type":"text","text":"Hi from SQLite without PTY!"})))
c.commit()
c.close()
`, ocDB, ocSID, ocSID, ocSID, ocSID, ocSID)
	if out, err := exec.Command("python3", "-c", initSQL).CombinedOutput(); err != nil {
		t.Skipf("python3 sqlite3 unavailable in test env: %v (%s)", err, out)
	}

	srv := h.sshServer(home)
	srvFP := ssh.FingerprintSHA256(srv.HostKey)

	// Fake exec handler: responds to convoLocate commands with our Claude / OpenCode process records,
	// and runs real python3 for OpenCode SQLite queries!
	locateOut := strings.Join([]string{
		"hostnow=1700000100",
		fmt.Sprintf("pid=501\nstart=100\nbtime=1700000000\nhz=100\nfg=1\nprocstart=100\nsid=%s\nlog=%s\nlogmtime=1700000090\nlogts=0\ntty=/dev/pts/1\ncwd=/tmp/proj\nanc=50:zsh,40:herdr\nagent=claude\nvia=\nep=\nauth=\nac=\nHERDR_PANE_ID=p-claude\nHERDR_SOCKET_PATH=/run/herdr/obs.sock", claudeSID, claudeLog),
		fmt.Sprintf("pid=502\nstart=100\nbtime=1700000000\nhz=100\nfg=1\nprocstart=100\nsid=%s\nlog=%s\nlogmtime=1700000090\nlogts=0\ntty=/dev/pts/2\ncwd=/repo/oc\nanc=51:zsh,40:herdr\nagent=opencode\nvia=\nep=\nauth=\nac=\nHERDR_PANE_ID=p-oc\nHERDR_SOCKET_PATH=/run/herdr/obs.sock", convoNoSession, ocDB),
	}, "\x00") + "\x00"

	shellPy := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, "python3") && strings.Contains(cmd, "sqlite3")
	})
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if fn := shellPy(cmd); fn != nil {
			return fn
		}
		return func(ch ssh.Channel) {
			_, _ = ch.Write([]byte(locateOut))
			_ = ch.CloseWrite()
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
		}
	})

	// Dial ONE shared SSH client directly (zero PTY sessions in s.terms!).
	dialed, err := sshx.Dial(ctx, h.srv.guard, sshx.Target{
		Address: "127.0.0.1", Port: srv.Addr.Port, User: "alice", Password: "alice-pass",
		Pinned: &sshx.Pinned{KeyType: srv.HostKey.Type(), KeyData: srv.HostKey.Marshal(), Fingerprint: srvFP},
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	t.Cleanup(func() { _ = dialed.Client.Close() })

	// Register observed herdr session directly in HostObserver (zero PTY in s.terms!).
	idTuple := term.ObservedIdentity{
		HostID:      99,
		MuxKind:     store.PersistHerdr,
		SocketPath:  "/run/herdr/obs.sock",
		ServerID:    "srv-obs",
		SessionID:   "default",
		SessionName: "default",
	}
	obsSess := term.NewObservedSession(term.ObservedSessionSpec{
		OwnerID:         uid,
		HostID:          99,
		HostName:        "fake-ssh",
		Persistence:     store.PersistHerdr,
		MuxSession:      "",
		HerdrSession:    "",
		HerdrSocketPath: "/run/herdr/obs.sock",
		SourceLabel:     "herdr:default",
		IdentityTuple:   idTuple,
		Client:          dialed.Client,
	})
	if obsSess.HasRingBuffer() {
		t.Fatal("observed session must not allocate ring buffer")
	}
	h.srv.observer.mu.Lock()
	h.srv.observer.bySessID[obsSess.ID] = obsSess
	h.srv.observer.sessOwner[obsSess.ID] = uid
	h.srv.observer.mu.Unlock()

	snap := &herdr.Snapshot{
		Version:    "0.9.5",
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work", Number: 1}},
		Panes: []herdr.Pane{
			{ID: "p-claude", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: "/tmp/proj", AgentSession: &herdr.AgentSessionInfo{Value: claudeSID}},
			{ID: "p-oc", WorkspaceID: "w1", Agent: "opencode", AgentStatus: herdr.StatusIdle, Cwd: "/repo/oc", AgentSession: &herdr.AgentSessionInfo{Value: ocSID}},
		},
		Agents: []herdr.Pane{
			{ID: "p-claude", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: "/tmp/proj", AgentSession: &herdr.AgentSessionInfo{Value: claudeSID}},
			{ID: "p-oc", WorkspaceID: "w1", Agent: "opencode", AgentStatus: herdr.StatusIdle, Cwd: "/repo/oc", AgentSession: &herdr.AgentSessionInfo{Value: ocSID}},
		},
	}
	h.srv.herdrSocks.set(obsSess.ID, "/run/herdr/obs.sock")
	h.srv.herdrSocks.setSids(obsSess.ID, snap)
	h.srv.herdrSocks.setServer(obsSess.ID, "srv-obs", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, func() {})

	// Confirm s.terms has ZERO open PTY sessions!
	if got := len(h.srv.terms.List(uid)); got != 0 {
		t.Fatalf("expected 0 open PTY sessions in s.terms, got %d", got)
	}

	// Tier 2A: Read Claude Code JSONL over SFTP on obs_* WITHOUT any PTY!
	rc := alice.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=p-claude", obsSess.ID), nil)
	mustStatus(t, rc, http.StatusOK, "GET obs Claude conversation via SFTP")
	if !strings.Contains(string(rc.Body), "Hi from SFTP without PTY!") {
		t.Fatalf("expected Claude SFTP conversation content, got: %s", rc.Body)
	}

	// Tier 2B: Read OpenCode SQLite via python3+sqlite3 over SSH on obs_* WITHOUT any PTY!
	ro := alice.do("GET", fmt.Sprintf("/api/sessions/%s/conversation?pane=p-oc", obsSess.ID), nil)
	mustStatus(t, ro, http.StatusOK, "GET obs OpenCode conversation via SQLite")
	if !strings.Contains(string(ro.Body), "Hi from SQLite without PTY!") {
		t.Fatalf("expected OpenCode SQLite conversation content, got: %s", ro.Body)
	}
}

func TestGitLandedClassifierAndBatchProbe(t *testing.T) {
	// 1. Unit tests for classifyGitLanded (including conservative unknown when no remote ref).
	now := int64(1700000100)
	if g := classifyGitLanded(false, "", 0, "", "", -1, false, now); g.State != GitLandedUnknown {
		t.Fatalf("non-repo = %+v, want unknown", g)
	}
	if g := classifyGitLanded(true, "feat/a", 2, "refs/remotes/origin/main", "main", 1, false, now); g.State != GitLandedDirty || g.DirtyCount != 2 || g.Ahead != 1 {
		t.Fatalf("dirty = %+v", g)
	}
	if g := classifyGitLanded(true, "feat/a", 0, "", "", -1, false, now); g.State != GitLandedUnknown {
		t.Fatalf("clean without remote tracking ref MUST be unknown (conservative), got %+v", g)
	}
	if g := classifyGitLanded(true, "feat/a", 0, "refs/remotes/origin/main", "main", 3, false, now); g.State != GitLandedAhead || g.Ahead != 3 || g.BaseBranch != "main" {
		t.Fatalf("ahead = %+v", g)
	}
	if g := classifyGitLanded(true, "main", 0, "refs/remotes/origin/main", "main", 0, true, now); g.State != GitLandedLanded || g.Ahead != 0 || g.BaseBranch != "main" {
		t.Fatalf("landed = %+v", g)
	}

	// 2. End-to-end local shell execution of gitLandedBatchCommand against 4 real local temp dirs:
	//    dirty, ahead, landed, and clean-no-remote (unknown)!
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v (%s)", args, dir, err, out)
		}
	}

	// Bare origin repo with one commit on main.
	origin := filepath.Join(base, "origin.git")
	if err := os.MkdirAll(origin, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(origin, "init", "--bare", "-b", "main")

	// Landed clone (clean, synced with origin/main).
	landedDir := filepath.Join(base, "landed")
	runGit(base, "clone", origin, landedDir)
	if err := os.WriteFile(filepath.Join(landedDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(landedDir, "add", "a.txt")
	runGit(landedDir, "commit", "-m", "init")
	runGit(landedDir, "push", "-u", "origin", "main")

	// Ahead clone (clean, 1 unpushed local commit ahead of origin/main).
	aheadDir := filepath.Join(base, "ahead")
	runGit(base, "clone", origin, aheadDir)
	if err := os.WriteFile(filepath.Join(aheadDir, "b.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(aheadDir, "add", "b.txt")
	runGit(aheadDir, "commit", "-m", "local work")

	// Dirty clone (uncommitted change).
	dirtyDir := filepath.Join(base, "dirty")
	runGit(base, "clone", origin, dirtyDir)
	if err := os.WriteFile(filepath.Join(dirtyDir, "a.txt"), []byte("modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Local-only repo with NO remote tracking ref -> MUST classify conservatively as "unknown"!
	noRemoteDir := filepath.Join(base, "no-remote")
	if err := os.MkdirAll(noRemoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(noRemoteDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(noRemoteDir, "c.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(noRemoteDir, "add", "c.txt")
	runGit(noRemoteDir, "commit", "-m", "local only")

	// Feature branch pushed to its own remote tracking branch (origin/feat/unmerged)
	// while ahead of origin/main by 1 commit -> MUST classify as "ahead" (ahead=1 against main),
	// NEVER "landed"!
	unmergedFeatDir := filepath.Join(base, "feat-unmerged")
	runGit(base, "clone", origin, unmergedFeatDir)
	runGit(unmergedFeatDir, "checkout", "-b", "feat/unmerged")
	if err := os.WriteFile(filepath.Join(unmergedFeatDir, "feat.txt"), []byte("unmerged feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(unmergedFeatDir, "add", "feat.txt")
	runGit(unmergedFeatDir, "commit", "-m", "feature commit not merged to main")
	runGit(unmergedFeatDir, "push", "-u", "origin", "feat/unmerged")

	dirs := []string{landedDir, aheadDir, dirtyDir, noRemoteDir, unmergedFeatDir}
	cmd := gitLandedBatchCommand(dirs)
	out, err := exec.Command("sh", "-c", cmd).Output()
	if err != nil {
		t.Fatalf("run gitLandedBatchCommand: %v", err)
	}
	parsed, ok := parseGitLandedBatch(out, len(dirs), now)
	if !ok || len(parsed) != 5 {
		t.Fatalf("parseGitLandedBatch ok=%v len=%d out=%q", ok, len(parsed), string(out))
	}
	if parsed[0].State != GitLandedLanded || parsed[0].BaseBranch != "main" {
		t.Fatalf("landedDir = %+v, want landed on main", parsed[0])
	}
	if parsed[1].State != GitLandedAhead || parsed[1].Ahead != 1 || parsed[1].BaseBranch != "main" {
		t.Fatalf("aheadDir = %+v, want ahead=1 on main", parsed[1])
	}
	if parsed[2].State != GitLandedDirty || parsed[2].DirtyCount != 1 {
		t.Fatalf("dirtyDir = %+v, want dirty=1", parsed[2])
	}
	if parsed[3].State != GitLandedUnknown {
		t.Fatalf("noRemoteDir = %+v, want conservative unknown", parsed[3])
	}
	if parsed[4].State != GitLandedAhead || parsed[4].Ahead != 1 || parsed[4].BaseBranch != "main" || parsed[4].Branch != "feat/unmerged" {
		t.Fatalf("unmergedFeatDir pushed to origin/feat/unmerged MUST be ahead=1 against main, NEVER landed: got %+v", parsed[4])
	}
}

func TestHostObserverInvalidateMidScanPreventsResurrectionAndClosesClient(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	home := t.TempDir()
	srv := h.sshServer(home)
	srvFP := ssh.FingerprintSHA256(srv.HostKey)

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "race-box", "address": "127.0.0.1", "port": srv.Addr.Port, "username": "alice",
		"auth": "password", "password": "alice-pass", "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: srv.HostKey.Type(), KeyData: srv.HostKey.Marshal(), Fingerprint: srvFP,
	}); err != nil {
		t.Fatal(err)
	}

	probeEntered := make(chan struct{})
	probeRelease := make(chan struct{})
	var dialedClientMu sync.Mutex
	var dialedClient *ssh.Client
	var probeOnce sync.Once

	h.srv.observer.hasActiveViewerFn = func(int64) bool { return true }
	h.srv.observer.dialFn = func(dctx context.Context, _ int64, _ int64, _ *store.Host) (*ssh.Client, error) {
		res, err := sshx.Dial(dctx, h.srv.guard, sshx.Target{
			Address: "127.0.0.1", Port: srv.Addr.Port, User: "alice", Password: "alice-pass",
			Pinned: &sshx.Pinned{KeyType: srv.HostKey.Type(), KeyData: srv.HostKey.Marshal(), Fingerprint: srvFP},
		})
		if err != nil {
			return nil, err
		}
		dialedClientMu.Lock()
		dialedClient = res.Client
		dialedClientMu.Unlock()
		return res.Client, nil
	}
	herdrJSON := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"/run/herdr/race.sock","session_dir":"/run/herdr/race"}]}`
	h.srv.observer.probeFn = func(_ context.Context, _ *ssh.Client, _ string) ([]byte, error) {
		probeOnce.Do(func() { close(probeEntered) })
		<-probeRelease
		return []byte("obsherdr=" + herdrJSON + "\x00hostnow=1700000100\x00"), nil
	}
	h.srv.observer.herdrSnapFn = func(_ context.Context, _ *ssh.Client, _ string) (*herdr.Snapshot, error) {
		return &herdr.Snapshot{
			Version:    "0.9.5",
			ServerID:   "srv-race",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "race", Number: 1}},
			Panes:      []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Cwd: "/repo"}},
			Agents:     []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking, Cwd: "/repo"}},
		}, nil
	}

	// Start observer via SyncUserHosts; pause mid-scan at probeEntered.
	h.srv.observer.SyncUserHosts(ctx, uid)
	select {
	case <-probeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for observer to enter probe")
	}

	// Invalidate host while scan is mid-flight, then release probe barrier.
	h.srv.observer.InvalidateHost(uid, hostID)
	close(probeRelease)

	// Wait briefly for in-flight scan goroutine to finish unwinding.
	time.Sleep(150 * time.Millisecond)

	// Assert ZERO resurrected obs_* sessions in manager.
	if got := h.srv.observer.ListObservedInfos(uid); len(got) != 0 {
		t.Fatalf("expected 0 resurrected obs_* sessions after InvalidateHost, got %+v", got)
	}
	h.srv.observer.mu.Lock()
	leftover := len(h.srv.observer.bySessID)
	h.srv.observer.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("expected empty bySessID after InvalidateHost, got %d", leftover)
	}

	// Assert ownClient was closed (SendRequest on a closed ssh.Client returns an error immediately).
	dialedClientMu.Lock()
	cl := dialedClient
	dialedClientMu.Unlock()
	if cl == nil {
		t.Fatal("expected observer to have dialed an SSH client")
	}
	if _, _, err := cl.SendRequest("keepalive@corral.test", true, nil); err == nil {
		t.Fatal("expected observer ownClient to be closed after InvalidateHost")
	}
}

func TestHostObserverHerdrLineageDecorationAndChildBlockedAutoWake(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "lin-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "lin-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:lin1",
	}); err != nil {
		t.Fatal(err)
	}

	const sockPath = "/run/herdr/lineage.sock"
	herdrJSON := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"` + sockPath + `","session_dir":"/run/herdr/default"}]}`
	var childBlocked atomic.Bool

	h.srv.observer.dialFn = func(_ context.Context, _ int64, _ int64, _ *store.Host) (*ssh.Client, error) {
		return nil, nil
	}
	h.srv.observer.probeFn = func(_ context.Context, _ *ssh.Client, _ string) ([]byte, error) {
		return []byte("obsherdr=" + herdrJSON + "\x00hostnow=1700000100\x00"), nil
	}
	// Real herdr.Snapshot with a parent pane (w1:p1) and child worker pane (w1:p2)
	// carrying ONLY herdr metadata tokens (no manually injected ParentPane JSON!).
	h.srv.observer.herdrSnapFn = func(_ context.Context, _ *ssh.Client, _ string) (*herdr.Snapshot, error) {
		childStatus := herdr.StatusWorking
		if childBlocked.Load() {
			childStatus = herdr.StatusBlocked
		}
		parentPane := herdr.Pane{
			ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusWorking,
			Cwd: "/repo", TerminalID: "term-parent",
			AgentSession: &herdr.AgentSessionInfo{Value: "11111111-1111-1111-1111-111111111111"},
		}
		childPane := herdr.Pane{
			ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: childStatus,
			Cwd: "/repo", TerminalID: "term-child",
			AgentSession: &herdr.AgentSessionInfo{Value: "22222222-2222-2222-2222-222222222222"},
			Tokens: map[string]string{
				"corral_parent_pane":    "w1:p1",
				"corral_parent_term":    "term-parent",
				"corral_parent_session": "11111111-1111-1111-1111-111111111111",
			},
		}
		return &herdr.Snapshot{
			Version:    "0.9.5",
			ServerID:   "srv-lin",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "work", Number: 1, AgentStatus: childStatus}},
			Panes:      []herdr.Pane{parentPane, childPane},
			Agents:     []herdr.Pane{parentPane, childPane},
		}, nil
	}

	// Scan 1: both parent and child are working.
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("ObserveHostOnce #1: %v", err)
	}
	obsList := h.srv.observer.ListObservedInfos(uid)
	if len(obsList) != 1 {
		t.Fatalf("expected 1 observed herdr session, got %d", len(obsList))
	}
	var sum herdrSummary
	if err := json.Unmarshal(obsList[0].Meta, &sum); err != nil {
		t.Fatalf("unmarshal obs meta: %v", err)
	}
	foundChildLineage := false
	for _, ws := range sum.Workspaces {
		for _, ag := range ws.Agents {
			if ag.PaneID == "w1:p2" && ag.ParentPane == "w1:p1" && ag.ParentSession == "11111111-1111-1111-1111-111111111111" {
				foundChildLineage = true
			}
		}
	}
	if !foundChildLineage {
		t.Fatalf("HostObserver failed to populate parent_pane/parent_session on observed herdr snapshot: %s", obsList[0].Meta)
	}

	serverKey := obsList[0].InboxServerKey
	if serverKey != "herdr:"+sockPath {
		t.Fatalf("expected canonical inbox_server_key %q, got %q", "herdr:"+sockPath, serverKey)
	}

	// Snooze the running parent pane w1:p1 while child is working.
	snz := alice.do("POST", "/api/inbox/snooze", map[string]any{
		"host_id": hostID, "server": serverKey, "pane": "w1:p1", "session": "11111111-1111-1111-1111-111111111111", "duration_ms": 3600000,
	})
	mustStatus(t, snz, http.StatusOK, "snooze running parent")

	// Scan 2: child worker w1:p2 transitions to StatusBlocked.
	childBlocked.Store(true)
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("ObserveHostOnce #2: %v", err)
	}

	// Verify inspectLiveAgentInboxStatus detects parent w1:p1 is child-blocked!
	found, hardAsk, byChild, _, _ := h.srv.inspectLiveAgentInboxStatus(uid, hostID, serverKey, "w1:p1")
	if !found || !hardAsk || !byChild {
		t.Fatalf("expected parent w1:p1 to be detected as child-blocked, got found=%v hardAsk=%v byChild=%v", found, hardAsk, byChild)
	}

	// Verify autoWakeSnoozed cleared parent w1:p1's snooze automatically!
	states, err := h.store.ListUserInboxSeenStates(ctx, uid, time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("ListUserInboxSeenStates: %v", err)
	}
	for _, st := range states {
		if st.Pane == "w1:p1" && st.SnoozedUntil != 0 {
			t.Fatalf("expected parent w1:p1 snooze auto-woken when child blocked, got %+v", st)
		}
	}
}

func TestHostObserverGitLandedFailureClearsStaleLanded(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "git-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "git-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:git1",
	}); err != nil {
		t.Fatal(err)
	}

	nowVal := time.Unix(1700000100, 0)
	h.srv.observer.nowFn = func() time.Time { return nowVal }
	h.srv.observer.dialFn = func(context.Context, int64, int64, *store.Host) (*ssh.Client, error) { return nil, nil }
	h.srv.observer.probeFn = func(context.Context, *ssh.Client, string) ([]byte, error) {
		return []byte(`obsherdr={"sessions":[{"name":"default","default":true,"running":true,"socket_path":"/run/herdr/g.sock","session_dir":"/run/herdr/g"}]}` + "\x00hostnow=1700000100\x00"), nil
	}
	h.srv.observer.herdrSnapFn = func(context.Context, *ssh.Client, string) (*herdr.Snapshot, error) {
		return &herdr.Snapshot{
			Version:    "0.9.5",
			ServerID:   "srv-g",
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "g", Number: 1}},
			Panes:      []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: "/repo/app"}},
			Agents:     []herdr.Pane{{ID: "p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: "/repo/app"}},
		}, nil
	}

	failProbe := false
	h.srv.observer.gitLandedFn = func(_ context.Context, _ *ssh.Client, dirs []string, now time.Time) (map[string]*GitLandedInfo, error) {
		if failProbe {
			return nil, context.DeadlineExceeded
		}
		return map[string]*GitLandedInfo{
			"/repo/app": {State: GitLandedLanded, Branch: "main", BaseBranch: "main", Ahead: 0, CheckedAt: now.Unix()},
		}, nil
	}

	// First scan caches "landed".
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(h.srv.observer.ListObservedInfos(uid)[0].Meta), `"state":"landed"`) {
		t.Fatalf("expected landed on first scan, got %s", h.srv.observer.ListObservedInfos(uid)[0].Meta)
	}

	// Advance past 20s throttle and fail the fresh gitLanded probe -> MUST overwrite stale "landed" with "unknown"!
	nowVal = nowVal.Add(25 * time.Second)
	failProbe = true
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatal(err)
	}
	meta2 := string(h.srv.observer.ListObservedInfos(uid)[0].Meta)
	if strings.Contains(meta2, `"state":"landed"`) || !strings.Contains(meta2, `"state":"unknown"`) {
		t.Fatalf("expected stale landed overwritten to unknown on fresh probe failure, got %s", meta2)
	}
}

func TestM2ObserverEpochFenceAndCloseNoRace(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "ep-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "ep-box", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:ep1",
	}); err != nil {
		t.Fatal(err)
	}

	h.srv.observer.dialFn = func(context.Context, int64, int64, *store.Host) (*ssh.Client, error) { return nil, nil }
	h.srv.observer.probeFn = func(context.Context, *ssh.Client, string) ([]byte, error) {
		return []byte("hostnow=1700000100\x00"), nil
	}

	// Verify InvalidateHost increments hostEpoch and ForgetUser increments userEpoch.
	k := hostObserverKey{ownerID: uid, hostID: hostID}
	h.srv.observer.SyncUserHosts(ctx, uid)
	h.srv.observer.mu.Lock()
	_, existsBefore := h.srv.observer.hosts[k]
	epBefore := h.srv.observer.hostEpoch[k]
	h.srv.observer.mu.Unlock()
	if !existsBefore {
		t.Fatal("expected observer created for eligible host")
	}

	h.srv.observer.InvalidateHost(uid, hostID)
	h.srv.observer.mu.Lock()
	_, existsAfter := h.srv.observer.hosts[k]
	epAfter := h.srv.observer.hostEpoch[k]
	h.srv.observer.mu.Unlock()
	if existsAfter {
		t.Fatal("expected observer removed on InvalidateHost")
	}
	if epAfter != epBefore+1 {
		t.Fatalf("hostEpoch = %d, want %d", epAfter, epBefore+1)
	}

	// Concurrent EnsureUserObserved / EnsureUserObservedExplicit + Close must not race or panic.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				h.srv.observer.EnsureUserObserved(uid)
			} else {
				h.srv.observer.EnsureUserObservedExplicit(uid, hostID)
			}
		}(i)
	}
	h.srv.observer.Close()
	wg.Wait()
}

func TestHostObserverHerdrPopulatesColdStartSinceFromLocate(t *testing.T) {
	h := newHarness(t)
	alice := h.member(h.admin(), "alice")
	uid := h.userID(alice)
	ctx := t.Context()

	kr := alice.do("POST", "/api/credentials", map[string]any{"name": "cs-k", "mode": "generate"})
	mustStatus(t, kr, http.StatusCreated, "create key")
	credID := int64(kr.json()["id"].(float64))

	rHost := alice.do("POST", "/api/hosts", map[string]any{
		"name": "cold-herdr", "address": "127.0.0.1", "port": 2222, "username": "alice",
		"auth": "key", "credential_id": credID, "auto_discover_agents": true,
	})
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))
	if err := h.store.PinHostKey(ctx, uid, hostID, &store.HostKey{
		KeyType: "ssh-ed25519", KeyData: []byte("k"), Fingerprint: "SHA256:cs1",
	}); err != nil {
		t.Fatal(err)
	}

	// Gateway clock is 1700000100s; remote host clock is 5s ahead (1700000105s) to
	// also exercise clock-offset calibration.
	const gwNowSec int64 = 1700000100
	const hostSkewSec int64 = 5
	const hostNowSec int64 = gwNowSec + hostSkewSec

	var gwNowMs atomic.Int64
	gwNowMs.Store(gwNowSec * 1000)
	h.srv.observer.nowFn = func() time.Time { return time.UnixMilli(gwNowMs.Load()) }
	h.srv.observer.dialFn = func(context.Context, int64, int64, *store.Host) (*ssh.Client, error) {
		return nil, nil
	}

	const (
		oneHourSec   int64 = 3600
		twoHoursSec  int64 = 2 * 3600
		threeDaysSec int64 = 3 * 24 * 3600
		fourDaysSec  int64 = 4 * 24 * 3600
		tenSec       int64 = 10
		sidIdle2h          = "11111111-2222-3333-4444-555555555551"
		sidCand3d          = "11111111-2222-3333-4444-555555555552"
		sidActive10s       = "11111111-2222-3333-4444-555555555553"
		sidBlocked1h       = "11111111-2222-3333-4444-555555555554"
		sidResume4d        = "11111111-2222-3333-4444-555555555555"
		sockPath           = "/run/herdr/default.sock"
	)

	herdrJSON := `{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"` + sockPath + `","session_dir":"/run/herdr/default"}]}`
	herdrProcRec := func(pid int, pane, agent, cwd, sid string, logMtime int64) string {
		logPath := ""
		if sid != "" {
			logPath = "/tmp/" + sid + ".jsonl"
		}
		return fmt.Sprintf(
			"pid=%d\nstart=100\nbtime=%d\nhz=100\nfg=1\nprocstart=100\nsid=%s\nlog=%s\nlogmtime=%d\nlogts=0\ntty=/dev/pts/1\ncwd=%s\nanc=\nagent=%s\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nlogstate=\nHERDR_PANE_ID=%s\nHERDR_SOCKET_PATH=%s",
			pid, hostNowSec-fourDaysSec-60, sid, logPath, logMtime, cwd, agent, pane, sockPath,
		)
	}
	candRec3d := fmt.Sprintf(
		"cand=/home/alice/.codex/sessions/2023/11/10/rollout-2023-11-10T00-00-00-%s.jsonl\ncandcwd=/repo/old-codex\ncandts=2023-11-10T00:00:00Z\ncandmtime=%d\ncandfork=",
		sidCand3d, hostNowSec-threeDaysSec,
	)
	candRec4d := fmt.Sprintf(
		"cand=/home/alice/.codex/sessions/2023/11/09/rollout-2023-11-09T00-00-00-%s.jsonl\ncandcwd=/repo/resume-codex\ncandts=2023-11-09T00:00:00Z\ncandmtime=%d\ncandfork=",
		sidResume4d, hostNowSec-fourDaysSec,
	)

	var currentHostNow atomic.Int64
	currentHostNow.Store(hostNowSec)

	h.srv.observer.probeFn = func(context.Context, *ssh.Client, string) ([]byte, error) {
		payload := strings.Join([]string{
			"obsherdr=" + herdrJSON,
			fmt.Sprintf("hostnow=%d", currentHostNow.Load()),
			// Pane p-idle-2h: idle Claude pane whose log was written 2h ago (from /proc logmtime).
			herdrProcRec(401, "p-idle-2h", "claude", "/repo/old-claude", sidIdle2h, hostNowSec-twoHoursSec),
			// Pane p-active-10s: active Claude pane written 10s ago.
			herdrProcRec(402, "p-active-10s", "claude", "/repo/active", sidActive10s, hostNowSec-tenSec),
			// Pane p-blocked-1h: blocked Claude pane waiting for approval (must not drift across polls!).
			herdrProcRec(403, "p-blocked-1h", "claude", "/repo/blocked", sidBlocked1h, hostNowSec-oneHourSec),
			// Pane p-resume-only: Codex started with `codex resume <sidResume4d>` whose lp.sid is
			// convoNoSession (zero UUID) and logmtime is 0 -> gets fallback Since from candRec4d,
			// while ag.Session stays empty!
			herdrProcRec(404, "p-resume-only", "codex", "/repo/resume-codex", convoNoSession, 0),
			fmt.Sprintf("resumeof=404 %s", sidResume4d),
			// Pane p-cand-3d has NO open logmtime in /proc (resumed Codex app-server daemon),
			// matched solely via AgentSession -> located.cands!
			candRec3d,
			candRec4d,
		}, "\x00") + "\x00"
		return []byte(payload), nil
	}
	h.srv.observer.herdrSnapFn = func(context.Context, *ssh.Client, string) (*herdr.Snapshot, error) {
		panes := []herdr.Pane{
			{ID: "p-idle-2h", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusIdle, Cwd: "/repo/old-claude", Title: "Old Claude", TerminalID: "t1"},
			{ID: "p-cand-3d", WorkspaceID: "w2", Agent: "codex", AgentStatus: herdr.StatusIdle, Cwd: "/repo/old-codex", Title: "Old Codex", TerminalID: "t2",
				AgentSession: &herdr.AgentSessionInfo{Value: sidCand3d, Source: "codex", Agent: "codex"}},
			{ID: "p-active-10s", WorkspaceID: "w3", Agent: "claude", AgentStatus: herdr.StatusWorking, Cwd: "/repo/active", Title: "Active Task", TerminalID: "t3"},
			{ID: "p-blocked-1h", WorkspaceID: "w4", Agent: "claude", AgentStatus: herdr.StatusBlocked, Cwd: "/repo/blocked", Title: "Blocked Task", TerminalID: "t4"},
			{ID: "p-resume-only", WorkspaceID: "w5", Agent: "codex", AgentStatus: herdr.StatusIdle, Cwd: "/repo/resume-codex", Title: "Resumed Codex", TerminalID: "t5"},
		}
		return &herdr.Snapshot{
			Version:  "0.9.5",
			ServerID: "srv-cold-1",
			Workspaces: []herdr.Workspace{
				{ID: "w1", Label: "old-claude", Number: 1},
				{ID: "w2", Label: "old-codex", Number: 2},
				{ID: "w3", Label: "active", Number: 3, Focused: true},
				{ID: "w4", Label: "blocked", Number: 4},
				{ID: "w5", Label: "resume-codex", Number: 5},
			},
			Panes:  panes,
			Agents: panes,
		}, nil
	}
	h.srv.observer.gitLandedFn = func(context.Context, *ssh.Client, []string, time.Time) (map[string]*GitLandedInfo, error) {
		return map[string]*GitLandedInfo{}, nil
	}

	readSummary := func() map[string]herdrAgent {
		t.Helper()
		sr := alice.do("GET", "/api/sessions", nil)
		mustStatus(t, sr, http.StatusOK, "GET /api/sessions")
		var sessions []term.Info
		if err := json.Unmarshal([]byte(sr.Body), &sessions); err != nil {
			t.Fatalf("unmarshal sessions: %v", err)
		}
		if len(sessions) != 1 {
			t.Fatalf("expected 1 observed herdr session, got %d: %s", len(sessions), sr.Body)
		}
		var sum herdrSummary
		if err := json.Unmarshal(sessions[0].Meta, &sum); err != nil {
			t.Fatalf("unmarshal herdr summary: %v (%s)", err, string(sessions[0].Meta))
		}
		out := map[string]herdrAgent{}
		for _, w := range sum.Workspaces {
			for _, ag := range w.Agents {
				out[ag.PaneID] = ag
			}
		}
		return out
	}

	// Scan #1: cold start.
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("ObserveHostOnce #1: %v", err)
	}
	scan1 := readSummary()

	// hostNow = hostNowSec*1000 + 999, gwNow = gwNowSec*1000 => clockOff = hostSkewSec*1000 + 999.
	// So calibrated Since for a log written `age` seconds before hostNowSec is:
	// (hostNowSec - age)*1000 - (hostSkewSec*1000 + 999) = (gwNowSec - age)*1000 - 999.
	wantAge := func(pane string, ageSec int64) {
		t.Helper()
		got := scan1[pane].Since
		if got <= 0 {
			t.Fatalf("pane %s cold-start Since = %d, want non-zero calibrated timestamp", pane, got)
		}
		want := (gwNowSec-ageSec)*1000 - 999
		if got != want {
			t.Fatalf("pane %s cold-start Since = %d, want %d (delta %dms)", pane, got, want, got-want)
		}
	}
	wantAge("p-idle-2h", twoHoursSec)
	wantAge("p-cand-3d", threeDaysSec)
	wantAge("p-active-10s", tenSec)
	wantAge("p-blocked-1h", oneHourSec)
	wantAge("p-resume-only", fourDaysSec)

	// P1-2: argv resumeOf must ONLY provide fallback Since and NEVER pollute ag.Session!
	if got := scan1["p-resume-only"].Session; got != "" {
		t.Fatalf("p-resume-only ag.Session = %q, want empty (argv resumeOf must not pollute Session)", got)
	}

	// P1-1: Scan #2 with gateway now advancing 15.37s (sub-second ms shift) and remote
	// integer-second hostNow advancing 15s while raw log mtimes stay unchanged.
	// Every unchanged pane (especially blocked & idle) MUST keep bitwise identical Since (0ms drift).
	gwNowMs.Store((gwNowSec+15)*1000 + 370)
	currentHostNow.Store(hostNowSec + 15)
	if err := h.srv.observer.ObserveHostOnce(ctx, uid, hostID); err != nil {
		t.Fatalf("ObserveHostOnce #2: %v", err)
	}
	scan2 := readSummary()
	for _, pane := range []string{"p-idle-2h", "p-cand-3d", "p-active-10s", "p-blocked-1h", "p-resume-only"} {
		if scan2[pane].Since != scan1[pane].Since {
			t.Fatalf("pane %s Since drifted across polls with unchanged log: scan1=%d scan2=%d (delta=%dms)",
				pane, scan1[pane].Since, scan2[pane].Since, scan2[pane].Since-scan1[pane].Since)
		}
	}
}
