package store

import (
	"context"
	"testing"
)

func TestApprovalReceiptsPersistenceAndMultiUserLookup(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	r1, err := s.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:    "sess-alice",
		HostID:       10,
		ServerKey:    "dev-box:22|default",
		Pane:         "w1:p1",
		AgentSession: "claude-sid-1",
		InstanceID:   "toolu_01",
		ToolName:     "Bash",
		Command:      "npm test",
		ChoiceKey:    "1",
		ChoiceLabel:  "Yes",
		UserID:       1,
		Username:     "alice",
		CreatedAt:    1000,
	})
	if err != nil {
		t.Fatalf("CreateApprovalReceipt: %v", err)
	}
	if r1.ID <= 0 {
		t.Fatalf("expected positive ID, got %+v", r1)
	}

	// Duplicate instance_id on same server_key + pane returns existing receipt.
	dup, err := s.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:   "sess-bob",
		ServerKey:   "dev-box:22|default",
		Pane:        "w1:p1",
		InstanceID:  "toolu_01",
		ChoiceLabel: "No",
		UserID:      2,
		Username:    "bob",
		CreatedAt:   1500,
	})
	if err != nil {
		t.Fatalf("duplicate CreateApprovalReceipt: %v", err)
	}
	if dup.ID != r1.ID || dup.Username != "alice" || dup.ChoiceLabel != "Yes" {
		t.Fatalf("expected deduplicated receipt %+v, got %+v", r1, dup)
	}

	// Second receipt on same pane, later timestamp.
	r2, err := s.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:    "sess-alice",
		HostID:       10,
		ServerKey:    "dev-box:22|default",
		Pane:         "w1:p1",
		AgentSession: "claude-sid-1",
		InstanceID:   "toolu_02",
		ToolName:     "Bash",
		Command:      "git status",
		ChoiceKey:    "3",
		ChoiceLabel:  "No",
		UserID:       2,
		Username:     "bob",
		CreatedAt:    2000,
	})
	if err != nil {
		t.Fatalf("second CreateApprovalReceipt: %v", err)
	}

	// Bob opens a different Corral session attached to the same server_key + pane
	// and sees both receipts in chronological order.
	list, err := s.ListApprovalReceipts(ctx, "sess-bob", "dev-box:22|default", "w1:p1", "claude-sid-1", 20)
	if err != nil {
		t.Fatalf("ListApprovalReceipts: %v", err)
	}
	if len(list) != 2 || list[0].ID != r1.ID || list[1].ID != r2.ID {
		t.Fatalf("unexpected receipts list: %+v", list)
	}

	// Different pane is isolated.
	other, err := s.ListApprovalReceipts(ctx, "sess-bob", "dev-box:22|default", "w1:p2", "claude-sid-1", 20)
	if err != nil {
		t.Fatalf("ListApprovalReceipts other pane: %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("expected 0 receipts on other pane, got %+v", other)
	}
}
