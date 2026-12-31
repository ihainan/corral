package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

func TestAgyBlockersContractNuxResizeAndSubagentGuard(t *testing.T) {
	t.Run("nuxCard_decoupled_from_blocking_picker_and_resize_mismatch_detected", func(t *testing.T) {
		r79 := strings.Repeat("─", 79)
		r80 := strings.Repeat("─", 80)
		nuxTransient := strings.Join([]string{
			"┃ Introducing Gemini Helium",
			"┃ Fast reasoning for coding tasks",
			"┃ esc to dismiss",
			"",
			r79,
			"> ",
			r79,
			"? for shortcuts   auto · Gemini Carbon · high",
		}, "\n")
		// At liveCols=80 with 79-col rule, box fails to parse -> resize mismatch MUST be detected,
		// and nuxCard's "┃ esc to dismiss" MUST NOT misclassify as errAgyPicker!
		if !agyHasResizeColMismatch([]byte(nuxTransient), 80) {
			t.Fatal("expected agyHasResizeColMismatch=true for 79-col rule at liveCols=80")
		}
		_, plainLines := splitAgyScreenLines(nuxTransient)
		if err := agyNotBoxedErr(plainLines); err == errAgyPicker {
			t.Fatalf("nuxCard must NOT be misclassified as errAgyPicker, got %v", err)
		}
		// Once redrawn at 80 cols, box parses cleanly and resize mismatch clears.
		nuxAligned := strings.ReplaceAll(nuxTransient, r79, r80)
		if agyHasResizeColMismatch([]byte(nuxAligned), 80) {
			t.Fatal("expected agyHasResizeColMismatch=false when rule matches liveCols=80")
		}
		if sb := inspectScreenBlockerWithCols("agy", nuxAligned, false, 80); sb.Code != "" {
			t.Fatalf("aligned nuxCard + empty input box should be clear, got %+v", sb)
		}
	})

	t.Run("workspace_trust_blocker_fields_and_shell_awk_parity", func(t *testing.T) {
		trustScr := strings.Join([]string{
			"Accessing workspace: /home/user/shared/Projects/AI/corral",
			"",
			"Do you trust the contents of this project?",
			"",
			"  > Yes, I trust this folder",
			"    No, exit",
			"",
			"↑/↓ Navigate · enter Confirm",
		}, "\n") + "\n"
		info, ok := convo.ParseAgyWorkspaceTrust(trustScr)
		if !ok {
			t.Fatal("ParseAgyWorkspaceTrust failed")
		}
		sb := inspectScreenBlockerWithCols("agy", trustScr, false, 80)
		if sb.Code != "workspace_trust" || sb.WorkspacePath != info.WorkspacePath || sb.TrustDigest != info.Digest || sb.ScreenDigest != info.Digest {
			t.Fatalf("inspectScreenBlocker(workspace_trust) = %+v, want path=%q digest=%q", sb, info.WorkspacePath, info.Digest)
		}

		// Verify SSH agyTrustPipe produces the EXACT same selected_index and 16-hex SHA-256 digest
		// across standard, narrow 47-col status bar, no-blank-line option, and space-wrapped path cases!
		trustParityCases := []struct {
			name     string
			scr      string
			wantPath string
		}{
			{"standard_80col", trustScr, "/home/user/shared/Projects/AI/corral"},
			{
				name: "narrow_47col_model_status_bar",
				scr: strings.Join([]string{
					"Accessing workspace:",
					"",
					"/tmp/agy-dbg-179",
					"7844692",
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
					"                      Gemini Hydrogen · medium",
				}, "\n") + "\n",
				wantPath: "/tmp/agy-dbg-1797844692",
			},
			{
				name: "narrow_47col_wrapped_status_bar",
				scr: strings.Join([]string{
					"Accessing workspace:",
					"",
					"/tmp/agy-dbg-1797844692",
					"",
					"Do you trust the contents of this project?",
					"> Yes, I trust this folder",
					"  No, exit",
					"  ↑/↓ Navigate · enter Confirm",
					"                      Gemini Hydrogen ·",
					"  medium",
				}, "\n") + "\n",
				wantPath: "/tmp/agy-dbg-1797844692",
			},
			{
				name: "space_wrapped_path_and_no_blank_line_before_option",
				scr: strings.Join([]string{
					"Accessing workspace: /work/My",
					" Project",
					"Do you trust the contents of this project?",
					"  > Yes, I trust this folder",
					"    No, exit",
					"↑/↓ Navigate · enter Confirm",
				}, "\n") + "\n",
				wantPath: "/work/My Project",
			},
		}
		for _, tc := range trustParityCases {
			t.Run(tc.name, func(t *testing.T) {
				gi, gok := convo.ParseAgyWorkspaceTrust(tc.scr)
				if !gok || gi.WorkspacePath != tc.wantPath {
					t.Fatalf("Go ParseAgyWorkspaceTrust(%s): ok=%v info=%+v, want path=%q", tc.name, gok, gi, tc.wantPath)
				}
				shCmd := exec.Command("sh", "-c", "out=$("+agyTrustPipe+") || exit 1; sel=$(printf '%s\n' \"$out\" | sed -n '1p'); pth=$(printf '%s\n' \"$out\" | sed -n '3p'); dig=$(printf '%s\n' \"$out\" | sed '1d' | sha256sum | cut -c1-16); printf '%s|%s|%s' \"$sel\" \"$pth\" \"$dig\"")
				shCmd.Stdin = strings.NewReader(tc.scr)
				out, err := shCmd.CombinedOutput()
				if err != nil {
					t.Fatalf("agyTrustPipe(%s) failed: %v\n%s", tc.name, err, string(out))
				}
				want := "0|" + tc.wantPath + "|" + gi.Digest
				if strings.TrimSpace(string(out)) != want {
					t.Fatalf("agyTrustPipe(%s) = %q, want %q", tc.name, strings.TrimSpace(string(out)), want)
				}
			})
		}
	})

	t.Run("survey_digest16_go_and_shell_parity", func(t *testing.T) {
		base := "\x1b[1mRun (gh pr merge 214) (ctrl+o to expand)\x1b[0m\n\nHow's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n\nesc to cancel   auto · Gemini Carbon · high\n"
		runShellDig := func(s string) string {
			t.Helper()
			shCmd := exec.Command("sh", "-c", agyScreenDigest16Pipe)
			shCmd.Stdin = strings.NewReader(s)
			out, err := shCmd.CombinedOutput()
			if err != nil {
				t.Fatalf("agyScreenDigest16Pipe failed: %v\n%s", err, string(out))
			}
			return strings.TrimSpace(string(out))
		}
		goDig := agyScreenDigest16([]byte(base))
		if !hex16Digest.MatchString(goDig) {
			t.Fatalf("goDig = %q, want 16-hex", goDig)
		}
		if got := runShellDig(base); got != goDig {
			t.Fatalf("agyScreenDigest16Pipe = %q, want %q", got, goDig)
		}

		// Ticking active-item elapsed timers, bracketed wall-clock timers, and
		// leading spinners + parenthesized durations MUST remain steady in BOTH Go and Shell.
		tickPairs := []struct {
			name string
			a    string
			b    string
		}{
			{
				name: "agent_elapsed_dot_duration",
				a:    "  ● Agent(self: Worker)  Matrix review... · 5m12s\n" + base,
				b:    "  ● Agent(self: Worker)  Matrix review... · 5m13s\n" + base,
			},
			{
				name: "agent_hms_vs_s",
				a:    "  ● Agent(self: Worker)  Matrix review... · 1h 2m 3s\n" + base,
				b:    "  ● Agent(self: Worker)  Matrix review... · 12s\n" + base,
			},
			{
				name: "bracketed_timer_row",
				a:    "  ● [20:38:04] 4m timer running\n" + base,
				b:    "  ● [20:38:05] 3m59s timer running\n" + base,
			},
			{
				name: "spinner_and_paren_duration",
				a:    "  ⠋ Working (12s)\n" + base,
				b:    "  ⠙ Working (13s)\n" + base,
			},
		}
		for _, tc := range tickPairs {
			ga := agyScreenDigest16([]byte(tc.a))
			gb := agyScreenDigest16([]byte(tc.b))
			sa := runShellDig(tc.a)
			sb := runShellDig(tc.b)
			if ga != gb || ga != sa || gb != sb {
				t.Fatalf("%s parity/stability failed: go=(%q,%q) sh=(%q,%q)", tc.name, ga, gb, sa, sb)
			}
		}
	})

	t.Run("proactive_feedback_in_herdr_screen_response", func(t *testing.T) {
		surveyWithCancel := strings.Join([]string{
			"Run (gh pr merge 214) (ctrl+o to expand)",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"esc to cancel   auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
		}, "\n")
		h, admin, _, base, _ := setupHerdrAgyEnv(t, surveyWithCancel, func() []byte { return nil })
		_ = h
		res := admin.do("GET", base+"/screen", nil)
		if res.Status != 200 {
			t.Fatalf("GET /screen status=%d body=%s", res.Status, string(res.Body))
		}
		body := res.json()
		if body["waiting"] != false || body["proactive_feedback"] != true {
			t.Fatalf("expected waiting=false + proactive_feedback=true, got %v", body)
		}
		if body["screen_not_ready"] == true {
			t.Fatalf("survey screen must NOT set screen_not_ready=true, got %v", body)
		}
		if sd, _ := body["survey_digest"].(string); !hex16Digest.MatchString(sd) {
			t.Fatalf("survey_digest=%q, want 16-hex", sd)
		}
	})

	t.Run("subagent_approval_card_rejected_on_awk_guard_and_go", func(t *testing.T) {
		cases := []struct {
			name string
			scr  string
		}{
			{"no_cursor_hint", "Subagent Researcher wants to run command\n  ls -la\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n"},
			{"wrapped_hint", "│ Subagent Coder needs │\n│ approval             │\n│ ↑/↓ navigate · 1-3   │\n│ select · enter confirm · esc deny │\n"},
			{"truncated_confirm", "Subagent Researcher\n↑/↓ navigate · 1-3 select · enter confirm\n"},
		}
		for _, tc := range cases {
			if !agyHasSubagentApprovalOrUnboundApproval([]byte(tc.scr), 80) {
				t.Fatalf("Go agyHasSubagentApprovalOrUnboundApproval(%s) = false, want true", tc.name)
			}
			if agyEscPanelSafe([]byte(tc.scr), 80) {
				t.Fatalf("Go agyEscPanelSafe(%s) = true, want false", tc.name)
			}
			cmd := exec.Command("sh", "-c", strings.ReplaceAll(agyScreenGuardPipe, `awk "$@"`, "awk"))
			cmd.Stdin = strings.NewReader(tc.scr)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("AWK guard(%s) err: %v\n%s", tc.name, err, string(out))
			}
			if got := strings.TrimSpace(string(out)); got != "waiting" {
				t.Fatalf("AWK guard(%s) = %q, want waiting", tc.name, got)
			}
		}
	})

	t.Run("flexInt64_and_disallow_unknown_fields_json_contract", func(t *testing.T) {
		var r1 agyDismissSurveyReq
		if err := json.NewDecoder(strings.NewReader(`{"pane":"w1:p1","pid":100,"start":555,"session":"11111111-1111-4111-8111-111111111111","survey_digest":"0123456789abcdef"}`)).Decode(&r1); err != nil {
			t.Fatalf("numeric start + session decode failed: %v", err)
		}
		if r1.Start != 555 || agyReqSID(r1.ClaudeSession, r1.Session) != "11111111-1111-4111-8111-111111111111" {
			t.Fatalf("r1 = %+v", r1)
		}
		var r2 agyTrustReq
		dec := json.NewDecoder(strings.NewReader(`{"pane":"w1:p1","pid":100,"start":"777","claude_session":"11111111-1111-4111-8111-111111111111","workspace_path":"/ws","trust_digest":"0123456789abcdef","action":"trust"}`))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r2); err != nil {
			t.Fatalf("string start + claude_session decode failed: %v", err)
		}
		if r2.Start != 777 || r2.Action != "trust" {
			t.Fatalf("r2 = %+v", r2)
		}
	})

	t.Run("transcript_anti_echo_detection", func(t *testing.T) {
		cleanLog := []byte(`{"type":"PLANNER_RESPONSE","text":"Done! All tests pass."}` + "\n")
		if agyTranscriptContainsSurveyEcho(cleanLog) {
			t.Fatal("clean log should not trigger survey echo")
		}
		echoLog := []byte(`{"type":"PLANNER_RESPONSE","text":"Example:\nHow's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip"}` + "\n")
		if !agyTranscriptContainsSurveyEcho(echoLog) {
			t.Fatal("assistant log echoing survey lines MUST trigger survey echo refusal")
		}
		// P1-5: Multi-line wrapped survey options in assistant JSONL must match.
		wrappedEchoLog := []byte(`{"type":"PLANNER_RESPONSE","text":"How's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine\n[3] Bad  [0] Skip"}` + "\n")
		if !agyTranscriptContainsSurveyEcho(wrappedEchoLog) {
			t.Fatal("multi-line wrapped survey echo in transcript MUST trigger refusal")
		}
		// P1-5: >64 KiB truncated leading JSONL fragment must NOT be silently dropped.
		hugePrefix := strings.Repeat("x", 90*1024)
		truncFrag := []byte(hugePrefix + `How's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine\n[3] Bad  [0] Skip"}` + "\n")
		if !agyTranscriptContainsSurveyEcho(truncFrag) {
			t.Fatal("truncated >64 KiB JSONL fragment echoing survey MUST trigger refusal")
		}
	})

	t.Run("p0_1_dangling_fence_p1_6_draft_p0_4_approval_vs_survey_p1_2_wrapped_survey_p1_7_astop", func(t *testing.T) {
		r80 := strings.Repeat("─", 80)
		idleBox := r80 + "\n> \n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
		runGuard := func(scr string, boxed bool) string {
			t.Helper()
			awkExpr := strings.ReplaceAll(agyScreenGuardPipe, `awk "$@"`, "awk")
			if boxed {
				awkExpr = strings.ReplaceAll(agyScreenGuardPipe, `awk "$@"`, "awk -v boxed=1")
			}
			cmd := exec.Command("sh", "-c", awkExpr)
			cmd.Stdin = strings.NewReader(scr)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("AWK guard err=%v\n%s", err, string(out))
			}
			return strings.TrimSpace(string(out))
		}

		// P0-1: Dangling closing fence at top of 90-line rolling buffer MUST NOT hide subagentApprovalCard.
		danglingFenceCard := "```\nSome prior output\n╭─ Subagent approval ───────────────╮\n│ ↑/↓ navigate · 1-3 select · enter confirm · esc deny │\n╰───────────────────────────────────╯\n" + idleBox
		if !agyHasSubagentApprovalOrUnboundApproval([]byte(danglingFenceCard), 80) {
			t.Fatal("P0-1 Go: dangling top fence must NOT blind subagentApprovalCard")
		}
		if got := runGuard(danglingFenceCard, true); got != "waiting" {
			t.Fatalf("P0-1 AWK: dangling top fence got %q, want waiting", got)
		}

		// P0-1 r2: Orphan ~~~ above card + ~~~ inside box draft MUST NOT pair across boxTop to hide card!
		orphanTildeDraftCard := "~~~\n╭─ Subagent approval ───────────────╮\n│ ↑/↓ navigate · 1-3 select · enter confirm · esc deny │\n╰───────────────────────────────────╯\n" + r80 + "\n> sample\n  ~~~\n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
		if !agyHasSubagentApprovalOrUnboundApproval([]byte(orphanTildeDraftCard), 80) {
			t.Fatal("P0-1 r2 Go: orphan ~~~ above + ~~~ inside box draft MUST still detect subagentApprovalCard")
		}
		if _, okBox := agyBoxWithCols([]byte(orphanTildeDraftCard), 80); okBox {
			t.Fatal("P0-1 r2 Go: agyBoxWithCols MUST refuse when subagentApprovalCard sits above box")
		}
		if got := runGuard(orphanTildeDraftCard, true); got != "waiting" {
			t.Fatalf("P0-1 r2 AWK guard: got %q, want waiting", got)
		}
		boxCmdR2 := exec.Command("sh", "-c", agyBoxPipe)
		boxCmdR2.Env = append(boxCmdR2.Environ(), "pcols=80")
		boxCmdR2.Stdin = strings.NewReader(orphanTildeDraftCard)
		if boxOutR2, err := boxCmdR2.CombinedOutput(); err != nil || len(bytes.TrimSpace(boxOutR2)) != 0 {
			t.Fatalf("P0-1 r2 AWK agyBoxPipe must return empty (refused), got err=%v out=%q", err, string(boxOutR2))
		}

		// P0-4 r2: Ordinary unbound tool approval above input box MUST also be rejected in Go + AWK!
		toolApprAboveBox := "Run this command?\n  rm -rf /tmp/demo\n› 1. Yes, run command\n  2. No, cancel\nEnter confirm · Esc cancel\n" + idleBox
		if !agyHasSubagentApprovalOrUnboundApproval([]byte(toolApprAboveBox), 80) {
			t.Fatal("P0-4 r2 Go: ordinary unbound tool approval above input box MUST return true")
		}
		if _, okBox := agyBoxWithCols([]byte(toolApprAboveBox), 80); okBox {
			t.Fatal("P0-4 r2 Go: agyBoxWithCols MUST refuse when ordinary tool approval sits above box")
		}
		if got := runGuard(toolApprAboveBox, true); got != "waiting" {
			t.Fatalf("P0-4 r2 AWK guard: got %q, want waiting", got)
		}
		boxCmdTool := exec.Command("sh", "-c", agyBoxPipe)
		boxCmdTool.Env = append(boxCmdTool.Environ(), "pcols=80")
		boxCmdTool.Stdin = strings.NewReader(toolApprAboveBox)
		if boxOutTool, err := boxCmdTool.CombinedOutput(); err != nil || len(bytes.TrimSpace(boxOutTool)) != 0 {
			t.Fatalf("P0-4 r2 AWK agyBoxPipe must return empty, got err=%v out=%q", err, string(boxOutTool))
		}

		// P1-6: User draft "Explain subagent approval" inside PromptModel MUST NOT trip approval guard.
		draftSubAppr := r80 + "\n> Explain subagent approval\n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
		if agyHasSubagentApprovalOrUnboundApproval([]byte(draftSubAppr), 80) {
			t.Fatal("P1-6 Go: input draft 'Explain subagent approval' must NOT trigger approval guard")
		}
		if got := runGuard(draftSubAppr, true); got == "waiting" {
			t.Fatalf("P1-6 AWK: input draft 'Explain subagent approval' must NOT return waiting")
		}

		// P1-6 r2: 3-divider ActiveItemsModel layout with "> esc deny" draft inside [div1..div2] MUST NOT be waiting!
		threeDivEscDenyDraft := r80 + "\n> esc deny\n" + r80 + "\n  ● Agent(research)  Running · 1m\n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
		if agyHasSubagentApprovalOrUnboundApproval([]byte(threeDivEscDenyDraft), 80) {
			t.Fatal("P1-6 r2 Go: 3-divider '> esc deny' draft must NOT trigger approval guard")
		}
		if got := runGuard(threeDivEscDenyDraft, true); got == "waiting" {
			t.Fatalf("P1-6 r2 AWK: 3-divider '> esc deny' draft must NOT return waiting")
		}

		// P1-9: Assistant prose indented continuation mentioning "Allow once" and "Deny"
		// MUST NOT trigger unbound approval lock; real unnumbered cursor approval MUST still block!
		asstProseAllowDeny := "● 权限设置说明\n  可选 Allow once 和 Deny 两项。\n" + idleBox
		if agyHasSubagentApprovalOrUnboundApproval([]byte(asstProseAllowDeny), 80) {
			t.Fatal("P1-9 Go: assistant prose mentioning Allow once & Deny must NOT trigger approval guard")
		}
		if _, okBox := agyBoxWithCols([]byte(asstProseAllowDeny), 80); !okBox {
			t.Fatal("P1-9 Go: agyBoxWithCols MUST parse empty input box below assistant prose mentioning Allow once & Deny")
		}
		if got := runGuard(asstProseAllowDeny, true); got != "dialog" {
			t.Fatalf("P1-9 AWK guard: assistant prose got %q, want dialog", got)
		}
		boxCmdProse := exec.Command("sh", "-c", agyBoxPipe)
		boxCmdProse.Env = append(boxCmdProse.Environ(), "pcols=80")
		boxCmdProse.Stdin = strings.NewReader(asstProseAllowDeny)
		if boxOutProse, err := boxCmdProse.CombinedOutput(); err != nil || len(bytes.TrimSpace(boxOutProse)) == 0 {
			t.Fatalf("P1-9 AWK agyBoxPipe MUST parse empty box below assistant prose, got err=%v out=%q", err, string(boxOutProse))
		}

		realCursorApprAbove := "Run this command?\n  > Yes, run command\n    No, cancel\nEnter confirm · Esc cancel\n" + idleBox
		if !agyHasSubagentApprovalOrUnboundApproval([]byte(realCursorApprAbove), 80) {
			t.Fatal("P1-9 Go: real unnumbered cursor tool approval above box MUST return true")
		}
		if _, okBox := agyBoxWithCols([]byte(realCursorApprAbove), 80); okBox {
			t.Fatal("P1-9 Go: agyBoxWithCols MUST reject real unnumbered cursor tool approval above box")
		}
		if got := runGuard(realCursorApprAbove, true); got != "waiting" {
			t.Fatalf("P1-9 AWK guard: real unnumbered cursor tool approval got %q, want waiting", got)
		}
		boxCmdReal := exec.Command("sh", "-c", agyBoxPipe)
		boxCmdReal.Env = append(boxCmdReal.Environ(), "pcols=80")
		boxCmdReal.Stdin = strings.NewReader(realCursorApprAbove)
		if boxOutReal, err := boxCmdReal.CombinedOutput(); err != nil || len(bytes.TrimSpace(boxOutReal)) != 0 {
			t.Fatalf("P1-9 AWK agyBoxPipe MUST return empty for real unnumbered cursor tool approval, got err=%v out=%q", err, string(boxOutReal))
		}

		// P1-7 r3: 3-divider ActiveItemsModel with finished background task row
		// ("● [00:01:02] Background tests finished" or indented / check mark) + stale esc to cancel
		// MUST return "dialog" (NOT "running") in SSH AWK (aligned with corrald)!
		for _, row := range []string{
			"● [00:01:02] Background tests finished",
			"  ● [00:01:02] Background tests finished",
			"  ✓ [00:01:02] Background tests passed",
			"  ✗ [00:01:02] Background tests failed",
		} {
			scrFin := r80 + "\n> \n" + r80 + "\n" + row + "\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"
			if got := runGuard(scrFin, true); got != "dialog" {
				t.Fatalf("P1-7 r3 AWK (%q): got %q, want dialog", row, got)
			}
		}
		scrActiveBg := r80 + "\n> \n" + r80 + "\n  ⠋ [00:01:02] Running background tests\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"
		if got := runGuard(scrActiveBg, true); got != "running" {
			t.Fatalf("P1-7 r3 AWK active spinner bg task: got %q, want running", got)
		}

		// P0-4: Unbound tool approval above survey MUST beat survey in BOTH Go and AWK.
		apprPlusSurvey := strings.Join([]string{
			"Run this command?",
			"  rm -rf /tmp/demo",
			"› 1. Allow once",
			"  2. Deny",
			"Enter confirm · Esc cancel",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"? for shortcuts   auto · Gemini Carbon · high",
		}, "\n") + "\n"
		if !agyHasSubagentApprovalOrUnboundApproval([]byte(apprPlusSurvey), 80) {
			t.Fatal("P0-4 Go: unbound approval above survey MUST return true")
		}
		if _, _, _, okS := agyDetectFeedbackSurveyFromRaw([]byte(apprPlusSurvey), 80); okS {
			t.Fatal("P0-4 Go: survey detector MUST reject screen containing unbound tool approval")
		}
		if got := runGuard(apprPlusSurvey, false); got != "waiting" {
			t.Fatalf("P0-4 AWK: unbound approval above survey got %q, want waiting", got)
		}

		// P1-2: Narrow survey footer "accept edits · Gemini Carbon ·\nhigh" MUST be recognized by BOTH Go and AWK.
		narrowSurveyWrappedFooter := strings.Join([]string{
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"accept edits · Gemini Carbon ·",
			"high",
		}, "\n") + "\n"
		if _, _, _, okS := agyDetectFeedbackSurveyFromRaw([]byte(narrowSurveyWrappedFooter), 40); !okS {
			t.Fatal("P1-2 Go: narrow survey with wrapped effort footer must parse")
		}
		if got := runGuard(narrowSurveyWrappedFooter, false); got != "survey" {
			t.Fatalf("P1-2 AWK: narrow survey with wrapped effort footer got %q, want survey", got)
		}

		// P1-7: Completed "● Tests passed (4s)", "● Running tests is now complete.",
		// input draft "> timeout (4s)", and 3-divider draft "  ⠋ Thinking... (4s)" MUST NOT pass astop!
		for _, tc := range []struct {
			name string
			scr  string
		}{
			{"completed_assistant_4s", "● Tests passed (4s)\n" + r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"completed_assistant_running_prose", "● Running tests is now complete.\n" + r80 + "\n> \n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"draft_timeout_4s", r80 + "\n> timeout (4s)\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
			{"three_divider_draft_spinner", r80 + "\n> hello\n  ⠋ Thinking... (4s)\n" + r80 + "\n? for shortcuts\n" + r80 + "\nesc to cancel   auto · Gemini Carbon · high\n"},
		} {
			if got := runGuard(tc.scr, true); got == "running" {
				t.Fatalf("P1-7 AWK(%s): got running, want dialog (refused)", tc.name)
			}
		}
	})

	t.Run("p0_2_convoHerdrPanelKey_stale_agy_false_blocks_approval_and_verifies_live_fg", func(t *testing.T) {
		subApprScr := "Subagent Researcher wants to run shell command\n  rm -rf /tmp/x\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n"
		toolApprScr := "Run this command?\n  rm -rf /tmp/x\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n"
		h, admin, hd, _, id := setupHerdrAgyEnv(t, subApprScr, func() []byte { return nil })
		hd.mu.Lock()
		hd.paneCols = 80
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID: "w1:p1",
				ForegroundProcesses: []herdr.ProcessEntry{
					{PID: 501, Name: "agy", Cmdline: "agy"},
				},
			},
		}
		hd.mu.Unlock()
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, id)
		if err != nil {
			t.Fatal(err)
		}

		// Even with cached agy=false (e.g. pane just switched from Claude/shell to agy),
		// Esc and non-Esc keys on BOTH subagentApprovalCard and unbound tool approval MUST be blocked (0 keys).
		for _, tc := range []struct {
			name string
			scr  string
			key  string
		}{
			{"stale_cache_subagent_esc", subApprScr, "esc"},
			{"stale_cache_subagent_digit", subApprScr, "1"},
			{"stale_cache_tool_appr_enter", toolApprScr, "enter"},
			{"stale_cache_tool_appr_esc", toolApprScr, "esc"},
		} {
			hd.setScreen(tc.scr)
			hd.setRecent(tc.scr)
			hd.mu.Lock()
			hd.sent = nil
			hd.mu.Unlock()
			rec := httptest.NewRecorder()
			outcome, reason := "", ""
			released := false
			handled := h.srv.convoHerdrPanelKey(rec, context.Background(), sess, "w1:p1", hd.path, true, false, false, tc.key, lookDigest([]byte(tc.scr)), 0, 0, &outcome, &reason, func() { released = true })
			hd.mu.Lock()
			sentN := len(hd.sent)
			hd.mu.Unlock()
			if !handled || rec.Code != http.StatusConflict || !released || sentN != 0 {
				t.Fatalf("P0-2 %s: handled=%v code=%d reason=%q released=%v sent=%d", tc.name, handled, rec.Code, reason, released, sentN)
			}
		}

		// P0-2 r2: When cached agy=false and pane.process_info returns an empty
		// ForegroundProcesses list, convoHerdrPanelKey MUST probe host /proc:
		//   - probe reports otherfg=agy -> block approval with 409 (0 keys);
		//   - probe reports noProc / unknown -> return handled=false without calling release().
		hd.mu.Lock()
		hd.procInfo["w1:p1"] = herdr.PaneProcessInfoResult{PaneID: "w1:p1", ForegroundProcesses: nil}
		hd.sent = nil
		hd.mu.Unlock()
		hd.setScreen(toolApprScr)
		hd.setRecent(toolApprScr)

		notifyTimingMu.Lock()
		origProbeHook := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{probed: true, otherFGAgent: "agy", otherFGPID: 501, otherFGStart: 601}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = origProbeHook
			notifyTimingMu.Unlock()
		})
		recProbeAgy := httptest.NewRecorder()
		outcome, reason := "", ""
		released := false
		handled := h.srv.convoHerdrPanelKey(recProbeAgy, context.Background(), sess, "w1:p1", hd.path, true, false, false, "enter", lookDigest([]byte(toolApprScr)), 0, 0, &outcome, &reason, func() { released = true })
		hd.mu.Lock()
		sentN := len(hd.sent)
		hd.mu.Unlock()
		if !handled || recProbeAgy.Code != http.StatusConflict || !released || sentN != 0 {
			t.Fatalf("P0-2 r2 empty procInfo + /proc=agy: handled=%v code=%d reason=%q released=%v sent=%d", handled, recProbeAgy.Code, reason, released, sentN)
		}

		notifyTimingMu.Lock()
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, _, _, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{probed: true, noProc: true}, true
		}
		notifyTimingMu.Unlock()
		recNoProc := httptest.NewRecorder()
		outcome, reason = "", ""
		released = false
		handled = h.srv.convoHerdrPanelKey(recNoProc, context.Background(), sess, "w1:p1", hd.path, true, false, false, "enter", lookDigest([]byte(toolApprScr)), 0, 0, &outcome, &reason, func() { released = true })
		hd.mu.Lock()
		sentN = len(hd.sent)
		hd.mu.Unlock()
		if handled || released || sentN != 0 {
			t.Fatalf("P0-2 r2 empty procInfo + /proc=noProc must fallback (handled=false, released=false, sent=0): got handled=%v released=%v sent=%d", handled, released, sentN)
		}
	})

	t.Run("p1_8_screen_subview_split_pid_start_and_mandatory_pid_start_on_actions", func(t *testing.T) {
		subDetailScr := "Viewing subagent (research-1)\n  reading files...\nesc to return · ctrl+o\n"
		transcriptScr := "Transcript · (1–20 of 50 lines)\n  ● Done.\nctrl+o to return · ↑/↓ scroll\n"
		botListScr := "Trajectory — Codebase Researcher\nRead-only trajectory view\nuse /bots to return\n"

		for _, tc := range []struct {
			name         string
			scr          string
			wantReason   string
			wantDigest16 bool
		}{
			{"subagent_detail_has_screen_digest", subDetailScr, "subagent_detail", true},
			{"transcript_view_has_screen_digest", transcriptScr, "transcript_view", true},
			{"subagent_view_bot_list_no_screen_digest", botListScr, "subagent_view", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, admin, _, base, _ := setupHerdrAgyEnv(t, tc.scr, func() []byte { return nil })
				res := admin.do("GET", base+"/screen", nil)
				if res.Status != 200 {
					t.Fatalf("GET /screen status=%d body=%s", res.Status, string(res.Body))
				}
				body := res.json()
				if body["approval_readonly"] != true || body["approval_readonly_reason"] != tc.wantReason {
					t.Fatalf("got readonly=%v reason=%v, want true/%q (body=%v)", body["approval_readonly"], body["approval_readonly_reason"], tc.wantReason, body)
				}
				sd, hasSD := body["screen_digest"].(string)
				if tc.wantDigest16 {
					if !hasSD || !hex16Digest.MatchString(sd) {
						t.Fatalf("expected 16-hex screen_digest for %s, got %v", tc.name, body["screen_digest"])
					}
				} else if hasSD && sd != "" {
					t.Fatalf("did not expect screen_digest for %s, got %q", tc.name, sd)
				}
				if pidF, _ := body["pid"].(float64); pidF <= 0 {
					t.Fatalf("expected pid > 0 in /screen response, got %v", body["pid"])
				}
				if startF, _ := body["start"].(float64); startF <= 0 {
					t.Fatalf("expected start > 0 in /screen response, got %v", body["start"])
				}
				if sessS, _ := body["session"].(string); sessS == "" {
					t.Fatalf("expected non-empty session in /screen response, got %v", body["session"])
				}
			})
		}

		// P1-8 r3 end-to-end: herdr has NO cached AgentSession, host agy process has a real SID:
		// 1) GET /herdr/panes/w1:p1/screen backfills the real verified session SID via refreshAgyPaneBinding;
		// 2) POST /conversation/close-dialog using /screen's fields returns 200 OK and sends 1 esc;
		// 3) POST /conversation/close-dialog with empty/zero session (stale pre-session snapshot) STILL
		//    returns 200 OK and sends 1 esc (passing real SID to host gate);
		// 4) POST /conversation/close-dialog with a DIFFERENT non-zero UUID STILL returns 409 agent_changed (0 keys).
		t.Run("p1_8_e2e_uncached_herdr_session_screen_and_close_dialog", func(t *testing.T) {
			const realSID = "11111111-1111-4111-8111-111111111111"
			const otherSID = "22222222-2222-4222-8222-222222222222"
			wantDig16 := agyScreenDigest16([]byte(subDetailScr))

			h2 := newHarness(t)
			admin2 := h2.admin()
			hd2 := newFakeHerdr(t)
			hd2.setScreen(subDetailScr)
			hd2.setRecent(subDetailScr)
			hd2.mu.Lock()
			hd2.paneCols = 80
			// Deliberately omit agent_session in herdr snapshot!
			hd2.panes = []any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle", "cwd": "/repo"}}
			hd2.agents = hd2.panes
			hd2.procInfo = map[string]herdr.PaneProcessInfoResult{
				"w1:p1": {
					PaneID:              "w1:p1",
					ShellPID:            50,
					ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy", Cmdline: "agy"}},
				},
			}
			hd2.mu.Unlock()

			locateOut := convoRec(
				"pid=501", "start=601", "fg=1", "procstart=601", "sid="+realSID,
				"log=/home/user/.gemini/antigravity-cli/brain/"+realSID+"/.system_generated/logs/transcript_full.jsonl",
				"anc=50:zsh,40:herdr,", "agent=agy",
				"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd2.path,
			)
			id2 := herdrExecEnv(t, h2, admin2, hd2, t.TempDir(), func(cmd string) func(ssh.Channel) {
				if strings.Contains(cmd, "'tree:50:501'") || strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
					return sshExecReply(locateOut, 0)
				}
				if strings.Contains(cmd, "'aescp:"+wantDig16+"'") {
					return func(ch ssh.Channel) {
						if !strings.Contains(cmd, "'"+realSID+"'") || !strings.Contains(cmd, "'esc'") {
							_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 23})
							return
						}
						if c, err := net.Dial("unix", hd2.path); err == nil {
							_, _ = c.Write([]byte(`{"id":"1","method":"pane.send_keys","params":{"pane_id":"w1:p1","keys":["esc"]}}` + "\n"))
							_, _ = bufio.NewReader(c).ReadBytes('\n')
							_ = c.Close()
						}
						_ = ch.CloseWrite()
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				return nil
			})
			eventually(t, "herdr agy pane discovered", func() bool {
				hp, ok := h2.srv.herdrSocks.paneOf(id2, "w1:p1")
				return ok && hp.Agent == "agy" && hp.AgentSession == nil
			})

			// 1) GET /screen backfills realSID even though herdr snapshot has AgentSession == nil.
			resScr := admin2.do("GET", "/api/sessions/"+id2+"/herdr/panes/w1:p1/screen", nil)
			if resScr.Status != http.StatusOK {
				t.Fatalf("GET /screen status=%d body=%s", resScr.Status, string(resScr.Body))
			}
			scrBody := resScr.json()
			if scrBody["session"] != realSID {
				t.Fatalf("GET /screen did not backfill realSID: got session=%v, want %q (body=%v)", scrBody["session"], realSID, scrBody)
			}
			if scrBody["screen_digest"] != wantDig16 {
				t.Fatalf("GET /screen screen_digest=%v, want %q", scrBody["screen_digest"], wantDig16)
			}

			// 2) POST /conversation/close-dialog with /screen's fields -> 200 OK + 1 esc!
			resClose1 := admin2.do("POST", "/api/sessions/"+id2+"/conversation/close-dialog", map[string]any{
				"pane": "w1:p1", "pid": scrBody["pid"], "start": scrBody["start"], "session": scrBody["session"], "screen_digest": scrBody["screen_digest"],
			})
			if resClose1.Status != http.StatusOK {
				t.Fatalf("close-dialog with backfilled SID: status=%d body=%s, want 200", resClose1.Status, string(resClose1.Body))
			}
			if got := hd2.typed(); len(got) != 1 {
				t.Fatalf("close-dialog (backfilled SID) sent %d events, want 1 esc (%v)", len(got), got)
			} else if ks, _ := got[0]["keys"].([]any); len(ks) != 1 || ks[0] != "esc" {
				t.Fatalf("close-dialog (backfilled SID) keys=%v, want [esc]", ks)
			}

			// 3) POST /conversation/close-dialog with empty/zero session (pre-session snapshot) -> STILL 200 OK + 1 esc!
			hd2.mu.Lock()
			hd2.sent = nil
			hd2.mu.Unlock()
			resCloseZero := admin2.do("POST", "/api/sessions/"+id2+"/conversation/close-dialog", map[string]any{
				"pane": "w1:p1", "pid": 501, "start": 601, "session": "", "screen_digest": wantDig16,
			})
			if resCloseZero.Status != http.StatusOK {
				t.Fatalf("close-dialog with empty/zero session -> real front.sid: status=%d body=%s, want 200", resCloseZero.Status, string(resCloseZero.Body))
			}
			if got := hd2.typed(); len(got) != 1 {
				t.Fatalf("close-dialog (zero session) sent %d events, want 1 esc (%v)", len(got), got)
			} else if ks, _ := got[0]["keys"].([]any); len(ks) != 1 || ks[0] != "esc" {
				t.Fatalf("close-dialog (zero session) keys=%v, want [esc]", ks)
			}

			// 4) POST /conversation/close-dialog with a DIFFERENT non-zero UUID -> 409 agent_changed + 0 keys!
			hd2.mu.Lock()
			hd2.sent = nil
			hd2.mu.Unlock()
			resCloseOther := admin2.do("POST", "/api/sessions/"+id2+"/conversation/close-dialog", map[string]any{
				"pane": "w1:p1", "pid": 501, "start": 601, "session": otherSID, "screen_digest": wantDig16,
			})
			if resCloseOther.Status != http.StatusConflict || resCloseOther.code() != "agent_changed" {
				t.Fatalf("close-dialog with mismatched non-zero SID: status=%d code=%q body=%s, want 409 agent_changed", resCloseOther.Status, resCloseOther.code(), string(resCloseOther.Body))
			}
			if got := hd2.typed(); len(got) != 0 {
				t.Fatalf("close-dialog (mismatched SID) must send 0 keys, got %v", got)
			}
		})

		// Mandatory (pid, start) enforcement on agy-trust and agy-dismiss-survey: missing pid/start MUST return 400!
		_, admin, _, _, id := setupHerdrAgyEnv(t, subDetailScr, func() []byte { return nil })
		resTrustNoPID := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-trust", map[string]any{
			"pane": "w1:p1", "workspace_path": "/workspace/demo", "trust_digest": "0123456789abcdef", "action": "trust",
		})
		if resTrustNoPID.Status != http.StatusBadRequest {
			t.Fatalf("agy-trust without pid/start: status=%d body=%s, want 400", resTrustNoPID.Status, string(resTrustNoPID.Body))
		}
		resSurveyNoStart := admin.do("POST", "/api/sessions/"+id+"/conversation/agy-dismiss-survey", map[string]any{
			"pane": "w1:p1", "pid": 501, "survey_digest": "0123456789abcdef",
		})
		if resSurveyNoStart.Status != http.StatusBadRequest {
			t.Fatalf("agy-dismiss-survey without start: status=%d body=%s, want 400", resSurveyNoStart.Status, string(resSurveyNoStart.Body))
		}

		// Survey endpoint accepts explicit choice "1", "2", "3", defaults "" -> "0", and rejects invalid "4".
		t.Run("agy_dismiss_survey_4_choices_and_validation", func(t *testing.T) {
			surveyScr := strings.Join([]string{
				"How's the CLI experience so far? Help us improve:",
				"[1] Good  [2] Fine  [3] Bad  [0] Skip",
				"",
				"? for shortcuts   auto · Gemini Carbon · high",
			}, "\n") + "\n"
			surveyDig16 := agyScreenDigest16([]byte(surveyScr))

			hS := newHarness(t)
			adminS := hS.admin()
			hdS := newFakeHerdr(t)
			hdS.setScreen(surveyScr)
			hdS.setRecent(surveyScr)
			hdS.mu.Lock()
			hdS.paneCols = 80
			hdS.panes = []any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle", "cwd": "/repo"}}
			hdS.agents = hdS.panes
			hdS.procInfo = map[string]herdr.PaneProcessInfoResult{
				"w1:p1": {
					PaneID:              "w1:p1",
					ShellPID:            50,
					ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy", Cmdline: "agy"}},
				},
			}
			hdS.mu.Unlock()

			locateOut := convoRec(
				"pid=501", "start=601", "fg=1", "procstart=601", "sid="+convoNoSession,
				"anc=50:zsh,40:herdr,", "agent=agy",
				"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hdS.path,
			)
			var sentChoices []string
			idS := herdrExecEnv(t, hS, adminS, hdS, t.TempDir(), func(cmd string) func(ssh.Channel) {
				if strings.Contains(cmd, "'tree:50:501'") || strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
					return sshExecReply(locateOut, 0)
				}
				if strings.Contains(cmd, "'asurvey:"+surveyDig16+"'") {
					return func(ch ssh.Channel) {
						// Extract trailing key arg ('0'|'1'|'2'|'3') from shell invocation.
						for _, chKey := range []string{"0", "1", "2", "3"} {
							if strings.HasSuffix(strings.TrimSpace(cmd), " '"+chKey+"'") {
								hdS.mu.Lock()
								sentChoices = append(sentChoices, chKey)
								hdS.mu.Unlock()
								_ = ch.CloseWrite()
								_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
						}
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 4})
					}
				}
				return nil
			})
			eventually(t, "herdr agy survey pane discovered", func() bool {
				hp, ok := hS.srv.herdrSocks.paneOf(idS, "w1:p1")
				return ok && hp.Agent == "agy"
			})

			for _, tc := range []struct {
				name       string
				choice     string
				omitChoice bool
				wantChoice string
			}{
				{"explicit_good_1", "1", false, "1"},
				{"explicit_fine_2", "2", false, "2"},
				{"explicit_bad_3", "3", false, "3"},
				{"empty_defaults_to_0", "", false, "0"},
				{"omitted_defaults_to_0", "", true, "0"},
			} {
				hdS.mu.Lock()
				sentChoices = nil
				hdS.mu.Unlock()
				payload := map[string]any{
					"pane": "w1:p1", "pid": 501, "start": 601, "survey_digest": surveyDig16,
				}
				if !tc.omitChoice {
					payload["choice"] = tc.choice
				}
				res := adminS.do("POST", "/api/sessions/"+idS+"/conversation/agy-dismiss-survey", payload)
				if res.Status != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s, want 200", tc.name, res.Status, string(res.Body))
				}
				body := res.json()
				if body["ok"] != true || body["choice"] != tc.wantChoice {
					t.Fatalf("%s: body=%v, want ok=true choice=%q", tc.name, body, tc.wantChoice)
				}
				hdS.mu.Lock()
				got := append([]string(nil), sentChoices...)
				hdS.mu.Unlock()
				if len(got) != 1 || got[0] != tc.wantChoice {
					t.Fatalf("%s: sentChoices=%v, want [%q]", tc.name, got, tc.wantChoice)
				}
			}

			// Invalid choice "4", "y", and "00" MUST return 400 Bad Request with 0 keys sent.
			for _, badChoice := range []string{"4", "y", "00"} {
				hdS.mu.Lock()
				sentChoices = nil
				hdS.mu.Unlock()
				resBad := adminS.do("POST", "/api/sessions/"+idS+"/conversation/agy-dismiss-survey", map[string]any{
					"pane": "w1:p1", "pid": 501, "start": 601, "survey_digest": surveyDig16, "choice": badChoice,
				})
				if resBad.Status != http.StatusBadRequest || resBad.code() != "bad_request" {
					t.Fatalf("invalid choice %q: status=%d code=%q body=%s, want 400 bad_request", badChoice, resBad.Status, resBad.code(), string(resBad.Body))
				}
				hdS.mu.Lock()
				got := append([]string(nil), sentChoices...)
				hdS.mu.Unlock()
				if len(got) != 0 {
					t.Fatalf("invalid choice %q must send 0 keys, got %v", badChoice, got)
				}
			}
		})

		// Survey dismissal succeeds on the first click even if scrollback above
		// the survey gained a new non-approval line since the client's
		// survey_digest was captured (gating host-side with the freshly verified
		// digest), while STILL returning 409 screen_changed with 0 keys when
		// replaced by an approval prompt or normal '>' input box.
		t.Run("agy_dismiss_survey_scrollback_growth_succeeds_and_replaced_screen_409", func(t *testing.T) {
			surveyOrig := strings.Join([]string{
				"Run (gh pr list) (ctrl+o to expand)",
				"",
				"How's the CLI experience so far? Help us improve:",
				"[1] Good  [2] Fine  [3] Bad  [0] Skip",
				"",
				"? for shortcuts   auto · Gemini Carbon · high",
			}, "\n") + "\n"
			surveyWithNewScrollback := "Background worker completed step 2.\n" + surveyOrig
			staleDig16 := agyScreenDigest16([]byte(surveyOrig))
			freshDig16 := agyScreenDigest16([]byte(surveyWithNewScrollback))
			if staleDig16 == freshDig16 {
				t.Fatalf("expected new scrollback line to change digest (%q)", staleDig16)
			}

			hS := newHarness(t)
			adminS := hS.admin()
			hdS := newFakeHerdr(t)
			hdS.setScreen(surveyWithNewScrollback)
			hdS.setRecent(surveyWithNewScrollback)
			hdS.mu.Lock()
			hdS.paneCols = 80
			hdS.panes = []any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle", "cwd": "/repo"}}
			hdS.agents = hdS.panes
			hdS.procInfo = map[string]herdr.PaneProcessInfoResult{
				"w1:p1": {
					PaneID:              "w1:p1",
					ShellPID:            50,
					ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy", Cmdline: "agy"}},
				},
			}
			hdS.mu.Unlock()

			locateOut := convoRec(
				"pid=501", "start=601", "fg=1", "procstart=601", "sid="+convoNoSession,
				"anc=50:zsh,40:herdr,", "agent=agy",
				"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hdS.path,
			)
			var seenGates []string
			idS := herdrExecEnv(t, hS, adminS, hdS, t.TempDir(), func(cmd string) func(ssh.Channel) {
				if strings.Contains(cmd, "'tree:50:501'") || strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
					return sshExecReply(locateOut, 0)
				}
				if strings.Contains(cmd, "'asurvey:") {
					return func(ch ssh.Channel) {
						hdS.mu.Lock()
						if strings.Contains(cmd, "'asurvey:"+freshDig16+"'") {
							seenGates = append(seenGates, "fresh")
						} else if strings.Contains(cmd, "'asurvey:"+staleDig16+"'") {
							seenGates = append(seenGates, "stale")
						} else {
							seenGates = append(seenGates, "other")
						}
						hdS.mu.Unlock()
						_ = ch.CloseWrite()
						_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					}
				}
				return nil
			})
			eventually(t, "herdr agy survey scrollback pane discovered", func() bool {
				hp, ok := hS.srv.herdrSocks.paneOf(idS, "w1:p1")
				return ok && hp.Agent == "agy"
			})

			// 1) Client sends staleDig16 after scrollback grew -> 200 OK using freshDig16 gate!
			resOK := adminS.do("POST", "/api/sessions/"+idS+"/conversation/agy-dismiss-survey", map[string]any{
				"pane": "w1:p1", "pid": 501, "start": 601, "survey_digest": staleDig16, "choice": "1",
			})
			if resOK.Status != http.StatusOK {
				t.Fatalf("scrollback growth dismiss: status=%d body=%s, want 200", resOK.Status, string(resOK.Body))
			}
			hdS.mu.Lock()
			gotGates := append([]string(nil), seenGates...)
			seenGates = nil
			hdS.mu.Unlock()
			if len(gotGates) != 1 || gotGates[0] != "fresh" {
				t.Fatalf("expected runGated to receive fresh asurvey digest, got %v", gotGates)
			}

			// 2) Replaced by an approval prompt -> 409 screen_changed + 0 keys!
			approvalScr := "Run this command?\n  rm -rf /tmp/x\n› 1. Allow once\n  2. Deny\nEnter confirm · Esc cancel\n"
			hdS.setScreen(approvalScr)
			hdS.setRecent(approvalScr)
			resAppr := adminS.do("POST", "/api/sessions/"+idS+"/conversation/agy-dismiss-survey", map[string]any{
				"pane": "w1:p1", "pid": 501, "start": 601, "survey_digest": freshDig16, "choice": "0",
			})
			if resAppr.Status != http.StatusConflict || resAppr.code() != "screen_changed" {
				t.Fatalf("replaced by approval: status=%d code=%q body=%s, want 409 screen_changed", resAppr.Status, resAppr.code(), string(resAppr.Body))
			}
			hdS.mu.Lock()
			nAppr := len(seenGates)
			hdS.mu.Unlock()
			if nAppr != 0 {
				t.Fatalf("replaced by approval must send 0 keys, got %d", nAppr)
			}

			// 3) Replaced by normal '>' input box -> 409 screen_changed + 0 keys!
			r80 := strings.Repeat("─", 80)
			normalBoxScr := r80 + "\n> \n" + r80 + "\n? for shortcuts   auto · Gemini Carbon · high\n"
			hdS.setScreen(normalBoxScr)
			hdS.setRecent(normalBoxScr)
			resBox := adminS.do("POST", "/api/sessions/"+idS+"/conversation/agy-dismiss-survey", map[string]any{
				"pane": "w1:p1", "pid": 501, "start": 601, "survey_digest": freshDig16, "choice": "0",
			})
			if resBox.Status != http.StatusConflict || resBox.code() != "screen_changed" {
				t.Fatalf("replaced by normal input box: status=%d code=%q body=%s, want 409 screen_changed", resBox.Status, resBox.code(), string(resBox.Body))
			}
			hdS.mu.Lock()
			nBox := len(seenGates)
			hdS.mu.Unlock()
			if nBox != 0 {
				t.Fatalf("replaced by normal input box must send 0 keys, got %d", nBox)
			}
		})
	})

	t.Run("convoHerdrPanelKey_rejects_subagent_approval_and_pid_mismatch", func(t *testing.T) {
		subApprScr := "Subagent Researcher wants to run shell command\n  rm -rf /tmp/x\n↑/↓ navigate · 1-3 select · enter confirm · esc deny\n"
		pickerScr := "Model Usage\n  Gemini Carbon  14%\n↑/↓ scroll · esc to close\n"
		h, admin, hd, _, id := setupHerdrAgyEnv(t, subApprScr, func() []byte { return nil })
		hd.mu.Lock()
		hd.paneCols = 80
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID: "w1:p1",
				ForegroundProcesses: []herdr.ProcessEntry{
					{PID: 501, Name: "agy", Cmdline: "agy"},
				},
			},
		}
		hd.mu.Unlock()
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, id)
		if err != nil {
			t.Fatal(err)
		}
		h.srv.locatedProcEverywhere(sess, "w1:p1", 501, 601, "agy", "11111111-1111-4111-8111-111111111111", "", "term-agy-p2", time.Now())

		// 1. Non-Esc key ("1", "enter", "down") and Esc on subagentApprovalCard MUST return 409 agent_waiting with 0 keys!
		for _, k := range []string{"1", "enter", "down", "esc"} {
			rec := httptest.NewRecorder()
			outcome, reason := "", ""
			released := false
			dig := lookDigest([]byte(subApprScr))
			handled := h.srv.convoHerdrPanelKey(rec, context.Background(), sess, "w1:p1", hd.path, false, true, false, k, dig, 501, 601, &outcome, &reason, func() { released = true })
			hd.mu.Lock()
			sentN := len(hd.sent)
			hd.mu.Unlock()
			if !handled || rec.Code != http.StatusConflict || reason != "agent_waiting" || !released || sentN != 0 {
				t.Fatalf("subagentApprovalCard key=%q: handled=%v code=%d reason=%q released=%v sent=%d", k, handled, rec.Code, reason, released, sentN)
			}
		}

		// 2. Valid picker with mismatched PID MUST return 409 agent_changed with 0 keys!
		hd.setScreen(pickerScr)
		hd.setRecent(pickerScr)
		hd.mu.Lock()
		hd.procInfo["w1:p1"] = herdr.PaneProcessInfoResult{
			PaneID: "w1:p1",
			ForegroundProcesses: []herdr.ProcessEntry{
				{PID: 8888, Name: "agy", Cmdline: "agy"},
			},
		}
		hd.mu.Unlock()
		rec := httptest.NewRecorder()
		outcome, reason := "", ""
		released := false
		dig16 := agyScreenDigest16([]byte(pickerScr))
		handled := h.srv.convoHerdrPanelKey(rec, context.Background(), sess, "w1:p1", hd.path, false, true, false, "esc", dig16, 501, 601, &outcome, &reason, func() { released = true })
		hd.mu.Lock()
		sentN := len(hd.sent)
		hd.mu.Unlock()
		if !handled || rec.Code != http.StatusConflict || reason != "agent_changed" || !released || sentN != 0 {
			t.Fatalf("PID mismatch: handled=%v code=%d reason=%q released=%v sent=%d", handled, rec.Code, reason, released, sentN)
		}

		// 3. Matching foreground agy (pid, start) + valid 16-hex screen_digest on picker Esc -> 200 OK + 1 key!
		hd.mu.Lock()
		hd.procInfo["w1:p1"] = herdr.PaneProcessInfoResult{
			PaneID: "w1:p1",
			ForegroundProcesses: []herdr.ProcessEntry{
				{PID: 501, Name: "agy", Cmdline: "agy"},
			},
		}
		hd.mu.Unlock()
		recOK := httptest.NewRecorder()
		outcome, reason = "", ""
		released = false
		handled = h.srv.convoHerdrPanelKey(recOK, context.Background(), sess, "w1:p1", hd.path, false, true, false, "esc", dig16, 501, 601, &outcome, &reason, func() { released = true })
		hd.mu.Lock()
		sentN = len(hd.sent)
		hd.mu.Unlock()
		if !handled || recOK.Code != http.StatusOK || !released || sentN != 1 {
			t.Fatalf("matching agy picker esc: handled=%v code=%d reason=%q released=%v sent=%d body=%s", handled, recOK.Code, reason, released, sentN, recOK.Body.String())
		}
	})
}

func TestReadAgyColorScreenWithColsHerdrDirectAndResizeRetry(t *testing.T) {
	origDelay := agyScreenRetryDelay
	origResize := agyResizeRetryDelays
	agyScreenRetryDelay = time.Millisecond
	agyResizeRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		agyScreenRetryDelay = origDelay
		agyResizeRetryDelays = origResize
	})

	r79 := strings.Repeat("─", 79)
	r80 := strings.Repeat("─", 80)
	frame1 := r79 + "\n> \n" + r79 + "\n? for shortcuts\n"
	frame2 := r80 + "\n> \n" + r80 + "\n? for shortcuts\n"
	reads := 0

	h, admin, hd, _, id := setupHerdrAgyEnv(t, frame1, func() []byte { return nil })
	hd.mu.Lock()
	hd.paneCols = 80
	hd.onRead = func(_ string) string {
		reads++
		if reads == 1 {
			return frame1
		}
		return frame2
	}
	hd.mu.Unlock()
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	gotScr, gotCols, via, err := h.srv.readAgyColorScreenWithCols(context.Background(), sess, "w1:p1", hd.path)
	if err != nil {
		t.Fatalf("readAgyColorScreenWithCols err=%v", err)
	}
	if via != "herdr" || gotCols != 80 || reads != 2 {
		t.Fatalf("got via=%q cols=%d reads=%d, want via=herdr cols=80 reads=2", via, gotCols, reads)
	}
	if !bytes.Contains(gotScr, []byte(r80)) {
		t.Fatalf("expected redrawn 80-col frame after resize retry, got %q", string(gotScr))
	}
}

func TestConvoGatedSSHMaxArgStrlenAllGates(t *testing.T) {
	const maxSafeLen = 110000 // strictly below Linux MAX_ARG_STRLEN (131072)
	hex64 := strings.Repeat("a", 64)
	hex16 := "0123456789abcdef"
	gates := []struct {
		name    string
		gate    string
		lenSpec string
		keys    []string
	}{
		{"look", "look", "keys", []string{"1"}},
		{"look_digest", "look:" + hex64, "keys", []string{"enter"}},
		{"afree", "afree:" + hex64, "5", nil},
		{"abox", "abox:" + hex64, "keys", []string{"agy_clear_draft"}},
		{"amode", "amode:" + hex64, "keys", []string{"shift+tab"}},
		{"asurvey", "asurvey:" + hex16, "keys", []string{"0"}},
		{"atrust_trust", "atrust:" + hex16 + ":trust", "keys", nil},
		{"atrust_exit", "atrust:" + hex16 + ":exit", "keys", nil},
		{"aescp16", "aescp:" + hex16, "keys", []string{"esc"}},
		{"aescp64", "aescp:" + hex64, "keys", []string{"esc"}},
		{"astop", "astop", "keys", []string{"esc"}},
		{"asendnow", "asendnow:" + hex64 + ":" + hex64, "keys", []string{"alt+m"}},
		{"box", "box:" + hex64, "keys", []string{"enter"}},
		{"rawbox", "rawbox:" + hex64, "keys", []string{"enter"}},
		{"cscreen", "cscreen:" + hex64, "keys", []string{"enter"}},
		{"creply", "creply:" + hex64, "keys", []string{"1"}},
		{"reply", "reply:" + hex64, "keys", []string{"1"}},
		{"panel_digest", "panel:" + hex64, "keys", []string{"enter"}},
		{"card", "card:" + hex64, "keys", []string{"1"}},
		{"ofree", "ofree:" + hex64, "5", nil},
		{"dfree", "dfree:" + hex64, "5", nil},
	}
	for _, mode := range []string{"tmux", "herdr"} {
		pane, sock := "%3", ""
		if mode == "herdr" {
			pane, sock = "w1:p1", "/tmp/herdr.sock"
		}
		for _, tc := range gates {
			cmd := convoGatedWithTmuxAndInstance(
				tc.gate, mode, "main-session", pane, sock,
				12345, 67890, "11111111-2222-4333-8444-555555555501",
				tc.lenSpec, tc.keys, 0,
				tmuxTargetID{SessionID: "$0", ServerPID: "504", SocketPath: "/tmp/tmux-1000/default"},
				claudeHostInstance{ID: "call_budget_1", LogPath: "/home/user/.codex/sessions/rollout.jsonl"},
			)
			if len(cmd) >= maxSafeLen {
				t.Fatalf("mode=%s gate=%s script length=%d bytes >= %d (Linux MAX_ARG_STRLEN=131072)", mode, tc.name, len(cmd), maxSafeLen)
			}
			if out, err := exec.Command("sh", "-n", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("mode=%s gate=%s sh -n syntax failed: %v\n%s", mode, tc.name, err, out)
			}
			if tc.name == "look_digest" && !strings.Contains(cmd, `if [ "$kind" = agy ] || [ -n "$agy" ]; then sleep 0.12`) {
				t.Fatalf("mode=%s gate=%s missing fast 0.12s agy screen() sleep", mode, tc.name)
			}
		}
	}
}

func TestAgySuggestionCursorBroadenedFooterAndAutoSkipSurvey(t *testing.T) {
	origPoll := autoSkipAgySurveyPollInterval
	autoSkipAgySurveyPollInterval = time.Millisecond
	t.Cleanup(func() { autoSkipAgySurveyPollInterval = origPoll })

	r80 := strings.Repeat("─", 80)
	idleBox := r80 + "\n> \n" + r80 + "\n? for shortcuts   auto · Gemini Neon · high\n"

	t.Run("suggestion_model_col0_cursor_and_broadened_footer_go_and_ssh_awk_parity", func(t *testing.T) {
		runBoxPipe := func(scr string) string {
			t.Helper()
			cmd := exec.Command("sh", "-c", agyBoxPipe)
			cmd.Env = append(cmd.Environ(), "pcols=80")
			cmd.Stdin = strings.NewReader(scr)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("agyBoxPipe err=%v\n%s", err, string(out))
			}
			return string(out)
		}
		runGuard := func(scr string, boxed bool) string {
			t.Helper()
			awkExpr := strings.ReplaceAll(agyScreenGuardPipe, `awk "$@"`, "awk")
			if boxed {
				awkExpr = strings.ReplaceAll(agyScreenGuardPipe, `awk "$@"`, "awk -v boxed=1")
			}
			cmd := exec.Command("sh", "-c", awkExpr)
			cmd.Stdin = strings.NewReader(scr)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("agyScreenGuardPipe err=%v\n%s", err, string(out))
			}
			return strings.TrimSpace(string(out))
		}

		// Live agy 1.6.7 SuggestionModel after pasting /model gemini-4-carbon-high:
		acScreen := strings.Join([]string{
			r80,
			"> /model gemini-4-carbon-high",
			r80,
			"> Gemini Carbon (High)  gemini-4-carbon-high",
			"",
			"  ↑/↓ navigate · enter select · tab complete",
			"esc to cancel                                     auto · Gemini Neon · high",
		}, "\n") + "\n"
		if box, ok := agyBoxWithCols([]byte(acScreen), 80); !ok || len(box) < 3 || !strings.Contains(box[1], "/model gemini-4-carbon-high") {
			t.Fatalf("Go agyBoxWithCols(SuggestionModel) = (%v, %v), want valid box", box, ok)
		}
		if agyHasSubagentApprovalOrUnboundApproval([]byte(acScreen), 80) {
			t.Fatal("Go agyHasSubagentApprovalOrUnboundApproval(SuggestionModel) = true, want false")
		}
		if got := runBoxPipe(acScreen); !strings.Contains(got, "> /model gemini-4-carbon-high") {
			t.Fatalf("AWK agyBoxPipe(SuggestionModel) = %q, want box with /model draft", got)
		}
		if got := runGuard(acScreen, true); got != "dialog" {
			t.Fatalf("AWK agyScreenGuardPipe(boxed=1, SuggestionModel) = %q, want dialog (not waiting)", got)
		}

		// Negative col-0 chevron cases in footer MUST be rejected by BOTH Go and AWK.
		badAC := []struct {
			name string
			scr  string
		}{
			{"numbered_option", r80 + "\n> /model x\n" + r80 + "\n> 1. Yes, allow\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"bang_chevron", r80 + "\n> /model x\n" + r80 + "\n! bash\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"colon_chevron", r80 + "\n> /model x\n" + r80 + "\n: search\n  ↑/↓ navigate · enter select · tab complete\n"},
			{"bare_gt", r80 + "\n> /model x\n" + r80 + "\n> \n  ↑/↓ navigate · enter select · tab complete\n"},
			{"no_tab_complete", r80 + "\n> /model x\n" + r80 + "\n> Gemini Carbon (High)\n? for shortcuts\n"},
			{"empty_box_draft", r80 + "\n> \n" + r80 + "\n> Gemini Carbon (High)\n  ↑/↓ navigate · enter select · tab complete\n"},
		}
		for _, bc := range badAC {
			if _, ok := agyBoxWithCols([]byte(bc.scr), 80); ok {
				t.Fatalf("Go agyBoxWithCols(%s) = true, want false", bc.name)
			}
			if out := strings.TrimSpace(runBoxPipe(bc.scr)); out != "" {
				t.Fatalf("AWK agyBoxPipe(%s) = %q, want empty", bc.name, out)
			}
		}

		// Broadened active-item footer rows (braille/star spinners & clipped rows) MUST match in Go + AWK.
		goodRows := []string{
			"  ⠋ Running tests...",
			"  ⠙ Bash(go test ./internal/web",
			"  ✽ Agent(self: Codebase Resea",
			"  ✻ Run(gh pr list --state open",
			"  ● Task(indexing workspace",
			"  ○ Timer(4m countdown",
			"  ◐ Tool(read_file",
			"  ▸ MCP(notion-search",
			"  ● Skill(zgcai-knowledge",
			"  ● Command(npm run build",
			"  ● Analyzing repository…",
		}
		for _, row := range goodRows {
			scr := r80 + "\n> \n" + r80 + "\n" + row + "\n? for shortcuts   auto · Gemini Neon · high\n"
			if _, ok := agyBoxWithCols([]byte(scr), 80); !ok {
				t.Fatalf("Go agyBoxWithCols rejected active footer row %q", row)
			}
			if out := strings.TrimSpace(runBoxPipe(scr)); out == "" {
				t.Fatalf("AWK agyBoxPipe rejected active footer row %q", row)
			}
		}

		// Strict modal/prose precedence MUST still reject these in Go + AWK.
		badRows := []string{
			"  1. Yes, continue...",
			"  Question 1/2...",
			"  ⠋ Allow sandbox bypass...",
			"  ✽ esc to close...",
			"● Assistant prose ending in...",
		}
		for _, row := range badRows {
			scr := r80 + "\n> \n" + r80 + "\n" + row + "\n? for shortcuts   auto · Gemini Neon · high\n"
			if _, ok := agyBoxWithCols([]byte(scr), 80); ok {
				t.Fatalf("Go agyBoxWithCols MUST reject modal/prose footer row %q", row)
			}
			if out := strings.TrimSpace(runBoxPipe(scr)); out != "" {
				t.Fatalf("AWK agyBoxPipe MUST reject modal/prose footer row %q, got %q", row, out)
			}
		}
	})

	t.Run("zero_bounce_auto_skip_survey_send_mode_model_effort_and_anti_echo", func(t *testing.T) {
		const realSID = "11111111-1111-4111-8111-111111111111"
		const logPath = "/home/user/.gemini/antigravity-cli/brain/" + realSID + "/.system_generated/logs/transcript_full.jsonl"
		surveyScr := strings.Join([]string{
			"● Done! All tests pass.",
			"",
			"How's the CLI experience so far? Help us improve:",
			"[1] Good  [2] Fine  [3] Bad  [0] Skip",
			"",
			"? for shortcuts   auto · Gemini Neon · high",
		}, "\n") + "\n"
		surveyDig16 := agyScreenDigest16([]byte(surveyScr))
		idleDig64, okIdle := agyBoxDigestWithCols([]byte(idleBox), 80)
		if !okIdle {
			t.Fatal("expected idleBox digest")
		}
		planBox := strings.Replace(idleBox, "auto · Gemini Neon · high", "plan · Gemini Neon · high", 1)
		carbonBox := strings.Replace(idleBox, "auto · Gemini Neon · high", "auto · Gemini Carbon · high", 1)
		mediumBox := strings.Replace(idleBox, "auto · Gemini Neon · high", "auto · Gemini Neon · medium", 1)

		cleanTail := []byte(`{"type":"PLANNER_RESPONSE","text":"Done! All tests pass."}` + "\n")
		echoTail := []byte(`{"type":"PLANNER_RESPONSE","text":"How's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip"}` + "\n")

		var curTail []byte
		agyTranscriptHookMu.Lock()
		origTailHook := agyTranscriptTailHook
		agyTranscriptTailHook = func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
			return curTail, len(curTail) > 0
		}
		agyTranscriptHookMu.Unlock()
		t.Cleanup(func() {
			agyTranscriptHookMu.Lock()
			agyTranscriptTailHook = origTailHook
			agyTranscriptHookMu.Unlock()
		})

		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setScreen(surveyScr)
		hd.setRecent(surveyScr)
		hd.mu.Lock()
		hd.paneCols = 80
		hd.panes = []any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle", "agent_session": map[string]any{"agent": "agy", "value": realSID}, "cwd": "/repo"}}
		hd.agents = hd.panes
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID:              "w1:p1",
				ShellPID:            50,
				ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy", Cmdline: "agy"}},
			},
		}
		hd.mu.Unlock()

		locateOut := convoRec(
			"pid=501", "start=601", "fg=1", "procstart=601", "sid="+realSID, "log="+logPath,
			"anc=50:zsh,40:herdr,", "agent=agy",
			"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
		)
		var ops []string
		var modelExit int
		id := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "'tree:50:501'") || strings.HasSuffix(cmd, ` corral 'herdr' '' '' '' ''`) {
				return sshExecReply(locateOut, 0)
			}
			if strings.Contains(cmd, "agy models") {
				return sshExecReply("gemini-4-neon-high\tGemini Neon (High)\ngemini-4-neon-medium\tGemini Neon (Medium)\ngemini-4-carbon-high\tGemini Carbon (High)\n", 0)
			}
			if strings.Contains(cmd, "settings.json") {
				return sshExecReply(`{"model":"gemini-4-neon-high"}`+"\n", 0)
			}
			if strings.Contains(cmd, "'asurvey:"+surveyDig16+"'") {
				return func(ch ssh.Channel) {
					hd.mu.Lock()
					ops = append(ops, "asurvey:0")
					hd.mu.Unlock()
					hd.setScreen(idleBox)
					hd.setRecent(idleBox)
					_ = ch.CloseWrite()
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			}
			if strings.Contains(cmd, "'afree:"+idleDig64+"'") {
				return func(ch ssh.Channel) {
					body, _ := io.ReadAll(ch)
					hd.mu.Lock()
					ops = append(ops, "afree:"+strings.TrimSpace(string(body)))
					ex := modelExit
					hd.mu.Unlock()
					if ex == 0 {
						switch strings.TrimSpace(string(body)) {
						case "/model gemini-4-carbon-high":
							hd.setScreen(carbonBox)
							hd.setRecent(carbonBox)
						case "/effort medium":
							hd.setScreen(mediumBox)
							hd.setRecent(mediumBox)
						}
					}
					_ = ch.CloseWrite()
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, byte(ex)})
				}
			}
			if strings.Contains(cmd, "'amode:"+idleDig64+"'") {
				return func(ch ssh.Channel) {
					hd.mu.Lock()
					ops = append(ops, "amode")
					hd.mu.Unlock()
					hd.setScreen(planBox)
					hd.setRecent(planBox)
					_ = ch.CloseWrite()
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				}
			}
			if strings.Contains(cmd, "capture-pane") || strings.Contains(cmd, "herdr pane read") {
				hd.mu.Lock()
				cur := hd.recent
				hd.mu.Unlock()
				return sshExecReply("CORRAL_PCOLS=80\n"+cur, 0)
			}
			return nil
		})
		eventually(t, "herdr agy auto-skip pane discovered", func() bool {
			hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && hp.Agent == "agy"
		})
		reset := func(tail []byte) {
			curTail = tail
			hd.setScreen(surveyScr)
			hd.setRecent(surveyScr)
			hd.mu.Lock()
			ops = nil
			modelExit = 0
			hd.mu.Unlock()
		}
		getOps := func() []string {
			hd.mu.Lock()
			defer hd.mu.Unlock()
			return append([]string(nil), ops...)
		}

		// 1. Clean transcript + /conversation/send -> auto-skips with '0' and sends message (200 OK).
		reset(cleanTail)
		resSend := admin.do("POST", "/api/sessions/"+id+"/conversation/send", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "text": "hello world",
		})
		if resSend.Status != http.StatusOK {
			t.Fatalf("send auto-skip: status=%d body=%s, want 200", resSend.Status, string(resSend.Body))
		}
		if got := getOps(); len(got) != 2 || got[0] != "asurvey:0" || got[1] != "afree:hello world" {
			t.Fatalf("send auto-skip ops=%v, want [asurvey:0 afree:hello world]", got)
		}

		// 2. Echoed transcript + /conversation/send -> refuses auto-skip (0 keys) -> 409 proactive_feedback.
		reset(echoTail)
		resSendEcho := admin.do("POST", "/api/sessions/"+id+"/conversation/send", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "text": "hello world",
		})
		if resSendEcho.Status != http.StatusConflict || resSendEcho.code() != "proactive_feedback" {
			t.Fatalf("send echoed survey: status=%d code=%q body=%s, want 409 proactive_feedback", resSendEcho.Status, resSendEcho.code(), string(resSendEcho.Body))
		}
		if got := getOps(); len(got) != 0 {
			t.Fatalf("send echoed survey must send 0 keys, got %v", got)
		}

		// 3. /conversation/interrupt on clean survey -> STILL 409 proactive_feedback (0 keys).
		reset(cleanTail)
		resInt := admin.do("POST", "/api/sessions/"+id+"/conversation/interrupt", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID,
		})
		if resInt.Status != http.StatusConflict || resInt.code() != "proactive_feedback" {
			t.Fatalf("interrupt on survey: status=%d code=%q body=%s, want 409 proactive_feedback", resInt.Status, resInt.code(), string(resInt.Body))
		}
		if got := getOps(); len(got) != 0 {
			t.Fatalf("interrupt on survey must send 0 keys, got %v", got)
		}

		// 4. Clean transcript + /conversation/mode -> auto-skips with '0' and switches to plan (200 OK).
		reset(cleanTail)
		resMode := admin.do("POST", "/api/sessions/"+id+"/conversation/mode", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "mode": "plan",
		})
		if resMode.Status != http.StatusOK {
			t.Fatalf("mode auto-skip: status=%d body=%s, want 200", resMode.Status, string(resMode.Body))
		}
		if got := getOps(); len(got) != 2 || got[0] != "asurvey:0" || got[1] != "amode" {
			t.Fatalf("mode auto-skip ops=%v, want [asurvey:0 amode]", got)
		}

		// 5. Echoed transcript + /conversation/mode -> 409 proactive_feedback (0 keys).
		reset(echoTail)
		resModeEcho := admin.do("POST", "/api/sessions/"+id+"/conversation/mode", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "mode": "plan",
		})
		if resModeEcho.Status != http.StatusConflict || resModeEcho.code() != "proactive_feedback" {
			t.Fatalf("mode echoed survey: status=%d code=%q body=%s, want 409 proactive_feedback", resModeEcho.Status, resModeEcho.code(), string(resModeEcho.Body))
		}
		if got := getOps(); len(got) != 0 {
			t.Fatalf("mode echoed survey must send 0 keys, got %v", got)
		}

		// 6. Clean transcript + /conversation/model -> auto-skips with '0' and switches model (200 OK).
		reset(cleanTail)
		resModel := admin.do("POST", "/api/sessions/"+id+"/conversation/model", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "model": "gemini-4-carbon-high",
		})
		if resModel.Status != http.StatusOK {
			t.Fatalf("model auto-skip: status=%d body=%s, want 200", resModel.Status, string(resModel.Body))
		}
		if got := getOps(); len(got) != 2 || got[0] != "asurvey:0" || got[1] != "afree:/model gemini-4-carbon-high" {
			t.Fatalf("model auto-skip ops=%v, want [asurvey:0 afree:/model gemini-4-carbon-high]", got)
		}

		// 7. Echoed transcript + /conversation/model -> 409 proactive_feedback (0 keys).
		reset(echoTail)
		resModelEcho := admin.do("POST", "/api/sessions/"+id+"/conversation/model", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "model": "gemini-4-carbon-high",
		})
		if resModelEcho.Status != http.StatusConflict || resModelEcho.code() != "proactive_feedback" {
			t.Fatalf("model echoed survey: status=%d code=%q body=%s, want 409 proactive_feedback", resModelEcho.Status, resModelEcho.code(), string(resModelEcho.Body))
		}
		if got := getOps(); len(got) != 0 {
			t.Fatalf("model echoed survey must send 0 keys, got %v", got)
		}

		// 8. Clean transcript + /conversation/effort -> auto-skips with '0' and switches effort (200 OK).
		reset(cleanTail)
		resEffort := admin.do("POST", "/api/sessions/"+id+"/conversation/effort", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "effort": "medium",
		})
		if resEffort.Status != http.StatusOK {
			t.Fatalf("effort auto-skip: status=%d body=%s, want 200", resEffort.Status, string(resEffort.Body))
		}
		if got := getOps(); len(got) != 2 || got[0] != "asurvey:0" || got[1] != "afree:/effort medium" {
			t.Fatalf("effort auto-skip ops=%v, want [asurvey:0 afree:/effort medium]", got)
		}

		// 9. runAgySlashSwitch exit 5 maps to 409 typed_check_failed (NOT 502 send_failed).
		reset(cleanTail)
		hd.setScreen(idleBox)
		hd.setRecent(idleBox)
		hd.mu.Lock()
		modelExit = 5
		hd.mu.Unlock()
		resExit5 := admin.do("POST", "/api/sessions/"+id+"/conversation/model", map[string]any{
			"pane": "w1:p1", "pid": 501, "start": 601, "session": realSID, "model": "gemini-4-carbon-high",
		})
		if resExit5.Status != http.StatusConflict || resExit5.code() != "typed_check_failed" {
			t.Fatalf("runAgySlashSwitch exit 5: status=%d code=%q body=%s, want 409 typed_check_failed", resExit5.Status, resExit5.code(), string(resExit5.Body))
		}
	})
}
