package store

import (
	"context"
	"testing"
	"time"
)

// Item 18: Store must refuse to persist a receipt with an empty pane.
func TestRound3Item18_StoreRejectsEmptyPane(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if _, _, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample",
		OwnerID:        1,
		HostID:         1,
		Pane:           "",
		AgentSession:   "agent-sid-1",
		InstanceID:     "toolu_empty_pane",
		ChoiceLabel:    "Allowed",
		UserID:         1,
		Username:       "alice",
		CreatedAt:      time.Now().UnixMilli(),
		EvidenceSource: ReceiptEvidenceRPC,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorRPC,
	}); err == nil {
		t.Fatal("Item 18: CreateApprovalReceipt must reject empty pane")
	}
}

// Item 19: A pre-existing legacy row with the same (session_id, pane,
// agent_session, instance_id) must NOT block a new v2 ('log_result' or 'rpc')
// receipt and must NEVER be returned as the result of CreateApprovalReceipt.
func TestRound3Item19_LegacyRowDoesNotBlockOrReturnForV2Receipt(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now()
	// Seed a legacy row directly (as migration 0059 leaves pre-existing rows).
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO approval_receipts (
			session_id, owner_id, host_id, pane, agent_session, instance_id,
			tool_name, command, choice_key, choice_label, user_id, username, created_at,
			evidence_source, verdict, actor_source
		) VALUES ('sess-sample', 1, 1, '%0', 'agent-sid-A', 'call_x', 'Bash', 'pwd', '1', 'Yes', 1, 'alice', ?, 'legacy', '', '')`,
		now.Add(-time.Minute).UnixMilli(),
	); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	// Inserting a new v2 RPC receipt for the exact same 4-tuple must succeed independently.
	saved, inserted, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample",
		OwnerID:        1,
		HostID:         1,
		Pane:           "%0",
		AgentSession:   "agent-sid-A",
		InstanceID:     "call_x",
		ToolName:       "Bash",
		Command:        "pwd",
		ChoiceKey:      "deny",
		ChoiceLabel:    "Denied",
		UserID:         2,
		Username:       "bob",
		CreatedAt:      now.UnixMilli(),
		EvidenceSource: ReceiptEvidenceRPC,
		Verdict:        ReceiptVerdictDenied,
		ActorSource:    ReceiptActorRPC,
	})
	if err != nil {
		t.Fatalf("Item 19: CreateApprovalReceipt err: %v", err)
	}
	if !inserted {
		t.Fatalf("Item 19: legacy row blocked new v2 receipt (returned %+v)", saved)
	}
	if saved.EvidenceSource != ReceiptEvidenceRPC || saved.Verdict != ReceiptVerdictDenied || saved.ChoiceLabel != "Denied" {
		t.Fatalf("Item 19: returned wrong row (expected new v2 rpc denied, got %+v)", saved)
	}

	// Second v2 insert for the same 4-tuple deduplicates against the v2 row (never legacy).
	dup, insDup, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-sample",
		OwnerID:        1,
		HostID:         1,
		Pane:           "%0",
		AgentSession:   "agent-sid-A",
		InstanceID:     "call_x",
		ChoiceLabel:    "Allowed",
		UserID:         1,
		Username:       "alice",
		CreatedAt:      now.Add(time.Second).UnixMilli(),
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || insDup || dup.ID != saved.ID || dup.EvidenceSource != ReceiptEvidenceRPC {
		t.Fatalf("Item 19: v2 duplicate must return v2 row id=%d, got ins=%v row=%+v err=%v", saved.ID, insDup, dup, err)
	}
}
