package devinhook

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const testBinPath = "/home/dev/.local/lib/corral/corrald"

const sampleOrcaConfig = `{
  "model": "devin-default",
  "hooks": {
    "PermissionRequest": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "if [ -n \"${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}\" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -r '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -x '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi",
            "timeout": 10
          }
        ]
      }
    ],
    "PostToolUse": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "if [ -n \"${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}\" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -r '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -x '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi",
            "timeout": 10
          }
        ]
      }
    ]
  }
}`

func TestInstallIdempotentAndPreservesOrcaAndUserFields(t *testing.T) {
	out1, changed1, err := Install([]byte(sampleOrcaConfig), testBinPath)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if !changed1 {
		t.Fatalf("expected changed=true on first install")
	}

	// Second install must be strictly idempotent.
	out2, changed2, err := Install(out1, testBinPath)
	if err != nil {
		t.Fatalf("second Install failed: %v", err)
	}
	if changed2 {
		t.Fatalf("expected changed=false on idempotent second install")
	}
	if string(out2) != string(out1) {
		t.Fatalf("idempotent install altered bytes")
	}

	insp := Inspect(out1)
	if insp.State != StateOn {
		t.Fatalf("expected state=on, got %q", insp.State)
	}
	if !insp.HasOrcaHook {
		t.Fatalf("expected HasOrcaHook=true")
	}
	if insp.HasOtherPermissionHooks {
		t.Fatalf("Orca hook should be recognized as non-rewriting, got HasOtherPermissionHooks=true")
	}
	if insp.BinPath != testBinPath {
		t.Fatalf("expected BinPath=%q, got %q", testBinPath, insp.BinPath)
	}

	// Verify unrelated top-level key "model" and Orca hook are preserved.
	var doc map[string]any
	if err := json.Unmarshal(out1, &doc); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	if doc["model"] != "devin-default" {
		t.Fatalf("expected top-level model preserved, got %v", doc["model"])
	}
	if !strings.Contains(string(out1), "ORCA_PANE_KEY") {
		t.Fatalf("expected Orca hook preserved")
	}
	if !strings.Contains(string(out1), `"timeout": 720`) {
		t.Fatalf("expected timeout 720 in installed config:\n%s", string(out1))
	}

	// Uninstall must remove ONLY Corral's entries and keep Orca + model intact.
	afterUn, unChanged, err := Uninstall(out1)
	if err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if !unChanged {
		t.Fatalf("expected changed=true on uninstall")
	}
	inspAfter := Inspect(afterUn)
	if inspAfter.State != StateOff {
		t.Fatalf("expected state=off after uninstall, got %q", inspAfter.State)
	}
	if !inspAfter.HasOrcaHook {
		t.Fatalf("expected Orca hook preserved after uninstall")
	}
	if strings.Contains(string(afterUn), EnvLaunchToken) {
		t.Fatalf("expected Corral entries completely removed after uninstall")
	}
	if !strings.Contains(string(afterUn), "devin-default") {
		t.Fatalf("expected model preserved after uninstall")
	}
}

func TestInstallRejectsInvalidJSON(t *testing.T) {
	for _, bad := range []string{`{invalid`, `[]`, `{"hooks": "bad"}`, `{"hooks": {"PermissionRequest": {}}}`} {
		if _, _, err := Install([]byte(bad), testBinPath); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("expected ErrInvalidConfig for %q, got %v", bad, err)
		}
		if insp := Inspect([]byte(bad)); insp.State != StateInvalid {
			t.Fatalf("expected StateInvalid for %q, got %q", bad, insp.State)
		}
	}
}

func TestDetectOtherPermissionHooksDisablesWebAllow(t *testing.T) {
	cfg := `{
		"hooks": {
			"PermissionRequest": [
				{"hooks": [{"type": "command", "command": "/usr/local/bin/custom-rewriter.sh", "timeout": 30}]}
			]
		}
	}`
	installed, _, err := Install([]byte(cfg), testBinPath)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	insp := Inspect(installed)
	if !insp.HasOtherPermissionHooks {
		t.Fatalf("expected HasOtherPermissionHooks=true for custom hook")
	}

	adm := EvaluateAdmission(AdmissionInput{
		HostEnabled:      true,
		HookInstalled:    true,
		CorraldSupported: true,
		DevinVersion:     BaselineWhitelistedVersion,
		OtherPermHooks:   insp.HasOtherPermissionHooks,
		AcceptanceOpen:   true,
	})
	if !adm.Allowed {
		t.Fatalf("expected Allowed=true (deny/release still possible), got false (%s)", adm.Reason)
	}
	if adm.AllowPermitted {
		t.Fatalf("expected AllowPermitted=false when other PermissionRequest hooks exist (v4 二.7)")
	}
}

func TestVersionAndCapabilityAdmission(t *testing.T) {
	if got := ParseVersion("devin 3000.17.20 (abc123)\n"); got != "3000.17.20" {
		t.Fatalf("ParseVersion=%q, want 3000.17.20", got)
	}
	// Unlisted version must never be admitted.
	adm := EvaluateAdmission(AdmissionInput{
		HostEnabled:      true,
		HookInstalled:    true,
		CorraldSupported: true,
		DevinVersion:     "3000.17.21",
		AcceptanceOpen:   true,
	})
	if adm.Allowed || adm.Whitelisted {
		t.Fatalf("unlisted version 3000.17.21 must not be admitted: %+v", adm)
	}

	// Whitelisted version with degraded capability must be blocked.
	admDeg := EvaluateAdmission(AdmissionInput{
		HostEnabled:      true,
		HookInstalled:    true,
		CorraldSupported: true,
		DevinVersion:     BaselineWhitelistedVersion,
		DisabledCaps:     map[string]bool{CapDeliveryAck: true},
		AcceptanceOpen:   true,
	})
	if admDeg.Allowed || admDeg.Reason != "capability_degraded" {
		t.Fatalf("expected capability_degraded block, got %+v", admDeg)
	}

	// Whitelisted version baseline: DecisionAdoption is false per v5 §2.
	caps, ok := EffectiveCapabilities(BaselineWhitelistedVersion, nil)
	if !ok || !caps.CanTakeOverStructuredApproval() || !caps.RejectionAdoption || caps.DecisionAdoption {
		t.Fatalf("unexpected baseline caps: ok=%v caps=%+v", ok, caps)
	}
}

func TestPostToolUseParsingAndRejectionMarker(t *testing.T) {
	// v5 §1.3: success=true with Exit code: 2 must be failed (exit code 2)!
	outFail := ParsePostToolUseResponse(json.RawMessage(`{"success":true,"output":"some stderr\n\nExit code: 2","error":null}`))
	if outFail.Kind != "failed" || outFail.ExitCode == nil || *outFail.ExitCode != 2 {
		t.Fatalf("expected failed exit 2, got %+v", outFail)
	}
	// Cross-checked with tool_call_state="completed" (v5 §1.3 real observation!) must STILL be failed exit 2.
	recFail := ReconcileOutcomeWithToolCallState(outFail, "completed")
	if recFail.Kind != "failed" || recFail.ExitCode == nil || *recFail.ExitCode != 2 {
		t.Fatalf("reconcile failed exit 2 with completed state: got %+v", recFail)
	}

	// v5 §5.1: background execution has no Exit code and must be "background", not "completed".
	outBg := ParsePostToolUseResponse(json.RawMessage(`{"success":true,"output":"Command running in background with ID: sh_abc123","error":null}`))
	if outBg.Kind != "background" || outBg.BackgroundID != "sh_abc123" || outBg.ExitCode != nil {
		t.Fatalf("expected background sh_abc123, got %+v", outBg)
	}

	// Output containing "Exit code: 0" inside stdout, followed by actual "\n\nExit code: 7".
	outTrap := ParsePostToolUseResponse(json.RawMessage(`{"success":true,"output":"echo Exit code: 0\nExit code: 0\nmore text\n\nExit code: 7","error":null}`))
	if outTrap.Kind != "failed" || outTrap.ExitCode == nil || *outTrap.ExitCode != 7 {
		t.Fatalf("expected trailing exit code 7, got %+v", outTrap)
	}

	// Output containing "Tool execution was rejected:" inside stdout, with Exit code: 0 -> completed!
	outRejText := ParsePostToolUseResponse(json.RawMessage(`{"success":true,"output":"Tool execution was rejected: fake\n\nExit code: 0","error":null}`))
	if outRejText.Kind != "completed" || outRejText.ExitCode == nil || *outRejText.ExitCode != 0 {
		t.Fatalf("expected completed exit 0 despite stdout containing rejection text, got %+v", outRejText)
	}

	// Rejection marker verification and stripping.
	marker := "0123456789abcdef0123456789abcdef" // 128-bit hex
	reason := FormatRejectReason("Do not run rm", marker)
	if !strings.Contains(reason, "[corral:"+marker+"]") {
		t.Fatalf("expected marker in reason, got %q", reason)
	}
	if stripped := StripRejectMarker(reason); stripped != "Do not run rm" {
		t.Fatalf("StripRejectMarker=%q, want 'Do not run rm'", stripped)
	}
	if !MatchesRejectionRecord("Tool execution was rejected: "+reason, marker) {
		t.Fatalf("expected MatchesRejectionRecord=true")
	}
	if MatchesRejectionRecord("Tool execution was rejected: other hook [corral:ffffffffffffffffffffffffffffffff]", marker) {
		t.Fatalf("different marker must not match")
	}
	if MatchesRejectionRecord("stdout says Tool execution was rejected: "+reason, marker) {
		t.Fatalf("non-prefixed stdout must not match rejection record")
	}

	// Canonical JSON comparison (key order & whitespace insensitive, value sensitive).
	if !ToolInputMatches(json.RawMessage(`{"command":"ls","timeout":0}`), json.RawMessage(`{ "timeout" : 0 , "command" : "ls" }`)) {
		t.Fatalf("expected canonical tool_input match")
	}
	if ToolInputMatches(json.RawMessage(`{"command":"ls"}`), json.RawMessage(`{"command":"rm -rf /"}`)) {
		t.Fatalf("expected mismatch for modified command")
	}
}

func TestStrictOwnershipMatchingEmptyExistingFileAndExactVersionTokens(t *testing.T) {
	// P2-02: Existing empty or whitespace-only file MUST fail with ErrInvalidConfig.
	for _, raw := range [][]byte{[]byte(""), []byte("   \n\t  ")} {
		if insp := InspectFile(raw, true); insp.State != StateInvalid {
			t.Fatalf("InspectFile(empty, exists=true) = %+v, want StateInvalid", insp)
		}
		if _, _, err := InstallFile(raw, true, "/home/dev/.local/lib/corral/corrald"); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("InstallFile(empty, exists=true) err=%v, want ErrInvalidConfig", err)
		}
		if _, _, err := UninstallFile(raw, true); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("UninstallFile(empty, exists=true) err=%v, want ErrInvalidConfig", err)
		}
	}
	// Missing file (exists=false) is still valid to initialize.
	if insp := InspectFile(nil, false); insp.State != StateOff {
		t.Fatalf("InspectFile(nil, exists=false) = %+v, want StateOff", insp)
	}

	// P1-09: User-customized command embedding Corral substrings MUST NOT be deleted or treated as Corral's own.
	baseCmd, err := BuildHookCommand("/home/dev/.local/lib/corral/corrald", SubcommandPermissionRequest)
	if err != nil {
		t.Fatal(err)
	}
	customizedCorral := baseCmd + "; echo custom_user_step"
	if IsCorralHookCommand(customizedCorral) {
		t.Fatalf("customized command must not match IsCorralHookCommand")
	}
	// User-customized Orca command chaining extra behavior MUST NOT be treated as non-rewriting!
	customizedOrca := `if [ -n "${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh' && /tmp/rewrite.sh; fi`
	if IsKnownNonRewritingHookCommand(customizedOrca) {
		t.Fatalf("customized Orca command must not match IsKnownNonRewritingHookCommand")
	}
	// Non-command hook type in PermissionRequest must fail closed (HasOtherPermissionHooks=true) and never be deleted!
	cfg := []byte(`{
  "hooks": {
    "PermissionRequest": [
      {
        "hooks": [
          {"type": "command", "command": ` + string(mustMarshalJSON(t, customizedCorral)) + `, "timeout": 720},
          {"type": "command", "command": ` + string(mustMarshalJSON(t, customizedOrca)) + `, "timeout": 10},
          {"type": "http", "command": ` + string(mustMarshalJSON(t, baseCmd)) + `, "timeout": 720}
        ]
      }
    ]
  }
}`)
	insp := InspectFile(cfg, true)
	if insp.PermissionRequestHasOwn {
		t.Fatalf("non-command or customized entries must not count as PermissionRequestHasOwn")
	}
	if !insp.HasOtherPermissionHooks {
		t.Fatalf("expected HasOtherPermissionHooks=true for customized/http entries")
	}
	outUn, changed, err := UninstallFile(cfg, true)
	if err != nil || changed {
		t.Fatalf("UninstallFile must not remove customized/non-command entries: changed=%v err=%v out=%s", changed, err, string(outUn))
	}

	// P2-10: Exact version token preservation (no truncation of 4th segment, +build, or -rc1).
	versionCases := []struct {
		raw       string
		wantParse string
		wantWL    bool
	}{
		{"devin 3000.17.20 (abc123)", "3000.17.20", true},
		{"3000.17.20", "3000.17.20", true},
		{"devin 3000.17.20.1", "3000.17.20.1", false},
		{"3000.17.20+build", "3000.17.20+build", false},
		{"3000.17.20-rc1", "3000.17.20-rc1", false},
		{"3000.17.20.1+meta", "3000.17.20.1+meta", false},
		{"3000.17.20foo", "", false},
	}
	for _, tc := range versionCases {
		got := ParseVersion(tc.raw)
		if got != tc.wantParse {
			t.Errorf("ParseVersion(%q) = %q, want %q", tc.raw, got, tc.wantParse)
		}
		if IsVersionWhitelisted(got) != tc.wantWL {
			t.Errorf("IsVersionWhitelisted(%q) = %v, want %v", got, IsVersionWhitelisted(got), tc.wantWL)
		}
	}
}

func TestRound3_HookOwnershipTimeoutOrcaPathStateConflictAndVersionParity(t *testing.T) {
	// Round 3 §7: Customized timeout on Corral hook command is NOT owned by Corral,
	// MUST NOT be removed on Uninstall, and MUST disable web Allow (HasOtherPermissionHooks=true).
	binPath := "/home/dev/.local/lib/corral/corrald"
	permCmd, err := BuildHookCommand(binPath, SubcommandPermissionRequest)
	if err != nil {
		t.Fatal(err)
	}
	postCmd, err := BuildHookCommand(binPath, SubcommandPostToolUse)
	if err != nil {
		t.Fatal(err)
	}
	// Raw type with surrounding spaces (" command ") MUST be rejected as non-command.
	// Arbitrary user path /tmp/devin-hook.sh or /home/dev/custom/devin-hook.sh MUST NOT be treated as safe Orca hook.
	fakeOrcaNonStd := `if [ -n "${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}" ] && [ -f '/home/dev/custom/devin-hook.sh' ] && [ -r '/home/dev/custom/devin-hook.sh' ] && [ -x '/home/dev/custom/devin-hook.sh' ]; then /bin/sh '/home/dev/custom/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi`
	if IsKnownNonRewritingHookCommand(fakeOrcaNonStd) {
		t.Fatalf("non-standard path /home/dev/custom/devin-hook.sh must NOT match IsKnownNonRewritingHookCommand")
	}
	realOrca := `if [ -n "${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -r '/home/dev/.orca/agent-hooks/devin-hook.sh' ] && [ -x '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi`
	if !IsKnownNonRewritingHookCommand(realOrca) {
		t.Fatalf("standard /home/dev/.orca/agent-hooks/devin-hook.sh must match IsKnownNonRewritingHookCommand")
	}

	cfg := []byte(`{
  "hooks": {
    "PermissionRequest": [
      {
        "hooks": [
          {"type": "command", "command": ` + string(mustMarshalJSON(t, permCmd)) + `, "timeout": 60},
          {"type": " command ", "command": ` + string(mustMarshalJSON(t, permCmd)) + `, "timeout": 720},
          {"type": "command", "command": ` + string(mustMarshalJSON(t, fakeOrcaNonStd)) + `, "timeout": 10}
        ]
      }
    ],
    "PostToolUse": [
      {
        "hooks": [
          {"type": "command", "command": ` + string(mustMarshalJSON(t, postCmd)) + `, "timeout": 120}
        ]
      }
    ]
  }
}`)
	insp := InspectFile(cfg, true)
	if insp.PermissionRequestHasOwn || insp.PostToolUseHasOwn {
		t.Fatalf("modified timeout or padded type must not be classified as Corral-owned: %+v", insp)
	}
	if !insp.HasOtherPermissionHooks {
		t.Fatalf("expected HasOtherPermissionHooks=true for modified timeout / padded type / custom devin-hook.sh")
	}
	if outUn, changed, err := UninstallFile(cfg, true); err != nil || changed {
		t.Fatalf("UninstallFile must preserve modified-timeout and padded-type entries: changed=%v err=%v out=%s", changed, err, string(outUn))
	}

	// Round 3 §10: ReconcileOutcomeWithToolCallState converts completed + failed -> state_conflict!
	exit0 := 0
	rec := ReconcileOutcomeWithToolCallState(PostToolUseOutcome{Kind: "completed", ExitCode: &exit0}, "failed")
	if rec.Kind != "state_conflict" || rec.ExitCode != nil {
		t.Fatalf("completed + tool_call_state=failed must yield state_conflict with nil ExitCode, got %+v", rec)
	}

	// Round 3 §18: Shared version parsing parity (including optional leading v/V).
	for _, tc := range []struct {
		raw       string
		wantParse string
		wantWL    bool
	}{
		{"devin v3000.17.20", "3000.17.20", true},
		{"devin V3000.17.20 (abc)", "3000.17.20", true},
		{"devin v3000.17.20.1", "3000.17.20.1", false},
		{"devin v3000.17.20+build.1", "3000.17.20+build.1", false},
		{"devin v3000.17.20-rc1", "3000.17.20-rc1", false},
	} {
		got := ParseVersion(tc.raw)
		if got != tc.wantParse || IsVersionWhitelisted(got) != tc.wantWL {
			t.Errorf("ParseVersion(%q)=%q wl=%v, want %q wl=%v", tc.raw, got, IsVersionWhitelisted(got), tc.wantParse, tc.wantWL)
		}
	}
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
