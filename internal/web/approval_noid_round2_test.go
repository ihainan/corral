package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestNoIDPhaseARound2OpenCodeVersionBindingAndLegacyTmux verifies P1-1 & P2-7:
//   - OpenCode v25 schema without st.bind is treated as unverified (A+ read-only).
//   - OpenCode v25 with mismatched sid, TerminalID, or located PID/Start is treated as conflict (A+ read-only).
//   - tmux legacy empty-pane cache key (sess.ID + "\x00") is adopted ONLY when bind.Pane matches the requested pane.
func TestNoIDPhaseARound2OpenCodeVersionBindingAndLegacyTmux(t *testing.T) {
	makeOCParser := func(sc string) *convo.OpenCode {
		oc := convo.NewOpenCode()
		oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"` + sc + `"}` + "\n"))
		return oc
	}

	t.Run("missing_bind_fails_closed", func(t *testing.T) {
		srv := &Server{}
		sess := &term.Session{ID: "web-oc-nobind", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		st := srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.agent = "opencode"
		st.sid = "ses_v25nobind1"
		st.parser = makeOCParser("v25")
		st.bind = nil
		st.mu.Unlock()
		ro, reason := srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_v25nobind1")
		if !ro || reason != "unverified_version" {
			t.Fatalf("missing bind got (%v, %q), want (true, unverified_version)", ro, reason)
		}
	})

	t.Run("mismatched_sid_fails_closed", func(t *testing.T) {
		srv := &Server{}
		sess := &term.Session{ID: "web-oc-sid", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		st := srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.agent = "opencode"
		st.sid = "ses_v25old1234"
		st.bind = &convoBind{Pane: "w1:p1", PID: 100, Start: 200, Session: "ses_v25old1234", Agent: "opencode"}
		st.parser = makeOCParser("v25")
		st.mu.Unlock()
		ro, reason := srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_v25new5678")
		if !ro || (reason != "evidence_conflict" && reason != "unverified_version") {
			t.Fatalf("mismatched sid got (%v, %q), want readonly conflict/unverified", ro, reason)
		}
	})

	t.Run("mismatched_herdr_terminal_or_located_proc_fails_closed", func(t *testing.T) {
		srv := &Server{herdrSocks: herdrSockets{path: map[string]string{"web-oc-term": "/tmp/h.sock"}}}
		sess := &term.Session{ID: "web-oc-term", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		pane := herdr.Pane{
			ID:           "w1:p1",
			Agent:        "opencode",
			TerminalID:   "term-new-2",
			AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: "ses_v25same123"},
		}
		srv.herdrSocks.setServer(sess.ID, "k-oc-term", 1, func() (*herdr.Snapshot, time.Time) {
			return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
		}, nil)
		st := srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.agent = "opencode"
		st.sid = "ses_v25same123"
		st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-old-1", PID: 100, Start: 200, Session: "ses_v25same123", Agent: "opencode"}
		st.parser = makeOCParser("v25")
		st.mu.Unlock()
		ro, reason := srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_v25same123")
		if !ro || reason != "evidence_conflict" {
			t.Fatalf("mismatched TerminalID got (%v, %q), want (true, evidence_conflict)", ro, reason)
		}

		// Now align TerminalID, but mismatch located process PID.
		st.mu.Lock()
		st.bind.TerminalID = "term-new-2"
		st.mu.Unlock()
		srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 999, 888, "opencode", "ses_v25same123", "", "term-new-2", time.Now())
		ro, reason = srv.readonlyApprovalPolicy(sess, "w1:p1", "opencode", "ses_v25same123")
		if !ro || reason != "evidence_conflict" {
			t.Fatalf("mismatched located PID got (%v, %q), want (true, evidence_conflict)", ro, reason)
		}
	})

	t.Run("tmux_legacy_empty_pane_key_adopted_only_on_matching_pane", func(t *testing.T) {
		srv := &Server{}
		sess := &term.Session{ID: "web-oc-tmux", OwnerID: 1, HostID: 1, Persistence: store.PersistTmux}
		legacy := srv.convos.get(sess.ID + "\x00")
		legacy.mu.Lock()
		legacy.agent = "opencode"
		legacy.sid = "ses_v25tmux123"
		legacy.bind = &convoBind{Pane: "%3", PID: 100, Start: 200, Session: "ses_v25tmux123", Agent: "opencode"}
		legacy.parser = makeOCParser("v25")
		legacy.mu.Unlock()

		// Matching pane %3 adopts legacy v25 state -> not readonly.
		ro, reason := srv.readonlyApprovalPolicy(sess, "%3", "opencode", "ses_v25tmux123")
		if ro || reason != "" {
			t.Fatalf("matching legacy tmux pane %%3 got (%v, %q), want (false, \"\")", ro, reason)
		}
		// Different pane %9 must NOT adopt legacy %3 state -> readonly unverified.
		ro, reason = srv.readonlyApprovalPolicy(sess, "%9", "opencode", "ses_v25tmux123")
		if !ro || reason != "unverified_version" {
			t.Fatalf("mismatched legacy tmux pane %%9 got (%v, %q), want (true, unverified_version)", ro, reason)
		}
	})
}

// TestNoIDPhaseARound2HerdrReplyUnidentifiedNonSubmitKeysProbedAndRefused verifies P1-2:
// when watcher/snapshot has hp.Agent == "", even non-submit keys (esc, down, tab)
// MUST run live foreground probe and refuse 409 approval_terminal_only (0 keys)
// for devin, agy, or unverified/empty foreground agents.
func TestNoIDPhaseARound2HerdrReplyUnidentifiedNonSubmitKeysProbedAndRefused(t *testing.T) {
	devinAsk := strings.Join([]string{
		"● Allow Exec(echo hi)?",
		"  ❭ Allow",
		"    Deny",
		"↑↓ select · ↵ confirm · esc cancel",
	}, "\n")

	for _, tc := range []struct {
		name     string
		probeRes herdrClaudeProbeResult
		probeOK  bool
		keys     []string
	}{
		{
			name:     "esc_on_unlabeled_devin",
			probeRes: herdrClaudeProbeResult{probed: true, scanAt: time.Now(), otherFGAgent: "devin"},
			probeOK:  true,
			keys:     []string{"esc"},
		},
		{
			name:     "down_on_unlabeled_agy",
			probeRes: herdrClaudeProbeResult{probed: true, scanAt: time.Now(), otherFGAgent: "agy"},
			probeOK:  true,
			keys:     []string{"down"},
		},
		{
			name:     "tab_on_unlabeled_empty_probe",
			probeRes: herdrClaudeProbeResult{probed: true, scanAt: time.Now()},
			probeOK:  true,
			keys:     []string{"tab"},
		},
		{
			name:     "esc_when_probe_unavailable",
			probeRes: herdrClaudeProbeResult{},
			probeOK:  false,
			keys:     []string{"esc"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.setScreen(devinAsk)
			hd.setRecent(devinAsk)
			hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked"}}
			hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked"}}
			base, id := herdrReplyEnv(t, h, admin, hd)
			h.srv.herdrSocks.setServer(id, "noid-r2-p1-2-"+tc.name, 1, func() (*herdr.Snapshot, time.Time) {
				return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "", AgentStatus: herdr.StatusBlocked}}}, time.Now()
			}, nil)

			notifyTimingMu.Lock()
			prevProbe := herdrReplyProbeHook
			herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
				return tc.probeRes, tc.probeOK
			}
			notifyTimingMu.Unlock()
			t.Cleanup(func() {
				notifyTimingMu.Lock()
				herdrReplyProbeHook = prevProbe
				notifyTimingMu.Unlock()
			})

			dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
			rep := admin.do("POST", base+"reply", map[string]any{
				"digest": dig,
				"keys":   tc.keys,
			})
			mustStatus(t, rep, 409, tc.name+" must refuse")
			if rep.code() != errCodeApprovalTerminalOnly {
				t.Fatalf("%s code = %q, want %q (body=%s)", tc.name, rep.code(), errCodeApprovalTerminalOnly, rep.Body)
			}
			if got := hd.typed(); len(got) != 0 {
				t.Fatalf("%s sent keys %v, want 0", tc.name, got)
			}
		})
	}
}

// TestNoIDPhaseARound2HerdrScreenReadonlyWhenOpenCodeBridgeActive verifies P2-3:
// when OpenCode has an active Bridge request (so /herdr/.../reply refuses keys),
// /herdr/.../screen MUST return approval_readonly=true so Terminal's ReplyDialog
// does not render clickable 409-bound buttons.
func TestNoIDPhaseARound2HerdrScreenReadonlyWhenOpenCodeBridgeActive(t *testing.T) {
	ocPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ git status\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocAnsi := strings.Replace(ocPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen(ocAnsi)
	hd.setRecent(ocAnsi)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-br-1", "agent_session": map[string]any{"agent": "opencode", "value": "ses_bridgeui12"}}}
	hd.agents = hd.panes
	base, id := herdrReplyEnv(t, h, admin, hd)
	pane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "opencode",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-br-1",
		AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: "ses_bridgeui12"},
	}
	h.srv.herdrSocks.setServer(id, "noid-r2-bridge-screen", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "opencode"
	st.sid = "ses_bridgeui12"
	st.ocService = true
	st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-br-1", PID: 300, Start: 400, Session: "ses_bridgeui12", Agent: "opencode"}
	oc := convo.NewOpenCode()
	oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v20_24"}` + "\n"))
	st.parser = oc
	st.mu.Unlock()

	h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: sess.OwnerID, HostID: sess.HostID}}, proto.PermissionRequestInfo{
		ID:          "oc:perm:bridge-screen-1",
		AgentKind:   proto.PermissionAgentOpenCode,
		Kind:        proto.PermissionKindPermission,
		SessionID:   "ses_bridgeui12",
		ToolName:    "shell",
		ToolInput:   json.RawMessage(`{"request_id":"bridge-screen-1","action":"shell","resources":["git status"]}`),
		CreatedAtMs: time.Now().UnixMilli(),
	})

	scrResp := admin.do("GET", base+"screen", nil)
	mustStatus(t, scrResp, 200, "GET screen with active OpenCode Bridge request")
	scr := scrResp.json()
	if ro, _ := scr["approval_readonly"].(bool); !ro {
		t.Fatalf("GET screen with active Bridge request must set approval_readonly=true, got %v (body=%v)", scr["approval_readonly"], scr)
	}
}

// TestNoIDPhaseARound2SummaryIsolationAndDevinQueryHardening verifies P2-5 & query hardening:
//   - readAgyReadonlySummary never reuses st.log/cwd when sid mismatches.
//   - readDevinReadonlySummary rejects callerSID vs st.sid mismatch.
//   - dvPendingToolCommand returns complete=false when command > 65536 chars.
//   - dvPendingToolCommand returns complete=false when a tool result node lacks tool_call_id.
func TestNoIDPhaseARound2SummaryIsolationAndDevinQueryHardening(t *testing.T) {
	t.Run("devin_sid_three_way_conflict", func(t *testing.T) {
		srv := &Server{}
		sess := &term.Session{ID: "web-dv-conflict", OwnerID: 1, HostID: 1, Persistence: store.PersistHerdr}
		st := srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.agent = "devin"
		st.sid = "brave-otter"
		st.log = "/tmp/sessions.db"
		st.bind = &convoBind{Pane: "w1:p1", Session: "brave-otter", Agent: "devin", cwd: "/old"}
		st.mu.Unlock()
		got := srv.readDevinReadonlySummary(context.Background(), sess, "w1:p1", "", "cuddly-dime", "/new", "")
		if got.Complete {
			t.Fatalf("readDevinReadonlySummary with callerSID!=st.sid returned complete=%+v, want false", got)
		}
	})

	t.Run("devin_query_overlong_command_and_missing_tool_call_id", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no python3")
		}
		runQuery := func(t *testing.T, nodes []dvNode, tip int) readonlyApprovalSummary {
			t.Helper()
			db := filepath.Join(t.TempDir(), "sessions.db")
			dvMake(t, db, nodes, tip, map[string]any{"cwd": "/repo"})
			if err := os.Chmod(db, 0o444); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("sh", "-c", dvPendingToolCommand(db, dvSID)).CombinedOutput()
			if err != nil {
				t.Fatalf("dvPendingToolCommand failed: %v (%s)", err, string(out))
			}
			var got readonlyApprovalSummary
			if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &got); err != nil {
				t.Fatalf("unmarshal %q: %v", string(out), err)
			}
			return got
		}

		// 1. Command > 65536 chars MUST return complete=false (never silently truncate).
		hugeCmd := "echo " + strings.Repeat("x", 70000)
		gotHuge := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "big"),
			asst(2, 1, "", "tool_calls", call("c1", "exec", map[string]any{"command": hugeCmd})),
		}, 2)
		if gotHuge.Complete {
			t.Fatalf("overlong command (>65536) got Complete=true (len=%d), want Complete=false", len(gotHuge.Command))
		}

		// 2. role == "tool" with empty tool_call_id MUST return complete=false.
		gotMissingID := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "run two"),
			asst(2, 1, "", "tool_calls",
				call("c1", "exec", map[string]any{"command": "echo 1"}),
				call("c2", "exec", map[string]any{"command": "echo 2"}),
			),
			result(3, 2, "", "finished one without id", nil),
		}, 3)
		if gotMissingID.Complete {
			t.Fatalf("tool node with empty tool_call_id got Complete=true (%+v), want Complete=false", gotMissingID)
		}

		// 3. Single tool_call with a preceding role == "tool" node lacking tool_call_id MUST also return complete=false.
		gotSingleMissingID := runQuery(t, []dvNode{
			sys0(0, -1),
			user(1, 0, "run one"),
			asst(2, 1, "", "tool_calls", call("c1", "exec", map[string]any{"command": "echo single"})),
			result(3, 2, "", "finished without id", nil),
		}, 3)
		if gotSingleMissingID.Complete {
			t.Fatalf("single tool_call + tool node missing tool_call_id got Complete=true (%+v), want Complete=false", gotSingleMissingID)
		}
	})
}

// TestNoIDPhaseARound3OpenCodeHerdrRestartedPIDRefused verifies Round 3 Item 2:
// when a herdr pane labeled opencode restarts from cached v25 PID 100 to a new
// OpenCode process PID 200 (TerminalID unchanged, st.bind not refreshed yet),
// live probe detects PID 200 != bind.PID 100 and refuses /herdr/.../reply with
// 409 approval_terminal_only and 0 keys.
func TestNoIDPhaseARound3OpenCodeHerdrRestartedPIDRefused(t *testing.T) {
	ocPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ echo restarted\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocAnsi := strings.Replace(ocPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen(ocAnsi)
	hd.setRecent(ocAnsi)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "opencode", "agent_status": "blocked", "terminal_id": "term-oc-restart", "agent_session": map[string]any{"agent": "opencode", "value": "ses_ocrestart1"}}}
	hd.agents = hd.panes
	base, id := herdrReplyEnv(t, h, admin, hd)
	pane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "opencode",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-oc-restart",
		AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: "ses_ocrestart1"},
	}
	h.srv.herdrSocks.setServer(id, "noid-r3-oc-restart", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "opencode"
	st.sid = "ses_ocrestart1"
	st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-oc-restart", PID: 100, Start: 200, Session: "ses_ocrestart1", Agent: "opencode"}
	oc := convo.NewOpenCode()
	oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v25"}` + "\n"))
	st.parser = oc
	st.mu.Unlock()

	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		// Pane restarted to a brand-new OpenCode process (PID 200, Start 300).
		return herdrClaudeProbeResult{
			probed:       true,
			scanAt:       time.Now(),
			otherFGAgent: "opencode",
			otherFGPID:   200,
			otherFGStart: 300,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	scr := admin.do("GET", base+"screen", nil).json()
	dig, _ := scr["digest"].(string)
	rep := admin.do("POST", base+"reply", map[string]any{
		"digest": dig,
		"keys":   []string{"enter"},
		"choice": "Allow once",
	})
	mustStatus(t, rep, 409, "restarted opencode PID must refuse")
	if rep.code() != errCodeApprovalTerminalOnly || len(hd.typed()) != 0 {
		t.Fatalf("restarted opencode reply = (%q, typed=%v), want %s and 0 keys", rep.code(), hd.typed(), errCodeApprovalTerminalOnly)
	}
}

// TestNoIDPhaseARound3OpenCodeV25BridgeHerdrScreenLabeledAndUnlabeled verifies
// Round 3 Item 3: OpenCode v25 with an active Bridge request returns
// approval_readonly=true, approval_readonly_reason="opencode_bridge_in_convo"
// on /herdr/.../screen both when hp.Agent=="opencode" and when hp.Agent=="".
func TestNoIDPhaseARound3OpenCodeV25BridgeHerdrScreenLabeledAndUnlabeled(t *testing.T) {
	ocPlain := "  ┃\n  ┃  △ Permission required\n  ┃\n  ┃  $ git diff\n  ┃\n  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm\n  ┃                                                  ~/proj\n"
	ocAnsi := strings.Replace(ocPlain, "Allow once", "\x1b[7mAllow once\x1b[0m", 1)

	for _, tc := range []struct {
		name    string
		hpAgent string
	}{
		{"labeled_opencode_v25_bridge", "opencode"},
		{"unlabeled_hp_agent_v25_bridge", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			admin := h.admin()
			hd := newFakeHerdr(t)
			hd.setScreen(ocAnsi)
			hd.setRecent(ocAnsi)
			hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": tc.hpAgent, "agent_status": "blocked", "terminal_id": "term-br-v25", "agent_session": map[string]any{"agent": "opencode", "value": "ses_brv25test1"}}}
			hd.agents = hd.panes
			base, id := herdrReplyEnv(t, h, admin, hd)
			pane := herdr.Pane{
				ID:           "w1:p1",
				Agent:        tc.hpAgent,
				AgentStatus:  herdr.StatusBlocked,
				TerminalID:   "term-br-v25",
				AgentSession: &herdr.AgentSessionInfo{Agent: "opencode", Value: "ses_brv25test1"},
			}
			h.srv.herdrSocks.setServer(id, "noid-r3-"+tc.name, 1, func() (*herdr.Snapshot, time.Time) {
				return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
			}, nil)

			me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			sess, err := h.srv.terms.Get(me, id)
			if err != nil {
				t.Fatal(err)
			}
			st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
			st.mu.Lock()
			st.agent = "opencode"
			st.sid = "ses_brv25test1"
			st.ocService = true
			st.bind = &convoBind{Pane: "w1:p1", TerminalID: "term-br-v25", PID: 310, Start: 410, Session: "ses_brv25test1", Agent: "opencode"}
			oc := convo.NewOpenCode()
			oc.Feed([]byte(`{"k":"s","title":"demo","busy":true,"sc":"v25"}` + "\n"))
			st.parser = oc
			st.mu.Unlock()

			h.srv.onCorraldPermissionRequest([]gw.HostUserRef{{UserID: sess.OwnerID, HostID: sess.HostID}}, proto.PermissionRequestInfo{
				ID:          "oc:perm:bridge-v25-" + tc.name,
				AgentKind:   proto.PermissionAgentOpenCode,
				Kind:        proto.PermissionKindPermission,
				SessionID:   "ses_brv25test1",
				ToolName:    "shell",
				ToolInput:   json.RawMessage(`{"request_id":"bridge-v25-1","action":"shell","resources":["git diff"]}`),
				CreatedAtMs: time.Now().UnixMilli(),
			})

			scrResp := admin.do("GET", base+"screen", nil)
			mustStatus(t, scrResp, 200, tc.name+" GET screen")
			scr := scrResp.json()
			if ro, _ := scr["approval_readonly"].(bool); !ro {
				t.Fatalf("%s approval_readonly = %v, want true (body=%v)", tc.name, scr["approval_readonly"], scr)
			}
			if reason, _ := scr["approval_readonly_reason"].(string); reason != "opencode_bridge_in_convo" {
				t.Fatalf("%s approval_readonly_reason = %q, want opencode_bridge_in_convo", tc.name, reason)
			}
		})
	}
}
