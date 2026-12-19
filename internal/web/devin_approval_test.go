package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/testutil"
)

func runDevinHookScript(t *testing.T, home, script string, stdin []byte, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(out), 0
}

func TestDevinHookScripts_AtomicMergeOrcaPreservationAndSafetyGuards(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "devin")
	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Pre-populate with user settings + real Orca hook entry.
	orcaInitial := []byte(`{
  "model": "swe-1.5",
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
}`)
	if err := os.WriteFile(cfgPath, orcaInitial, 0o600); err != nil {
		t.Fatal(err)
	}

	rawOut, code := runDevinHookScript(t, home, devinHookRead, nil)
	if code != 0 {
		t.Fatalf("devinHookRead failed: code=%d", code)
	}
	fr := parseDevinHookRead([]byte(rawOut))
	if fr.kind != "file" || !fr.sum {
		t.Fatalf("unexpected read: %+v", fr)
	}

	// Install Corral hook atomically.
	binPath := "/home/dev/.local/lib/corral/corrald"
	nextBytes, changed, err := devinhook.Install(fr.config, binPath)
	if err != nil || !changed {
		t.Fatalf("Install: changed=%v err=%v", changed, err)
	}
	out, code := runDevinHookScript(t, home, devinHookWrite, nextBytes, sha256HexBytes(fr.config), sha256HexBytes(nextBytes))
	if code != 0 || strings.TrimSpace(out) != "done" {
		t.Fatalf("devinHookWrite: code=%d out=%q", code, out)
	}

	// Verify 0600 permissions, Orca preserved, model preserved, Corral installed.
	st, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config.json perm = %o, want 0600", st.Mode().Perm())
	}
	written, _ := os.ReadFile(cfgPath)
	insp := devinhook.Inspect(written)
	if insp.State != devinhook.StateOn || !insp.HasOrcaHook || insp.HasOtherPermissionHooks {
		t.Fatalf("post-install inspect = %+v", insp)
	}
	if !strings.Contains(string(written), `"model": "swe-1.5"`) {
		t.Fatalf("user top-level field lost: %s", string(written))
	}

	// Concurrent modification guard (wrong prior sha -> exit 3, file untouched).
	_, code = runDevinHookScript(t, home, devinHookWrite, nextBytes, "0000000000000000000000000000000000000000000000000000000000000000", sha256HexBytes(nextBytes))
	if code != 3 {
		t.Fatalf("stale sha exit code = %d, want 3", code)
	}

	// Uninstall removes ONLY Corral entries and keeps Orca intact!
	unBytes, changed, err := devinhook.Uninstall(written)
	if err != nil || !changed {
		t.Fatalf("Uninstall: changed=%v err=%v", changed, err)
	}
	out, code = runDevinHookScript(t, home, devinHookWrite, unBytes, sha256HexBytes(written), sha256HexBytes(unBytes))
	if code != 0 || strings.TrimSpace(out) != "done" {
		t.Fatalf("uninstall write: code=%d out=%q", code, out)
	}
	afterUn, _ := os.ReadFile(cfgPath)
	inspAfter := devinhook.Inspect(afterUn)
	if inspAfter.State != devinhook.StateOff || !inspAfter.HasOrcaHook {
		t.Fatalf("post-uninstall inspect = %+v, want StateOff with Orca preserved", inspAfter)
	}

	// Symlink guard: refuse to write through symlink (exit 4).
	symHome := t.TempDir()
	symDir := filepath.Join(symHome, ".config", "devin")
	_ = os.MkdirAll(symDir, 0o700)
	targetFile := filepath.Join(symHome, "real.json")
	_ = os.WriteFile(targetFile, []byte("{}"), 0o600)
	_ = os.Symlink(targetFile, filepath.Join(symDir, "config.json"))
	_, code = runDevinHookScript(t, symHome, devinHookWrite, nextBytes, "none", sha256HexBytes(nextBytes))
	if code != 4 {
		t.Fatalf("symlink write exit code = %d, want 4", code)
	}
}

func TestDevinHookEndpoints_ConsentInvalidJSONAndOtherHooks(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)
	srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, ".config/devin") || strings.Contains(cmd, "devin")
	}))
	hostID := h.hostFor(admin, srv.Addr.Port)
	mustStatus(t, admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID}), 201, "open session")

	u := fmt.Sprintf("/api/hosts/%d/devin-hook", hostID)

	// GET initially returns state=off and file path.
	r := admin.do("GET", u, nil)
	mustStatus(t, r, 200, "get initial")
	j := r.json()
	if j["state"] != "off" || j["file"] != "~/.config/devin/config.json" {
		t.Fatalf("unexpected initial devin-hook info: %v", j)
	}

	// POST on=true WITHOUT confirmed=true MUST be rejected with 400 consent_required (task §1).
	r = admin.do("POST", u, map[string]any{"on": true, "confirmed": false})
	mustStatus(t, r, 400, "consent required")
	if r.json()["error"] != "consent_required" {
		t.Fatalf("expected consent_required, got %v", r.json())
	}

	// Invalid JSON in ~/.config/devin/config.json MUST abort cleanly without overwriting!
	cfgDir := filepath.Join(home, ".config", "devin")
	_ = os.MkdirAll(cfgDir, 0o700)
	cfgPath := filepath.Join(cfgDir, "config.json")
	invalidContent := []byte(`{"hooks": // invalid json`)
	_ = os.WriteFile(cfgPath, invalidContent, 0o600)

	r = admin.do("GET", u, nil)
	mustStatus(t, r, 200, "get invalid")
	if r.json()["cannot"] != "invalid" {
		t.Fatalf("expected cannot=invalid, got %v", r.json())
	}

	r = admin.do("POST", u, map[string]any{"on": false})
	mustStatus(t, r, 422, "abort invalid json")
	if got, _ := os.ReadFile(cfgPath); !bytes.Equal(got, invalidContent) {
		t.Fatalf("invalid config.json was modified: %q", string(got))
	}

	// Multi-hook detection: unknown rewriting PermissionRequest hook sets has_other_permission_hooks=true & allow_permitted=false (v4 二.7).
	otherHook := []byte(`{"hooks":{"PermissionRequest":[{"hooks":[{"type":"command","command":"/usr/local/bin/rewrite-input.sh","timeout":30}]}]}}`)
	_ = os.WriteFile(cfgPath, otherHook, 0o600)
	r = admin.do("GET", u, nil)
	mustStatus(t, r, 200, "get other hooks")
	j = r.json()
	if j["has_other_permission_hooks"] != true || j["allow_permitted"] != false {
		t.Fatalf("expected has_other_permission_hooks=true and allow_permitted=false, got %v", j)
	}
}

func TestDevinLaunchEnvInjectionAndTokenRedaction(t *testing.T) {
	tok := "deadbeef0123456789abcdef01234567"
	sock := "/home/dev/.local/state/corral/corrald.sock"
	cmd := agentTmuxCmd("devin-1", "/home/dev/proj", "devin", "", agentStart{
		permHookLaunch: tok,
		permHookSocket: sock,
	})
	if !strings.Contains(cmd, devinhook.EnvLaunchToken+"=") || !strings.Contains(cmd, devinhook.EnvSocketPath+"=") {
		t.Fatalf("tmux devin launch missing env vars: %s", cmd)
	}
	if strings.Contains(cmd, "--config") || strings.Contains(cmd, "--settings") {
		t.Fatalf("devin launch must NOT pass --config or --settings: %s", cmd)
	}

	// Verify pane_inspect redacts CORRAL_DEVIN_LAUNCH and --launch tokens!
	redacted := redactPermLaunchTokens(cmd)
	if strings.Contains(redacted, tok) {
		t.Fatalf("CORRAL_DEVIN_LAUNCH token was NOT redacted in pane_inspect: %s", redacted)
	}
	redactedFlag := redactPermLaunchTokens("/home/dev/.local/lib/corral/corrald devin-permission-request --launch " + tok)
	if strings.Contains(redactedFlag, tok) {
		t.Fatalf("--launch token was NOT redacted in pane_inspect: %s", redactedFlag)
	}
}

func TestDevinApprovalReceiptLifecycleAndReadOnlySQLiteVerification(t *testing.T) {
	h := newHarness(t)
	s := h.srv
	ctx := context.Background()

	// Create a real SQLite sessions.db matching Devin 3000.17.20 schema (v5 §1.2, §1.3).
	home := t.TempDir()
	dbDir := filepath.Join(home, ".local", "share", "devin", "cli")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "sessions.db")
	marker := "0123456789abcdef0123456789abcdef"

	seedSQL := `
import json, sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("CREATE TABLE message_nodes (node_id INTEGER PRIMARY KEY, session_id TEXT, chat_message TEXT)")
con.execute("CREATE TABLE tool_call_state (session_id TEXT, tool_call_id TEXT, state TEXT)")
m1 = json.dumps({"role": "tool", "tool_call_id": "call-rej-match", "content": "Tool execution was rejected: Denied by user [corral:" + sys.argv[2] + "]"})
m2 = json.dumps({"role": "tool", "tool_call_id": "call-rej-other", "content": "Tool execution was rejected: Denied by another hook"})
m3 = json.dumps({"role": "tool", "tool_call_id": "call-allow-ok", "content": "ok\nExit code: 0"})
con.execute("INSERT INTO message_nodes VALUES (1, 'dv-1', ?)", (m1,))
con.execute("INSERT INTO message_nodes VALUES (2, 'dv-1', ?)", (m2,))
con.execute("INSERT INTO message_nodes VALUES (3, 'dv-1', ?)", (m3,))
con.execute("INSERT INTO tool_call_state VALUES ('dv-1', 'call-rej-match', 'rejected')")
con.execute("INSERT INTO tool_call_state VALUES ('dv-1', 'call-rej-other', 'rejected')")
con.execute("INSERT INTO tool_call_state VALUES ('dv-1', 'call-allow-ok', 'completed')")
con.commit()
con.close()
`
	if out, err := exec.Command("python3", "-I", "-c", seedSQL, dbPath, marker).CombinedOutput(); err != nil {
		t.Fatalf("seed sessions.db failed: %v (%s)", err, string(out))
	}

	// Verify our read-only Python rejection verification script directly (marker via stdin, NEVER argv!).
	cmdMatch := exec.Command("python3", "-I", "-c", dvRejectionVerifyScript, "", "dv-1", "call-rej-match")
	cmdMatch.Env = append(os.Environ(), "HOME="+home, "XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	cmdMatch.Stdin = strings.NewReader(marker + "\n")
	outMatch, err := cmdMatch.Output()
	if err != nil {
		t.Fatalf("verify reject script failed: %v", err)
	}
	if strings.Contains(string(outMatch), marker) {
		t.Fatalf("dvRejectionVerifyScript must NEVER echo the reject marker!")
	}
	var parsedMatch struct {
		Found   bool   `json:"found"`
		Matched bool   `json:"matched"`
		State   string `json:"tool_call_state"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(outMatch), &parsedMatch); err != nil {
		t.Fatalf("parse script output %q: %v", string(outMatch), err)
	}
	if !parsedMatch.Found || !parsedMatch.Matched || parsedMatch.State != "rejected" {
		t.Fatalf("matched rejection verify = %+v, want found=true matched=true state=rejected", parsedMatch)
	}

	// Other hook rejection without our marker -> found=true, matched=false!
	cmdOther := exec.Command("python3", "-I", "-c", dvRejectionVerifyScript, "", "dv-1", "call-rej-other")
	cmdOther.Env = append(os.Environ(), "HOME="+home, "XDG_DATA_HOME="+filepath.Join(home, ".local", "share"))
	cmdOther.Stdin = strings.NewReader(marker + "\n")
	outOther, err := cmdOther.Output()
	if err != nil {
		t.Fatalf("verify other reject failed: %v", err)
	}
	var parsedOther struct {
		Found   bool `json:"found"`
		Matched bool `json:"matched"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(outOther), &parsedOther)
	if !parsedOther.Found || parsedOther.Matched {
		t.Fatalf("other hook rejection = %+v, want found=true matched=false", parsedOther)
	}

	// Verify separated receipt lifecycle in store + gateway handlers:
	// 1) Submission recorded (RPC ok) WITHOUT delivery ack -> delivery is NOT confirmed yet!
	hostID := int64(42)
	ownerID := int64(1)
	baseMs := time.Now().UnixMilli()
	if _, _, err := s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
		SessionID:     "web-sess-1",
		OwnerID:       ownerID,
		HostID:        hostID,
		Pane:          "pane-1",
		AgentSession:  "dv-1",
		RequestID:     "req-1",
		ToolUseID:     "call-allow-ok",
		ToolName:      "exec",
		ToolInputHash: devinhook.ToolInputSHA256(json.RawMessage(`{"command":"echo ok"}`)),
		Behavior:      "allow",
		UserID:        ownerID,
		Username:      "alice",
		SubmittedAt:   baseMs,
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := s.store.GetDevinApprovalRecord(ctx, hostID, "req-1", "dv-1", "call-allow-ok")
	if err != nil || rec == nil {
		t.Fatalf("GetDevinApprovalRecord: rec=%v err=%v", rec, err)
	}
	if rec.Delivery != nil {
		t.Fatalf("RPC submission alone must NOT set Delivery!")
	}
	if rBefore := rec.ToApprovalReceipt(); rBefore.Verdict != "delivery_unknown" {
		t.Fatalf("before delivery ack, verdict = %q, want delivery_unknown", rBefore.Verdict)
	}

	// 0) Seed whitelisted Devin host state so execution_result & rejection_adoption are active (Round 3 §12).
	if err := s.store.SetHostDevinEnabled(ctx, ownerID, hostID, true, true, false, devinhook.BaselineWhitelistedVersion); err != nil {
		t.Fatal(err)
	}

	// 2) Mint a valid Devin launch binding so spoofed events are rejected and bound events are accepted.
	launchTok, err := s.permHooks.mintDevinPreLaunchToken(ownerID, hostID, "/home/dev/.local/state/herdr/default.sock")
	if err != nil {
		t.Fatal(err)
	}
	refs := []gw.HostUserRef{{UserID: ownerID, HostID: hostID}}
	// Unbound / spoofed token must be ignored.
	s.onCorraldPermissionDelivered(refs, proto.PermissionDeliveredEventData{
		ID:          "req-1",
		AgentKind:   proto.PermissionAgentDevin,
		LaunchToken: "ffffffffffffffffffffffffffffffff",
		SessionID:   "dv-1",
		ToolUseID:   "call-allow-ok",
		Delivered:   true,
		AtMs:        baseMs + 5,
	})
	if recSpoof, _ := s.store.GetDevinApprovalRecord(ctx, hostID, "req-1", "dv-1", "call-allow-ok"); recSpoof.Delivery != nil {
		t.Fatalf("spoofed launch token must NOT record delivery!")
	}
	// Legitimate independent delivery ack arrives -> delivery recorded.
	s.onCorraldPermissionDelivered(refs, proto.PermissionDeliveredEventData{
		ID:          "req-1",
		AgentKind:   proto.PermissionAgentDevin,
		LaunchToken: launchTok,
		SessionID:   "dv-1",
		ToolUseID:   "call-allow-ok",
		Delivered:   true,
		AtMs:        baseMs + 10,
	})
	// 3) PostToolUse arrives with exit code 0 -> allow receipt with execution result, NEVER attributed to web operator!
	zero := 0
	s.onCorraldPermissionPostToolUse(refs, proto.PermissionPostToolUseEventData{
		ID:           "req-1",
		AgentKind:    proto.PermissionAgentDevin,
		LaunchToken:  launchTok,
		SessionID:    "dv-1",
		ToolUseID:    "call-allow-ok",
		ToolName:     "exec",
		ToolInput:    json.RawMessage(`{"command":"echo ok"}`),
		ToolInputSHA: devinhook.ToolInputSHA256(json.RawMessage(`{"command":"echo ok"}`)),
		OutcomeKind:  store.DevinOutcomeCompleted,
		ExitCode:     &zero,
		AtMs:         baseMs + 20,
	})
	rec, _ = s.store.GetDevinApprovalRecord(ctx, hostID, "req-1", "dv-1", "call-allow-ok")
	r1 := rec.ToApprovalReceipt()
	if r1.Verdict != "allow_delivered" || r1.ChoiceLabel != "allow_delivered:completed" || r1.Username != "" || r1.ActorSource != store.ReceiptActorUnknown {
		t.Fatalf("allow receipt must NOT attribute actor and must carry completed outcome: %+v", r1)
	}

	// 4) Circuit break event persists host circuit_broken=true!
	s.onCorraldDevinCircuitBreak(refs, proto.DevinCircuitBreakEventData{
		LaunchToken: launchTok,
		SessionID:   "dv-1",
		ToolUseID:   "call-mismatch",
		Reason:      "post_tool_use_input_mismatch",
		AtMs:        baseMs + 50,
	})
	hst, found, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil || !found || !hst.CircuitBroken {
		t.Fatalf("circuit breaker state not persisted: found=%v st=%+v err=%v", found, hst, err)
	}
}

func TestDevinCapabilitiesAdminAPI_DegradeOnlyNeverOpensNewVersions(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()

	// GET returns baseline whitelist (3000.17.20) with 6 capabilities (decision_adoption=false).
	r := admin.do("GET", "/api/admin/devin-capabilities", nil)
	mustStatus(t, r, 200, "get capabilities")
	j := r.json()
	versions, _ := j["whitelisted_versions"].([]any)
	if len(versions) == 0 || versions[0] != devinhook.BaselineWhitelistedVersion {
		t.Fatalf("expected whitelisted_versions with %s, got %v", devinhook.BaselineWhitelistedVersion, j)
	}

	// POST degrade for an UNWHITELISTED version (3000.17.21) is rejected — NEVER opens or adds new versions!
	r = admin.do("POST", "/api/admin/devin-capabilities/degrade", map[string]any{
		"version":    "3000.17.21",
		"capability": "structured_approval",
		"reason":     "probe attempted new version",
		"source":     "cliprobe",
	})
	mustStatus(t, r, 400, "unwhitelisted rejected")

	// POST degrade for whitelisted 3000.17.20 disables that capability persistently.
	r = admin.do("POST", "/api/admin/devin-capabilities/degrade", map[string]any{
		"version":    devinhook.BaselineWhitelistedVersion,
		"capability": string(devinhook.CapRejectionAdoption),
		"reason":     "daily cliprobe detected rejection format drift",
		"source":     "cliprobe",
	})
	mustStatus(t, r, 200, "degrade capability")
	if r.json()["ok"] != true {
		t.Fatalf("degrade response = %v", r.json())
	}

	// Verify effective capabilities reflect the degradation immediately.
	r = admin.do("GET", "/api/admin/devin-capabilities", nil)
	mustStatus(t, r, 200, "get after degrade")
	eff := r.json()["effective"].(map[string]any)
	caps := eff[devinhook.BaselineWhitelistedVersion].(map[string]any)
	if caps["rejection_adoption"] != false {
		t.Fatalf("expected rejection_adoption=false after degrade, got %v", caps)
	}

	// Degrading core structured_approval closes admission for that version.
	r = admin.do("POST", "/api/admin/devin-capabilities/degrade", map[string]any{
		"version":    devinhook.BaselineWhitelistedVersion,
		"capability": string(devinhook.CapStructuredApproval),
		"reason":     "hook decision schema broke",
		"source":     "cliprobe",
	})
	mustStatus(t, r, 200, "degrade structured_approval")

	r = admin.do("GET", "/api/admin/devin-capabilities", nil)
	mustStatus(t, r, 200, "get after core degrade")
	eff = r.json()["effective"].(map[string]any)
	caps = eff[devinhook.BaselineWhitelistedVersion].(map[string]any)
	if caps["structured_approval"] != false {
		t.Fatalf("expected structured_approval=false after core degrade, got %v", caps)
	}
}

func TestDevinApprovalReceipt_TimeoutReleaseWritesNoReceiptAndAcceptanceGateEnv(t *testing.T) {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	list, err := s.ListDevinApprovalReceipts(ctx, "web-sess-timeout", "pane-1", "dv-timeout-sess", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 receipts on timeout/release, got %d", len(list))
	}

	srv := &Server{store: s}
	t.Setenv("CORRAL_DEVIN_APPROVAL_OPEN", "0")
	if srv.devinApprovalAcceptanceOpen() {
		t.Fatalf("expected acceptance gate closed when CORRAL_DEVIN_APPROVAL_OPEN=0")
	}
	t.Setenv("CORRAL_DEVIN_APPROVAL_OPEN", "1")
	if !srv.devinApprovalAcceptanceOpen() {
		t.Fatalf("expected acceptance gate open when CORRAL_DEVIN_APPROVAL_OPEN=1")
	}
}

// Group 5, 6, 7 Round-2 regression tests (review1-report.md §5):
//   - Group 5: real Devin pending timeout writes 0 receipts + clock-skew immunity via RemainingSubmitMs (P2-08)
//   - Group 6: realistic 3000.17.20 sessions.db (>300 message_nodes rows, tool_call_state, stdin marker),
//     delivery-before-marker & marker-before-delivery race-free coordinator (P1-11),
//     GET probe preserving circuit_broken + CAS expected_gen breaker reset (P1-08),
//     empty existing config.json refusal (P2-02), and assistant/summary marker stripping (P3-02)
//   - Group 7: real Bearer PAT middleware auth on /api/v1/admin/devin-capabilities/degrade (P1-16, P2-10)
func TestDevinApprovalRound2_TimeoutClockSkewMarkerCoordinatorAndSessionsDB(t *testing.T) {
	t.Run("p2_08_real_timeout_writes_zero_receipts_and_clock_skew_immune", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })

		now := time.Now().UTC().Truncate(time.Second)
		s := &Server{store: st}
		s.permHooks.nowFn = func() time.Time { return now }

		tok, err := s.permHooks.mintDevinPreLaunchToken(1, 10, "/home/dev/.local/state/herdr/default.sock")
		if err != nil {
			t.Fatal(err)
		}
		s.permHooks.bindHerdrLaunch(tok, "/home/dev/.local/state/herdr/default.sock", "ws-1", "pane-1")

		// Remote wall clock is 1 hour behind gateway clock, yet RemainingSubmitMs is 300s!
		req := proto.PermissionRequestInfo{
			ID:                  "req-skew-1",
			AgentKind:           proto.PermissionAgentDevin,
			LaunchToken:         tok,
			SessionID:           "dv-skew-1",
			ToolUseID:           "call-skew-1",
			ToolName:            "exec",
			ToolInput:           json.RawMessage(`{"command":"ls"}`),
			CreatedAtMs:         now.Add(-time.Hour).UnixMilli(),
			WebSubmitDeadlineMs: now.Add(-50 * time.Minute).UnixMilli(),
			ExpiresAtMs:         now.Add(-49 * time.Minute).UnixMilli(),
			RemainingSubmitMs:   300_000,
		}
		tgt, _ := s.permHooks.lookupLaunch(tok)
		s.permHooks.upsertRequest(1, 10, req, tgt)

		pctx := permSessionCtx{
			OwnerID:        1,
			HostID:         10,
			WebSessionID:   "web-1",
			Persistence:    store.PersistHerdr,
			HerdrSocket:    "/home/dev/.local/state/herdr/default.sock",
			HerdrWorkspace: "ws-1",
			Pane:           "pane-1",
			DevinSessionID: "dv-skew-1",
		}
		// At T+100s: must STILL be active with ~200s remaining despite skewed wall clock!
		now = now.Add(100 * time.Second)
		matched, _ := s.permHooks.matchAllForConversation(pctx, proto.PermissionAgentDevin, "")
		if len(matched) != 1 || matched[0].RemainingMs == nil || *matched[0].RemainingMs != 200_000 {
			t.Fatalf("clock-skewed Devin request should still be active with 200000ms remaining, got %+v", matched)
		}

		// Advance clock past RemainingSubmitMs (T+301s): must expire & write ZERO receipts!
		now = now.Add(201 * time.Second)
		matched, _ = s.permHooks.matchAllForConversation(pctx, proto.PermissionAgentDevin, "")
		if len(matched) != 0 {
			t.Fatalf("expired Devin request should not match pending: %+v", matched)
		}
		recs, err := st.ListDevinApprovalReceipts(context.Background(), "web-1", "pane-1", "dv-skew-1", 20)
		if err != nil || len(recs) != 0 {
			t.Fatalf("timeout must write 0 receipts, got %d (err=%v)", len(recs), err)
		}
	})

	t.Run("p1_11_marker_delivery_coordinator_both_orders_fire_once", func(t *testing.T) {
		var coord devinRejectMarkerStore
		pm1 := &devinPendingRejectMarker{requestID: "req-m1", marker: "0123456789abcdef0123456789abcdef", createdAt: time.Now()}
		// Order 1: delivery arrives BEFORE Decide RPC returns and registers marker.
		if ready := coord.markDelivered("req-m1", true); ready != nil {
			t.Fatalf("delivery before marker should wait, got %+v", ready)
		}
		ready := coord.registerMarker("req-m1", pm1)
		if ready == nil || ready.requestID != "req-m1" {
			t.Fatalf("registerMarker after delivery must trigger verification immediately, got %+v", ready)
		}
		// Duplicate delivery must NOT fire a second time.
		if dup := coord.markDelivered("req-m1", true); dup != nil {
			t.Fatalf("duplicate delivery must not re-trigger verification")
		}

		// Order 2: marker registered BEFORE delivery arrives.
		pm2 := &devinPendingRejectMarker{requestID: "req-m2", marker: "fedcba9876543210fedcba9876543210", createdAt: time.Now()}
		if ready := coord.registerMarker("req-m2", pm2); ready != nil {
			t.Fatalf("marker before delivery should wait, got %+v", ready)
		}
		ready = coord.markDelivered("req-m2", true)
		if ready == nil || ready.requestID != "req-m2" {
			t.Fatalf("delivery after marker must trigger verification immediately, got %+v", ready)
		}

		// Order 3: delivery failed destroys pending marker without verifying.
		pm3 := &devinPendingRejectMarker{requestID: "req-m3", marker: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", createdAt: time.Now()}
		_ = coord.registerMarker("req-m3", pm3)
		if ready := coord.markDelivered("req-m3", false); ready != nil {
			t.Fatalf("failed delivery must not trigger verification")
		}
		if ready := coord.markDelivered("req-m3", true); ready != nil {
			t.Fatalf("canceled slot must remain empty after failed delivery")
		}
	})

	t.Run("p2_06_sessions_db_over_300_nodes_and_tool_call_state", func(t *testing.T) {
		home := t.TempDir()
		dbDir := filepath.Join(home, ".local", "share", "devin", "cli", "sessions")
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(dbDir, "sessions.db")
		marker := "0123456789abcdef0123456789abcdef"
		seedPy := `import json, sqlite3, sys
db_path, marker = sys.argv[1], sys.argv[2]
con = sqlite3.connect(db_path)
con.execute("CREATE TABLE sessions (id TEXT PRIMARY KEY, main_chain_id INTEGER, working_directory TEXT, title TEXT, last_activity_at INTEGER)")
con.execute("CREATE TABLE message_nodes (row_id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, node_id INTEGER, parent_node_id INTEGER, created_at INTEGER, metadata TEXT, chat_message TEXT)")
con.execute("CREATE TABLE tool_call_state (session_id TEXT, tool_call_id TEXT, state TEXT, updated_at INTEGER)")
con.execute("INSERT INTO sessions VALUES ('dv-300', 320, '/home/dev/app', 'test', 1700000000)")
# Put the rejected tool record at node_id=5, followed by >310 later nodes!
rej_msg = json.dumps({"role": "tool", "tool_call_id": "call-early-5", "content": "Tool execution was rejected: blocked in web [corral:" + marker + "]"})
con.execute("INSERT INTO message_nodes (session_id, node_id, parent_node_id, created_at, metadata, chat_message) VALUES ('dv-300', 5, 4, 1700000005, '{}', ?)", (rej_msg,))
# Real Devin 3000.17.20 stores tool call lifecycle states in table tool_call_state.
con.execute("INSERT INTO tool_call_state VALUES ('dv-300', 'call-done-6', 'completed', 1700000006)")
done_msg = json.dumps({"role": "tool", "tool_call_id": "call-done-6", "content": "ok\n\nExit code: 0"})
con.execute("INSERT INTO message_nodes (session_id, node_id, parent_node_id, created_at, metadata, chat_message) VALUES ('dv-300', 6, 5, 1700000006, '{}', ?)", (done_msg,))
for i in range(7, 325):
    m = json.dumps({"role": "assistant", "content": "filler message " + str(i)})
    con.execute("INSERT INTO message_nodes (session_id, node_id, parent_node_id, created_at, metadata, chat_message) VALUES ('dv-300', ?, ?, ?, '{}', ?)", (i, i-1, 1700000000+i, m))
con.commit()
con.close()
`
		if out, err := exec.Command("python3", "-I", "-c", seedPy, dbPath, marker).CombinedOutput(); err != nil {
			t.Fatalf("seed sessions.db: %v\n%s", err, string(out))
		}
		cmd := dvRejectionVerifyCommand(dbPath, "dv-300", "call-early-5")
		if strings.Contains(cmd, marker) {
			t.Fatalf("reject marker leaked into command argv!")
		}
		out, code := runDevinHookScript(t, home, cmd, []byte(marker+"\n"))
		if code != 0 || !strings.Contains(out, `"matched":true`) {
			t.Fatalf("expected early node (>300 behind tip) to match rejection, code=%d out=%q", code, out)
		}
		out2, code2 := runDevinHookScript(t, home, dvToolCallStateCommand(dbPath, "dv-300", "call-done-6"), nil)
		if code2 != 0 || !strings.Contains(out2, `"state":"completed"`) {
			t.Fatalf("expected tool_call_state=completed for early node, code=%d out=%q", code2, out2)
		}
	})

	t.Run("p1_08_probe_preserves_circuit_breaker_and_p2_02_empty_file_rejected", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		ctx := context.Background()

		if err := st.SetHostDevinEnabled(ctx, 1, 77, true, true, false, "3000.17.20"); err != nil {
			t.Fatal(err)
		}
		if err := st.TripHostDevinCircuitBreaker(ctx, 1, 77, "tool_input_mismatch"); err != nil {
			t.Fatal(err)
		}
		// Ordinary GET probe refresh MUST NOT clear circuit_broken!
		if err := st.UpdateHostDevinProbeState(ctx, 1, 77, "3000.17.20", true, false); err != nil {
			t.Fatal(err)
		}
		hst, ok, err := st.GetHostDevinApprovalState(ctx, 1, 77)
		if err != nil || !ok || !hst.CircuitBroken || hst.CircuitGen != 1 {
			t.Fatalf("probe refresh wiped circuit breaker: ok=%v st=%+v err=%v", ok, hst, err)
		}
		// Stale expected_gen MUST fail CAS reset.
		if reset, _, err := st.ResetHostDevinCircuitBreaker(ctx, 1, 77, 999); err != nil || reset {
			t.Fatalf("stale expected_gen should fail reset: reset=%v err=%v", reset, err)
		}
		// Matching expected_gen succeeds.
		if reset, _, err := st.ResetHostDevinCircuitBreaker(ctx, 1, 77, hst.CircuitGen); err != nil || !reset {
			t.Fatalf("matching expected_gen should reset breaker: reset=%v err=%v", reset, err)
		}

		// P2-02: Existing empty config.json MUST be rejected as invalid_config.
		if _, _, err := devinhook.InstallFile([]byte("   \n"), true, "/home/dev/.local/lib/corral/corrald"); !errors.Is(err, devinhook.ErrInvalidConfig) {
			t.Fatalf("expected ErrInvalidConfig for existing empty config.json, got %v", err)
		}
	})

	t.Run("p3_02_convo_strips_reject_marker_across_all_roles", func(t *testing.T) {
		marker := "0123456789abcdef0123456789abcdef"
		var dv convo.Devin
		lines := strings.Join([]string{
			`{"k":"s","title":"Title [corral:` + marker + `]"}`,
			`{"k":"u","id":"u1","c":"User asks [corral:` + marker + `]"}`,
			`{"k":"a","id":"a1","th":"Thinking [corral:` + marker + `]","c":"Assistant quoted [corral:` + marker + `]"}`,
			`{"k":"sum","id":"s1","c":"Compacted summary [corral:` + marker + `]"}`,
		}, "\n") + "\n"
		dv.Feed([]byte(lines))
		raw, err := json.Marshal(dv.Since(0))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), marker) || strings.Contains(dv.Title(), marker) {
			t.Fatalf("reject marker leaked into convo entries or title: title=%q entries=%s", dv.Title(), string(raw))
		}
	})
}

// Group 7 Round-2 regression test: real Bearer PAT admin middleware auth on
// /api/v1/admin/devin-capabilities and /api/v1/admin/devin-capabilities/degrade (P1-16, P2-10).
func TestDevinCapabilitiesV1AdminPATMiddlewareAuth(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	alice := h.member(admin, "alice")

	// Mint admin read PAT, admin write PAT, and non-admin member write PAT.
	r := admin.do("POST", "/api/me/tokens", map[string]any{"name": "cliprobe-read", "scope": "read"})
	mustStatus(t, r, http.StatusCreated, "admin read token")
	adminReadTok := r.json()["token"].(string)

	r = admin.do("POST", "/api/me/tokens", map[string]any{"name": "cliprobe-write", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "admin write token")
	adminWriteTok := r.json()["token"].(string)

	r = alice.do("POST", "/api/me/tokens", map[string]any{"name": "alice-write", "scope": "write"})
	mustStatus(t, r, http.StatusCreated, "alice write token")
	aliceWriteTok := r.json()["token"].(string)

	// 1. Missing/invalid Bearer token -> 401.
	res, _ := h.bearerDo("GET", "/api/v1/admin/devin-capabilities", "", nil, nil)
	mustStatus(t, res, http.StatusUnauthorized, "missing bearer -> 401")
	res, _ = h.bearerDo("POST", "/api/v1/admin/devin-capabilities/degrade", "crl_invalid_token", map[string]any{
		"version": devinhook.BaselineWhitelistedVersion, "capabilities": []string{"execution_result"},
	}, nil)
	mustStatus(t, res, http.StatusUnauthorized, "invalid bearer -> 401")

	// 2. Non-admin member PAT -> 403 on both GET and POST.
	res, _ = h.bearerDo("GET", "/api/v1/admin/devin-capabilities", aliceWriteTok, nil, nil)
	mustStatus(t, res, http.StatusForbidden, "non-admin PAT GET -> 403")
	res, _ = h.bearerDo("POST", "/api/v1/admin/devin-capabilities/degrade", aliceWriteTok, map[string]any{
		"version": devinhook.BaselineWhitelistedVersion, "capabilities": []string{"execution_result"},
	}, nil)
	mustStatus(t, res, http.StatusForbidden, "non-admin PAT POST -> 403")

	// 3. Admin read-only PAT -> 200 on GET, 403 on POST degrade.
	res, _ = h.bearerDo("GET", "/api/v1/admin/devin-capabilities", adminReadTok, nil, nil)
	mustStatus(t, res, http.StatusOK, "admin read PAT GET -> 200")
	res, _ = h.bearerDo("POST", "/api/v1/admin/devin-capabilities/degrade", adminReadTok, map[string]any{
		"version": devinhook.BaselineWhitelistedVersion, "capabilities": []string{"execution_result"},
	}, nil)
	mustStatus(t, res, http.StatusForbidden, "admin read PAT POST -> 403")

	// 4. P2-10: Unwhitelisted 4-part / build / prerelease versions rejected with 400 (never truncated!).
	for _, badVer := range []string{"3000.17.20.1", "3000.17.20+build.9", "3000.17.20-rc1", "3000.17.21"} {
		res, _ = h.bearerDo("POST", "/api/v1/admin/devin-capabilities/degrade", adminWriteTok, map[string]any{
			"version": badVer, "capabilities": []string{"execution_result"}, "reason": "probe_failed",
		}, nil)
		mustStatus(t, res, http.StatusBadRequest, "non-exact version rejected: "+badVer)
	}

	// 5. Admin write PAT -> 200 degrades whitelisted 3000.17.20 capability!
	res, _ = h.bearerDo("POST", "/api/v1/admin/devin-capabilities/degrade", adminWriteTok, map[string]any{
		"version":      devinhook.BaselineWhitelistedVersion,
		"capabilities": []string{string(devinhook.CapExecutionResult)},
		"reason":       "execution_result_tail_format_changed",
		"source":       "cliprobe",
	}, nil)
	mustStatus(t, res, http.StatusOK, "admin write PAT degrade -> 200")
	capsMap, _ := res.json()["capabilities"].(map[string]any)
	if capsMap["execution_result"] != false {
		t.Fatalf("expected execution_result=false in degrade response: %v", res.json())
	}
}

// TestDevinApprovalRound3_AllWebFixes covers Round 3 §2, §5, §6, §8, §12, §14, §15, §16.
func TestDevinApprovalRound3_AllWebFixes(t *testing.T) {
	// 1. Round 3 §2: devinHookRead resolves devin_bin=<abs> via agentSupplementPathBody.
	t.Run("r3_02_devin_hook_read_resolves_devin_bin", func(t *testing.T) {
		tmpHome := t.TempDir()
		binDir := filepath.Join(tmpHome, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		fakeDevin := filepath.Join(binDir, "devin")
		if err := os.WriteFile(fakeDevin, []byte("#!/bin/sh\necho 'devin 3000.17.20'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", devinHookRead)
		cmd.Env = []string{"HOME=" + tmpHome, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("devinHookRead failed: %v\n%s", err, string(out))
		}
		res := parseDevinHookRead(out)
		if res.devinVersion != "3000.17.20" || res.devinBin != fakeDevin {
			t.Fatalf("parseDevinHookRead = %+v, want version=3000.17.20 bin=%q", res, fakeDevin)
		}
	})

	// 2. Round 3 §5: orphanDevinReleaseRef refuses foreign gateway / foreign scope.
	t.Run("r3_05_orphan_release_ref_guards_shared_corrald", func(t *testing.T) {
		h := newHarness(t)
		s := h.srv
		myGW := s.devinGatewayInstanceID()
		refs := []gw.HostUserRef{{UserID: 1, HostID: 10}, {UserID: 2, HostID: 20}}

		if _, ok := s.orphanDevinReleaseRef(refs, proto.PermissionRequestInfo{
			ID: "r1", Scope: proto.DevinScopeKey(1, 10), GatewayInstanceID: "other-gw",
		}); ok {
			t.Fatalf("must NOT release request owned by another gateway instance")
		}
		if _, ok := s.orphanDevinReleaseRef(refs, proto.PermissionRequestInfo{
			ID: "r2", Scope: proto.DevinScopeKey(9, 99), GatewayInstanceID: myGW,
		}); ok {
			t.Fatalf("must NOT release request owned by non-matching scope")
		}
		if _, ok := s.orphanDevinReleaseRef(refs, proto.PermissionRequestInfo{
			ID: "r3", Scope: "", GatewayInstanceID: myGW,
		}); ok {
			t.Fatalf("must NOT release request with empty scope")
		}
		ref, ok := s.orphanDevinReleaseRef(refs, proto.PermissionRequestInfo{
			ID: "r4", Scope: proto.DevinScopeKey(2, 20), GatewayInstanceID: myGW,
		})
		if !ok || ref.UserID != 2 || ref.HostID != 20 {
			t.Fatalf("expected owned ref (2, 20), got ok=%v ref=%+v", ok, ref)
		}
	})

	// 3. Round 3 §6: POST /api/hosts/{id}/devin-hook reset_breaker requires expected_gen > 0.
	t.Run("r3_06_reset_breaker_requires_positive_expected_gen", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv := h.sshServer(t.TempDir())
		hostID := h.hostFor(admin, srv.Addr.Port)
		ctx := context.Background()
		_ = h.srv.store.SetHostDevinEnabled(ctx, 1, hostID, true, true, false, devinhook.BaselineWhitelistedVersion)
		_ = h.srv.store.TripHostDevinCircuitBreaker(ctx, 1, hostID, "tamper")

		// Missing expected_gen -> 400 expected_gen_required
		r := admin.do("POST", fmt.Sprintf("/api/hosts/%d/devin-hook", hostID), map[string]any{
			"reset_breaker": true,
		})
		mustStatus(t, r, http.StatusBadRequest, "missing expected_gen rejected")
		if r.json()["error"] != "expected_gen_required" {
			t.Fatalf("expected error=expected_gen_required, got %v", r.json())
		}
		// Zero expected_gen -> 400 expected_gen_required
		r = admin.do("POST", fmt.Sprintf("/api/hosts/%d/devin-hook", hostID), map[string]any{
			"reset_breaker": true,
			"expected_gen":  0,
		})
		mustStatus(t, r, http.StatusBadRequest, "zero expected_gen rejected")
		st, _, _ := h.srv.store.GetHostDevinApprovalState(ctx, 1, hostID)
		if !st.CircuitBroken {
			t.Fatalf("invalid reset_breaker cleared circuit_broken!")
		}
	})

	// 4. Round 3 §8: Concurrent duplicate submissions grant unique ownership; indeterminate RPC keeps row for late delivery.
	t.Run("r3_08_concurrent_submission_unique_owner_and_unknown_rpc_reconciles", func(t *testing.T) {
		h := newHarness(t)
		s := h.srv
		ctx := context.Background()
		const ownerID, hostID int64 = 1, 88
		baseMs := time.Now().UnixMilli()

		var winners atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, inserted, err := s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
					SessionID: "ws-r3-8", OwnerID: ownerID, HostID: hostID, Pane: "p1",
					AgentSession: "dv-r3-8", RequestID: "req-race-8", ToolUseID: "call-race-8",
					Behavior: "allow", UserID: int64(idx + 1), Username: fmt.Sprintf("u%d", idx+1),
					SubmitState: store.DevinSubmitPending, SubmittedAt: baseMs,
				})
				if err == nil && inserted {
					winners.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("expected exactly 1 submission winner, got %d", winners.Load())
		}
		// Indeterminate RPC outcome marks SubmitState=unknown (preserves row), and late delivery still merges!
		if err := s.store.FinalizeDevinSubmission(ctx, hostID, "req-race-8", store.DevinSubmitUnknown); err != nil {
			t.Fatal(err)
		}
		if err := s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID: hostID, RequestID: "req-race-8", Status: store.DevinDeliveryDelivered, DeliveredAt: baseMs + 10,
		}); err != nil {
			t.Fatal(err)
		}
		rec, err := s.store.GetDevinApprovalRecord(ctx, hostID, "req-race-8", "", "")
		if err != nil || rec == nil || rec.Delivery == nil {
			t.Fatalf("unknown submission failed to reconcile late delivery: %+v err=%v", rec, err)
		}
		if rec.Submission.SubmitState != store.DevinSubmitUnknown || rec.Delivery.Status != store.DevinDeliveryDelivered {
			t.Fatalf("unexpected reconciled state: sub=%+v del=%+v", rec.Submission, rec.Delivery)
		}
	})

	// 5. Round 3 §12: !wl boolean inversion fixed — unwhitelisted host fails closed on execution_result & rejection_adoption!
	t.Run("r3_12_unwhitelisted_host_fails_closed_on_execution_and_rejection_adoption", func(t *testing.T) {
		h := newHarness(t)
		s := h.srv
		ctx := context.Background()
		const ownerID, hostID int64 = 1, 91
		// Explicitly non-whitelisted version (wl=false).
		_ = s.store.SetHostDevinEnabled(ctx, ownerID, hostID, true, true, false, "3000.99.99")
		launchTok, err := s.permHooks.mintDevinPreLaunchToken(ownerID, hostID, "/home/dev/.local/state/herdr/default.sock")
		if err != nil {
			t.Fatal(err)
		}
		refs := []gw.HostUserRef{{UserID: ownerID, HostID: hostID}}
		baseMs := time.Now().UnixMilli()

		_, _, _ = s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
			SessionID: "ws-12", OwnerID: ownerID, HostID: hostID, Pane: "p1",
			AgentSession: "dv-12", RequestID: "req-wl-allow", ToolUseID: "call-wl-allow",
			Behavior: "allow", ToolInputHash: devinhook.ToolInputSHA256(json.RawMessage(`{"command":"ls"}`)),
			SubmittedAt: baseMs,
		})
		_ = s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID: hostID, RequestID: "req-wl-allow", Status: store.DevinDeliveryDelivered, DeliveredAt: baseMs + 5,
		})
		zero := 0
		s.onCorraldPermissionPostToolUse(refs, proto.PermissionPostToolUseEventData{
			ID: "req-wl-allow", AgentKind: proto.PermissionAgentDevin, LaunchToken: launchTok,
			SessionID: "dv-12", ToolUseID: "call-wl-allow", ToolName: "exec",
			ToolInput:    json.RawMessage(`{"command":"ls"}`),
			ToolInputSHA: devinhook.ToolInputSHA256(json.RawMessage(`{"command":"ls"}`)),
			OutcomeKind:  store.DevinOutcomeCompleted, ExitCode: &zero, AtMs: baseMs + 10,
		})
		recAllow, _ := s.store.GetDevinApprovalRecord(ctx, hostID, "req-wl-allow", "", "")
		if recAllow == nil || recAllow.Execution == nil || recAllow.Execution.Outcome != store.DevinOutcomeUnknown {
			t.Fatalf("unwhitelisted host must NOT adopt completed outcome (fail-closed -> unknown): %+v", recAllow)
		}

		// Rejection adoption must also NOT trigger when wl=false!
		_, _, _ = s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
			SessionID: "ws-12", OwnerID: ownerID, HostID: hostID, Pane: "p1",
			AgentSession: "dv-12", RequestID: "req-wl-deny", ToolUseID: "call-wl-deny",
			Behavior: "deny", UserID: 1, Username: "alice", SubmittedAt: baseMs + 20,
		})
		var verifyCalls atomic.Int32
		devinVerifyMu.Lock()
		origHook := devinRejectionVerifyHook
		devinRejectionVerifyHook = func(_ context.Context, _ int64, _, _, _ string) (bool, bool, string) {
			verifyCalls.Add(1)
			return true, true, "rejected"
		}
		devinVerifyMu.Unlock()
		t.Cleanup(func() {
			devinVerifyMu.Lock()
			devinRejectionVerifyHook = origHook
			devinVerifyMu.Unlock()
		})
		s.startDevinRejectionVerify(&devinPendingRejectMarker{
			ownerID: ownerID, hostID: hostID, requestID: "req-wl-deny",
			agentSession: "dv-12", toolUseID: "call-wl-deny", marker: "0123456789abcdef0123456789abcdef",
		})
		time.Sleep(50 * time.Millisecond)
		if verifyCalls.Load() != 0 {
			t.Fatalf("rejection verify must NOT run when wl=false, got %d calls", verifyCalls.Load())
		}
	})

	// 6. Round 3 §14: runDevinRejectionVerify retries past (found=true, matched=false) until matched=true!
	t.Run("r3_14_rejection_verify_continues_after_found_unmatched", func(t *testing.T) {
		h := newHarness(t)
		s := h.srv
		ctx := context.Background()
		const ownerID, hostID int64 = 1, 92
		baseMs := time.Now().UnixMilli()
		_ = s.store.SetHostDevinEnabled(ctx, ownerID, hostID, true, true, false, devinhook.BaselineWhitelistedVersion)
		_, _, _ = s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
			SessionID: "ws-14", OwnerID: ownerID, HostID: hostID, Pane: "p1",
			AgentSession: "dv-14", RequestID: "req-retry-14", ToolUseID: "call-retry-14",
			Behavior: "deny", UserID: 1, Username: "alice", SubmittedAt: baseMs,
		})
		_ = s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID: hostID, RequestID: "req-retry-14", Status: store.DevinDeliveryDelivered, DeliveredAt: baseMs + 5,
		})

		var attempts atomic.Int32
		devinVerifyMu.Lock()
		origHook := devinRejectionVerifyHook
		devinRejectionVerifyHook = func(_ context.Context, _ int64, _, _, _ string) (bool, bool, string) {
			if attempts.Add(1) == 1 {
				return true, false, "completed" // older row with same tool_call_id!
			}
			return true, true, "rejected" // new row flushed on attempt 2!
		}
		devinVerifyMu.Unlock()
		t.Cleanup(func() {
			devinVerifyMu.Lock()
			devinRejectionVerifyHook = origHook
			devinVerifyMu.Unlock()
		})

		s.runDevinRejectionVerify(&devinPendingRejectMarker{
			ownerID: ownerID, hostID: hostID, requestID: "req-retry-14",
			agentSession: "dv-14", toolUseID: "call-retry-14", marker: "0123456789abcdef0123456789abcdef",
		})
		if attempts.Load() < 2 {
			t.Fatalf("expected >= 2 attempts after found&&!matched, got %d", attempts.Load())
		}
		rec, _ := s.store.GetDevinApprovalRecord(ctx, hostID, "req-retry-14", "", "")
		if rec.Execution == nil || !rec.Execution.RejectionAdopted {
			t.Fatalf("expected RejectionAdopted=true on retry 2, got %+v", rec.Execution)
		}
	})

	// 7. Round 3 §15: Bounded tool_call_state worker pool reconciles completed + failed -> state_conflict!
	t.Run("r3_15_bounded_tool_state_worker_pool_reconciles_state_conflict", func(t *testing.T) {
		h := newHarness(t)
		s := h.srv
		ctx := context.Background()
		const ownerID, hostID int64 = 1, 93
		baseMs := time.Now().UnixMilli()
		_ = s.store.SetHostDevinEnabled(ctx, ownerID, hostID, true, true, false, devinhook.BaselineWhitelistedVersion)
		if _, _, err := s.store.RecordDevinSubmission(ctx, store.DevinApprovalSubmission{
			SessionID: "ws-15", OwnerID: ownerID, HostID: hostID, Pane: "p1",
			DBPath:       "/home/dev/.local/share/devin/cli/sessions/sessions.db",
			AgentSession: "dv-15", RequestID: "req-pool-15", ToolUseID: "call-pool-15",
			Behavior: "allow", SubmittedAt: baseMs,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID: hostID, RequestID: "req-pool-15", Status: store.DevinDeliveryDelivered, DeliveredAt: baseMs + 5,
		}); err != nil {
			t.Fatal(err)
		}
		exit0 := 0
		if err := s.store.UpsertDevinExecution(ctx, store.DevinApprovalExecution{
			HostID: hostID, RequestID: "req-pool-15", AgentSession: "dv-15", ToolUseID: "call-pool-15",
			Outcome: store.DevinOutcomeCompleted, ExitCode: &exit0, UpdatedAt: baseMs + 10,
		}); err != nil {
			t.Fatal(err)
		}

		doneCh := make(chan struct{}, 1)
		devinVerifyMu.Lock()
		origStateHook := devinToolCallStateHook
		devinToolCallStateHook = func(_ context.Context, _ int64, _, _ string) string {
			select {
			case doneCh <- struct{}{}:
			default:
			}
			return "failed"
		}
		devinVerifyMu.Unlock()
		t.Cleanup(func() {
			devinVerifyMu.Lock()
			devinToolCallStateHook = origStateHook
			devinVerifyMu.Unlock()
		})

		s.enqueueDevinToolStateCheck(devinToolStateTask{
			ownerID: ownerID, hostID: hostID, webSessionID: "ws-15",
			dbPath:    "/home/dev/.local/share/devin/cli/sessions/sessions.db",
			requestID: "req-pool-15", agentSession: "dv-15", toolUseID: "call-pool-15",
			parsed: devinhook.PostToolUseOutcome{Kind: store.DevinOutcomeCompleted, ExitCode: &exit0},
			atMs:   baseMs + 10,
		})
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("tool_call_state worker pool did not execute task")
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			rec, _ := s.store.GetDevinApprovalRecord(ctx, hostID, "req-pool-15", "", "")
			if rec != nil && rec.Execution != nil && rec.Execution.Outcome == store.DevinOutcomeStateConflict {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		rec, err := s.store.GetDevinApprovalRecord(ctx, hostID, "req-pool-15", "", "")
		t.Fatalf("worker pool did not reconcile completed+failed to state_conflict: rec=%+v err=%v", rec, err)
	})

	// 8. Round 3 §16: Reconnect sync does NOT double-subtract elapsed time from RemainingSubmitMs,
	// and explicit HasSubmitDeadline=true with RemainingSubmitMs=0 stays expired (never resets to 600s).
	t.Run("r3_16_reconnect_remaining_ms_no_double_subtract_and_zero_expired", func(t *testing.T) {
		curNow := time.Now().UTC().Truncate(time.Second)
		ps := &permHookStore{nowFn: func() time.Time { return curNow }}

		herdrSock := "/home/dev/.local/state/herdr/default.sock"
		tgt := permLaunchTarget{
			OwnerID:         1,
			HostID:          94,
			HerdrSocket:     herdrSock,
			HerdrSocketHash: herdrSocketHash(herdrSock),
			Pane:            "pane-16",
		}
		sessCtx := permSessionCtx{
			OwnerID:        1,
			HostID:         94,
			WebSessionID:   "ws-16",
			Persistence:    store.PersistHerdr,
			HerdrSocket:    herdrSock,
			Pane:           "pane-16",
			DevinSessionID: "dv-16",
		}
		// Initial arrival at T0 with 600s remaining.
		req0 := proto.PermissionRequestInfo{
			ID: "req-reconn-16", AgentKind: proto.PermissionAgentDevin,
			SessionID: "dv-16", ToolUseID: "call-16", ToolName: "exec",
			RemainingSubmitMs: 600_000, HasSubmitDeadline: true,
		}
		if !ps.upsertRequest(1, 94, req0, tgt) {
			t.Fatal("upsertRequest failed")
		}

		// Advance clock 400s; reconnect sync arrives carrying fresh RemainingSubmitMs=200_000.
		// Must preserve exact 200_000ms (NOT 200_000 - 400_000 = 0!).
		curNow = curNow.Add(400 * time.Second)
		reqSync := req0
		reqSync.RemainingSubmitMs = 200_000
		ps.syncHostWithOverflow(1, 94, []resolvedLaunchReq{{req: reqSync, target: tgt}}, 0)

		reqs, _ := ps.matchAllForConversation(sessCtx, proto.PermissionAgentDevin, "")
		if len(reqs) != 1 {
			t.Fatalf("expected 1 active Devin request after reconnect sync, got %d", len(reqs))
		}
		if reqs[0].RemainingMs == nil || *reqs[0].RemainingMs != 200_000 {
			t.Fatalf("reconnect sync double-subtracted RemainingMs: got %v, want 200000", reqs[0].RemainingMs)
		}

		// Explicit expired request (HasSubmitDeadline=true, RemainingSubmitMs=0, WebSubmitExpired=true)
		// MUST be filtered out immediately as expired (never fall back to 600_000!).
		reqExp := proto.PermissionRequestInfo{
			ID: "req-exp-16", AgentKind: proto.PermissionAgentDevin,
			SessionID: "dv-16", ToolUseID: "call-exp-16", ToolName: "exec",
			RemainingSubmitMs: 0, HasSubmitDeadline: true, WebSubmitExpired: true,
		}
		if !ps.upsertRequest(1, 94, reqExp, tgt) {
			t.Fatal("upsertRequest(expired) failed")
		}
		reqsAfter, _ := ps.matchAllForConversation(sessCtx, proto.PermissionAgentDevin, "")
		for _, item := range reqsAfter {
			if item.ID == "req-exp-16" {
				t.Fatalf("expired Devin request fell back to active card with RemainingMs=%d, want filtered out", item.RemainingMs)
			}
		}
	})
}
