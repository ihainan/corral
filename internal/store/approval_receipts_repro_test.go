package store

import (
	"context"
	"os"
	"testing"
	"time"
)

// 13. Approval receipts DB unique index must include agent_session so two
// distinct agent sessions running sequentially in the same (session_id, pane)
// cannot collide when an instance_id is reused.
func TestScreenMatchRepro_ApprovalReceiptUniqueKeyMissingAgentSession(t *testing.T) {
	if os.Getenv("CORRAL_SCREENMATCH_REPRO") != "1" {
		t.Skip("set CORRAL_SCREENMATCH_REPRO=1 to run screen-match/receipt redesign reproduction tests")
	}

	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	alice, err := st.CreateUser(ctx, "alice", "Alice", "hash-alice", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	host, err := st.CreateHost(ctx, &Host{
		OwnerID:  alice.ID,
		Name:     "devbox",
		Address:  "127.0.0.1",
		Port:     22,
		Username: "dev",
		Auth:     AuthPassword,
	})
	if err != nil {
		t.Fatalf("CreateHost: %v", err)
	}

	now := time.Now()
	_, ins1, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:    "sess-sample-1",
		OwnerID:      alice.ID,
		HostID:       host.ID,
		Pane:         "w1:p1",
		AgentSession: "agent-session-alpha",
		InstanceID:   "call_reused_1",
		ToolName:     "Bash",
		Command:      "ls /home/dev/sample-project",
		ChoiceKey:    "1",
		ChoiceLabel:  "Yes",
		UserID:       alice.ID,
		Username:     alice.Username,
		CreatedAt:    now.Add(-5 * time.Second).UnixMilli(),
	})
	if err != nil || !ins1 {
		t.Fatalf("first CreateApprovalReceipt failed: ins=%v err=%v", ins1, err)
	}

	saved2, ins2, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:    "sess-sample-1",
		OwnerID:      alice.ID,
		HostID:       host.ID,
		Pane:         "w1:p1",
		AgentSession: "agent-session-beta",
		InstanceID:   "call_reused_1",
		ToolName:     "Bash",
		Command:      "pwd",
		ChoiceKey:    "2",
		ChoiceLabel:  "No",
		UserID:       alice.ID,
		Username:     alice.Username,
		CreatedAt:    now.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("second CreateApprovalReceipt err: %v", err)
	}
	if !ins2 || saved2.AgentSession != "agent-session-beta" {
		t.Fatalf("expected distinct agent_session receipt to insert independently, got inserted=%v saved.AgentSession=%q", ins2, saved2.AgentSession)
	}
}
