package store

import (
	"context"
	"testing"

	"github.com/ihainan/corral/internal/devinhook"
)

func TestDevinApprovalSeparatedStorageOutOfOrderAndLateUpdates(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	// 1. Out-of-order: delivery and PostToolUse arrive BEFORE submission finishes!
	if err := s.RecordDevinDelivery(ctx, DevinApprovalDelivery{
		HostID:       10,
		RequestID:    "req-1",
		AgentSession: "bright-fox",
		ToolUseID:    "call_1",
		Status:       DevinDeliveryDelivered,
		DeliveredAt:  1005,
	}); err != nil {
		t.Fatalf("RecordDevinDelivery failed: %v", err)
	}
	exitTwo := 2
	if err := s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID:        10,
		AgentSession:  "bright-fox",
		ToolUseID:     "call_1",
		RequestID:     "req-1",
		Outcome:       DevinOutcomeFailed,
		ExitCode:      &exitTwo,
		ToolCallState: "completed",
		UpdatedAt:     1010,
	}); err != nil {
		t.Fatalf("UpsertDevinExecution failed: %v", err)
	}

	// Now submission arrives.
	sub, inserted, err := s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID:      "ws-1",
		OwnerID:        1,
		HostID:         10,
		Pane:           "p1",
		AgentSession:   "bright-fox",
		RequestID:      "req-1",
		ToolUseID:      "call_1",
		ToolName:       "exec",
		CommandSummary: "false",
		Behavior:       "allow",
		UserID:         1,
		Username:       "alice",
		SubmittedAt:    1000,
	})
	if err != nil || !inserted || sub.ID == 0 {
		t.Fatalf("RecordDevinSubmission failed: inserted=%v err=%v", inserted, err)
	}

	// Duplicate submission must be idempotent.
	_, dupInserted, err := s.RecordDevinSubmission(ctx, sub)
	if err != nil || dupInserted {
		t.Fatalf("expected duplicate submission inserted=false, got inserted=%v err=%v", dupInserted, err)
	}

	// Stale unknown delivery must NOT downgrade "delivered".
	if err := s.RecordDevinDelivery(ctx, DevinApprovalDelivery{
		HostID:    10,
		RequestID: "req-1",
		Status:    DevinDeliveryUnknown,
	}); err != nil {
		t.Fatalf("stale unknown delivery errored: %v", err)
	}

	rec, err := s.GetDevinApprovalRecord(ctx, 10, "req-1", "", "")
	if err != nil || rec == nil {
		t.Fatalf("GetDevinApprovalRecord failed: %v", err)
	}
	receipt := rec.ToApprovalReceipt()
	// v5 §2: web allow must NEVER be attributed to web operator!
	if receipt.Username != "" || receipt.UserID != 0 || receipt.ActorSource != ReceiptActorUnknown {
		t.Fatalf("allow receipt must not attribute operator: %+v", receipt)
	}
	if receipt.Verdict != "allow_delivered" || receipt.ChoiceLabel != "allow_delivered:failed:2" {
		t.Fatalf("unexpected allow receipt: %+v", receipt)
	}

	// 2. Deny path: delivered first -> "deny_delivered", then late rejection adoption -> "rejected_web" with actor!
	_, _, err = s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID:    "ws-1",
		OwnerID:      1,
		HostID:       10,
		Pane:         "p1",
		AgentSession: "bright-fox",
		RequestID:    "req-2",
		ToolUseID:    "call_2",
		ToolName:     "exec",
		Behavior:     "deny",
		UserID:       1,
		Username:     "alice",
		SubmittedAt:  2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Before delivery ack arrives -> delivery_unknown (RPC success alone never creates delivered receipt!).
	recBeforeDeliv, _ := s.GetDevinApprovalRecord(ctx, 10, "req-2", "", "")
	if got := recBeforeDeliv.ToApprovalReceipt(); got.Verdict != "delivery_unknown" || got.Username != "" {
		t.Fatalf("before delivery ack expected delivery_unknown unattributed, got %+v", got)
	}

	_ = s.RecordDevinDelivery(ctx, DevinApprovalDelivery{
		HostID:       10,
		RequestID:    "req-2",
		AgentSession: "bright-fox",
		ToolUseID:    "call_2",
		Status:       DevinDeliveryDelivered,
		DeliveredAt:  2005,
	})
	recDelivered, _ := s.GetDevinApprovalRecord(ctx, 10, "req-2", "", "")
	if got := recDelivered.ToApprovalReceipt(); got.Verdict != "deny_delivered" || got.Username != "" {
		t.Fatalf("delivered deny without DB evidence expected deny_delivered unattributed, got %+v", got)
	}

	// Late sessions.db verification confirms marker-bearing rejection record -> upgrades to rejected_web + actor!
	_ = s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID:           10,
		AgentSession:     "bright-fox",
		ToolUseID:        "call_2",
		RequestID:        "req-2",
		Outcome:          DevinOutcomeRejectedWeb,
		ToolCallState:    "failed",
		RejectionAdopted: true,
		UpdatedAt:        2050,
	})
	recAdopted, _ := s.GetDevinApprovalRecord(ctx, 10, "req-2", "", "")
	if got := recAdopted.ToApprovalReceipt(); got.Verdict != "rejected_web" || got.Username != "alice" || got.ActorSource != ReceiptActorRPC {
		t.Fatalf("adopted deny expected rejected_web attributed to alice, got %+v", got)
	}

	// 3. Background execution + InputMismatch sticky override.
	_, _, _ = s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID:    "ws-1",
		OwnerID:      1,
		HostID:       10,
		Pane:         "p1",
		AgentSession: "bright-fox",
		RequestID:    "req-3",
		ToolUseID:    "call_3",
		Behavior:     "allow",
		SubmittedAt:  3000,
	})
	_ = s.RecordDevinDelivery(ctx, DevinApprovalDelivery{HostID: 10, RequestID: "req-3", Status: DevinDeliveryDelivered})
	_ = s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID:       10,
		AgentSession: "bright-fox",
		ToolUseID:    "call_3",
		Outcome:      DevinOutcomeBackground,
		BackgroundID: "bg_42",
	})
	recBg, _ := s.GetDevinApprovalRecord(ctx, 10, "req-3", "", "")
	if got := recBg.ToApprovalReceipt(); got.ChoiceLabel != "allow_delivered:background" {
		t.Fatalf("expected background receipt, got %+v", got)
	}

	// Input mismatch must override sticky.
	_ = s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID:        10,
		AgentSession:  "bright-fox",
		ToolUseID:     "call_3",
		InputMismatch: true,
	})
	recMis, _ := s.GetDevinApprovalRecord(ctx, 10, "req-3", "", "")
	if got := recMis.ToApprovalReceipt(); got.ChoiceLabel != "input_mismatch" {
		t.Fatalf("expected input_mismatch receipt, got %+v", got)
	}

	// 4. Capability degradation is degrade-only.
	if err := s.DisableDevinCapability(ctx, devinhook.BaselineWhitelistedVersion, devinhook.CapRejectionAdoption, "probe failed", "cliprobe"); err != nil {
		t.Fatalf("DisableDevinCapability failed: %v", err)
	}
	disabled, err := s.ListDisabledDevinCapabilities(ctx, devinhook.BaselineWhitelistedVersion)
	if err != nil || !disabled[devinhook.CapRejectionAdoption] {
		t.Fatalf("expected rejection_adoption disabled, got %v err=%v", disabled, err)
	}
}
