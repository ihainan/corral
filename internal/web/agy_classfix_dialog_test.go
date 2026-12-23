package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

func wrapWebSoft(s string, width int) []string {
	words := strings.Fields(s)
	if len(words) == 0 || width <= 0 {
		return nil
	}
	var out []string
	cur := words[0]
	for _, w := range words[1:] {
		if len([]rune(cur))+1+len([]rune(w)) <= width {
			cur += " " + w
		} else {
			out = append(out, cur)
			cur = w
		}
	}
	out = append(out, cur)
	return out
}

func wrapWebHard(s string, width int) []string {
	runes := []rune(s)
	if len(runes) == 0 || width <= 0 {
		return nil
	}
	var out []string
	for len(runes) > width {
		out = append(out, string(runes[:width]))
		runes = runes[width:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func TestAgyClassFixSubagentAndTrustReadonlyWithoutFallbackError(t *testing.T) {
	parentLog := []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}` + "\n")

	cases := []struct {
		name                string
		screen              string
		wantReadonly        bool
		wantReason          string
		wantInteractivePath string
	}{
		{
			name: "subagent_detail_view_36col",
			screen: strings.Join([]string{
				"Trajectory — Codebase Researcher",
				"(12 steps)",
				"  1. Read /workspace/demo/main.go",
				"Read-only trajectory",
				"view · use /bots to",
				"return",
			}, "\n"),
			wantReadonly: true,
			wantReason:   "subagent_view",
		},
		{
			name: "workspace_trust_project_38col_hard",
			screen: strings.Join([]string{
				strings.Repeat("─", 38),
				"Do you trust the contents of this proj",
				"ect?",
				"  /workspace/demo",
				"",
				"  > Yes, I trust this folder",
				"    No, exit",
				"",
				"↑/↓ Navigate · enter Confirm",
			}, "\n"),
			wantReadonly:        false,
			wantInteractivePath: "/workspace/demo",
		},
		{
			name: "workspace_trust_folder_36col_soft",
			screen: strings.Join([]string{
				strings.Repeat("─", 36),
				"Do you trust the files in this",
				"folder?",
				"  /workspace/demo",
				"› 1. Yes, trust this folder",
				"  2. No, exit",
				"Enter confirm · Esc cancel",
			}, "\n"),
			wantReadonly:        false,
			wantInteractivePath: "/workspace/demo",
		},
		{
			name: "workspace_trust_truncated_path_fail_closed_readonly",
			screen: strings.Join([]string{
				strings.Repeat("─", 36),
				"Do you trust the files in this",
				"folder?",
				"  /workspace/…/demo",
				"› 1. Yes, trust this folder",
				"  2. No, exit",
				"Enter confirm · Esc cancel",
			}, "\n"),
			wantReadonly: true,
			wantReason:   "workspace_trust",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, admin, _, base, _ := setupHerdrAgyEnv(t, tc.screen, func() []byte { return parentLog })
			res := admin.do("GET", base+"/screen", nil)
			if res.Status != 200 {
				t.Fatalf("GET /screen status=%d body=%s", res.Status, string(res.Body))
			}
			body := res.json()
			if tc.wantReadonly {
				if body["approval_readonly"] != true {
					t.Fatalf("approval_readonly=%v, want true (body=%v)", body["approval_readonly"], body)
				}
				if body["approval_readonly_reason"] != tc.wantReason {
					t.Fatalf("approval_readonly_reason=%v, want %q", body["approval_readonly_reason"], tc.wantReason)
				}
			} else {
				if body["approval_readonly"] != false || body["waiting"] != true || body["prompt_kind"] != "agy_workspace_trust" {
					t.Fatalf("expected interactive agy_workspace_trust response, got body=%v", body)
				}
				if body["workspace_path"] != tc.wantInteractivePath {
					t.Fatalf("workspace_path=%v, want %q", body["workspace_path"], tc.wantInteractivePath)
				}
				if td, _ := body["trust_digest"].(string); !hex16Digest.MatchString(td) {
					t.Fatalf("trust_digest=%q, want 16-hex", td)
				}
			}
			if _, hasInst := body["instance_id"]; hasInst {
				t.Fatalf("unexpected parent instance_id bound on %s: %v", tc.name, body["instance_id"])
			}
			// Must NOT record a screen_fallbacks error metric for expected non-tool views.
			h.srv.screenFallbacks.mu.Lock()
			gotFallbacks := len(h.srv.screenFallbacks.pending) + len(h.srv.screenFallbacks.seen)
			h.srv.screenFallbacks.mu.Unlock()
			if gotFallbacks != 0 {
				t.Fatalf("expected 0 screen_fallbacks recorded for %s, got %d", tc.name, gotFallbacks)
			}
		})
	}
}

func TestAgyClassFixBgWait10Headers14LineFooterExclusionsAndStableSig(t *testing.T) {
	// 1. 14-line validated ActiveItemsModel + wrapped status bar under an approval dialog.
	footer14 := func(timer string) []string {
		return []string{
			strings.Repeat("─", 44),
			"● [" + timer + "] Worker 1 running",
			"● [" + timer + "] Worker 2 working",
			"● [" + timer + "] Worker 3 running",
			"● [" + timer + "] Worker 4 running",
			"● [" + timer + "] Worker 5 running",
			"● [" + timer + "] Worker 6 working",
			"● [" + timer + "] Worker 7 working",
			"● [" + timer + "] Worker 8 queued",
			"  ↑ 3 more",
			"  2 subagents",
			"── 48% · 96k/200k ctx ──",
			"  accept edits · Gemini Carbon · AI Credits: 84%",
			"  · high · /agents",
		}
	}
	baseApproval := []string{
		"────────────────────────────────────────────",
		"  https://docs.example.org/spec",
		"Allow access to this URL?",
		"› 1. Allow once",
		"  2. Deny",
		"Enter confirm · Esc cancel",
	}
	scrA := strings.Join(append(append([]string(nil), baseApproval...), footer14("00:12")...), "\n")
	scrB := strings.Join(append(append([]string(nil), baseApproval...), footer14("01:49")...), "\n")

	wA, kA, sigA := classifyAgyBgWait(scrA)
	wB, kB, sigB := classifyAgyBgWait(scrB)
	if !wA || kA != waitKindApprove || !wB || kB != waitKindApprove {
		t.Fatalf("14-line footer approval: A=(%v,%q) B=(%v,%q), want true/approve", wA, kA, wB, kB)
	}
	if sigA == "" || sigA != sigB {
		t.Fatalf("ticking footer timer changed wait sig: sigA=%q sigB=%q", sigA, sigB)
	}

	// 2. All 10 ToolConfirmationModel headers + WorkspaceTrustModel across 36-48 cols (soft & hard wrap).
	headers := []string{
		"Run this command?",
		"Allow sandbox bypass for command execution?",
		"Allow administrator elevation?",
		"Accept this file edit?",
		"Allow creation of this file?",
		"Allow access to this file?",
		"Allow external directory access?",
		"Allow access to this URL?",
		"Allow calling this tool?",
		"Allow remote debugging?",
		"Do you trust the contents of this project?",
		"Do you trust the files in this folder?",
	}
	for _, hdr := range headers {
		for _, mode := range []string{"soft", "hard"} {
			wrapFn := wrapWebSoft
			if mode == "hard" {
				wrapFn = wrapWebHard
			}
			for _, w := range []int{36, 38, 40, 42, 46, 48, 80} {
				lines := append([]string{strings.Repeat("─", min(w, 60))}, wrapFn(hdr, w)...)
				lines = append(lines, "› 1. Yes", "  2. No", "Enter confirm · Esc cancel")
				waits, kind, sig := classifyAgyBgWait(strings.Join(lines, "\n"))
				if !waits || kind != waitKindApprove || sig == "" {
					t.Fatalf("classifyAgyBgWait(%q, %s, %dcol) = (%v, %q, %q), want true/approve", hdr, mode, w, waits, kind, sig)
				}
			}
		}
	}

	// 3. Wrapped 1-4 line file-edit footer + Esc Later question footer.
	for _, w := range []int{36, 40, 44, 48} {
		lines := []string{
			strings.Repeat("─", w),
			"Accept this file edit?",
			"› 1. Accept",
			"  2. Reject",
		}
		lines = append(lines, wrapWebHard("Esc disabled during file edits — press 1 to accept or 2 to reject.", w)...)
		waits, kind, _ := classifyAgyBgWait(strings.Join(lines, "\n"))
		if !waits || kind != waitKindApprove {
			t.Fatalf("wrapped file-edit footer %dcol = (%v, %q), want true/approve", w, waits, kind)
		}
	}
	escLaterScr := strings.Join([]string{
		"Question 1/2: Which cluster?",
		"› 1. Staging",
		"  2. Prod",
		"Enter Select · Esc Later",
	}, "\n")
	if waits, kind, _ := classifyAgyBgWait(escLaterScr); !waits || kind != waitKindQuestion {
		t.Fatalf("esc later = (%v, %q), want true/question", waits, kind)
	}

	// 3b. P1-D: Default-mode model-only status bars (47-col, colon model name, and
	//     2-line wrapped pairs) beneath approval/trust dialogs MUST strip cleanly.
	realTrust47Base := strings.Join([]string{
		"Accessing workspace:",
		"",
		"/tmp/agy-dbg-1797844692",
		"",
		"Do you trust the contents of this project?",
		"",
		"Antigravity CLI requires permission to read,",
		"edit, and execute files here.",
		"",
		"> Yes, I trust this folder",
		"  No, exit",
		"",
		"  ↑/↓ Navigate · enter Confirm",
	}, "\n")
	for name, footer := range map[string]string{
		"default_model_only": "                      Gemini Hydrogen · medium",
		"colon_model_name":   "                  gemini-api:v1beta · none",
		"wrapped_model_pair": "                      Gemini Hydrogen ·\n  medium",
		"wrapped_mode_pair":  "accept edits · Gemini Carbon ·\n  high",
	} {
		waits, kind, sig := classifyAgyBgWait(realTrust47Base + "\n" + footer + "\n")
		if !waits || kind != waitKindApprove || sig == "" {
			t.Fatalf("P1-D classifyAgyBgWait(%s) = (%v, %q, %q), want true/approve", name, waits, kind, sig)
		}
	}

	// 4. Non-tool panels MUST be excluded from background wait alerts.
	excluded := map[string]string{
		"limit_quota":   "Quota limit reached\nUpgrade to keep going\n› 1. Upgrade\n  2. Dismiss\nEnter confirm · Esc cancel",
		"limit_credits": "Out of AI credits\n› 1. Buy credits\n  2. Close\nEnter confirm · Esc cancel",
		"feedback":      "What went wrong? Select a category\n› 1. Bug\n  2. Slow\nEnter confirm · Esc cancel",
		"feedback_more": "Mind telling us more?\n› 1. Submit\n  2. Cancel\nEnter confirm · Esc cancel",
		"mcp_auth":      "Authenticate MCP server: notion\n› 1. Open browser\n  2. Cancel\nEnter confirm · Esc cancel",
		"settings_err":  "Could not overwrite the file: settings.json\n› 1. Retry\n  2. Cancel\nEnter confirm · Esc cancel",
		"unpair":        "⚠ Unpair device workstation\n› 1. Confirm\n  2. Cancel\nEnter confirm · Esc cancel",
		"btw_dismiss":   "Quick answer\nPress Enter/Esc to dismiss",
		"subagent_view": "Trajectory — Researcher (8 steps)\n  1. Read main.go\nRead-only trajectory view · use /bots to return",
		"subagent_embedded_approval": strings.Join([]string{
			"Viewing subagent: Researcher",
			"Requesting permission for:",
			"  echo test",
			"Run this command?",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
		}, "\n"),
	}
	for name, scr := range excluded {
		if waits, kind, _ := classifyAgyBgWait(scr); waits {
			t.Fatalf("excluded panel %s falsely triggered classifyAgyBgWait: kind=%q", name, kind)
		}
	}
}

func TestAgyClassFixBgWaitMonotonicProbeOrdering(t *testing.T) {
	wk := newWaitKindTracker()
	st := newAgyBgWaitState()
	pane := herdr.Pane{ID: "w1:p1", Agent: "agy", AgentStatus: herdr.StatusIdle}
	approveScr := "Run this command?\n› 1. Allow\n  2. Deny\nEnter confirm · Esc cancel"
	idleScr := "Done.\n────────────────────────\n> Ask anything...\n────────────────────────"

	var transitions []herdr.Transition
	notify := func(tr herdr.Transition) { transitions = append(transitions, tr) }

	// Periodic probe starts first (seq=1) while approval is still on screen.
	seqPeriodic := st.beginProbe(pane.ID, "sess-1", 1)
	// Transition probe starts slightly later (seq=2) after user answered and screen became idle.
	seqTransition := st.beginProbe(pane.ID, "sess-1", 1)

	// Transition probe (seq=2) arrives first -> clears/stays idle.
	if ok := applyAgyBgWaitProbeOrdered(wk, st, pane, "sess-1", 1, seqTransition, "ws1", herdr.StatusWorking, herdr.StatusIdle, idleScr, notify); !ok {
		t.Fatal("expected newer seq=2 probe to be accepted")
	}
	// Slow periodic probe (seq=1) returns late with stale approval screen -> MUST be dropped!
	if ok := applyAgyBgWaitProbeOrdered(wk, st, pane, "sess-1", 1, seqPeriodic, "ws1", herdr.StatusIdle, herdr.StatusIdle, approveScr, notify); ok {
		t.Fatal("stale seq=1 periodic probe must NOT overwrite newer seq=2 probe")
	}
	if wk.hasOverrideBlocked(pane.ID) || len(transitions) != 0 {
		t.Fatalf("stale probe mutated blocked override or emitted notification: blocked=%v trans=%+v", wk.hasOverrideBlocked(pane.ID), transitions)
	}

	// New round barrier invalidates in-flight probe from earlier round.
	seqRound1 := st.beginProbe(pane.ID, "sess-1", 1)
	st.advanceBarrier(pane.ID, "sess-1", 2)
	if ok := applyAgyBgWaitProbeOrdered(wk, st, pane, "sess-1", 1, seqRound1, "ws1", herdr.StatusWorking, herdr.StatusIdle, approveScr, notify); ok {
		t.Fatal("round 1 probe must be dropped after round 2 barrier")
	}
}

func TestAgyClassFixIndependentTurnErrorBadgeAndRoundIsolation(t *testing.T) {
	bg := newBgProber(nil)
	categories := []string{
		"rate_limit",
		"authentication_failed",
		"billing_error",
		"server_error",
		"invalid_request",
		"unknown",
	}
	for idx, cat := range categories {
		round := int64(idx + 1)
		seq := bg.beginAgyTurnErrProbe("w1:p1", "sess-a", round)
		if !bg.recordAgyTurnErr("w1:p1", "sess-a", round, seq, cat) {
			t.Fatalf("recordAgyTurnErr(%q) returned false", cat)
		}
		sum := herdrSummary{Workspaces: []herdrWorkspace{{
			ID: "w1",
			Agents: []herdrAgent{{
				PaneID: "w1:p1", Agent: "agy", Status: herdr.StatusDone, Session: "sess-a", Round: round,
			}},
		}}}
		bg.decorate(&sum)
		if got := sum.Workspaces[0].Agents[0].Failed; got != cat {
			t.Fatalf("decorate failed badge = %q, want %q", got, cat)
		}
	}

	// Stale 429 DB query from round 10 arriving AFTER round 11 started MUST NOT
	// overwrite round 11's successful idle/done state.
	seqR10 := bg.beginAgyTurnErrProbe("w1:p2", "sess-b", 10)
	// Round 11 starts -> clears error and advances probeSeq barrier.
	bg.consider("w1:p2", "agy", herdr.StatusWorking, "sess-b", 11)
	// Round 11 finishes cleanly.
	seqR11 := bg.beginAgyTurnErrProbe("w1:p2", "sess-b", 11)
	bg.recordAgyTurnErr("w1:p2", "sess-b", 11, seqR11, "")
	// Now delayed round 10 429 arrives -> MUST be rejected!
	if applied := bg.recordAgyTurnErr("w1:p2", "sess-b", 10, seqR10, "rate_limit"); applied {
		t.Fatal("delayed round 10 rate_limit overwrote round 11")
	}
	sumR11 := herdrSummary{Workspaces: []herdrWorkspace{{
		ID: "w1",
		Agents: []herdrAgent{{
			PaneID: "w1:p2", Agent: "agy", Status: herdr.StatusDone, Session: "sess-b", Round: 11,
		}},
	}}}
	bg.decorate(&sumR11)
	if got := sumR11.Workspaces[0].Agents[0].Failed; got != "" {
		t.Fatalf("round 11 unexpectedly decorated with stale error %q", got)
	}
}

func TestAgyClassFixNotifyTextWrappedProjectTrust(t *testing.T) {
	for _, hdr := range []string{
		"Do you trust the contents of this project?",
		"Do you trust the files in this folder?",
	} {
		for _, mode := range []string{"soft", "hard"} {
			wrapFn := wrapWebSoft
			if mode == "hard" {
				wrapFn = wrapWebHard
			}
			for _, w := range []int{36, 38, 40, 42, 60} {
				lines := append([]string{strings.Repeat("─", w)}, wrapFn(hdr, w)...)
				lines = append(lines,
					"  Antigravity CLI requires permission.",
					"",
					"  > Yes, I trust this folder",
					"    No, exit",
					"",
					"↑/↓ Navigate · enter Confirm",
				)
				wa, ok := cursorTrustWaitAsk("agy", lines)
				if !ok || wa.kind != waitKindConfirm {
					t.Fatalf("cursorTrustWaitAsk(%q, %s, %dcol) = (%+v, %v), want ok=true kind=confirm", hdr, mode, w, wa, ok)
				}
			}
		}
	}
}

func TestInferTmuxRawStatusAgyEvidenceAndErrorBadge(t *testing.T) {
	now := time.Now()
	hostNow := now.UnixMilli()
	proc := &convoProc{
		agent: "agy",
		pid:   4201,
		start: 99001,
		sid:   "22222222-2222-4222-8222-222222222222",
		wrote: hostNow - 25000, // 25s silence (> 8s tmuxActiveWriteWindow!)
	}
	prevIdle := &tmuxPaneState{
		occupantID:  tmuxOccupantID(proc),
		agent:       "agy",
		pid:         proc.pid,
		start:       proc.start,
		status:      herdr.StatusIdle,
		convoStatus: "idle",
		convoAt:     now.Add(-2 * time.Second),
		convoPID:    proc.pid,
		convoStart:  proc.start,
	}

	// 1. Tool running >8s without log writes MUST stay StatusWorking, overriding cached idle convoStatus!
	paneWorking := tmuxPaneRecord{
		PaneID:       "%1",
		AgyTurnState: "working",
		AgyTurnMark:  "agy:4:PLANNER_RESPONSE:working",
	}
	infWork := inferTmuxRawStatus(paneWorking, proc, nil, hostNow, prevIdle, now)
	if infWork.status != herdr.StatusWorking {
		t.Fatalf("agy >8s tool silence status=%q, want StatusWorking", infWork.status)
	}

	// 2. Active approval/question dialog on screen MUST return StatusBlocked even with cached idle convoStatus!
	paneBlocked := tmuxPaneRecord{
		PaneID:            "%1",
		AgyTurnState:      "working",
		AgyScreenWaitKind: string(waitKindApprove),
	}
	infBlock := inferTmuxRawStatus(paneBlocked, proc, nil, hostNow, prevIdle, now)
	if infBlock.status != herdr.StatusBlocked || infBlock.waitKind != string(waitKindApprove) {
		t.Fatalf("agy live dialog status=(%q,%q), want (blocked,approve)", infBlock.status, infBlock.waitKind)
	}

	// 3. Explicit turn completion returns StatusIdle with explicitComplete=true.
	paneDone := tmuxPaneRecord{
		PaneID:       "%1",
		AgyTurnState: "complete",
		AgyTurnMark:  "agy:5:PLANNER_RESPONSE:complete",
	}
	infDone := inferTmuxRawStatus(paneDone, proc, nil, hostNow, nil, now)
	if infDone.status != herdr.StatusIdle || !infDone.explicitComplete {
		t.Fatalf("agy explicit complete = %+v, want StatusIdle explicitComplete=true", infDone)
	}

	// 4. Live idle PromptModel input box returns StatusIdle with explicitComplete=true.
	paneBoxIdle := tmuxPaneRecord{
		PaneID:        "%1",
		AgyScreenIdle: true,
	}
	infBox := inferTmuxRawStatus(paneBoxIdle, proc, nil, hostNow, nil, now)
	if infBox.status != herdr.StatusIdle || !infBox.explicitComplete {
		t.Fatalf("agy live idle box = %+v, want StatusIdle explicitComplete=true", infBox)
	}

	// 5. applyTmuxAgyEvidenceOutput parses batched screen + transcript tail cleanly via decimal pane indices.
	panes := []tmuxPaneRecord{{ServerPID: "777", PaneID: "%5"}}
	batchOut := "@@corral-agy-scr 0\nRun this command?\n› 1. Allow\n  2. Deny\nEnter confirm · Esc cancel\n@@corral-agy-end\n@@corral-agy-log 0\n{\"step_index\":7,\"type\":\"PLANNER_RESPONSE\",\"tool_calls\":[{\"name\":\"run_command\"}]}\n@@corral-agy-end\n"
	applyTmuxAgyEvidenceOutput(panes, []byte(batchOut))
	if panes[0].AgyScreenWaitKind != string(waitKindApprove) || panes[0].AgyTurnState != "working" {
		t.Fatalf("applyTmuxAgyEvidenceOutput parsed %+v, want approve/working", panes[0])
	}

	// 5b. P1-5: JSONL "working" (USER_INPUT/GENERIC tail after DB-only 429 error)
	// MUST converge to StatusIdle (explicitComplete=true, agyIdleConflict=true)
	// when the live tmux screen shows an idle PromptModel box, even overriding
	// stale cached prev.convoStatus=="busy".
	prevBusy := &tmuxPaneState{
		occupantID:  tmuxOccupantID(proc),
		agent:       "agy",
		pid:         proc.pid,
		start:       proc.start,
		status:      herdr.StatusWorking,
		convoStatus: "busy",
		convoAt:     now.Add(-2 * time.Second),
		convoPID:    proc.pid,
		convoStart:  proc.start,
	}
	paneDBOnlyErr := tmuxPaneRecord{
		PaneID:        "%1",
		AgyTurnState:  "working",
		AgyTurnMark:   "agy:8:USER_INPUT:working",
		AgyScreenIdle: true,
	}
	infConflict := inferTmuxRawStatus(paneDBOnlyErr, proc, nil, hostNow, prevBusy, now)
	if infConflict.status != herdr.StatusIdle || !infConflict.explicitComplete || !infConflict.agyIdleConflict {
		t.Fatalf("DB-only 429 conflict inference = %+v, want StatusIdle explicitComplete=true agyIdleConflict=true", infConflict)
	}
	// When live screen is actively spinning (AgyScreenActive=true), stay StatusWorking!
	paneStillSpinning := tmuxPaneRecord{
		PaneID:          "%1",
		AgyTurnState:    "working",
		AgyTurnMark:     "agy:8:USER_INPUT:working",
		AgyScreenIdle:   false,
		AgyScreenActive: true,
	}
	infSpin := inferTmuxRawStatus(paneStillSpinning, proc, nil, hostNow, prevBusy, now)
	if infSpin.status != herdr.StatusWorking {
		t.Fatalf("active spinning agy screen status=%q, want StatusWorking", infSpin.status)
	}

	// 5c. P1-5 Round 2 counterexample 1: "● Everything is working" above an idle
	// PromptModel box MUST classify as (isIdle=true, isActive=false) and NOT active!
	r40 := strings.Repeat("─", 40)
	proseAboveIdleBox := "● Everything is working\n" + r40 + "\n>\n" + r40 + "\n? for shortcuts\n"
	if wk, idle, active := classifyTmuxAgyScreen(proseAboveIdleBox); wk != "" || !idle || active {
		t.Fatalf("P1-5 classifyTmuxAgyScreen(● Everything is working + idle box) = (%q,%v,%v), want ('',true,false)", wk, idle, active)
	}
	// Working footer ("esc to cancel") below box still classifies as active.
	workingWithBox := "● Checking\n" + r40 + "\n>\n" + r40 + "\nesc to cancel   auto · Gemini\n"
	if wk, idle, active := classifyTmuxAgyScreen(workingWithBox); wk != "" || idle || !active {
		t.Fatalf("P1-5 classifyTmuxAgyScreen(esc to cancel below box) = (%q,%v,%v), want ('',false,true)", wk, idle, active)
	}

	// 5c-bis. 47-col narrow screen with running tool + queued message replacing
	// "esc to cancel" with "press ↑ to edit queued messages" MUST NOT report
	// isIdle=true (would override AgyTurnState=="working").
	r47 := strings.Repeat("─", 47)
	narrowRunningWithQueue := strings.Join([]string{
		"○ Running (python3 -c \"import time; time.sleep(12)\")",
		"▸ 这是一条超过二十四个字节的中文排队消息",
		"  (alt+m to send immediately)",
		r47,
		"> ",
		r47,
		"press ↑ to edit queued messages",
		"auto · Gemini 4 Neon · high",
	}, "\n") + "\n"
	if wk, idle, active := classifyTmuxAgyScreen(narrowRunningWithQueue); wk != "" || idle || !active {
		t.Fatalf("classifyTmuxAgyScreen(47-col ○ Running + queued) = (%q,%v,%v), want ('',false,true)", wk, idle, active)
	}
	paneRunningQueued := tmuxPaneRecord{
		PaneID:          "%1",
		AgyTurnState:    "working",
		AgyTurnMark:     "agy:9:PLANNER_RESPONSE:working",
		AgyScreenIdle:   false,
		AgyScreenActive: true,
	}
	if inf := inferTmuxRawStatus(paneRunningQueued, proc, nil, hostNow, prevBusy, now); inf.status != herdr.StatusWorking {
		t.Fatalf("47-col ○ Running + queued inference = %+v, want StatusWorking", inf)
	}

	// When ○ Running has scrolled off above top-10, unpaused queued message cues
	// still prevent asserting isIdle=true, deferring to AgyTurnState=="working".
	narrowQueuedOnly := strings.Join([]string{
		"▸ 这是一条排队消息 (alt+m to send immediately)",
		r47,
		"> ",
		r47,
		"press ↑ to edit queued messages",
	}, "\n") + "\n"
	if wk, idle, active := classifyTmuxAgyScreen(narrowQueuedOnly); wk != "" || idle || active {
		t.Fatalf("classifyTmuxAgyScreen(47-col unpaused queued only) = (%q,%v,%v), want ('',false,false)", wk, idle, active)
	}
	paneQueuedOnly := tmuxPaneRecord{
		PaneID:          "%1",
		AgyTurnState:    "working",
		AgyTurnMark:     "agy:9:PLANNER_RESPONSE:working",
		AgyScreenIdle:   false,
		AgyScreenActive: false,
	}
	if inf := inferTmuxRawStatus(paneQueuedOnly, proc, nil, hostNow, prevBusy, now); inf.status != herdr.StatusWorking {
		t.Fatalf("47-col unpaused queued + working JSONL inference = %+v, want StatusWorking", inf)
	}

	// Completed history ("● Ran (...)") above empty PromptModel box with no
	// active cues or unpaused queue still classifies as idle.
	completedRanIdle := strings.Join([]string{
		"● Ran (python3 -c \"print('ok')\")",
		"  ok",
		r47,
		"> ",
		r47,
		"? for shortcuts",
	}, "\n") + "\n"
	if wk, idle, active := classifyTmuxAgyScreen(completedRanIdle); wk != "" || !idle || active {
		t.Fatalf("classifyTmuxAgyScreen(● Ran + idle box) = (%q,%v,%v), want ('',true,false)", wk, idle, active)
	}

	// Historical "○ Running (...)" above a newer completed "● Ran (...)" + idle
	// PromptModel box MUST stop upward scan at "● Ran" and classify as idle (NOT active).
	histRunningAboveCompleted := strings.Join([]string{
		"○ Running (old-cmd)",
		"● Ran (python3 -c \"print('ok')\")",
		"  ok",
		r47,
		"> ",
		r47,
		"? for shortcuts",
	}, "\n") + "\n"
	if wk, idle, active := classifyTmuxAgyScreen(histRunningAboveCompleted); wk != "" || !idle || active {
		t.Fatalf("classifyTmuxAgyScreen(historical ○ Running above ● Ran + idle box) = (%q,%v,%v), want ('',true,false)", wk, idle, active)
	}

	// Paused queued messages above idle box MUST still classify as idle so
	// paused queues do not pin tmux status to working forever.
	pausedQueueIdle := strings.Join([]string{
		"Queued messages are paused",
		"▸ queued follow-up",
		r47,
		"> ",
		r47,
		"press ↑ to edit queued messages",
	}, "\n") + "\n"
	if wk, idle, active := classifyTmuxAgyScreen(pausedQueueIdle); wk != "" || !idle || active {
		t.Fatalf("classifyTmuxAgyScreen(paused queued + idle box) = (%q,%v,%v), want ('',true,false)", wk, idle, active)
	}

	// 5d. P1-5 Round 2 counterexample 2: JSONL "working" + live AgyScreenIdle=true
	// with FRESH cached prev.convoStatus=="idle" MUST still set agyIdleConflict=true
	// and preserve AgyTurnMark so throttled agyErrProbes fire!
	infFreshIdleConflict := inferTmuxRawStatus(paneDBOnlyErr, proc, nil, hostNow, prevIdle, now)
	if infFreshIdleConflict.status != herdr.StatusIdle || !infFreshIdleConflict.explicitComplete || !infFreshIdleConflict.agyIdleConflict || infFreshIdleConflict.codexTurnMark != paneDBOnlyErr.AgyTurnMark {
		t.Fatalf("P1-5 fresh idle cache conflict = %+v, want StatusIdle explicitComplete=true agyIdleConflict=true mark=%q", infFreshIdleConflict, paneDBOnlyErr.AgyTurnMark)
	}

	// 6. tmuxSessionTracker independent error badge respects (occupant, session, round, seq).
	tr := &tmuxSessionTracker{
		panes: map[string]*tmuxPaneState{
			"%1": {
				occupantID:   "occ-1",
				agent:        "agy",
				sid:          "sess-1",
				status:       herdr.StatusDone,
				round:        3,
				agyFailedSeq: 5,
			},
		},
		lastSummary: &tmuxSummary{
			T: "tmux",
			Workspaces: []herdrWorkspace{{
				ID:     "@1",
				Agents: []herdrAgent{{PaneID: "%1", Agent: "agy", Status: herdr.StatusDone, Session: "sess-1", Round: 3}},
			}},
		},
	}
	// Stale seq=4 rejected.
	if _, changed := tr.applyAgyTurnErrorLocked("%1", "occ-1", "sess-1", 3, 4, "rate_limit"); changed {
		t.Fatal("stale seq=4 must not update tmux failed badge")
	}
	// Matching seq=5 updates summary JSON with failed="rate_limit".
	b, changed := tr.applyAgyTurnErrorLocked("%1", "occ-1", "sess-1", 3, 5, "rate_limit")
	if !changed || len(b) == 0 {
		t.Fatal("matching seq=5 failed to update tmux failed badge")
	}
	var gotSum tmuxSummary
	if err := json.Unmarshal(b, &gotSum); err != nil {
		t.Fatal(err)
	}
	if gotSum.Workspaces[0].Agents[0].Failed != "rate_limit" {
		t.Fatalf("tmux summary Failed=%q, want rate_limit", gotSum.Workspaces[0].Agents[0].Failed)
	}
	// Round 4 starts working -> stale round 3 write rejected and summary clears failed.
	tr.panes["%1"].status = herdr.StatusWorking
	tr.panes["%1"].round = 4
	tr.panes["%1"].failed = ""
	tr.panes["%1"].agyFailedRound = 0
	tr.panes["%1"].agyFailedSeq = 6
	if _, ch := tr.applyAgyTurnErrorLocked("%1", "occ-1", "sess-1", 3, 5, "server_error"); ch {
		t.Fatal("stale round 3 error must not overwrite round 4")
	}
}

// TestTmuxAgyEvidenceBatchCommandShExecution verifies P1-4 end-to-end by
// generating the real POSIX sh command for panes whose PaneIDs contain '%'
// (e.g. "%5", "%12"), asserting zero NUL bytes, executing the script via
// /bin/sh -c with a mock tmux binary and real JSONL log files, and verifying
// applyTmuxAgyEvidenceOutput populates every pane accurately.
func TestTmuxAgyEvidenceBatchCommandShExecution(t *testing.T) {
	tmp := t.TempDir()
	sid5 := "55555555-5555-4555-8555-555555555555"
	sid12 := "12121212-1212-4121-8121-121212121212"

	log5 := filepath.Join(tmp, "brain", sid5, ".system_generated", "logs", "transcript_full.jsonl")
	log12 := filepath.Join(tmp, "brain", sid12, ".system_generated", "logs", "transcript_full.jsonl")
	for _, lp := range []string{log5, log12} {
		if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(log5, []byte(`{"step_index":3,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command"}]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log12, []byte(`{"step_index":9,"type":"USER_INPUT","content":"<USER_REQUEST>hi</USER_REQUEST>"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeTmux := filepath.Join(tmp, "tmux")
	tmuxScript := `#!/bin/sh
target=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-t" ]; then
    target="$2"
    shift 2
    continue
  fi
  shift
done
case "$target" in
  "%5")
    printf '%s\n' "Run this command?" "› 1. Allow once" "  2. Deny" "Enter confirm · Esc cancel"
    ;;
  "%12")
    printf '%s\n' "────────────────────────────────────────" "> " "────────────────────────────────────────"
    ;;
esac
`
	if err := os.WriteFile(fakeTmux, []byte(tmuxScript), 0o755); err != nil {
		t.Fatal(err)
	}

	panes := []tmuxPaneRecord{
		{ServerPID: "777", PaneID: "%5"},
		{ServerPID: "777", PaneID: "%12"},
	}
	matched := map[string]*convoProc{
		tmuxPaneMatchKey("777", "%5"):  {agent: "agy", sid: sid5, log: log5},
		tmuxPaneMatchKey("777", "%12"): {agent: "agy", sid: sid12, log: log12},
	}

	targets := buildTmuxAgyEvidenceTargets("", panes, matched)
	if len(targets) != 2 {
		t.Fatalf("buildTmuxAgyEvidenceTargets len=%d, want 2", len(targets))
	}
	cmdStr := buildTmuxAgyEvidenceCmd(targets)
	if strings.Contains(cmdStr, "\x00") {
		t.Fatalf("generated tmux evidence command contains NUL byte: %q", cmdStr)
	}
	if strings.Contains(cmdStr, "@@corral-agy-scr %5") || strings.Contains(cmdStr, "@@corral-agy-log %5") {
		t.Fatalf("generated command interpolated raw %%5 into printf format string: %q", cmdStr)
	}

	c := exec.Command("/bin/sh", "-c", cmdStr)
	c.Env = append(os.Environ(), "PATH="+tmp+":"+os.Getenv("PATH"))
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("/bin/sh -c evidence command failed: %v\noutput:\n%s", err, string(out))
	}

	applyTmuxAgyEvidenceOutput(panes, out)
	if panes[0].AgyScreenWaitKind != string(waitKindApprove) || panes[0].AgyTurnState != "working" || panes[0].AgyTurnMark != "agy:3:PLANNER_RESPONSE:working" {
		t.Fatalf("pane[0] (%%5) = %+v, want waitKind=approve working step 3", panes[0])
	}
	if !panes[1].AgyScreenIdle || panes[1].AgyScreenActive || panes[1].AgyTurnState != "working" || panes[1].AgyTurnMark != "agy:9:USER_INPUT:working" {
		t.Fatalf("pane[1] (%%12) = %+v, want idle box + USER_INPUT working step 9", panes[1])
	}
}

// TestTmuxAgyDBOnly429ConflictProbeReusesProcLog verifies P1-5:
//  1. When JSONL ends in USER_INPUT ("working") while the live tmux screen
//     returns to an idle PromptModel box (DB-only 429 error), tmuxSessionTracker
//     converges from Working -> Done/Idle and emits a throttled agyErrProbe
//     carrying tmux's verified proc.log + sid.
//  2. Server.agyTurnOutcomeForPaneWithLog directly reuses that proc.log + sid
//     WITHOUT requiring any open chat tab (s.convos) or herdr lineage.
func TestTmuxAgyDBOnly429ConflictProbeReusesProcLog(t *testing.T) {
	sid := "42904290-4290-4429-8429-429042904290"
	logPath := "/home/dev/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	now := time.Now()
	proc := &convoProc{
		agent:   "agy",
		pid:     8801,
		start:   123456,
		sid:     sid,
		log:     logPath,
		fg:      true,
		fgKnown: true,
	}

	tr := newTmuxSessionTracker()
	var nextR int64
	alloc := func(string, string) int64 {
		nextR++
		return nextR
	}

	paneBase := tmuxPaneRecord{
		ServerPID:   "777",
		ServerStart: "100",
		SessionID:   "$1",
		SessionName: "main",
		WindowID:    "@1",
		WindowIndex: 0,
		WindowName:  "dev",
		PaneID:      "%5",
		PanePID:     8800,
		CurrentPath: "/workspace/demo",
	}

	// Scan 1 (priming): pane is actively working (USER_INPUT + spinner).
	p1 := paneBase
	p1.AgyTurnState = "working"
	p1.AgyTurnMark = "agy:10:USER_INPUT:working"
	p1.AgyScreenActive = true
	matched := map[string]*convoProc{tmuxPaneMatchKey("777", "%5"): proc}
	tr.applyScan("main", "$1", "777", "", []tmuxPaneRecord{p1}, matched, nil, now.UnixMilli(), now, alloc)
	if tr.panes["%5"].status != herdr.StatusWorking {
		t.Fatalf("scan 1 status=%q, want StatusWorking", tr.panes["%5"].status)
	}

	// Scan 2: 429 occurred only in SQLite DB -> JSONL still says USER_INPUT "working",
	// but live screen is now an idle PromptModel box!
	p2 := paneBase
	p2.AgyTurnState = "working"
	p2.AgyTurnMark = "agy:10:USER_INPUT:working"
	p2.AgyScreenIdle = true
	res2 := tr.applyScan("main", "$1", "777", "", []tmuxPaneRecord{p2}, matched, nil, now.Add(2*time.Second).UnixMilli(), now.Add(2*time.Second), alloc)
	if tr.panes["%5"].status != herdr.StatusDone {
		t.Fatalf("scan 2 status=%q, want StatusDone (left StatusWorking)", tr.panes["%5"].status)
	}
	if len(res2.agyErrProbes) != 1 {
		t.Fatalf("scan 2 agyErrProbes=%d, want 1", len(res2.agyErrProbes))
	}
	pr := res2.agyErrProbes[0]
	if pr.logPath != logPath || pr.sid != sid || pr.paneID != "%5" {
		t.Fatalf("probe did not reuse verified proc.log/sid: %+v", pr)
	}

	// Scan 3 (1s later, within throttle interval): must NOT spam duplicate probes!
	res3 := tr.applyScan("main", "$1", "777", "", []tmuxPaneRecord{p2}, matched, nil, now.Add(3*time.Second).UnixMilli(), now.Add(3*time.Second), alloc)
	if len(res3.agyErrProbes) != 0 {
		t.Fatalf("scan 3 within throttle interval emitted %d probes, want 0", len(res3.agyErrProbes))
	}

	// P1-5 Round 2: fresh cached idle convoStatus on a new round (no working->done transition)
	// with JSONL working + live AgyScreenIdle=true MUST still trigger throttled agyErrProbes!
	trIdleCache := &tmuxSessionTracker{panes: map[string]*tmuxPaneState{}}
	trIdleCache.panes["%5"] = &tmuxPaneState{
		occupantID:  tmuxOccupantID(proc),
		agent:       "agy",
		pid:         proc.pid,
		start:       proc.start,
		sid:         sid,
		agyLogPath:  logPath,
		status:      herdr.StatusIdle,
		round:       2,
		convoStatus: "idle",
		convoAt:     now.Add(-1 * time.Second),
		convoPID:    proc.pid,
		convoStart:  proc.start,
	}
	resIdleCache := trIdleCache.applyScan("main", "$1", "777", "", []tmuxPaneRecord{p2}, matched, nil, now.UnixMilli(), now, alloc)
	if len(resIdleCache.agyErrProbes) != 1 {
		t.Fatalf("P1-5 fresh idle cache scan emitted %d probes, want 1", len(resIdleCache.agyErrProbes))
	}

	// Verify Server.agyTurnOutcomeForPaneWithLog directly reuses proc.log/sid
	// even when NO chat tab (s.convos) and NO herdr lineage exist!
	var gotHookLog, gotHookSID string
	prevHook := agyTurnOutcomeLogHook
	agyTurnOutcomeLogHook = func(_ *term.Session, lp, id string) (turnOutcome, bool) {
		gotHookLog = lp
		gotHookSID = id
		return turnOutcome{failKind: "rate_limit", hasUserTurn: true}, true
	}
	t.Cleanup(func() { agyTurnOutcomeLogHook = prevHook })

	srv := &Server{}
	outcome := srv.agyTurnOutcomeForPaneWithLog(nil, pr.pane, pr.logPath, pr.sid)
	if outcome.failKind != "rate_limit" || gotHookLog != logPath || gotHookSID != sid {
		t.Fatalf("agyTurnOutcomeForPaneWithLog = (%+v, log=%q, sid=%q), want rate_limit with reused proc.log/sid", outcome, gotHookLog, gotHookSID)
	}

	// Apply probe result with strict (occID, sid, round, seq) check -> lights up badge!
	ps := tr.panes["%5"]
	ps.agyFailedSeq++
	seq := ps.agyFailedSeq
	b, changed := tr.applyAgyTurnErrorLocked("%5", ps.occupantID, ps.sid, ps.round, seq, outcome.failKind)
	if !changed || len(b) == 0 {
		t.Fatal("applyAgyTurnErrorLocked did not light up rate_limit badge")
	}
	var sum tmuxSummary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Workspaces[0].Agents[0].Failed != "rate_limit" {
		t.Fatalf("tmux summary Failed=%q, want rate_limit", sum.Workspaces[0].Agents[0].Failed)
	}
}
