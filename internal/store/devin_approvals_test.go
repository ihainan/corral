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
		RequestID:    "req-3",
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
		RequestID:     "req-3",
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

func TestDevinApprovalRound2_InstanceIsolationAtomicMergeAndCircuitGen(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	// 1. P1-12: Two distinct instances R1 (alice) and R2 (bob) for the SAME native tool_use_id.
	_, ins1, err := s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID: "ws-iso", OwnerID: 1, HostID: 20, Pane: "p1",
		AgentSession: "sess-iso", RequestID: "req-R1", ToolUseID: "call-same",
		Behavior: "deny", UserID: 1, Username: "alice", SubmittedAt: 1000,
	})
	if err != nil || !ins1 {
		t.Fatalf("insert R1: ins=%v err=%v", ins1, err)
	}
	_, ins2, err := s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID: "ws-iso", OwnerID: 1, HostID: 20, Pane: "p1",
		AgentSession: "sess-iso", RequestID: "req-R2", ToolUseID: "call-same",
		Behavior: "deny", UserID: 2, Username: "bob", SubmittedAt: 2000,
	})
	if err != nil || !ins2 {
		t.Fatalf("insert R2 for same tool_use_id must succeed as distinct instance: ins=%v err=%v", ins2, err)
	}
	_ = s.RecordDevinDelivery(ctx, DevinApprovalDelivery{HostID: 20, RequestID: "req-R1", AgentSession: "sess-iso", ToolUseID: "call-same", Status: DevinDeliveryDelivered, DeliveredAt: 1010})
	_ = s.RecordDevinDelivery(ctx, DevinApprovalDelivery{HostID: 20, RequestID: "req-R2", AgentSession: "sess-iso", ToolUseID: "call-same", Status: DevinDeliveryDelivered, DeliveredAt: 2010})
	if err := s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID: 20, RequestID: "req-R2", AgentSession: "sess-iso", ToolUseID: "call-same",
		Outcome: DevinOutcomeRejectedWeb, RejectionAdopted: true, UpdatedAt: 2050,
	}); err != nil {
		t.Fatal(err)
	}
	r1, _ := s.GetDevinApprovalRecord(ctx, 20, "req-R1", "", "")
	r2, _ := s.GetDevinApprovalRecord(ctx, 20, "req-R2", "", "")
	if got := r1.ToApprovalReceipt(); got.Verdict != "deny_delivered" || got.Username != "" {
		t.Fatalf("R1 must NOT inherit R2's rejection adoption: %+v", got)
	}
	if got := r2.ToApprovalReceipt(); got.Verdict != "rejected_web" || got.Username != "bob" {
		t.Fatalf("R2 expected rejected_web attributed to bob: %+v", got)
	}

	// 2. P1-13: Out-of-order execution: newer failed(2, t=200) MUST NOT be overwritten by older completed(0, t=100),
	// and newer foreground completed(0, t=300) replacing background clears stale background_id.
	exit2 := 2
	exit0 := 0
	if err := s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID: 20, RequestID: "req-ooo", AgentSession: "sess-iso", ToolUseID: "call-ooo",
		Outcome: DevinOutcomeFailed, ExitCode: &exit2, UpdatedAt: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID: 20, RequestID: "req-ooo", AgentSession: "sess-iso", ToolUseID: "call-ooo",
		Outcome: DevinOutcomeCompleted, ExitCode: &exit0, UpdatedAt: 100,
	}); err != nil {
		t.Fatal(err)
	}
	_, _, _ = s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID: "ws-iso", OwnerID: 1, HostID: 20, Pane: "p1",
		AgentSession: "sess-iso", RequestID: "req-ooo", ToolUseID: "call-ooo",
		Behavior: "allow", SubmittedAt: 50,
	})
	_ = s.RecordDevinDelivery(ctx, DevinApprovalDelivery{HostID: 20, RequestID: "req-ooo", Status: DevinDeliveryDelivered, DeliveredAt: 60})
	recOOO, _ := s.GetDevinApprovalRecord(ctx, 20, "req-ooo", "", "")
	if recOOO.Execution.Outcome != DevinOutcomeFailed || recOOO.Execution.ExitCode == nil || *recOOO.Execution.ExitCode != 2 {
		t.Fatalf("older completed(t=100) overwrote newer failed(t=200): %+v", recOOO.Execution)
	}

	_ = s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID: 20, RequestID: "req-bg", AgentSession: "sess-iso", ToolUseID: "call-bg",
		Outcome: DevinOutcomeBackground, BackgroundID: "bg-stale", UpdatedAt: 250,
	})
	_ = s.UpsertDevinExecution(ctx, DevinApprovalExecution{
		HostID: 20, RequestID: "req-bg", AgentSession: "sess-iso", ToolUseID: "call-bg",
		Outcome: DevinOutcomeCompleted, ExitCode: &exit0, UpdatedAt: 300,
	})
	_, _, _ = s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID: "ws-iso", OwnerID: 1, HostID: 20, Pane: "p1",
		AgentSession: "sess-iso", RequestID: "req-bg", ToolUseID: "call-bg",
		Behavior: "allow", SubmittedAt: 10,
	})
	recBG, _ := s.GetDevinApprovalRecord(ctx, 20, "req-bg", "", "")
	if recBG.Execution.Outcome != DevinOutcomeCompleted || recBG.Execution.BackgroundID != "" {
		t.Fatalf("stale background_id leaked across foreground update: %+v", recBG.Execution)
	}

	// 3. P1-13 & P2-09: Concurrent first-insert + updates preserving sticky input_mismatch & rejection_adopted.
	done := make(chan error, 8)
	for i := 0; i < 4; i++ {
		go func(idx int) {
			done <- s.UpsertDevinExecution(ctx, DevinApprovalExecution{
				HostID: 20, RequestID: "req-conc", AgentSession: "sess-iso", ToolUseID: "call-conc",
				Outcome: DevinOutcomeCompleted, ExitCode: &exit0, UpdatedAt: int64(100 + idx),
			})
		}(i)
	}
	go func() {
		done <- s.UpsertDevinExecution(ctx, DevinApprovalExecution{
			HostID: 20, RequestID: "req-conc", AgentSession: "sess-iso", ToolUseID: "call-conc",
			InputMismatch: true, UpdatedAt: 102,
		})
	}()
	go func() {
		done <- s.UpsertDevinExecution(ctx, DevinApprovalExecution{
			HostID: 20, RequestID: "req-conc", AgentSession: "sess-iso", ToolUseID: "call-conc",
			RejectionAdopted: true, UpdatedAt: 103,
		})
	}()
	for i := 0; i < 6; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent UpsertDevinExecution error: %v", err)
		}
	}
	_, _, _ = s.RecordDevinSubmission(ctx, DevinApprovalSubmission{
		SessionID: "ws-iso", OwnerID: 1, HostID: 20, Pane: "p1",
		AgentSession: "sess-iso", RequestID: "req-conc", ToolUseID: "call-conc",
		Behavior: "allow", SubmittedAt: 10,
	})
	recConc, _ := s.GetDevinApprovalRecord(ctx, 20, "req-conc", "", "")
	if !recConc.Execution.InputMismatch || !recConc.Execution.RejectionAdopted {
		t.Fatalf("concurrent sticky flags lost: %+v", recConc.Execution)
	}
	if r := recConc.ToApprovalReceipt(); r.Verdict != DevinOutcomeInputMismatch || r.ChoiceLabel != DevinOutcomeInputMismatch {
		t.Fatalf("input_mismatch must override delivery_unknown: %+v", r)
	}

	// 4. P1-02 & P1-08: Column-specific host state updates preserve circuit_broken and clear empty version;
	// stale expectedGen reset cannot wipe a newer concurrent circuit break.
	if err := s.SetHostDevinEnabled(ctx, 1, 30, true, true, false, "3000.17.20"); err != nil {
		t.Fatal(err)
	}
	if err := s.TripHostDevinCircuitBreaker(ctx, 1, 30, "mismatch-1"); err != nil {
		t.Fatal(err)
	}
	st1, _, _ := s.GetHostDevinApprovalState(ctx, 1, 30)
	if !st1.CircuitBroken || st1.CircuitGen != 1 {
		t.Fatalf("expected broken gen=1, got %+v", st1)
	}
	if err := s.UpdateHostDevinProbeState(ctx, 1, 30, "", true, false); err != nil {
		t.Fatal(err)
	}
	st2, _, _ := s.GetHostDevinApprovalState(ctx, 1, 30)
	if !st2.CircuitBroken || st2.DevinVersion != "" || !st2.Enabled {
		t.Fatalf("probe state must clear empty version and preserve circuit_broken & enabled: %+v", st2)
	}
	_ = s.TripHostDevinCircuitBreaker(ctx, 1, 30, "mismatch-2")
	resetOK, curGen, err := s.ResetHostDevinCircuitBreaker(ctx, 1, 30, 1)
	if err != nil || resetOK || curGen != 2 {
		t.Fatalf("stale reset must not clear gen=2: ok=%v curGen=%d err=%v", resetOK, curGen, err)
	}
	resetOK, _, err = s.ResetHostDevinCircuitBreaker(ctx, 1, 30, 2)
	if err != nil || !resetOK {
		t.Fatalf("matching gen=2 reset must succeed: ok=%v err=%v", resetOK, err)
	}

	// 5. P2-04 & P3-03: Durable launch binding save/get/delete.
	if err := s.SaveDevinLaunchBinding(ctx, DevinLaunchBindingRecord{
		LaunchToken: "tok-durable-1", OwnerID: 1, HostID: 30, Mode: "herdr", Pane: "p9", WebSessionID: "ws-9",
	}); err != nil {
		t.Fatal(err)
	}
	gotBind, err := s.GetDevinLaunchBinding(ctx, "tok-durable-1")
	if err != nil || gotBind == nil || gotBind.Pane != "p9" {
		t.Fatalf("GetDevinLaunchBinding = %+v, err=%v", gotBind, err)
	}
	if err := s.DeleteDevinLaunchBinding(ctx, "tok-durable-1"); err != nil {
		t.Fatal(err)
	}
	if gone, _ := s.GetDevinLaunchBinding(ctx, "tok-durable-1"); gone != nil {
		t.Fatalf("expected deleted binding to be nil")
	}
}
