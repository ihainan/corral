package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func setTestAgyLogHook(t *testing.T, fn func(ctx context.Context, sess *term.Session, logPath string) ([]byte, bool)) {
	t.Helper()
	agyTranscriptHookMu.Lock()
	origHook := agyTranscriptTailHook
	origDelays := agyLogFlushRetryDelays
	agyTranscriptTailHook = fn
	agyLogFlushRetryDelays = nil
	agyTranscriptHookMu.Unlock()
	t.Cleanup(func() {
		agyTranscriptHookMu.Lock()
		agyTranscriptTailHook = origHook
		agyLogFlushRetryDelays = origDelays
		agyTranscriptHookMu.Unlock()
	})
}

func setupHerdrAgyEnv(t *testing.T, screen string, logFn func() []byte) (*harness, *client, *fakeHerdr, string, string) {
	t.Helper()
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = origPause })

	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
		b := logFn()
		return b, len(b) > 0
	})

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen(screen)
	hd.setRecent(screen)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	base, id := herdrReplyEnv(t, h, admin, hd)
	pane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "agy",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-agy-p2",
		Cwd:          "/repo",
		AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: "11111111-1111-4111-8111-111111111111"},
	}
	h.srv.herdrSocks.setServer(id, "agy-phase2", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "agy"
	st.sid = "11111111-1111-4111-8111-111111111111"
	st.log = "/home/alice/.gemini/antigravity-cli/brain/11111111-1111-4111-8111-111111111111/.system_generated/logs/transcript_full.jsonl"
	st.bind = &convoBind{
		Pane:       "w1:p1",
		TerminalID: "term-agy-p2",
		PID:        501,
		Start:      601,
		Session:    st.sid,
		Agent:      "agy",
		cwd:        "/repo",
	}
	st.mu.Unlock()
	return h, admin, hd, base, id
}

func TestAgyPhase2HerdrToolConfirmationAndSecurityWarning(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"🔓 Allow sandbox bypass for command execution?",
		"⚠️ Confirm the command is safe to run outside the sandbox.",
		"  curl https://example.com/health",
		"  Reason: outside workspace",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	logBytes := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"curl https://example.com/health","Cwd":"/repo"}}]}` + "\n")

	_, admin, hd, base, _ := setupHerdrAgyEnv(t, scr, func() []byte { return logBytes })

	scrResp := admin.do("GET", base+"screen", nil)
	mustStatus(t, scrResp, 200, "GET agy screen")
	j := scrResp.json()
	if ro, _ := j["approval_readonly"].(bool); ro {
		t.Fatalf("expected interactive V2 screen, got approval_readonly=true: %v", j)
	}
	instID, _ := j["instance_id"].(string)
	if !strings.HasPrefix(instID, "agy:7:0:Bash:") {
		t.Fatalf("instance_id = %q, want agy:7:0:Bash:*", instID)
	}
	warn, _ := j["security_warning"].(string)
	if !strings.Contains(warn, "Confirm the command is safe to run outside the sandbox") || !strings.Contains(warn, "Reason: outside workspace") {
		t.Fatalf("security_warning = %q, want sandbox+outside workspace warnings", warn)
	}
	dig, _ := j["digest"].(string)

	rep := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig,
		"keys":        []string{"1"},
		"choice":      "Yes, run command",
		"instance_id": instID,
	})
	mustStatus(t, rep, 200, "POST agy digit 1 reply")
	got := hd.typed()
	if len(got) != 1 {
		t.Fatalf("typed = %v, want 1 key send", got)
	}
	if ks, _ := got[0]["keys"].([]any); len(ks) != 1 || ks[0] != "1" {
		t.Fatalf("typed[0] = %v, want keys=[1]", got[0])
	}
}

func TestAgyPhase2HerdrAmendExpandedAndAmbiguousDegradeReadonly(t *testing.T) {
	singleLog := []byte(`{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"rm -rf /tmp/demo","Cwd":"/repo"}}]}` + "\n")
	ambigLog := []byte(`{"step_index":10,"type":"PLANNER_RESPONSE","tool_calls":[` +
		`{"name":"run_command","args":{"CommandLine":"echo demo -a","Cwd":"/repo"}},` +
		`{"name":"run_command","args":{"CommandLine":"echo demo -b","Cwd":"/repo"}}` +
		`]}` + "\n")

	cases := []struct {
		name         string
		screen       string
		log          []byte
		wantReason   string
		wantComplete bool
		wantCands    int
	}{
		{
			name: "amend_empty_immediate_readonly",
			screen: strings.Join([]string{
				"Run this command?",
				"  rm -rf /tmp/demo",
				"› 1. Yes, run command",
				"  2. No, and tell Antigravity CLI what to do differently",
				"> ",
				"Enter Submit · Esc Cancel",
			}, "\n"),
			log:          singleLog,
			wantReason:   "amend_active",
			wantComplete: true,
		},
		{
			name: "expanded_view_immediate_readonly",
			screen: strings.Join([]string{
				"Expanded Tool Permission Editor",
				"Full Command: (1–10 of 50 lines)",
				"  rm -rf /tmp/demo",
				"Requested Permission (Editable):",
				"> rm -rf /tmp/demo",
				"↑↓ scroll Full Command · esc back",
			}, "\n"),
			log:          singleLog,
			wantReason:   "expanded_view",
			wantComplete: true,
		},
		{
			name: "ambiguous_multi_pending_candidates",
			screen: strings.Join([]string{
				"Run this command?",
				"  echo demo",
				"› 1. Yes, run command",
				"  2. No, cancel",
				"Enter confirm · Esc cancel",
			}, "\n"),
			log:          ambigLog,
			wantReason:   "ambiguous_call_id",
			wantComplete: false,
			wantCands:    2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, admin, _, base, _ := setupHerdrAgyEnv(t, tc.screen, func() []byte { return tc.log })
			r := admin.do("GET", base+"screen", nil)
			mustStatus(t, r, 200, tc.name)
			j := r.json()
			if notReady, _ := j["screen_not_ready"].(bool); notReady {
				t.Fatalf("%s returned screen_not_ready=true instead of immediate approval_readonly: %v", tc.name, j)
			}
			if ro, _ := j["approval_readonly"].(bool); !ro {
				t.Fatalf("%s approval_readonly=%v, want true (body=%v)", tc.name, j["approval_readonly"], j)
			}
			if reason, _ := j["approval_readonly_reason"].(string); reason != tc.wantReason {
				t.Fatalf("%s approval_readonly_reason=%q, want %q", tc.name, reason, tc.wantReason)
			}
			sum, _ := j["approval_summary"].(map[string]any)
			if comp, _ := sum["complete"].(bool); comp != tc.wantComplete {
				t.Fatalf("%s approval_summary.complete=%v, want %v (%v)", tc.name, comp, tc.wantComplete, sum)
			}
			if tc.wantCands > 0 {
				cands, _ := sum["candidates"].([]any)
				if len(cands) != tc.wantCands {
					t.Fatalf("%s candidates=%d, want %d", tc.name, len(cands), tc.wantCands)
				}
			}
		})
	}
}

func TestAgyPhase2HerdrAskQuestionMultiStepAndWriteIn(t *testing.T) {
	askLog := []byte(`{"step_index":55,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[` +
		`{"question":"Pick environment","options":["Staging","Production"]},` +
		`{"question":"Select checks","is_multi_select":true,"options":["Unit","Lint"]}` +
		`]}}]}` + "\n")

	q1Scr := strings.Join([]string{
		"Question 1/2: Pick environment",
		"› 1. Staging",
		"  2. Production",
		"  3. Write-in",
		"Enter Select · ← Back · → Next · Esc Skip",
	}, "\n")
	q1WriteInScr := strings.Join([]string{
		"Question 1/2: Pick environment",
		"  1. Staging",
		"  2. Production",
		"› 3. Write-in",
		"  Your answer:",
		"  > ",
		"Enter Submit · Esc Cancel",
	}, "\n")
	q2Scr := strings.Join([]string{
		"Question 2/2: Select checks",
		"› 1. [ ] Unit",
		"  2. [ ] Lint",
		"  Submit All",
		"Space Toggle · Enter Submit All · ← Back · Esc Skip",
	}, "\n")
	q2CheckedScr := strings.Join([]string{
		"Question 2/2: Select checks",
		"› 1. [x] Unit",
		"  2. [ ] Lint",
		"  Submit All",
		"Space Toggle · Enter Submit All · ← Back · Esc Skip",
	}, "\n")

	_, admin, hd, base, _ := setupHerdrAgyEnv(t, q1Scr, func() []byte { return askLog })

	// 1. Fetch Question 1/2.
	s1 := admin.do("GET", base+"screen", nil).json()
	instID, _ := s1["instance_id"].(string)
	dig1, _ := s1["digest"].(string)
	if !strings.HasPrefix(instID, "agy:55:0:AskUserQuestion:") {
		t.Fatalf("Q1 instance_id = %q", instID)
	}

	// Free-text while Your answer: is NOT open MUST be rejected (409 menu_changed, 0 keys).
	badText := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig1,
		"text":        "custom-env",
		"instance_id": instID,
	})
	mustStatus(t, badText, http.StatusConflict, "free text refused when Write-in closed")
	if badText.code() != "menu_changed" {
		t.Fatalf("free text refused code = %q, want menu_changed", badText.code())
	}

	// Click Write-in option 3 -> succeeds.
	rWriteIn := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig1,
		"keys":        []string{"3"},
		"choice":      "Write-in",
		"instance_id": instID,
	})
	mustStatus(t, rWriteIn, 200, "click Write-in")

	// 2. Screen transitions to Your answer: open.
	hd.setScreen(q1WriteInScr)
	hd.setRecent(q1WriteInScr)
	s1w := admin.do("GET", base+"screen", nil).json()
	dig1w, _ := s1w["digest"].(string)

	// Digit key MUST be refused while Your answer: is open!
	badDigit := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig1w,
		"keys":        []string{"1"},
		"choice":      "Staging",
		"instance_id": instID,
	})
	mustStatus(t, badDigit, http.StatusConflict, "digit refused while Your answer: open")

	// Submit single-line Write-in text -> succeeds when terminal echoes pasted text!
	hd.mu.Lock()
	hd.onInput = func(txt string) {
		updated := strings.Replace(q1WriteInScr, "  > ", "  > "+txt, 1)
		hd.screen = updated
		hd.recent = updated
	}
	hd.mu.Unlock()
	rText := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig1w,
		"text":        "canary-west",
		"instance_id": instID,
	})
	mustStatus(t, rText, 200, "submit Write-in text")
	hd.mu.Lock()
	hd.onInput = nil
	hd.mu.Unlock()

	// 3. Screen transitions to Question 2/2 multi-select -> toggle checkbox 1, then Submit All!
	hd.setScreen(q2Scr)
	hd.setRecent(q2Scr)
	s2 := admin.do("GET", base+"screen", nil).json()
	dig2, _ := s2["digest"].(string)
	rToggle := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig2,
		"keys":        []string{"1"},
		"choice":      "[ ] Unit",
		"instance_id": instID,
	})
	mustStatus(t, rToggle, 200, "toggle Q2 checkbox 1")

	hd.setScreen(q2CheckedScr)
	hd.setRecent(q2CheckedScr)
	s2c := admin.do("GET", base+"screen", nil).json()
	dig2c, _ := s2c["digest"].(string)
	// Simulate Down x2 moving cursor onto Submit All before Enter re-read.
	q2SubmitFocused := strings.Replace(strings.Replace(q2CheckedScr, "› 1. [x] Unit", "  1. [x] Unit", 1), "  Submit All", "› Submit All", 1)
	hd.mu.Lock()
	hd.onKeys = func(keys []any) {
		for _, k := range keys {
			if s, _ := k.(string); s == "down" {
				hd.screen = q2SubmitFocused
				hd.recent = q2SubmitFocused
			}
		}
	}
	hd.mu.Unlock()
	rSubmitAll := admin.do("POST", base+"reply", map[string]any{
		"digest":      dig2c,
		"keys":        []string{"down", "down", "enter"},
		"choice":      "Submit All",
		"instance_id": instID,
	})
	mustStatus(t, rSubmitAll, 200, "submit Q2 Submit All")
}

func TestAgyPhase2ReplyDigitCheckPipeAwk(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk missing")
	}
	runPipe := func(screen, digit string) error {
		cmd := exec.Command("sh", "-c", `_rd_digit="$1"; `+replyDigitCheckPipe, "sh", digit)
		cmd.Stdin = strings.NewReader(screen)
		return cmd.Run()
	}

	// 1. Menu with 10 ActiveItemsModel background task lines + context divider -> PASS (exit 0).
	withActiveItems := strings.Join([]string{
		"Run this command?",
		"  go test ./...",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
		"────────── 35% · 70k/200k ctx ──────────",
		"· 10 background tasks",
		"● [00:10] task-1 working",
		"● [00:09] task-2 working",
		"● [00:08] task-3 running",
		"● [00:07] task-4 running",
		"◐ [00:06] task-5 in progress",
		"◐ [00:05] task-6 in progress",
		"○ [00:04] task-7 queued",
		"○ [00:03] task-8 queued",
		"▸ [00:02] task-9 working",
		"▸ [00:01] task-10 running",
		"  auto · Gemini 4 Neon (High)",
	}, "\n") + "\n"
	if err := runPipe(withActiveItems, "1"); err != nil {
		t.Fatalf("replyDigitCheckPipe rejected valid agy menu with ActiveItems strip: %v", err)
	}

	// 2. Write-in `Your answer:` open below options -> MUST REFUSE (exit 1).
	withWriteIn := strings.Join([]string{
		"Question 1/2: Pick env",
		"› 1. Staging",
		"  2. Write-in",
		"  Your answer:",
		"  > ",
		"Enter Submit · Esc Cancel",
	}, "\n") + "\n"
	if err := runPipe(withWriteIn, "1"); err == nil {
		t.Fatalf("replyDigitCheckPipe unexpectedly accepted digit while Your answer: is open")
	}

	// 3. Empty Amend `> ` input below options -> MUST REFUSE (exit 1).
	withEmptyAmend := strings.Join([]string{
		"Run this command?",
		"  echo hi",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"> ",
		"Enter Submit · Esc Cancel",
	}, "\n") + "\n"
	if err := runPipe(withEmptyAmend, "1"); err == nil {
		t.Fatalf("replyDigitCheckPipe unexpectedly accepted digit while Amend input is open")
	}

	// 4. Queued messages status bar with right-aligned mode indicator -> PASS (exit 0).
	withQueuedStatus := strings.Join([]string{
		"────────────────────────────────────────────",
		"  go test ./...",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
		"Press up to edit queued messages                                     auto · Gemini 4 Neon · high",
		"alt+m to send immediately",
	}, "\n") + "\n"
	if err := runPipe(withQueuedStatus, "1"); err != nil {
		t.Fatalf("replyDigitCheckPipe rejected valid agy menu with queued messages status bar: %v", err)
	}
}

func TestAgyPhase2InspectScreenBlockerTopLevel(t *testing.T) {
	cases := []struct {
		name   string
		screen string
		want   string
	}{
		{
			name:   "workspace_trust",
			screen: "Do you trust the files in this folder?\n  /home/dev/repo\n› 1. Yes, trust folder\n",
			want:   "workspace_trust",
		},
		{
			name:   "subagent_detail",
			screen: "Viewing subagent (research-1)\n  reading files...\nesc to return · ctrl+o\n",
			want:   "subagent_detail",
		},
		{
			name:   "transcript_view",
			screen: "Transcript · (1/3)\n  ● Done\nctrl+o to return\n",
			want:   "transcript_view",
		},
		{
			name:   "subagent_view",
			screen: "Read-only trajectory view — use /bots to return\n  ● Subagent output\n",
			want:   "subagent_view",
		},
		{
			name:   "auth_required",
			screen: "Authentication required\nSign in with Google or run agy login\n",
			want:   "auth_required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inspectScreenBlocker("agy", tc.screen, false)
			if got.Code != tc.want {
				t.Fatalf("inspectScreenBlocker(agy, %s) = %+v, want Code=%q", tc.name, got, tc.want)
			}
		})
	}
}

func TestAgyPhase2GateClassificationAndScriptBudget(t *testing.T) {
	dig := strings.Repeat("b", 64)
	gate := "areplyv2:" + dig
	if !isReplyGate(gate) {
		t.Fatalf("isReplyGate(%q) = false, want true", gate)
	}
	if isDisabledApprovalGate(gate) {
		t.Fatalf("isDisabledApprovalGate(%q) = true, want false", gate)
	}
	if !isDisabledApprovalGate("areply:" + dig) {
		t.Fatalf("legacy areply: must remain disabled")
	}
	if capName := gatedCapName(gate); capName != "pane.answer" {
		t.Fatalf("gatedCapName(%q) = %q, want pane.answer", gate, capName)
	}
	cmd := convoGatedWithTmux(gate, "tmux", "$1", "%1", "", 100, 200, "11111111-1111-4111-8111-111111111111", "keys", []string{"1"}, 0, tmuxTargetID{SessionID: "$1"})
	if len(cmd) >= 118784 {
		t.Fatalf("areplyv2 convoGated script exceeded 116 KiB budget: %d bytes", len(cmd))
	}
}

func TestAgyPhase2ScreenMatchV2DisabledFallsBackToAgyReadonly(t *testing.T) {
	scr := strings.Join([]string{
		"Run this command?",
		"  echo disabled-v2",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n")
	logBytes := []byte(`{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo disabled-v2","Cwd":"/repo"}}]}` + "\n")
	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
		return logBytes, true
	})
	h := newHarness(t, func(c *config.Config) {
		c.ScreenMatchV2 = false
	})
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.setScreen(scr)
	hd.setRecent(scr)
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "blocked"}}
	base, id := herdrReplyEnv(t, h, admin, hd)
	pane := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusBlocked, Cwd: "/repo"}
	h.srv.herdrSocks.setServer(id, "agy-v2off", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{pane}}, time.Now()
	}, nil)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.agent = "agy"
	st.sid = "11111111-1111-4111-8111-111111111111"
	st.log = "/home/alice/.gemini/antigravity-cli/brain/11111111-1111-4111-8111-111111111111/.system_generated/logs/transcript_full.jsonl"
	st.bind = &convoBind{Pane: "w1:p1", Agent: "agy", Session: st.sid, cwd: "/repo"}
	st.mu.Unlock()

	r := admin.do("GET", base+"screen", nil)
	mustStatus(t, r, 200, "GET screen v2 off")
	j := r.json()
	if ro, _ := j["approval_readonly"].(bool); !ro || j["approval_readonly_reason"] != "agy" {
		t.Fatalf("v2 off screen = %v, want approval_readonly=true reason=agy", j)
	}
	sum, _ := j["approval_summary"].(map[string]any)
	if comp, _ := sum["complete"].(bool); !comp || sum["command"] != "echo disabled-v2" {
		t.Fatalf("v2 off summary = %v, want complete echo disabled-v2", sum)
	}
}

func TestAgyPhase2TierBNewCommandTriggersRelocNow(t *testing.T) {
	rule := strings.Repeat("─", 80)
	agyIdle := strings.Join([]string{
		"\x1b[90m" + rule + "\x1b[0m",
		"\x1b[94m>\x1b[39m \x1b[90mType your message or /help\x1b[39m",
		"\x1b[90m" + rule + "\x1b[0m",
		"? for shortcuts                                      auto · Gemini 4 Neon · high",
	}, "\n") + "\n"
	sid := "22222222-2222-4222-8222-222222222222"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"

	var sentNew atomic.Bool
	env := newFakeGatedEnv(t, nil)
	env.srv.setCorraldManager(nil)
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "corral-send-"):
				b, _ := io.ReadAll(ch)
				if strings.TrimSpace(string(b)) == "/new" {
					sentNew.Store(true)
				}
			case strings.Contains(cmd, "capture-pane -p -e"):
				_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + agyIdle))
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sess := env.sess
	sess.SetPersistence(store.PersistTmux)
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "/tmp/tmux")
	env.srv.cfg = &config.Config{ScreenMatchV2: true}
	env.srv.screenMatchV2Enabled = true
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{}}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	st := env.srv.convos.get(convoStateKey(sess, "%0"))
	st.mu.Lock()
	st.agent = "agy"
	st.sid = sid
	st.log = logPath
	st.bind = &convoBind{Pane: "%0", PID: 100, Start: 200, Session: sid, Agent: "agy", cwd: "/repo"}
	st.mu.Unlock()
	if st.relocAfter.Load() != 0 {
		t.Fatalf("expected relocAfter=0 before /new")
	}

	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
		t.Fatal(err)
	}
	u := &store.User{ID: env.userID, Username: "alice", Role: "admin"}
	body, _ := json.Marshal(map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": sid,
		"text":    "/new",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/command", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", sess.ID)
	req = req.WithContext(context.WithValue(context.WithValue(req.Context(), userKey, u), loginKey, loginHash))
	rec := httptest.NewRecorder()
	env.srv.convoPress(rec, req, "command")

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /conversation/command /new = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if !sentNew.Load() {
		t.Fatalf("/new was not written to stdin of convoGated")
	}
	if st.relocAfter.Load() == 0 {
		t.Fatalf("expected convoRelocNow to set relocAfter != 0 after /new")
	}
}

func TestAgyPhase2TmuxConvoScreenAndAreplyV2(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = origPause })

	scr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  go test ./internal/convo/...",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n") + "\n"
	sid := "33333333-3333-4333-8333-333333333333"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	logBytes := []byte(`{"step_index":88,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/...","Cwd":"/repo"}}]}` + "\n")
	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
		return logBytes, true
	})

	locateOut := "tmux=%0 99 /dev/pts/1\x00panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nTMUX=/tmp/tmux,99,0\nTMUX_PANE=%0\ntty=/dev/pts/1\x00"
	framedScreen := strings.Join([]string{
		"190",
	}, "")
	_ = framedScreen

	var sawAreplyV2 atomic.Bool
	env := newFakeGatedEnv(t, nil)
	env.srv.setCorraldManager(nil)
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "CORRAL_LOGSNAP"):
				_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t2\t128\t1\n"))
			case strings.Contains(cmd, "corral-send-"):
				_, _ = io.Copy(io.Discard, ch)
				if strings.Contains(cmd, "areplyv2:") {
					sawAreplyV2.Store(true)
				}
			case strings.Contains(cmd, "capture-pane -p -J"):
				_, _ = ch.Write([]byte(strconv.Itoa(len(scr)) + "\n" + scr + scr))
			case strings.Contains(cmd, "capture-pane -p"):
				_, _ = ch.Write([]byte(scr))
			default:
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sess := env.sess
	sess.SetPersistence(store.PersistTmux)
	sess.TmuxSession = "s1"
	sess.SetTmuxIdentity("$0", "99", "/tmp/tmux")
	env.srv.cfg = &config.Config{ScreenMatchV2: true}
	env.srv.screenMatchV2Enabled = true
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
	u := &store.User{ID: env.userID, Username: "alice", Role: "admin"}

	doPost := func(what string, payload map[string]any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/"+what, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		req = req.WithContext(context.WithValue(context.WithValue(req.Context(), userKey, u), loginKey, loginHash))
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, what)
		return rec
	}

	scrRec := doPost("screen", map[string]any{
		"pane":    "%0",
		"pid":     100,
		"start":   200,
		"session": sid,
	})
	if scrRec.Code != http.StatusOK {
		t.Fatalf("tmux /conversation/screen = %d body=%s", scrRec.Code, scrRec.Body.String())
	}
	var scrJSON map[string]any
	if err := json.Unmarshal(scrRec.Body.Bytes(), &scrJSON); err != nil {
		t.Fatal(err)
	}
	instID, _ := scrJSON["instance_id"].(string)
	dig, _ := scrJSON["digest"].(string)
	if !strings.HasPrefix(instID, "agy:88:0:Bash:") {
		t.Fatalf("tmux screen instance_id = %q, want agy:88:0:Bash:* (body=%v)", instID, scrJSON)
	}

	repRec := doPost("reply", map[string]any{
		"pane":        "%0",
		"pid":         100,
		"start":       200,
		"session":     sid,
		"digest":      dig,
		"keys":        []string{"1"},
		"choice":      "Yes, run command",
		"instance_id": instID,
	})
	if repRec.Code != http.StatusOK {
		t.Fatalf("tmux /conversation/reply = %d body=%s, want 200", repRec.Code, repRec.Body.String())
	}
	if !sawAreplyV2.Load() {
		t.Fatalf("expected tmux /conversation/reply to invoke convoGated with areplyv2: gate")
	}
}

func TestAgyPhase2HerdrProcessIdentityMismatchRefuses(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  ./deploy.sh",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n")
	logA := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"./deploy.sh","Cwd":"/repo"}}]}` + "\n")

	h, admin, hd, base, id := setupHerdrAgyEnv(t, scr, func() []byte { return logA })
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	st.bind.PID = 1001
	st.bind.Start = 5000
	st.mu.Unlock()

	// Step 1: While process A (1001/5000) is foreground, GET /screen binds cleanly.
	var curPID, curStart atomic.Int64
	curPID.Store(1001)
	curStart.Store(5000)
	notifyTimingMu.Lock()
	origProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
		return herdrClaudeProbeResult{
			otherFGAgent: "agy",
			otherFGPID:   curPID.Load(),
			otherFGStart: curStart.Load(),
			scanAt:       time.Now(),
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = origProbe
		notifyTimingMu.Unlock()
	})

	s1 := admin.do("GET", base+"screen", nil)
	mustStatus(t, s1, 200, "GET screen with matching proc A")
	j1 := s1.json()
	instA, _ := j1["instance_id"].(string)
	digA, _ := j1["digest"].(string)
	if !strings.HasPrefix(instA, "agy:7:0:Bash:") {
		t.Fatalf("expected bound instance_id for proc A, got %v", j1)
	}

	// Step 2: Process B (2002/6000) replaces A in the same pane while stale bind still points to A.
	curPID.Store(2002)
	curStart.Store(6000)

	s2 := admin.do("GET", base+"screen", nil)
	mustStatus(t, s2, 200, "GET screen after proc swap")
	j2 := s2.json()
	if ro, _ := j2["approval_readonly"].(bool); !ro {
		t.Fatalf("expected approval_readonly=true after proc swap, got %v", j2)
	}
	if _, leaked := j2["instance_id"]; leaked {
		t.Fatalf("leaked stale instance_id after proc swap: %v", j2)
	}
	if sum, _ := j2["approval_summary"].(map[string]any); sum != nil {
		if cmd, _ := sum["command"].(string); cmd != "" {
			t.Fatalf("leaked stale logA command in approval_summary: %v", sum)
		}
	}

	// Step 3: POST /reply using A's instance_id must return 409 instance_changed with 0 keys sent.
	rep := admin.do("POST", base+"reply", map[string]any{
		"digest":      digA,
		"keys":        []string{"1"},
		"choice":      "Yes, run command",
		"instance_id": instA,
	})
	mustStatus(t, rep, http.StatusConflict, "POST reply after proc swap")
	if rep.code() != "instance_changed" {
		t.Fatalf("POST reply after proc swap code = %q, want instance_changed (body=%s)", rep.code(), rep.Body)
	}
	if got := hd.typed(); len(got) != 0 {
		t.Fatalf("expected 0 keys sent on proc mismatch, got %v", got)
	}
}

func TestAgyPhase2CrossSessionReplayRefused(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  ./deploy.sh",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n")
	sameLog := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"./deploy.sh","Cwd":"/repo"}}]}` + "\n")

	h, admin, hd, base, id := setupHerdrAgyEnv(t, scr, func() []byte { return sameLog })
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))

	// Session A.
	sidA := "aaaaaaaa-1111-4111-8111-111111111111"
	st.mu.Lock()
	st.sid = sidA
	st.log = "/home/alice/.gemini/antigravity-cli/brain/" + sidA + "/.system_generated/logs/transcript_full.jsonl"
	st.bind.Session = sidA
	st.mu.Unlock()
	paneA := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "agy",
		AgentStatus:  herdr.StatusBlocked,
		TerminalID:   "term-agy-p2",
		Cwd:          "/repo",
		AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: sidA},
	}
	h.srv.herdrSocks.setServer(id, "agy-p2-a", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{paneA}}, time.Now()
	}, nil)

	sA := admin.do("GET", base+"screen", nil).json()
	instA, _ := sA["instance_id"].(string)
	digA, _ := sA["digest"].(string)
	if !strings.HasPrefix(instA, "agy:7:0:Bash:") {
		t.Fatalf("session A instance_id = %q", instA)
	}

	// Rebind same pane to Session B with identical stepIdx/callIdx/cmd.
	sidB := "bbbbbbbb-2222-4222-8222-222222222222"
	st.mu.Lock()
	st.sid = sidB
	st.log = "/home/alice/.gemini/antigravity-cli/brain/" + sidB + "/.system_generated/logs/transcript_full.jsonl"
	st.bind.Session = sidB
	st.mu.Unlock()
	paneB := paneA
	paneB.AgentSession = &herdr.AgentSessionInfo{Agent: "agy", Value: sidB}
	h.srv.herdrSocks.setServer(id, "agy-p2-b", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{paneB}}, time.Now()
	}, nil)

	sB := admin.do("GET", base+"screen", nil).json()
	instB, _ := sB["instance_id"].(string)
	if instB == "" || instB == instA {
		t.Fatalf("session B instance_id = %q must differ from session A %q", instB, instA)
	}

	// Replaying session A's instance_id against session B must fail 409 instance_changed with 0 keys.
	rep := admin.do("POST", base+"reply", map[string]any{
		"digest":      digA,
		"keys":        []string{"1"},
		"choice":      "Yes, run command",
		"instance_id": instA,
	})
	mustStatus(t, rep, http.StatusConflict, "replay session A instance_id on session B")
	if rep.code() != "instance_changed" {
		t.Fatalf("replay code = %q, want instance_changed (body=%s)", rep.code(), rep.Body)
	}
	if got := hd.typed(); len(got) != 0 {
		t.Fatalf("expected 0 keys sent on cross-session replay, got %v", got)
	}
}

func TestAgyPhase2HerdrTailShPipelinePrecedenceAndBudget(t *testing.T) {
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk missing")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum missing")
	}
	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  echo recent-ok",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n") + "\n"
	_, dig, _ := screenOf([]byte(scr))

	// Check script size budget < 118,784 B across all gates.
	for _, gate := range []string{"", "free", "reply:" + dig, "areplyv2:" + dig} {
		cmd := convoGatedWithTmuxAndInstance(gate, "herdr", "", "w1:p1", "/tmp/fake.sock", 0, 0, "", "keys", []string{"1"}, 0, tmuxTargetID{}, claudeHostInstance{})
		if len(cmd) >= 118784 {
			t.Fatalf("convoGatedWithTmuxAndInstance(%q) exceeded 116 KiB: %d bytes", gate, len(cmd))
		}
	}

	// Real sh -c execution: fake `herdr` returns non-empty approval screen on
	// `--source recent` and empty on `--source visible`, verifying herdrTailSh
	// pipes BOTH branches into `steady_pipe | sha256sum`.
	tmpDir := t.TempDir()
	binDir := filepath.Join(tmpDir, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scrFile := filepath.Join(tmpDir, "screen.txt")
	if err := os.WriteFile(scrFile, []byte(scr), 0o600); err != nil {
		t.Fatal(err)
	}
	sentFile := filepath.Join(tmpDir, "sent.txt")
	fakeHerdrBin := filepath.Join(binDir, "herdr")
	herdrScript := `#!/bin/sh
if [ "$1" = "pane" ] && [ "$2" = "read" ]; then
  case "$*" in
    *"--source recent"*) cat ` + scrFile + `; exit 0 ;;
    *) exit 0 ;;
  esac
fi
if [ "$1" = "pane" ] && [ "$2" = "send-keys" ]; then
  printf '%s\n' "$*" >> ` + sentFile + `
  exit 0
fi
exit 0
`
	if err := os.WriteFile(fakeHerdrBin, []byte(herdrScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// Spawn a minimal foreground PTY child carrying HERDR_PANE_ID +
	// HERDR_SOCKET_PATH so convoGated's real host liveness check passes while
	// exercising areplyv2: + herdrTailSh pipeline precedence.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 missing")
	}
	fakeSock := filepath.Join(tmpDir, "fake.sock")
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("python3", "-c", `
import ctypes, fcntl, os, pty, signal, sys, termios, time
m, s = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    fcntl.ioctl(s, termios.TIOCSCTTY, 0)
    os.dup2(s, 0); os.dup2(s, 1); os.dup2(s, 2)
    os.close(m); os.close(s)
    ctypes.CDLL("libc.so.6").prctl(15, b"agy\x00", 0, 0, 0)
    os.write(3, f"{os.getpid()}\n".encode())
    os.close(3)
    while True:
        time.sleep(10)
os.close(s)
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    time.sleep(10)
`)
	child.ExtraFiles = []*os.File{pw}
	child.Env = append(os.Environ(), "HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+fakeSock)
	if err := child.Start(); err != nil {
		pw.Close()
		pr.Close()
		t.Fatal(err)
	}
	pw.Close()
	t.Cleanup(func() {
		_ = child.Process.Signal(os.Interrupt)
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	})
	pidBuf := make([]byte, 32)
	n, err := pr.Read(pidBuf)
	pr.Close()
	if err != nil || n == 0 {
		t.Fatalf("failed reading child pid: %v", err)
	}
	childPID, err := strconv.ParseInt(strings.TrimSpace(string(pidBuf[:n])), 10, 64)
	if err != nil {
		t.Fatalf("parse child pid: %v", err)
	}
	statBytes, err := os.ReadFile("/proc/" + strconv.FormatInt(childPID, 10) + "/stat")
	if err != nil {
		t.Skipf("cannot read /proc/%d/stat: %v", childPID, err)
	}
	statStr := string(statBytes)
	rparen := strings.LastIndexByte(statStr, ')')
	if rparen < 0 {
		t.Skip("unexpected /proc/stat format")
	}
	fields := strings.Fields(statStr[rparen+1:])
	if len(fields) < 20 {
		t.Skip("short /proc/stat fields")
	}
	childStart, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		t.Skipf("cannot parse start time: %v", err)
	}

	cmdStr := convoGatedWithTmuxAndInstance("areplyv2:"+dig, "herdr", "", "w1:p1", fakeSock, childPID, childStart, "", "keys", []string{"1"}, 0, tmuxTargetID{}, claudeHostInstance{})
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Env = append(os.Environ(), "HOME="+tmpDir, "PATH="+binDir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("areplyv2 herdr gated script failed (likely herdrTailSh pipe precedence): err=%v out=%q", err, string(out))
	}
	sent, err := os.ReadFile(sentFile)
	if err != nil || !strings.Contains(string(sent), "send-keys") {
		t.Fatalf("expected fake herdr to receive send-keys, got err=%v content=%q", err, string(sent))
	}
}

func TestAgyPhase2WriteInDraftAntiConcatAndPostPasteVerify(t *testing.T) {
	askLog := []byte(`{"step_index":60,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick environment","options":["Staging","Production"]}]}}]}` + "\n")

	draftScr := strings.Join([]string{
		"── Question ──",
		"Pick environment",
		"  1. Staging",
		"  2. Production",
		"› 3. Write-in",
		"  Your answer:",
		"  canary-eu",
		"Enter Submit · Esc Cancel",
	}, "\n")
	blankScr := strings.Replace(draftScr, "  canary-eu", "  > ", 1)

	// 1. Existing terminal draft `canary-eu` -> MUST return 409 state_changed with 0 paste/keys.
	_, admin1, hd1, base1, _ := setupHerdrAgyEnv(t, draftScr, func() []byte { return askLog })
	s1 := admin1.do("GET", base1+"screen", nil).json()
	rep1 := admin1.do("POST", base1+"reply", map[string]any{
		"digest":      s1["digest"],
		"text":        "prod",
		"instance_id": s1["instance_id"],
	})
	mustStatus(t, rep1, http.StatusConflict, "existing draft must be refused")
	if rep1.code() != "state_changed" {
		t.Fatalf("existing draft refusal code = %q, want state_changed (body=%s)", rep1.code(), rep1.Body)
	}
	if got := hd1.typed(); len(got) != 0 {
		t.Fatalf("expected 0 paste/keys when terminal draft exists, got %v", got)
	}

	// 2. Blank `Your answer:` -> pastes "prod", verifies post-paste draft == "prod", then presses Enter.
	_, admin2, hd2, base2, _ := setupHerdrAgyEnv(t, blankScr, func() []byte { return askLog })
	hd2.mu.Lock()
	hd2.onInput = func(txt string) {
		updated := strings.Replace(blankScr, "  > ", "  "+txt, 1)
		hd2.screen = updated
		hd2.recent = updated
	}
	hd2.mu.Unlock()
	s2 := admin2.do("GET", base2+"screen", nil).json()
	rep2 := admin2.do("POST", base2+"reply", map[string]any{
		"digest":      s2["digest"],
		"text":        "prod",
		"instance_id": s2["instance_id"],
	})
	mustStatus(t, rep2, 200, "blank Write-in submit succeeds")
	got2 := hd2.typed()
	if len(got2) != 2 || got2[0]["method"] != "pane.send_input" || got2[1]["method"] != "pane.send_keys" {
		t.Fatalf("expected send_input + enter, got %v", got2)
	}

	// 3. Post-paste pollution (e.g. concurrent terminal input turns `prod` into `canary-euprod`) ->
	//    MUST return 409 partial_sent and NOT press Enter!
	_, admin3, hd3, base3, _ := setupHerdrAgyEnv(t, blankScr, func() []byte { return askLog })
	hd3.mu.Lock()
	hd3.onInput = func(txt string) {
		updated := strings.Replace(blankScr, "  > ", "  canary-eu"+txt, 1)
		hd3.screen = updated
		hd3.recent = updated
	}
	hd3.mu.Unlock()
	s3 := admin3.do("GET", base3+"screen", nil).json()
	rep3 := admin3.do("POST", base3+"reply", map[string]any{
		"digest":      s3["digest"],
		"text":        "prod",
		"instance_id": s3["instance_id"],
	})
	mustStatus(t, rep3, http.StatusConflict, "polluted post-paste draft must refuse before Enter")
	if rep3.code() != "partial_sent" {
		t.Fatalf("polluted post-paste code = %q, want partial_sent (body=%s)", rep3.code(), rep3.Body)
	}
	got3 := hd3.typed()
	if len(got3) != 1 || got3[0]["method"] != "pane.send_input" {
		t.Fatalf("expected ONLY send_input (NO Enter) on polluted post-paste draft, got %v", got3)
	}
}

func TestAgyPhase2Round3ProcSwapAmendExpandedNoLeak(t *testing.T) {
	logA := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"./secret-proc-a.sh","Cwd":"/repo"}}]}` + "\n")
	amendScr := strings.Join([]string{
		"Run this command?",
		"  ./secret-proc-a.sh",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"> ",
		"Enter Submit · Esc Cancel",
	}, "\n")
	expandedScr := strings.Join([]string{
		"Expanded Tool Permission Editor",
		"Full Command: (1–10 of 50 lines)",
		"  ./secret-proc-a.sh",
		"Requested Permission (Editable):",
		"> ./secret-proc-a.sh",
		"↑↓ scroll Full Command · esc back",
	}, "\n")

	for _, tc := range []struct {
		name       string
		screen     string
		wantReason string
	}{
		{name: "amend_proc_swap", screen: amendScr, wantReason: "amend_active"},
		{name: "expanded_proc_swap", screen: expandedScr, wantReason: "expanded_view"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, admin, _, base, id := setupHerdrAgyEnv(t, tc.screen, func() []byte { return logA })
			me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
			sess, err := h.srv.terms.Get(me, id)
			if err != nil {
				t.Fatal(err)
			}
			st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
			st.mu.Lock()
			st.bind.PID = 1001
			st.bind.Start = 5000
			st.mu.Unlock()

			// Process B (2002/6000) replaced Process A (1001/5000).
			notifyTimingMu.Lock()
			origProbe := herdrReplyProbeHook
			herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
				return herdrClaudeProbeResult{
					otherFGAgent: "agy",
					otherFGPID:   2002,
					otherFGStart: 6000,
					scanAt:       time.Now(),
				}, true
			}
			notifyTimingMu.Unlock()
			t.Cleanup(func() {
				notifyTimingMu.Lock()
				herdrReplyProbeHook = origProbe
				notifyTimingMu.Unlock()
			})

			r := admin.do("GET", base+"screen", nil)
			mustStatus(t, r, 200, tc.name)
			j := r.json()
			if ro, _ := j["approval_readonly"].(bool); !ro {
				t.Fatalf("%s: expected approval_readonly=true, got %v", tc.name, j)
			}
			if reason, _ := j["approval_readonly_reason"].(string); reason != tc.wantReason {
				t.Fatalf("%s: approval_readonly_reason = %q, want %q", tc.name, reason, tc.wantReason)
			}
			sum, _ := j["approval_summary"].(map[string]any)
			if comp, _ := sum["complete"].(bool); comp {
				t.Fatalf("%s: leaked complete summary across proc swap: %v", tc.name, sum)
			}
			if cmd, _ := sum["command"].(string); cmd != "" {
				t.Fatalf("%s: leaked proc A command %q across proc swap", tc.name, cmd)
			}
		})
	}
}

func TestAgyPhase2Round3WriteInPipeAndPreEnterRaceCheck(t *testing.T) {
	askLog := []byte(`{"step_index":61,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick region","is_multi_select":true,"options":["US","EU"]}]}}]}` + "\n")
	blankScr := strings.Join([]string{
		"── Question ──",
		"Pick region",
		"  1. [x] US",
		"  2. [ ] EU",
		"› 3. Write-in",
		"  Your answer:",
		"  > ",
		"Enter Submit · Esc Cancel",
	}, "\n")

	// P1-D: Write-in containing '|' ("east|west") passes stripAgyDraftFromStepKey and submits Enter.
	t.Run("writein_with_pipe_character_succeeds", func(t *testing.T) {
		_, admin, hd, base, _ := setupHerdrAgyEnv(t, blankScr, func() []byte { return askLog })
		hd.mu.Lock()
		hd.onInput = func(txt string) {
			updated := strings.Replace(blankScr, "  > ", "  > "+txt, 1)
			hd.screen = updated
			hd.recent = updated
		}
		hd.mu.Unlock()
		s := admin.do("GET", base+"screen", nil).json()
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      s["digest"],
			"text":        "east|west",
			"instance_id": s["instance_id"],
		})
		mustStatus(t, rep, 200, "Write-in with pipe character")
		got := hd.typed()
		if len(got) != 2 || got[0]["method"] != "pane.send_input" || got[1]["method"] != "pane.send_keys" {
			t.Fatalf("expected send_input + enter for east|west, got %v", got)
		}
	})

	// P1-F: Concurrent append '-eu' during readAndVerifyFinalV2 probe is caught by immediate pre-Enter screen check.
	t.Run("pre_enter_screen_recheck_blocks_mid_probe_pollution", func(t *testing.T) {
		h, admin, hd, base, id := setupHerdrAgyEnv(t, blankScr, func() []byte { return askLog })
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, id)
		if err != nil {
			t.Fatal(err)
		}
		st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		st.bind.PID = 501
		st.bind.Start = 601
		st.mu.Unlock()

		var pasted atomic.Bool
		var pollutedOnce atomic.Bool
		notifyTimingMu.Lock()
		origProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			// Mutate terminal screen during the post-paste readAndVerifyFinalV2 probe
			// (after paneScreenFullFor already captured clean "prod").
			if pasted.Load() && pollutedOnce.CompareAndSwap(false, true) {
				polluted := strings.Replace(blankScr, "  > ", "  > prod-eu", 1)
				hd.setScreen(polluted)
				hd.setRecent(polluted)
			}
			return herdrClaudeProbeResult{
				otherFGAgent: "agy",
				otherFGPID:   501,
				otherFGStart: 601,
				scanAt:       time.Now(),
			}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = origProbe
			notifyTimingMu.Unlock()
		})

		hd.mu.Lock()
		hd.onInput = func(txt string) {
			updated := strings.Replace(blankScr, "  > ", "  > "+txt, 1)
			hd.screen = updated
			hd.recent = updated
			pasted.Store(true)
		}
		hd.mu.Unlock()

		s := admin.do("GET", base+"screen", nil).json()
		rep := admin.do("POST", base+"reply", map[string]any{
			"digest":      s["digest"],
			"text":        "prod",
			"instance_id": s["instance_id"],
		})
		mustStatus(t, rep, http.StatusConflict, "mid-probe draft pollution must refuse before Enter")
		if rep.code() != "partial_sent" {
			t.Fatalf("code = %q, want partial_sent (body=%s)", rep.code(), rep.Body)
		}
		got := hd.typed()
		if len(got) != 1 || got[0]["method"] != "pane.send_input" {
			t.Fatalf("expected 0 Enter sends (only send_input), got %v", got)
		}
	})
}

func TestAgyPhase2Round3HerdrConvoReplyTextUsesRecentScreen(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	t.Cleanup(func() { convo.MenuEnterRepaintPause = origPause })

	sid := "44444444-4444-4444-8444-444444444444"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	askLog := []byte(`{"step_index":70,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick environment","options":["Staging","Production"]}]}}]}` + "\n")
	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
		return askLog, true
	})

	blankRecent := strings.Join([]string{
		"── Question ──",
		"Pick environment",
		"  1. Staging",
		"  2. Production",
		"› 3. Write-in",
		"  Your answer:",
		"  > ",
		"Enter Submit · Esc Cancel",
	}, "\n") + "\n"
	staleVisible := "Scrolled up old build output...\nline 2\nline 3\n"

	var pastedText atomic.Value
	pastedText.Store("")
	var sawRecentVerify atomic.Bool
	var sawVisibleVerify atomic.Bool
	var sawEnterCmd atomic.Bool

	env := newFakeGatedEnv(t, nil)
	env.srv.setCorraldManager(nil)
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			switch {
			case strings.Contains(cmd, "CORRAL_LOGSNAP"):
				_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t2\t128\t1\n"))
			case strings.Contains(cmd, "corral-send-"):
				b, _ := io.ReadAll(ch)
				if s := strings.TrimSpace(string(b)); s != "" {
					pastedText.Store(s)
				} else if strings.Contains(cmd, "Enter") {
					sawEnterCmd.Store(true)
				}
			case strings.Contains(cmd, "--source recent"):
				sawRecentVerify.Store(true)
				cur := blankRecent
				if p := pastedText.Load().(string); p != "" {
					cur = strings.Replace(blankRecent, "  > ", "  > "+p, 1)
				}
				_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + cur))
			case strings.Contains(cmd, "--source visible"):
				sawVisibleVerify.Store(true)
				_, _ = ch.Write([]byte(staleVisible))
			default:
				locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
				_, _ = ch.Write([]byte(locateOut))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	sess := env.sess
	sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{ScreenMatchV2: true}
	env.srv.screenMatchV2Enabled = true
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}
	env.srv.auth = auth.NewService(env.srv.store, time.Hour, 24*time.Hour)

	_, loginHash, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srv.store.CreateLoginSession(context.Background(), loginHash, env.userID, "", ""); err != nil {
		t.Fatal(err)
	}
	u := &store.User{ID: env.userID, Username: "alice", Role: "admin"}

	doPost := func(what string, payload map[string]any) *httptest.ResponseRecorder {
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.ID+"/conversation/"+what, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", sess.ID)
		req = req.WithContext(context.WithValue(context.WithValue(req.Context(), userKey, u), loginKey, loginHash))
		rec := httptest.NewRecorder()
		env.srv.convoPress(rec, req, what)
		return rec
	}

	scrRec := doPost("screen", map[string]any{
		"pane":    "w1:p1",
		"pid":     100,
		"start":   200,
		"session": sid,
	})
	if scrRec.Code != http.StatusOK {
		t.Fatalf("herdr /conversation/screen = %d body=%s", scrRec.Code, scrRec.Body.String())
	}
	var scrJSON map[string]any
	if err := json.Unmarshal(scrRec.Body.Bytes(), &scrJSON); err != nil {
		t.Fatal(err)
	}

	sawRecentVerify.Store(false)
	sawVisibleVerify.Store(false)

	repRec := doPost("reply", map[string]any{
		"pane":        "w1:p1",
		"pid":         100,
		"start":       200,
		"session":     sid,
		"digest":      scrJSON["digest"],
		"text":        "canary-eu",
		"instance_id": scrJSON["instance_id"],
	})
	if repRec.Code != http.StatusOK {
		t.Fatalf("herdr /conversation/reply text = %d body=%s, want 200", repRec.Code, repRec.Body.String())
	}
	if !sawRecentVerify.Load() {
		t.Fatalf("expected post-paste readTextScreen to query --source recent")
	}
	if sawVisibleVerify.Load() {
		t.Fatalf("unexpected --source visible query during agy herdr text reply")
	}
	if !sawEnterCmd.Load() {
		t.Fatalf("expected final Enter command after recent post-paste verification")
	}
}

func TestAgyPhase2Round3LogCommandKindByTool(t *testing.T) {
	cases := []struct {
		name         string
		screen       string
		log          []byte
		wantHasCmd   bool
		wantKind     string
		wantToolName string
	}{
		{
			name: "ask_question_omits_log_command",
			screen: strings.Join([]string{
				"Question 1/2: Pick environment",
				"› 1. Staging",
				"  2. Production",
				"Enter Select · ← Back · → Next · Esc Skip",
			}, "\n"),
			log:          []byte(`{"step_index":81,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"Pick environment","options":["Staging","Production"]},{"question":"Pick region","options":["US","EU"]}]}}]}` + "\n"),
			wantHasCmd:   false,
			wantKind:     "",
			wantToolName: "AskUserQuestion",
		},
		{
			name: "bash_sets_command_kind",
			screen: strings.Join([]string{
				"────────────────────────────────────────────",
				"  go test ./internal/convo/...",
				"Run this command?",
				"› 1. Yes, run command",
				"  2. No, cancel",
				"Enter confirm · Esc cancel",
			}, "\n"),
			log:          []byte(`{"step_index":82,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/...","Cwd":"/repo"}}]}` + "\n"),
			wantHasCmd:   true,
			wantKind:     "command",
			wantToolName: "Bash",
		},
		{
			name: "edit_file_sets_file_kind",
			screen: strings.Join([]string{
				"────────────────────────────────────────────",
				"  Edit: /repo/main.go  +2 -1",
				"Accept this file edit?",
				"› 1. Yes, accept edit",
				"  2. No, reject edit",
				"Esc disabled during file edits — press 1 to accept or 2 to reject.",
			}, "\n"),
			log:          []byte(`{"step_index":83,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"TargetFile":"/repo/main.go"}}]}` + "\n"),
			wantHasCmd:   true,
			wantKind:     "file",
			wantToolName: "Edit",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, admin, _, base, _ := setupHerdrAgyEnv(t, tc.screen, func() []byte { return tc.log })
			r := admin.do("GET", base+"screen", nil)
			mustStatus(t, r, 200, tc.name)
			j := r.json()
			if tn, _ := j["log_tool_name"].(string); tn != tc.wantToolName {
				t.Fatalf("%s: log_tool_name = %q, want %q (body=%v)", tc.name, tn, tc.wantToolName, j)
			}
			_, hasCmd := j["log_command"]
			if hasCmd != tc.wantHasCmd {
				t.Fatalf("%s: has log_command = %v, want %v (body=%v)", tc.name, hasCmd, tc.wantHasCmd, j)
			}
			gotKind, hasKind := j["log_command_kind"].(string)
			if tc.wantKind == "" {
				if hasKind {
					t.Fatalf("%s: unexpected log_command_kind=%q", tc.name, gotKind)
				}
			} else if gotKind != tc.wantKind {
				t.Fatalf("%s: log_command_kind = %q, want %q (body=%v)", tc.name, gotKind, tc.wantKind, j)
			}
		})
	}
}

func TestAgyTurn1PopulateHerdrScreenRefreshesBinding(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  echo turn1-ready",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n")
	sid := "55555555-5555-4555-8555-555555555555"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	logBytes := []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo turn1-ready","Cwd":"/repo"}}]}` + "\n")

	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, p string) ([]byte, bool) {
		if p != logPath {
			return nil, false
		}
		return logBytes, true
	})
	agyTranscriptHookMu.Lock()
	agyLogFlushRetryDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	agyTranscriptHookMu.Unlock()

	hd := newFakeHerdr(t)
	hd.setScreen(scr)
	hd.setRecent(scr)

	var locateCalls atomic.Int32
	env := newFakeGatedEnv(t, nil)
	env.srv.setCorraldManager(nil)
	env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			if strings.Contains(cmd, "CORRAL_LOGSNAP") {
				_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t2\t128\t1\n"))
			} else {
				n := locateCalls.Add(1)
				if n == 1 {
					// First locate still sees brand-new agy before Turn-1 transcript exists.
					locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + convoNoSession + "\nlog=\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=" + hd.path + "\ntty=/dev/pts/1\x00"
					_, _ = ch.Write([]byte(locateOut))
				} else {
					// Second locate picks up the newly created Turn-1 transcript_full.jsonl.
					locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=" + hd.path + "\ntty=/dev/pts/1\x00"
					_, _ = ch.Write([]byte(locateOut))
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})

	sess := env.sess
	sess.SetPersistence(store.PersistHerdr)
	env.srv.cfg = &config.Config{ScreenMatchV2: true}
	env.srv.screenMatchV2Enabled = true
	env.srv.pending = map[int64]map[*liveSocket]struct{}{}
	env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: hd.path}}

	// Seed Turn-1 pre-prompt state: bound to convoNoSession with no log yet.
	st := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
	defer st.done()
	st.mu.Lock()
	st.agent = "agy"
	st.sid = convoNoSession
	st.log = ""
	st.reason = convoNoLog
	st.bind = &convoBind{
		Pane:    "w1:p1",
		PID:     100,
		Start:   200,
		Session: convoNoSession,
		Agent:   "agy",
		cwd:     "/repo",
	}
	st.mu.Unlock()

	text, dig, _ := screenOf([]byte(scr))
	resp := map[string]any{"text": text, "digest": dig}
	hp := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusBlocked, Cwd: "/repo"}
	env.srv.populateHerdrScreenV2(context.Background(), sess, hd.path, "w1:p1", "agy", hp, scr, text, dig, resp)

	if ro, _ := resp["approval_readonly"].(bool); ro {
		t.Fatalf("expected Turn-1 herdr screen to refresh binding and succeed, got approval_readonly=true (%v)", resp)
	}
	if inst, _ := resp["instance_id"].(string); !strings.HasPrefix(inst, "agy:") {
		t.Fatalf("instance_id = %q, want agy:* (resp=%v)", inst, resp)
	}
	if locateCalls.Load() < 2 {
		t.Fatalf("expected retry across agyLogFlushRetryDelays (locateCalls=%d >= 2)", locateCalls.Load())
	}
}

func TestAgyTurn1ConvoScreenRebindingAvoidsMissingCallID(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  echo turn1-convo",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n") + "\n"
	sid := "66666666-6666-4666-8666-666666666666"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"

	t.Run("rebinds_same_proc_returns_screen_not_ready", func(t *testing.T) {
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return nil, false
		})
		agyTranscriptHookMu.Lock()
		agyLogFlushRetryDelays = []time.Duration{5 * time.Millisecond}
		agyTranscriptHookMu.Unlock()

		var locateCalls atomic.Int32
		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				switch {
				case strings.Contains(cmd, "--source recent"):
					_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + scr))
				case strings.Contains(cmd, "CORRAL_LOGSNAP"):
					_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t2\t128\t1\n"))
				default:
					if locateCalls.Add(1) == 1 {
						locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + convoNoSession + "\nlog=\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
						_, _ = ch.Write([]byte(locateOut))
					} else {
						locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
						_, _ = ch.Write([]byte(locateOut))
					}
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		st := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
		defer st.done()
		st.mu.Lock()
		st.agent = "agy"
		st.sid = convoNoSession
		st.log = ""
		st.reason = convoNoLog
		st.bind = &convoBind{Pane: "w1:p1", PID: 100, Start: 200, Session: convoNoSession, Agent: "agy", cwd: "/repo"}
		st.mu.Unlock()

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", "", convoNoSession, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if notReady, _ := body["screen_not_ready"].(bool); !notReady || body["screen_not_ready_reason"] != "agy_session_rebinding" {
			t.Fatalf("body = %v, want screen_not_ready=true reason=agy_session_rebinding", body)
		}
		if ro, _ := body["approval_readonly"].(bool); ro {
			t.Fatalf("must not degrade to approval_readonly during agy_session_rebinding: %v", body)
		}
		if st.relocAfter.Load() == 0 {
			t.Fatalf("expected convoRelocNow to set relocAfter != 0")
		}
	})

	t.Run("still_unbound_falls_back_to_missing_call_id", func(t *testing.T) {
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return nil, false
		})
		agyTranscriptHookMu.Lock()
		agyLogFlushRetryDelays = []time.Duration{5 * time.Millisecond}
		agyTranscriptHookMu.Unlock()

		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "--source recent") {
					_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + scr))
				} else {
					locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + convoNoSession + "\nlog=\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
					_, _ = ch.Write([]byte(locateOut))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", "", convoNoSession, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if ro, _ := body["approval_readonly"].(bool); !ro || body["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("body = %v, want approval_readonly=true reason=missing_call_id", body)
		}
	})

	t.Run("real_sid_empty_log_refreshes_and_binds_instance_id_directly", func(t *testing.T) {
		logBytes := []byte(`{"step_index":2,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo turn1-convo","Cwd":"/repo"}}]}` + "\n")
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, gotPath string) ([]byte, bool) {
			if gotPath != logPath {
				return nil, false
			}
			return logBytes, true
		})
		agyTranscriptHookMu.Lock()
		agyLogFlushRetryDelays = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
		agyTranscriptHookMu.Unlock()

		var locateCalls atomic.Int32
		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				switch {
				case strings.Contains(cmd, "--source recent"):
					_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + scr))
				case strings.Contains(cmd, "CORRAL_LOGSNAP"):
					_, _ = ch.Write([]byte("CORRAL_LOGSNAP\t1\t2\t128\t1\n"))
				default:
					if locateCalls.Add(1) == 1 {
						// Presence lock exists (real sid), but transcript_full.jsonl not created yet.
						locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
						_, _ = ch.Write([]byte(locateOut))
					} else {
						// Next refresh picks up the newly created transcript_full.jsonl.
						locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=" + logPath + "\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
						_, _ = ch.Write([]byte(locateOut))
					}
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		st := env.srv.convos.get(convoStateKey(sess, "w1:p1"))
		defer st.done()
		st.mu.Lock()
		st.agent = "agy"
		st.sid = sid
		st.log = ""
		st.reason = convoNoLog
		st.bind = &convoBind{Pane: "w1:p1", PID: 100, Start: 200, Session: sid, Agent: "agy", cwd: "/repo"}
		st.mu.Unlock()

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", "", sid, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if ro, _ := body["approval_readonly"].(bool); ro {
			t.Fatalf("must bind instance_id directly without missing_call_id degradation: %v", body)
		}
		if notReady, _ := body["screen_not_ready"].(bool); notReady {
			t.Fatalf("expected direct instance_id binding, got screen_not_ready=true: %v", body)
		}
		if inst, _ := body["instance_id"].(string); !strings.HasPrefix(inst, "agy:2:0:Bash:") {
			t.Fatalf("instance_id = %q, want agy:2:0:Bash:* (body=%v)", inst, body)
		}
		if locateCalls.Load() < 2 {
			t.Fatalf("expected retry across agyLogFlushRetryDelays (locateCalls=%d >= 2)", locateCalls.Load())
		}
	})

	t.Run("real_sid_empty_log_never_appears_falls_back_missing_call_id", func(t *testing.T) {
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return nil, false
		})
		agyTranscriptHookMu.Lock()
		agyLogFlushRetryDelays = []time.Duration{5 * time.Millisecond}
		agyTranscriptHookMu.Unlock()

		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "--source recent") {
					_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + scr))
				} else {
					locateOut := "panetty=/dev/pts/1\x00pid=100\nstart=200\nprocstart=200\nfg=1\nsid=" + sid + "\nlog=\ncwd=/repo\nagent=agy\nanc=50:bash,10:herdr\nHERDR_PANE_ID=w1:p1\nHERDR_SOCKET_PATH=/tmp/herdr.sock\ntty=/dev/pts/1\x00"
					_, _ = ch.Write([]byte(locateOut))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", "", sid, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if ro, _ := body["approval_readonly"].(bool); !ro || body["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("body = %v, want approval_readonly=true reason=missing_call_id", body)
		}
	})
}

func TestAgyTornReadDismissedDialogAvoidsMissingCallID(t *testing.T) {
	menuScr := strings.Join([]string{
		"────────────────────────────────────────────",
		"  printf 'CMD230_OK\\n' > cmd_ok.txt",
		"Run this command?",
		"› 1. Yes, run command",
		"  2. No, cancel",
		"Enter confirm · Esc cancel",
	}, "\n") + "\n"
	idleScr := strings.Join([]string{
		"● CMD230_DONE",
		"────────────────────────────────────────────",
		"> ",
		"────────────────────────────────────────────",
		"? for shortcuts",
	}, "\n") + "\n"
	settledLog := []byte(strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"printf 'CMD230_OK\\n' > cmd_ok.txt","Cwd":"/repo"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","content":"CMD230_DONE"}`,
	}, "\n") + "\n")
	sid := "77777777-7777-4777-8777-777777777777"
	logPath := "/home/alice/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"

	t.Run("convo_screen_torn_read_returns_screen_changed_zero_fallbacks", func(t *testing.T) {
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return settledLog, true
		})
		var screenReads atomic.Int32
		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "--source recent") {
					if screenReads.Add(1) == 1 {
						_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + menuScr))
					} else {
						_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + idleScr))
					}
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", logPath, sid, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if notReady, _ := body["screen_not_ready"].(bool); !notReady || body["screen_not_ready_reason"] != "screen_changed" {
			t.Fatalf("body = %v, want screen_not_ready=true reason=screen_changed", body)
		}
		if ro, _ := body["approval_readonly"].(bool); ro {
			t.Fatalf("torn read must not degrade to approval_readonly: %v", body)
		}
		env.srv.screenFallbacks.mu.Lock()
		gotFallbacks := len(env.srv.screenFallbacks.pending) + len(env.srv.screenFallbacks.seen)
		env.srv.screenFallbacks.mu.Unlock()
		if gotFallbacks != 0 {
			t.Fatalf("expected 0 screen_fallbacks on torn read, got %d", gotFallbacks)
		}
	})

	t.Run("convo_screen_unchanged_still_reports_missing_call_id", func(t *testing.T) {
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return settledLog, true
		})
		env := newFakeGatedEnv(t, nil)
		env.srv.setCorraldManager(nil)
		env.sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
			return func(ch ssh.Channel) {
				defer ch.Close()
				if strings.Contains(cmd, "--source recent") {
					_, _ = ch.Write([]byte("CORRAL_PCOLS=80\n" + menuScr))
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
			}
		})
		sess := env.sess
		sess.SetPersistence(store.PersistHerdr)
		env.srv.cfg = &config.Config{ScreenMatchV2: true}
		env.srv.screenMatchV2Enabled = true
		env.srv.pending = map[int64]map[*liveSocket]struct{}{}
		env.srv.herdrSocks = herdrSockets{path: map[string]string{sess.ID: "/tmp/herdr.sock"}}

		rec := httptest.NewRecorder()
		var outcome, reason string
		env.srv.convoScreenWithLocate(rec, context.Background(), sess, "w1:p1", "/tmp/herdr.sock", "agy", logPath, sid, "/repo", 100, 200, convoLocated{}, &outcome, &reason, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if ro, _ := body["approval_readonly"].(bool); !ro || body["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("body = %v, want approval_readonly=true reason=missing_call_id", body)
		}
	})

	t.Run("herdr_screen_torn_read_returns_screen_changed_zero_fallbacks", func(t *testing.T) {
		h, admin, hd, base, _ := setupHerdrAgyEnv(t, menuScr, func() []byte { return settledLog })
		setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			// Simulate terminal clearing to idle while transcript_full.jsonl is read.
			hd.setScreen(idleScr)
			hd.setRecent(idleScr)
			return settledLog, true
		})

		res := admin.do("GET", base+"screen", nil)
		mustStatus(t, res, 200, "GET herdr torn-read screen")
		body := res.json()
		if notReady, _ := body["screen_not_ready"].(bool); !notReady || body["screen_not_ready_reason"] != "screen_changed" {
			t.Fatalf("herdr torn-read body = %v, want screen_not_ready=true reason=screen_changed", body)
		}
		if ro, _ := body["approval_readonly"].(bool); ro {
			t.Fatalf("herdr torn read must not degrade to approval_readonly: %v", body)
		}
		h.srv.screenFallbacks.mu.Lock()
		gotFallbacks := len(h.srv.screenFallbacks.pending) + len(h.srv.screenFallbacks.seen)
		h.srv.screenFallbacks.mu.Unlock()
		if gotFallbacks != 0 {
			t.Fatalf("expected 0 screen_fallbacks on herdr torn read, got %d", gotFallbacks)
		}
	})

	t.Run("herdr_screen_unchanged_still_reports_missing_call_id", func(t *testing.T) {
		_, admin, _, base, _ := setupHerdrAgyEnv(t, menuScr, func() []byte { return settledLog })

		res := admin.do("GET", base+"screen", nil)
		mustStatus(t, res, 200, "GET herdr unchanged missing_call_id screen")
		body := res.json()
		if ro, _ := body["approval_readonly"].(bool); !ro || body["approval_readonly_reason"] != "missing_call_id" {
			t.Fatalf("herdr unchanged body = %v, want approval_readonly=true reason=missing_call_id", body)
		}
	})
}
