package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
            "command": "if [ -n \"${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}\" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi",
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
            "command": "if [ -n \"${ORCA_PANE_KEY-}${ORCA_AGENT_PANE-}\" ] && [ -f '/home/dev/.orca/agent-hooks/devin-hook.sh' ]; then /bin/sh '/home/dev/.orca/agent-hooks/devin-hook.sh'; else { command -p cat 2>/dev/null || cat; } >/dev/null 2>&1 || :; fi",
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
		SubmittedAt:   1000,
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
		AtMs:        1005,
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
		AtMs:        1010,
	})
	// 3) PostToolUse arrives with exit code 0 -> allow receipt with execution result, NEVER attributed to web operator!
	zero := 0
	s.onCorraldPermissionPostToolUse(refs, proto.PermissionPostToolUseEventData{
		ID:          "req-1",
		AgentKind:   proto.PermissionAgentDevin,
		LaunchToken: launchTok,
		SessionID:   "dv-1",
		ToolUseID:   "call-allow-ok",
		ToolName:    "exec",
		OutcomeKind: store.DevinOutcomeCompleted,
		ExitCode:    &zero,
		AtMs:        1020,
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
		AtMs:        1050,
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
