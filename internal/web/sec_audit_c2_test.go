package web

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/store"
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

// TestReview1Item13_OpenCodeByteCapOverflowDoesNotReleaseSharedHostRecords verifies Review #13:
// when host record A reaches its per-host pending byte cap on a shared OpenCode
// permission request while sibling host record B still has headroom, A's
// overflow handling MUST ONLY drop/dismiss A's local card and MUST NOT call
// daemon permission.release (which would wipe out B's card too).
func TestReview1Item13_OpenCodeByteCapOverflowDoesNotReleaseSharedHostRecords(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	uA, err := h.srv.store.CreateUser(ctx, "oc-a", "OC A", "hash", "admin")
	if err != nil {
		t.Fatal(err)
	}
	uB, err := h.srv.store.CreateUser(ctx, "oc-b", "OC B", "hash", "user")
	if err != nil {
		t.Fatal(err)
	}
	hostA, err := h.srv.store.CreateHost(ctx, &store.Host{OwnerID: uA.ID, Name: "oc-host-a", Address: "10.0.2.1", Port: 22, Username: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}
	hostB, err := h.srv.store.CreateHost(ctx, &store.Host{OwnerID: uB.ID, Name: "oc-host-b", Address: "10.0.2.1", Port: 22, Username: "ubuntu"})
	if err != nil {
		t.Fatal(err)
	}

	h.srv.permHooks.maxPendingPerHost = 32
	h.srv.permHooks.maxPendingPerSession = 32
	h.srv.permHooks.maxPendingBytesPerHost = 1024

	var releaseCalls atomic.Int32
	h.srv.permHooks.overflowReleaseFn = func(_ context.Context, _, _ int64, _ string) error {
		releaseCalls.Add(1)
		return nil
	}

	// Pre-fill hostA's pending table with a 700-byte request so hostA will
	// exceed its 1024-byte cap on the next OpenCode request, while hostB is empty.
	fillPayload := json.RawMessage(`"` + strings.Repeat("a", 700) + `"`)
	ok, _, reason := h.srv.permHooks.upsertRequestTracked(uA.ID, hostA.ID, proto.PermissionRequestInfo{
		ID:        "req-fill-a",
		AgentKind: proto.PermissionAgentOpenCode,
		SessionID: "ses-fill-a",
		ToolName:  "Bash",
		ToolInput: fillPayload,
	}, permLaunchTarget{})
	if !ok || reason != "" {
		t.Fatalf("seed fill on hostA failed: ok=%v reason=%q", ok, reason)
	}

	// Now deliver a shared 500-byte OpenCode permission request to both hostA and hostB.
	sharedPayload := json.RawMessage(`"` + strings.Repeat("b", 500) + `"`)
	sharedReq := proto.PermissionRequestInfo{
		ID:        "req-oc-shared",
		AgentKind: proto.PermissionAgentOpenCode,
		SessionID: "ses-oc-shared",
		ToolName:  "Bash",
		ToolInput: sharedPayload,
	}
	refs := []gw.HostUserRef{
		{UserID: uA.ID, HostID: hostA.ID},
		{UserID: uB.ID, HostID: hostB.ID},
	}
	h.srv.onCorraldPermissionRequest(refs, sharedReq)

	time.Sleep(60 * time.Millisecond)

	if got := releaseCalls.Load(); got != 0 {
		t.Fatalf("OpenCode single-record byte-cap overflow called daemon permission.release %d time(s); must be 0 so sibling hostB cards are not wiped out!", got)
	}

	// Host A should not hold req-oc-shared, while Host B MUST still hold req-oc-shared.
	h.srv.permHooks.mu.Lock()
	bA := h.srv.permHooks.buckets[permScopeKey{ownerID: uA.ID, hostID: hostA.ID}]
	bB := h.srv.permHooks.buckets[permScopeKey{ownerID: uB.ID, hostID: hostB.ID}]
	_, inA := bA.pending["req-oc-shared"]
	var inB bool
	if bB != nil {
		_, inB = bB.pending["req-oc-shared"]
	}
	h.srv.permHooks.mu.Unlock()
	if inA {
		t.Fatal("overflowed hostA should not retain req-oc-shared")
	}
	if !inB {
		t.Fatal("sibling hostB should still retain req-oc-shared")
	}
}
