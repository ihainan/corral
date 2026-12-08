package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// TestConvoGatedLockRejectsReaderlessFIFO verifies SecAudit Item #11 (shell side):
// when the pane lock path in ~/.local/state/corral/run or XDG_RUNTIME_DIR is a
// readerless FIFO owned by the same user, convoGated MUST NOT block on opening
// the lock path.
func TestConvoGatedLockRejectsReaderlessFIFO(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	home := t.TempDir()
	runDir := filepath.Join(home, ".local", "state", "corral", "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(runDir, "corral-send-tmux-_99")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	// Also point convoSystemRunBase to a temp dir containing a readerless FIFO
	// so both _d1 and _d2 hit readerless FIFOs.
	sysBase := t.TempDir()
	uidDir := filepath.Join(sysBase, filepath.Base(home))
	_ = uidDir
	origBase := convoSystemRunBase
	convoSystemRunBase = sysBase
	t.Cleanup(func() { convoSystemRunBase = origBase })

	cmdStr := convoGatedCommand("claude", "tmux", "$1", "%99", "", 999999, 1, "sid", 0, []string{"Enter"}, 0)
	if strings.Contains(cmdStr, `9>>"$_lf"`) || strings.Contains(cmdStr, `8>>"$_lf"`) {
		t.Fatalf("convoGated script still uses blocking O_WRONLY append redirection on lock file")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sh, "-c", cmdStr)
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_RUNTIME_DIR=" + runDir,
		"PATH=/usr/bin:/bin",
		"LC_ALL=C",
	}
	cmd.Stdin = strings.NewReader("")
	_ = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatal("convoGated blocked on readerless FIFO lock path")
	}
}

// TestPermHookStoreEnforcesPendingByteCapAndStripsOverflowPayloads verifies
// SecAudit Item #16: gateway pending approval table enforces a per-host byte
// cap on both new inserts and existing-ID updates, and overflow tracking never
// retains oversized raw JSON payloads.
func TestPermHookStoreEnforcesPendingByteCapAndStripsOverflowPayloads(t *testing.T) {
	ps := &permHookStore{}
	ps.maxPendingPerHost = 32
	ps.maxPendingPerSession = 32
	ps.maxPendingBytesPerHost = 1024

	bigPayload := json.RawMessage(`"` + strings.Repeat("x", 600) + `"`)
	hugePayload := json.RawMessage(`"` + strings.Repeat("y", 1100) + `"`)

	// 1. First 600B request fits under 1024B cap.
	ok, isNew, reason := ps.upsertRequestTracked(1, 10, proto.PermissionRequestInfo{
		ID:        "req-1",
		AgentKind: proto.PermissionAgentOpenCode,
		SessionID: "ses-1",
		ToolName:  "Bash",
		ToolInput: bigPayload,
	}, permLaunchTarget{})
	if !ok || !isNew || reason != "" {
		t.Fatalf("first request: got ok=%v isNew=%v reason=%q, want true/true/empty", ok, isNew, reason)
	}

	// 2. Second 600B request pushes total over 1024B -> rejected with host_pending_bytes_cap.
	ok, isNew, reason = ps.upsertRequestTracked(1, 10, proto.PermissionRequestInfo{
		ID:        "req-2",
		AgentKind: proto.PermissionAgentOpenCode,
		SessionID: "ses-1",
		ToolName:  "Bash",
		ToolInput: bigPayload,
	}, permLaunchTarget{})
	if ok || isNew || reason != "host_pending_bytes_cap" {
		t.Fatalf("second request over byte cap: got ok=%v isNew=%v reason=%q, want false/false/host_pending_bytes_cap", ok, isNew, reason)
	}

	// 3. Updating existing req-1 with >1024B payload is also rejected.
	ok, _, reason = ps.upsertRequestTracked(1, 10, proto.PermissionRequestInfo{
		ID:        "req-1",
		AgentKind: proto.PermissionAgentOpenCode,
		SessionID: "ses-1",
		ToolName:  "Bash",
		ToolInput: hugePayload,
	}, permLaunchTarget{})
	if ok || reason != "host_pending_bytes_cap" {
		t.Fatalf("update over byte cap: got ok=%v reason=%q, want false/host_pending_bytes_cap", ok, reason)
	}

	// 4. syncHostWithOverflow enforces byte cap and reports overflow.
	_, _, ov := ps.syncHostWithOverflow(1, 10, []resolvedLaunchReq{
		{req: proto.PermissionRequestInfo{ID: "req-1", AgentKind: proto.PermissionAgentOpenCode, SessionID: "ses-1", ToolName: "Bash", ToolInput: bigPayload}},
		{req: proto.PermissionRequestInfo{ID: "req-3", AgentKind: proto.PermissionAgentOpenCode, SessionID: "ses-1", ToolName: "Bash", ToolInput: bigPayload}},
	}, 0)
	if len(ov) != 1 || ov[0].req.ID != "req-3" || ov[0].reason != "host_pending_bytes_cap" {
		t.Fatalf("syncHostWithOverflow expected req-3 overflowed by host_pending_bytes_cap, got %+v", ov)
	}

	// 5. beginOverflowRelease strips large JSON payloads so overflow tracking cannot balloon memory.
	ps.beginOverflowRelease(1, 10, proto.PermissionRequestInfo{
		ID:                    "req-2",
		AgentKind:             proto.PermissionAgentOpenCode,
		SessionID:             "ses-1",
		ToolName:              "Bash",
		ToolInput:             hugePayload,
		PermissionSuggestions: hugePayload,
	}, "host_pending_bytes_cap")
	ps.mu.Lock()
	st := ps.buckets[permScopeKey{ownerID: 1, hostID: 10}].overflowReleasing["req-2"]
	ps.mu.Unlock()
	if len(st.req.ToolInput) != 0 || len(st.req.PermissionSuggestions) != 0 {
		t.Fatalf("overflowReleasing retained raw JSON payloads: input=%d sugg=%d", len(st.req.ToolInput), len(st.req.PermissionSuggestions))
	}
}
