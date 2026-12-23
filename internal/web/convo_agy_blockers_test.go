package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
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
			"Accessing workspace: /home/ihainan/shared/Projects/AI/corral",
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

		// Verify SSH agyTrustPipe produces the EXACT same selected_index and 16-hex SHA-256 digest!
		shCmd := exec.Command("sh", "-c", "out=$("+agyTrustPipe+") || exit 1; sel=$(printf '%s\n' \"$out\" | sed -n '1p'); dig=$(printf '%s\n' \"$out\" | sed '1d' | sha256sum | cut -c1-16); printf '%s %s' \"$sel\" \"$dig\"")
		shCmd.Stdin = strings.NewReader(trustScr)
		out, err := shCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agyTrustPipe failed: %v\n%s", err, string(out))
		}
		want := "0 " + info.Digest
		if strings.TrimSpace(string(out)) != want {
			t.Fatalf("agyTrustPipe = %q, want %q", strings.TrimSpace(string(out)), want)
		}
	})

	t.Run("survey_digest16_go_and_shell_parity", func(t *testing.T) {
		scr := "\x1b[1mRun (gh pr merge 214) (ctrl+o to expand)\x1b[0m\n\nHow's the CLI experience so far? Help us improve:\n[1] Good  [2] Fine  [3] Bad  [0] Skip\n\nesc to cancel   auto · Gemini Carbon · high\n"
		goDig := agyScreenDigest16([]byte(scr))
		if !hex16Digest.MatchString(goDig) {
			t.Fatalf("goDig = %q, want 16-hex", goDig)
		}
		shCmd := exec.Command("sh", "-c", agyScreenDigest16Pipe)
		shCmd.Stdin = strings.NewReader(scr)
		out, err := shCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agyScreenDigest16Pipe failed: %v\n%s", err, string(out))
		}
		if got := strings.TrimSpace(string(out)); got != goDig {
			t.Fatalf("agyScreenDigest16Pipe = %q, want %q", got, goDig)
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
