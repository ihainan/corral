package convo

import (
	"strings"
	"testing"
)

func TestAgyToolConfirmationHeadersWarningsAndCompat(t *testing.T) {
	headers := []struct {
		name     string
		header   string
		body     string
		footer   string
		wantCat  string
		okTools  []string
		badTools []string
		wantWarn string
		wantEsc  bool
	}{
		{
			name:     "run_command",
			header:   "Run this command?",
			body:     "  go test ./internal/convo/...",
			footer:   "Enter confirm · Tab amend · Esc cancel",
			wantCat:  "command",
			okTools:  []string{"Bash", "run_command"},
			badTools: []string{"Edit", "Write", "AskUserQuestion"},
		},
		{
			name:     "sandbox_bypass",
			header:   "🔓 Allow sandbox bypass for command execution?",
			body:     "⚠️ Confirm the command is safe to run outside the sandbox.\n  curl https://example.com",
			footer:   "1-3 to select · Enter confirm · Esc cancel",
			wantCat:  "command",
			okTools:  []string{"Bash", "run_command"},
			badTools: []string{"Edit", "Read", "AskUserQuestion"},
			wantWarn: "Confirm the command is safe to run outside the sandbox",
		},
		{
			name:     "admin_elevation",
			header:   "Allow administrator elevation?",
			body:     "  systemctl restart nginx",
			footer:   "Enter confirm · Esc cancel",
			wantCat:  "command",
			okTools:  []string{"Bash"},
			badTools: []string{"Write", "AskUserQuestion"},
			wantWarn: "Allow administrator elevation?",
		},
		{
			name:     "file_edit_esc_disabled",
			header:   "Accept this file edit?",
			body:     "  Edit: internal/convo/agy_binding.go",
			footer:   "Esc disabled during file edits — press 1 to accept or 2 to reject.",
			wantCat:  "file_edit",
			okTools:  []string{"Edit", "Write", "edit_file", "write_file", "replace_file_content"},
			badTools: []string{"Bash", "Read", "AskUserQuestion"},
			wantEsc:  true,
		},
		{
			name:     "file_create",
			header:   "Allow creation of this file?",
			body:     "  New file: /tmp/demo.txt\n  Reason: outside workspace",
			footer:   "Enter confirm · Esc cancel",
			wantCat:  "file_edit",
			okTools:  []string{"Write", "write_file"},
			badTools: []string{"Bash", "AskUserQuestion"},
			wantWarn: "Reason: outside workspace",
		},
		{
			name:     "file_access",
			header:   "Allow access to this file?",
			body:     "  /etc/hosts\n  Reason: outside workspace",
			footer:   "Enter confirm · Esc cancel",
			wantCat:  "file_access",
			okTools:  []string{"Read", "Bash", "Edit", "mcp__fs__read"},
			badTools: []string{"AskUserQuestion", "ask_question"},
			wantWarn: "Reason: outside workspace",
		},
		{
			name:     "grant_requested",
			header:   "Grant requested permission?",
			body:     "  Requesting permission for: mcp__notion__search",
			footer:   "Enter confirm · Esc cancel",
			wantCat:  "generic",
			okTools:  []string{"mcp__notion__search", "Bash", "Read"},
			badTools: []string{"AskUserQuestion", "ask_question"},
		},
	}

	for _, tc := range headers {
		t.Run(tc.name, func(t *testing.T) {
			scr := strings.Join([]string{
				"────────────────────────────────────────────────────────────",
				tc.header,
				tc.body,
				"",
				"› 1. Yes, allow once",
				"  2. No, and tell Antigravity CLI what to do differently",
				"",
				tc.footer,
			}, "\n")
			rd := CheckDialogReady("agy", scr)
			if !rd.Ready || rd.Menu == nil {
				t.Fatalf("CheckDialogReady(agy) = %+v, want Ready=true", rd)
			}
			if dk := ClassifyDialogKind("agy", rd); dk != V2DialogPermission {
				t.Fatalf("ClassifyDialogKind = %q, want %q", dk, V2DialogPermission)
			}
			meta := ParseAgyDialogMeta(scr)
			if !meta.IsPermission || meta.PermCategory != tc.wantCat {
				t.Fatalf("ParseAgyDialogMeta = %+v, want IsPermission=true PermCategory=%q", meta, tc.wantCat)
			}
			if tc.wantWarn != "" && !strings.Contains(meta.SecurityWarning, tc.wantWarn) {
				t.Fatalf("SecurityWarning = %q, want substring %q", meta.SecurityWarning, tc.wantWarn)
			}
			if meta.EscDisabled != tc.wantEsc {
				t.Fatalf("EscDisabled = %v, want %v", meta.EscDisabled, tc.wantEsc)
			}
			for _, okT := range tc.okTools {
				if !AgyToolCompatibleWithDialog(okT, rd) {
					t.Errorf("AgyToolCompatibleWithDialog(%q) = false, want true", okT)
				}
			}
			for _, badT := range tc.badTools {
				if AgyToolCompatibleWithDialog(badT, rd) {
					t.Errorf("AgyToolCompatibleWithDialog(%q) = true, want false", badT)
				}
			}
		})
	}
}

func TestAgyAmendAndExpandedViewFailClosed(t *testing.T) {
	cases := []struct {
		name       string
		screen     string
		wantReason string
	}{
		{
			name: "amend_empty_input",
			screen: strings.Join([]string{
				"Run this command?",
				"  rm -rf /tmp/foo",
				"› 1. Yes, run command",
				"  2. No, and tell Antigravity CLI what to do differently",
				"> ",
				"Enter Submit · Esc Cancel",
			}, "\n"),
			wantReason: "agy_amend_active",
		},
		{
			name: "amend_with_text",
			screen: strings.Join([]string{
				"Run this command?",
				"  rm -rf /tmp/foo",
				"› 1. Yes, run command",
				"  2. No, and tell Antigravity CLI what to do differently",
				"> only delete tmp/foo/bar",
				"Enter Submit · Esc Cancel",
			}, "\n"),
			wantReason: "agy_amend_active",
		},
		{
			name: "amend_enter_submit_footer_only",
			screen: strings.Join([]string{
				"Run this command?",
				"  echo hi",
				"› 1. Yes, run command",
				"  2. No",
				"Enter Submit · Esc Cancel",
			}, "\n"),
			wantReason: "agy_amend_active",
		},
		{
			name: "expanded_view_editor",
			screen: strings.Join([]string{
				"Expanded Tool Permission Editor",
				"Full Command: (1–20 of 80 lines)",
				"  echo line1",
				"Requested Permission (Editable):",
				"> echo line1",
				"↑↓ scroll Full Command · esc back",
			}, "\n"),
			wantReason: "agy_expanded_view",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rd := CheckDialogReady("agy", tc.screen)
			if rd.Ready || rd.Reason != tc.wantReason {
				t.Fatalf("CheckDialogReady = %+v, want Ready=false Reason=%q", rd, tc.wantReason)
			}
			if m, ok := ParseChoiceMenuFor("agy", tc.screen); ok || m != nil {
				t.Fatalf("ParseChoiceMenuFor(agy) unexpectedly succeeded on %s: %+v", tc.name, m)
			}
		})
	}
}

func TestAgyActiveItemsFooterBelowMenu(t *testing.T) {
	lines := []string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  go test ./...",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
		"────────── 42% · 84k/200k ctx ──────────",
		"· 4 background tasks",
		"● [00:12] subagent-1 working",
		"◐ [00:08] subagent-2 running",
		"▸ [00:03] lint job in progress",
		"○ [00:01] build queued",
		"  auto · Gemini 4 Neon (High)",
		"  ? for shortcuts",
	}
	scr := strings.Join(lines, "\n")
	rd := CheckDialogReady("agy", scr)
	if !rd.Ready || rd.Menu == nil || len(rd.Menu.Options) != 2 {
		t.Fatalf("CheckDialogReady with ActiveItems strip = %+v, want Ready=true with 2 options", rd)
	}
	if dk := ClassifyDialogKind("agy", rd); dk != V2DialogPermission {
		t.Fatalf("ClassifyDialogKind = %q, want permission", dk)
	}
}

func TestAgyResolveAndVerifyTranscriptBinding(t *testing.T) {
	runScr := strings.Join([]string{
		"Run this command?",
		"  go test ./internal/convo/...",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")

	t.Run("single_pending_deterministic_and_answered", func(t *testing.T) {
		log1 := `{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/...","Cwd":"/repo"}}]}` + "\n"
		m1, rd := ResolveAgyCallV2([]byte(log1), runScr)
		if !rd.Ready || m1.Status != InstanceOK || !strings.HasPrefix(m1.CallID, "agy:12:0:Bash:") {
			t.Fatalf("ResolveAgyCallV2 single = (%+v, ready=%v), want InstanceOK agy:12:0:Bash:*", m1, rd.Ready)
		}
		// Deterministic across repeated calls.
		m2, _ := ResolveAgyCallV2([]byte(log1), runScr)
		if m2.CallID != m1.CallID {
			t.Fatalf("synthetic CallID not deterministic: %q vs %q", m1.CallID, m2.CallID)
		}
		// Verify pending OK.
		v1, _ := VerifyAgyCallPendingV2([]byte(log1), m1.CallID, runScr)
		if v1.Status != InstanceOK || v1.CallID != m1.CallID {
			t.Fatalf("VerifyAgyCallPendingV2 pending = %+v, want InstanceOK", v1)
		}
		// Mismatched screen command fails closed.
		otherScr := strings.Replace(runScr, "go test ./internal/convo/...", "rm -rf /var/data", 1)
		if bad, _ := ResolveAgyCallV2([]byte(log1), otherScr); bad.Status != InstanceNotFound {
			t.Fatalf("mismatched command preview = %+v, want InstanceNotFound", bad)
		}
		// After GENERIC result arrives -> InstanceAnswered.
		logDone := log1 + `{"step_index":13,"type":"GENERIC","content":"Command exited with code 0."}` + "\n"
		vDone, _ := VerifyAgyCallPendingV2([]byte(logDone), m1.CallID, runScr)
		if vDone.Status != InstanceAnswered {
			t.Fatalf("VerifyAgyCallPendingV2 after GENERIC = %+v, want InstanceAnswered", vDone)
		}
		// After newer PLANNER_RESPONSE without GENERIC -> InstanceSuperseded.
		logNew := log1 + `{"step_index":15,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/...","Cwd":"/repo"}}]}` + "\n"
		vSup, _ := VerifyAgyCallPendingV2([]byte(logNew), m1.CallID, runScr)
		if vSup.Status != InstanceSuperseded {
			t.Fatalf("VerifyAgyCallPendingV2 after newer step = %+v, want InstanceSuperseded", vSup)
		}
	})

	t.Run("multi_pending_unique_disambiguation_vs_ambiguous", func(t *testing.T) {
		logDistinct := `{"step_index":20,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"echo alpha-one"}},` +
			`{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/..."}}` +
			`]}` + "\n"
		m, _ := ResolveAgyCallV2([]byte(logDistinct), runScr)
		if m.Status != InstanceOK || !strings.HasPrefix(m.CallID, "agy:20:1:Bash:") {
			t.Fatalf("multi-pending unique disambiguation = %+v, want InstanceOK agy:20:1:Bash:*", m)
		}
		// After call 0 completes with GENERIC, call 1 MUST keep its original callIdx=1 synthID!
		logAfter0 := logDistinct + `{"step_index":21,"type":"GENERIC","content":"alpha-one"}` + "\n"
		vStill, _ := VerifyAgyCallPendingV2([]byte(logAfter0), m.CallID, runScr)
		if vStill.Status != InstanceOK || vStill.CallID != m.CallID {
			t.Fatalf("callIdx shifted after sibling GENERIC: got %+v, want %q", vStill, m.CallID)
		}

		// Two identical/ambiguous commands -> MUST fail closed with InstanceAmbiguous + Candidates!
		logAmbig := `{"step_index":30,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/... -count=1"}},` +
			`{"name":"run_command","args":{"CommandLine":"go test ./internal/convo/... -count=2"}}` +
			`]}` + "\n"
		mAmb, _ := ResolveAgyCallV2([]byte(logAmbig), runScr)
		if mAmb.Status != InstanceAmbiguous || len(mAmb.Candidates) != 2 {
			t.Fatalf("ambiguous multi-pending = %+v, want InstanceAmbiguous with 2 candidates", mAmb)
		}
	})

	t.Run("non_tool_trust_dialog_never_binds", func(t *testing.T) {
		trustScr := strings.Join([]string{
			"Do you trust the files in this folder?",
			"  /home/dev/repo",
			"› 1. Yes, trust this folder",
			"  2. No, exit",
			"Enter confirm · Esc cancel",
		}, "\n")
		log1 := `{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"pwd"}}]}` + "\n"
		rd := CheckDialogReady("agy", trustScr)
		if !rd.Ready || ClassifyDialogKind("agy", rd) != V2DialogNonTool {
			t.Fatalf("trust dialog classify = (%v, %q), want Ready=true V2DialogNonTool", rd.Ready, ClassifyDialogKind("agy", rd))
		}
		if m, _ := ResolveAgyCallV2([]byte(log1), trustScr); m.Status != InstanceNotFound {
			t.Fatalf("non-tool trust dialog bound unexpectedly: %+v", m)
		}
	})
}

func TestAgyAskQuestionSingleMultiCheckboxAndWriteIn(t *testing.T) {
	askLog := `{"step_index":40,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":[` +
		`{"question":"Which deployment target should we use?","options":["Staging","Production"]},` +
		`{"question":"Select modules to test","is_multi_select":true,"options":["API","Web","Worker"]}` +
		`]}}]}` + "\n"

	// 1. Multi-question Question 1/2 (single-select + Write-in).
	q1Scr := strings.Join([]string{
		"Question 1/2: Which deployment target should we use?",
		"› 1. Staging",
		"  2. Production",
		"  3. Write-in",
		"Enter Select · ← Back · → Next · Esc Skip",
	}, "\n")
	m1, rd1 := ResolveAgyCallV2([]byte(askLog), q1Scr)
	if !rd1.Ready || m1.Status != InstanceOK || m1.ToolName != "AskUserQuestion" {
		t.Fatalf("Question 1/2 resolve = (%+v, %+v)", m1, rd1)
	}
	if ClassifyDialogKind("agy", rd1) != V2DialogQuestion {
		t.Fatalf("Question 1/2 kind = %q, want question", ClassifyDialogKind("agy", rd1))
	}
	step1 := DialogStepKey("agy", rd1)
	if !strings.Contains(step1, "q=1/2") || !strings.Contains(step1, "writein=0") {
		t.Fatalf("Question 1/2 stepKey = %q", step1)
	}
	// Question 1/2 is intermediate -> IsDialogFinalSubmitAction MUST be false!
	if IsDialogFinalSubmitAction("agy", rd1, []string{"1"}, "") {
		t.Fatalf("Question 1/2 digit 1 must NOT be final submit")
	}
	if IsDialogFinalSubmitAction("agy", rd1, []string{"3"}, "") {
		t.Fatalf("Write-in digit 3 must NOT be final submit")
	}
	if IsDialogFinalSubmitAction("agy", rd1, nil, "custom") {
		t.Fatalf("free text while Write-in is closed must NOT be final submit")
	}

	// 2. Write-in opened (`Your answer:` visible) on Question 1/2.
	q1WriteInScr := strings.Join([]string{
		"Question 1/2: Which deployment target should we use?",
		"  1. Staging",
		"  2. Production",
		"› 3. Write-in",
		"  Your answer:",
		"  > ",
		"Enter Submit · Esc Cancel",
	}, "\n")
	rd1W := CheckDialogReady("agy", q1WriteInScr)
	if !rd1W.Ready || !rd1W.AgyWriteInActive || rd1W.Menu.Kind != "agy_ask_writein" {
		t.Fatalf("Write-in open readiness = %+v", rd1W)
	}
	step1W := DialogStepKey("agy", rd1W)
	if step1W == step1 || !strings.Contains(step1W, "writein=1") {
		t.Fatalf("Write-in stepKey = %q (prev=%q), want distinct writein=1", step1W, step1)
	}
	// Digit keys MUST be refused while Your answer: is open!
	if _, err := ResolveDialogDigitTargetV2("agy", rd1W, []string{"1"}, "Staging"); err == nil {
		t.Fatalf("ResolveDialogDigitTargetV2 must refuse digits when Your answer: is open")
	}
	if err := VerifyDialogDigitTarget("agy", rd1W, []string{"1"}, "1. Staging"); err == nil {
		t.Fatalf("VerifyDialogDigitTarget must refuse digits when Your answer: is open")
	}
	// Esc while Your answer: is open only closes write-in -> not final!
	if IsDialogFinalSubmitAction("agy", rd1W, []string{"esc"}, "") {
		t.Fatalf("Esc while Your answer: is open must NOT be final submit")
	}

	// 3. Single-question Write-in open -> free text IS final submit!
	singleWriteInScr := strings.Join([]string{
		"── Question ──",
		"Which deployment target should we use?",
		"  1. Staging",
		"  2. Production",
		"  3. Write-in",
		"  Your answer:",
		"  > canary-eu",
		"Enter Submit · Esc Cancel",
	}, "\n")
	rdSW := CheckDialogReady("agy", singleWriteInScr)
	if !rdSW.Ready || !rdSW.AgyWriteInActive || !IsDialogFinalSubmitAction("agy", rdSW, nil, "canary-eu") {
		t.Fatalf("single-question Write-in text submit must be final: rd=%+v", rdSW)
	}

	// 4. Multi-select Question 2/2 with checkboxes + Submit All row.
	q2Unchecked := strings.Join([]string{
		"Question 2/2: Select modules to test",
		"› 1. [ ] API",
		"  2. [ ] Web",
		"  3. [ ] Worker",
		"  Submit All",
		"Space Toggle · Enter Submit All · ← Back · Esc Skip",
	}, "\n")
	q2Checked := strings.Join([]string{
		"Question 2/2: Select modules to test",
		"› 1. [x] API",
		"  2. [ ] Web",
		"  3. [✓] Worker",
		"  Submit All",
		"Space Toggle · Enter Submit All · ← Back · Esc Skip",
	}, "\n")
	m2, rd2 := ResolveAgyCallV2([]byte(askLog), q2Unchecked)
	if !rd2.Ready || m2.Status != InstanceOK || m2.CallID != m1.CallID {
		t.Fatalf("Question 2/2 resolve = (%+v, %+v), want same CallID %q", m2, rd2, m1.CallID)
	}
	if len(rd2.Menu.Options) != 4 || !rd2.Menu.Options[3].IsSubmit || rd2.Menu.Options[3].Label != "Submit All" {
		t.Fatalf("Question 2/2 options = %+v, want 3 checkboxes + Submit All", rd2.Menu.Options)
	}
	// Digit '1' toggles checkbox on multi-select (allowed by Resolve/Verify, NOT final submit).
	if tgt, err := ResolveDialogDigitTargetV2("agy", rd2, []string{"1"}, "[ ] API"); err != nil || tgt != "1. [ ] API" {
		t.Fatalf("multi-select digit 1 target = (%q, %v), want (1. [ ] API, nil)", tgt, err)
	}
	if IsDialogFinalSubmitAction("agy", rd2, []string{"1"}, "") {
		t.Fatalf("multi-select digit toggle must NOT be final submit")
	}
	// Down x3 + Enter lands on Submit All -> IS final submit!
	if !IsDialogFinalSubmitAction("agy", rd2, []string{"Down", "Down", "Down", "Enter"}, "") {
		t.Fatalf("multi-select Submit All on Question 2/2 MUST be final submit")
	}
	rd2Checked := CheckDialogReady("agy", q2Checked)
	step2A := DialogStepKey("agy", rd2)
	step2B := DialogStepKey("agy", rd2Checked)
	if step2A == step2B || !strings.Contains(step2B, "checked=1,3") {
		t.Fatalf("multi-select step keys did not track checked state: %q vs %q", step2A, step2B)
	}
}

func TestAgyPhase2Round2ScopedIDsLayoutPreviewsAndDraft(t *testing.T) {
	// P0-2: Same stepIdx/callIdx/cmd in two different sessions -> distinct synthetic CallIDs.
	t.Run("scoped_call_id_prevents_cross_session_replay", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  ./deploy.sh",
			"Run this command?",
			"› 1. Yes, run command",
			"  2. No, cancel",
			"Enter confirm · Esc cancel",
		}, "\n")
		log := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"./deploy.sh","Cwd":"/repo"}}]}` + "\n")
		mA, _ := ResolveAgyCallV2Scoped(log, AgyCallScope("sid-aaa", ""), scr)
		mB, _ := ResolveAgyCallV2Scoped(log, AgyCallScope("sid-bbb", ""), scr)
		if mA.Status != InstanceOK || mB.Status != InstanceOK {
			t.Fatalf("scoped resolve failed: A=%+v B=%+v", mA, mB)
		}
		if mA.CallID == mB.CallID {
			t.Fatalf("cross-session synthetic CallIDs collided: %q", mA.CallID)
		}
		if v, _ := VerifyAgyCallPendingV2Scoped(log, AgyCallScope("sid-bbb", ""), mA.CallID, scr); v.Status != InstanceSuperseded {
			t.Fatalf("session A CallID accepted under session B: got %+v, want InstanceSuperseded", v)
		}
		// Fallback to UUID in logPath when sid is empty.
		uuidLog := "/home/u/.gemini/antigravity-cli/brain/11111111-2222-4333-8444-555555555555/.system_generated/logs/transcript_full.jsonl"
		if got := AgyCallScope("", uuidLog); got != "11111111-2222-4333-8444-555555555555" {
			t.Fatalf("AgyCallScope from logPath = %q, want uuid", got)
		}
	})

	// P0-5: Real agy 1.6.1 layout (preview + Reason: outside workspace ABOVE confirmation question).
	t.Run("real_agy_1_6_1_preview_above_question_layout", func(t *testing.T) {
		scr := strings.Join([]string{
			"Earlier output above divider",
			"────────────────────────────────────────────",
			"  curl https://api.example.com/v1/deploy",
			"  Reason: outside workspace",
			"Run this command?",
			"› 1. Yes, allow once",
			"  2. No, and tell Antigravity CLI what to do differently",
			"Enter confirm · Tab amend · Esc cancel",
		}, "\n")
		rd := CheckDialogReady("agy", scr)
		if !rd.Ready || rd.Menu == nil {
			t.Fatalf("CheckDialogReady failed on real agy 1.6.1 layout: %+v", rd)
		}
		if !strings.Contains(rd.Menu.Subject, "curl https://api.example.com/v1/deploy") || !strings.Contains(rd.Menu.Subject, "Reason: outside workspace") {
			t.Fatalf("Subject truncated preview above Run this command?: %q", rd.Menu.Subject)
		}
		if warn := ExtractAgySecurityWarning(scr); !strings.Contains(warn, "Reason: outside workspace") {
			t.Fatalf("ExtractAgySecurityWarning missed Reason above Run this command?: %q", warn)
		}
		// Multi-pending disambiguation must work with preview above question!
		logMulti := []byte(`{"step_index":12,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"curl https://api.example.com/v1/status"}},` +
			`{"name":"run_command","args":{"CommandLine":"curl https://api.example.com/v1/deploy"}}` +
			`]}` + "\n")
		m, _ := ResolveAgyCallV2(logMulti, scr)
		if m.Status != InstanceOK || !strings.HasPrefix(m.CallID, "agy:12:1:Bash:") {
			t.Fatalf("multi-pending disambiguation on preview-above-question = %+v, want callIdx=1", m)
		}
	})

	// P1-6: Strict non-conflicting command match & full-length prefix disambiguation.
	t.Run("command_preview_strict_no_substring_and_full_prefix", func(t *testing.T) {
		dangerScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  echo ready && ./deploy.sh",
			"Run this command?",
			"› 1. Yes, allow once",
			"  2. No, cancel",
			"Enter confirm · Esc cancel",
		}, "\n")
		shortLog := []byte(`{"step_index":14,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo ready"}}]}` + "\n")
		if m, _ := ResolveAgyCallV2(shortLog, dangerScr); m.Status != InstanceNotFound {
			t.Fatalf("short log matched longer dangerous screen command: %+v, want InstanceNotFound", m)
		}

		// Two concurrent commands sharing identical >24-char prefix.
		longLog := []byte(`{"step_index":15,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"./scripts/deploy-environment --target staging"}},` +
			`{"name":"run_command","args":{"CommandLine":"./scripts/deploy-environment --target production"}}` +
			`]}` + "\n")
		prodScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  ./scripts/deploy-environment --target production",
			"Run this command?",
			"› 1. Yes, allow once",
			"  2. No, cancel",
			"Enter confirm · Esc cancel",
		}, "\n")
		mProd, _ := ResolveAgyCallV2(longLog, prodScr)
		if mProd.Status != InstanceOK || !strings.HasPrefix(mProd.CallID, "agy:15:1:Bash:") {
			t.Fatalf("long prefix full command = %+v, want callIdx=1 production", mProd)
		}
		prodTruncScr := strings.Replace(prodScr, "--target production", "--target prod...", 1)
		mTrunc, _ := ResolveAgyCallV2(longLog, prodTruncScr)
		if mTrunc.Status != InstanceOK || !strings.HasPrefix(mTrunc.CallID, "agy:15:1:Bash:") {
			t.Fatalf("long prefix truncated command = %+v, want callIdx=1 production", mTrunc)
		}
	})

	// P1-7: File edit preview with diff body mentioning other filenames / a.b identifiers.
	t.Run("file_edit_diff_body_identifiers_not_rejected", func(t *testing.T) {
		editScr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Edit: /repo/main.go  +3 -1",
			"  + // see README.md",
			"  + import './other.ts'",
			"  + console.log(user.name)",
			"  Reason: outside workspace",
			"Accept this file edit?",
			"› 1. Yes, accept edit",
			"  2. No, reject edit",
			"Esc disabled during file edits — press 1 to accept or 2 to reject.",
		}, "\n")
		editLog := []byte(`{"step_index":16,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"edit_file","args":{"TargetFile":"/repo/main.go"}}]}` + "\n")
		m, rd := ResolveAgyCallV2(editLog, editScr)
		if !rd.Ready || m.Status != InstanceOK {
			t.Fatalf("file edit with diff body tokens = (%+v, ready=%v), want InstanceOK", m, rd.Ready)
		}
		// Multi-pending strict path matching: a.go vs pkg/a.go must bind uniquely to pkg/a.go.
		multiEditLog := []byte(`{"step_index":17,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"edit_file","args":{"TargetFile":"a.go"}},` +
			`{"name":"edit_file","args":{"TargetFile":"pkg/a.go"}}` +
			`]}` + "\n")
		pkgEditScr := strings.Replace(editScr, "Edit: /repo/main.go  +3 -1", "pkg/a.go  +2 -0", 1)
		mPkg, _ := ResolveAgyCallV2(multiEditLog, pkgEditScr)
		if mPkg.Status != InstanceOK || !strings.HasPrefix(mPkg.CallID, "agy:17:1:Edit:") {
			t.Fatalf("strict path match pkg/a.go = %+v, want callIdx=1", mPkg)
		}
	})

	// P1-9: Write-in OwnDraft extraction & step key tracking.
	t.Run("write_in_own_draft_tracked", func(t *testing.T) {
		draftScr := strings.Join([]string{
			"Question 1/2: Pick env",
			"  1. Staging",
			"› 2. Write-in",
			"  Your answer:",
			"  canary-eu",
			"Enter Submit · Esc Cancel",
		}, "\n")
		rd := CheckDialogReady("agy", draftScr)
		if !rd.Ready || !rd.AgyWriteInActive || rd.Menu == nil || rd.Menu.OwnDraft != "canary-eu" {
			t.Fatalf("OwnDraft = %q (rd=%+v), want canary-eu", rd.Menu.OwnDraft, rd)
		}
		if step := DialogStepKey("agy", rd); !strings.Contains(step, "|draft=canary-eu") {
			t.Fatalf("DialogStepKey missing draft: %q", step)
		}
		emptyScr := strings.Replace(draftScr, "  canary-eu", "  > ", 1)
		rdEmpty := CheckDialogReady("agy", emptyScr)
		if !rdEmpty.Ready || rdEmpty.Menu == nil || rdEmpty.Menu.OwnDraft != "" {
			t.Fatalf("empty Write-in OwnDraft = %q, want empty", rdEmpty.Menu.OwnDraft)
		}
	})

	// P1-10: agy 1.6.1 multi-select without Submit row & multi-select Write-in final submit.
	t.Run("agy_1_6_1_multiselect_without_submit_row_and_writein_final", func(t *testing.T) {
		noSubmitMulti := strings.Join([]string{
			"── Question ──",
			"Select modules to test",
			"› 1. [x] API",
			"  2. [ ] Web",
			"  3. Write-in",
			"↑/↓ Navigate · Space Toggle · Enter Submit",
		}, "\n")
		rd := CheckDialogReady("agy", noSubmitMulti)
		if !rd.Ready || rd.Menu == nil {
			t.Fatalf("CheckDialogReady multi without Submit = %+v", rd)
		}
		if !IsDialogFinalSubmitAction("agy", rd, []string{"enter"}, "") {
			t.Fatalf("Enter on checked option in agy 1.6.1 multi-select without Submit row MUST be final")
		}
		if IsDialogFinalSubmitAction("agy", rd, []string{"down", "down", "enter"}, "") {
			t.Fatalf("Enter on Write-in row in multi-select MUST NOT be final")
		}
		// Write-in text submit on single-question multi-select IS final!
		multiWriteIn := strings.Join([]string{
			"── Question ──",
			"Select modules to test",
			"  1. [x] API",
			"  2. [ ] Web",
			"› 3. Write-in",
			"  Your answer:",
			"  > ",
			"Enter Submit · Esc Cancel",
		}, "\n")
		rdMW := CheckDialogReady("agy", multiWriteIn)
		if !rdMW.Ready || !IsDialogFinalSubmitAction("agy", rdMW, nil, "custom-mod") {
			t.Fatalf("single-question multi-select Write-in text MUST be final: rd=%+v", rdMW)
		}
	})
}

func TestAgyPhase2Round3PipeMakefileAndStepKeyDraftLast(t *testing.T) {
	// P0-A: Wrapped pipe command without "$ " prefix preserves trailing ASCII '|'.
	t.Run("wrapped_pipe_command_preserves_ascii_pipe", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  echo ready |",
			"  ./deploy.sh",
			"Run this command?",
			"› 1. Yes, allow once",
			"  2. No, cancel",
			"Enter confirm · Esc cancel",
		}, "\n")
		log := []byte(`{"step_index":21,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"run_command","args":{"CommandLine":"echo ready ./deploy.sh","Cwd":"/repo"}},` +
			`{"name":"run_command","args":{"CommandLine":"echo ready | ./deploy.sh","Cwd":"/repo"}}` +
			`]}` + "\n")
		m, rd := ResolveAgyCallV2(log, scr)
		if !rd.Ready || m.Status != InstanceOK || m.Command != "echo ready | ./deploy.sh" || !strings.HasPrefix(m.CallID, "agy:21:1:Bash:") {
			t.Fatalf("wrapped pipe resolve = (%+v, ready=%v), want InstanceOK callIdx=1 'echo ready | ./deploy.sh'", m, rd.Ready)
		}
	})

	// P1-C: Extensionless file stat header (Makefile +1 -0) binds uniquely and isolates diff body.
	t.Run("extensionless_makefile_stat_header_and_diff_body_isolation", func(t *testing.T) {
		scr := strings.Join([]string{
			"────────────────────────────────────────────",
			"  Makefile  +1 -0",
			"  + # see /repo/README.md",
			"Accept this file edit?",
			"› 1. Yes, accept edit",
			"  2. No, reject edit",
			"Esc disabled during file edits — press 1 to accept or 2 to reject.",
		}, "\n")
		log := []byte(`{"step_index":22,"type":"PLANNER_RESPONSE","tool_calls":[` +
			`{"name":"edit_file","args":{"TargetFile":"/repo/README.md"}},` +
			`{"name":"edit_file","args":{"TargetFile":"/repo/Makefile"}}` +
			`]}` + "\n")
		m, rd := ResolveAgyCallV2(log, scr)
		if !rd.Ready || m.Status != InstanceOK || m.Command != "/repo/Makefile" || !strings.HasPrefix(m.CallID, "agy:22:1:Edit:") {
			t.Fatalf("extensionless Makefile resolve = (%+v, ready=%v), want InstanceOK callIdx=1 '/repo/Makefile'", m, rd.Ready)
		}
	})

	// P1-D: |draft= is always the final field in agyDialogStepKey (after |checked=...) so '|' in draft is safe.
	t.Run("step_key_places_draft_last_after_checked", func(t *testing.T) {
		scr := strings.Join([]string{
			"Question 1/2: Select modules",
			"  1. [x] API",
			"  2. [ ] Web",
			"› 3. Write-in",
			"  Your answer:",
			"  east|west",
			"Enter Submit · Esc Cancel",
		}, "\n")
		rd := CheckDialogReady("agy", scr)
		if !rd.Ready || !rd.AgyWriteInActive {
			t.Fatalf("CheckDialogReady = %+v, want Ready & AgyWriteInActive", rd)
		}
		step := DialogStepKey("agy", rd)
		checkedIdx := strings.Index(step, "|checked=1")
		draftIdx := strings.Index(step, "|draft=east|west")
		if checkedIdx < 0 || draftIdx < 0 || draftIdx < checkedIdx {
			t.Fatalf("DialogStepKey = %q, want |checked=1 before |draft=east|west", step)
		}
		if !strings.HasSuffix(step, "|draft=east|west") {
			t.Fatalf("DialogStepKey = %q, want |draft= to be the trailing field", step)
		}
	})
}

func TestAgy161RealHerdrRunCommandAndSingleAskQuestion(t *testing.T) {
	realRunCmdScreen := strings.Join([]string{
		"Requesting permission for:",
		"   touch marker_perm.txt && ls -l marker_perm.txt",
		"",
		"Run this command?",
		"> 1. Yes, run command",
		"  2. Yes, and always allow in this conversation for commands that start with 'touch'",
		"  3. Yes, and always allow for commands that start with 'touch' (Persist to settings.json)",
		"  4. No, cancel",
		"",
		"  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command",
		"esc to cancel                                                 Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
	}, "\n")

	realSingleAskScreen := strings.Join([]string{
		"Question 1/1: 请选择方案",
		"",
		"> 1. Alpha",
		"  2. Beta",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                                          auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
	}, "\n")

	t.Run("real_run_command_default_mode_footer_and_escaped_transcript", func(t *testing.T) {
		rd := CheckDialogReady("agy", realRunCmdScreen)
		if !rd.Ready || rd.Menu == nil {
			t.Fatalf("CheckDialogReady(agy, realRunCmdScreen) = %+v, want Ready=true", rd)
		}
		if rd.Menu.Selected != 0 || len(rd.Menu.Options) != 4 {
			t.Fatalf("parsed menu = selected:%d options:%d, want selected:0 options:4", rd.Menu.Selected, len(rd.Menu.Options))
		}
		if meta := ParseAgyDialogMeta(realRunCmdScreen); !meta.IsPermission || meta.PermCategory != "command" {
			t.Fatalf("ParseAgyDialogMeta = %+v, want IsPermission=true PermCategory=command", meta)
		}
		// Narrow pane status bar without `esc to cancel` prefix must also be stripped via ⚑ N needs you / alt+[ agents.
		narrowRunCmd := strings.Replace(
			realRunCmdScreen,
			"esc to cancel                                                 Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
			"Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
			1,
		)
		if rdNarrow := CheckDialogReady("agy", narrowRunCmd); !rdNarrow.Ready || rdNarrow.Menu == nil || len(rdNarrow.Menu.Options) != 4 {
			t.Fatalf("CheckDialogReady(agy, narrowRunCmd) = %+v, want Ready=true with 4 options", rdNarrow)
		}

		// Real agy 1.6.1 transcript.jsonl double-quoted CommandLine string.
		transcript := []byte(`{"step_index":5,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"touch marker_perm.txt && ls -l marker_perm.txt\""}}]}` + "\n")
		m, rdScoped := ResolveAgyCallV2Scoped(transcript, AgyCallScope("real-session-1", ""), realRunCmdScreen)
		if !rdScoped.Ready || m.Status != InstanceOK || m.ToolName != "Bash" {
			t.Fatalf("ResolveAgyCallV2Scoped(run_command) = (%+v, ready=%v), want InstanceOK ToolName=Bash", m, rdScoped.Ready)
		}
		if m.Command != "touch marker_perm.txt && ls -l marker_perm.txt" {
			t.Fatalf("resolved Command = %q, want %q", m.Command, "touch marker_perm.txt && ls -l marker_perm.txt")
		}
	})

	t.Run("real_single_ask_question_1_of_1_and_write_in_ellipsis", func(t *testing.T) {
		if !isAgyWriteInLabel("Write-in...") || !isAgyWriteInLabel("Write-in…") || !isAgyWriteInLabel("3. Write-in...") || !isAgyWriteInLabel("[ ] Write-in...") {
			t.Fatalf("isAgyWriteInLabel must recognize Write-in with trailing ellipsis")
		}
		if isAgyWriteInLabel("Write-in custom") {
			t.Fatalf("isAgyWriteInLabel must not match arbitrary suffixes")
		}

		rd := CheckDialogReady("agy", realSingleAskScreen)
		if !rd.Ready || rd.Menu == nil {
			t.Fatalf("CheckDialogReady(agy, realSingleAskScreen) = %+v, want Ready=true", rd)
		}
		if rd.Menu.Selected != 0 || len(rd.Menu.Options) != 3 || rd.Menu.Options[2].Label != "Write-in..." {
			t.Fatalf("parsed menu = %+v, want 3 options ending in Write-in...", rd.Menu)
		}
		if dk := ClassifyDialogKind("agy", rd); dk != V2DialogQuestion {
			t.Fatalf("ClassifyDialogKind = %q, want %q", dk, V2DialogQuestion)
		}
		meta := ParseAgyDialogMeta(realSingleAskScreen)
		if !meta.IsAskQuestion || meta.QuestionCur != 1 || meta.QuestionTotal != 1 {
			t.Fatalf("ParseAgyDialogMeta = %+v, want IsAskQuestion=true QuestionCur=1 QuestionTotal=1", meta)
		}
		if isAgyIntermediateQuestionStep(rd) {
			t.Fatalf("isAgyIntermediateQuestionStep(Question 1/1) = true, want false")
		}
		if !IsDialogFinalSubmitAction("agy", rd, []string{"1"}, "") {
			t.Fatalf("Question 1/1 digit 1 must be final submit")
		}
		if IsDialogFinalSubmitAction("agy", rd, []string{"3"}, "") {
			t.Fatalf("Question 1/1 digit 3 (Write-in...) must NOT be final submit")
		}

		// Real agy 1.6.1 transcript.jsonl JSON-stringified questions array.
		transcript := []byte(`{"step_index":8,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"is_multi_select\":false,\"options\":[\"Alpha\",\"Beta\"],\"question\":\"请选择方案\"}]"}}]}` + "\n")
		m, rdScoped := ResolveAgyCallV2Scoped(transcript, AgyCallScope("real-session-1", ""), realSingleAskScreen)
		if !rdScoped.Ready || m.Status != InstanceOK || m.ToolName != "AskUserQuestion" {
			t.Fatalf("ResolveAgyCallV2Scoped(ask_question) = (%+v, ready=%v), want InstanceOK ToolName=AskUserQuestion", m, rdScoped.Ready)
		}
		if len(m.Asks) != 1 || m.Asks[0].Question != "请选择方案" {
			t.Fatalf("resolved Asks = %+v, want 1 question 请选择方案", m.Asks)
		}
	})

	t.Run("generic_requesting_permission_upgrades_to_file_edit_and_file_access", func(t *testing.T) {
		editWithGeneric := strings.Join([]string{
			"Requesting permission for:",
			"   Edit: /repo/internal/convo/agy_binding.go",
			"",
			"Accept this file edit?",
			"> 1. Yes, accept edit",
			"  2. No, reject edit",
			"",
			"  ↑/↓ Navigate · f see full diff · ctrl+r review artifacts",
			"esc to cancel                                                 Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents",
		}, "\n")
		rdEdit := CheckDialogReady("agy", editWithGeneric)
		if !rdEdit.Ready {
			t.Fatalf("CheckDialogReady(editWithGeneric) = %+v, want Ready=true", rdEdit)
		}
		if meta := ParseAgyDialogMeta(editWithGeneric); !meta.IsPermission || meta.PermCategory != "file_edit" {
			t.Fatalf("ParseAgyDialogMeta(editWithGeneric) = %+v, want PermCategory=file_edit", meta)
		}

		accessWithGeneric := strings.Join([]string{
			"Requesting permission for:",
			"   /etc/hosts",
			"",
			"Allow access to this file?",
			"> 1. Yes, allow access",
			"  2. No, cancel",
			"",
			"  ↑/↓ Navigate · f full diff · ctrl+r review",
			"Gemini Carbon · high · alt+[ agents",
		}, "\n")
		rdAccess := CheckDialogReady("agy", accessWithGeneric)
		if !rdAccess.Ready {
			t.Fatalf("CheckDialogReady(accessWithGeneric) = %+v, want Ready=true", rdAccess)
		}
		if meta := ParseAgyDialogMeta(accessWithGeneric); !meta.IsPermission || meta.PermCategory != "file_access" {
			t.Fatalf("ParseAgyDialogMeta(accessWithGeneric) = %+v, want PermCategory=file_access", meta)
		}
	})
}
