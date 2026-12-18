package store

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestApprovalReceiptsUniqueDedupeSessionIsolationPruneAndCascade(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	admin, err := st.CreateUser(ctx, "admin", "Admin", "hash-admin", RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	alice, err := st.CreateUser(ctx, "alice", "Alice", "hash-alice", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	bob, err := st.CreateUser(ctx, "bob", "Bob", "hash-bob", RoleMember)
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	hostAlice, err := st.CreateHost(ctx, &Host{
		OwnerID: alice.ID, Name: "devbox", Address: "127.0.0.1", Port: 22, Username: "dev", Auth: AuthPassword,
	})
	if err != nil {
		t.Fatalf("CreateHost alice: %v", err)
	}

	now := time.Now()
	t1 := now.Add(-10 * time.Second).UnixMilli()
	t2 := now.Add(-5 * time.Second).UnixMilli()

	// 1. Atomic UNIQUE dedupe under concurrent calls for the same (session_id, pane, agent_session, instance_id).
	var wg sync.WaitGroup
	insertedCount := 0
	var mu sync.Mutex
	var results []ApprovalReceipt
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			user := alice
			choice := "Allowed"
			verdict := ReceiptVerdictAllowed
			if idx%2 == 1 {
				user = bob
				choice = "Denied"
				verdict = ReceiptVerdictDenied
			}
			r, ins, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
				SessionID:      "sess-alice",
				OwnerID:        alice.ID,
				HostID:         hostAlice.ID,
				Pane:           "w1:p1",
				AgentSession:   "claude-sid-1",
				InstanceID:     "toolu_race",
				ToolName:       "Bash",
				Command:        "npm test",
				ChoiceKey:      "1",
				ChoiceLabel:    choice,
				UserID:         user.ID,
				Username:       user.Username,
				CreatedAt:      t1,
				EvidenceSource: ReceiptEvidenceLogResult,
				Verdict:        verdict,
				ActorSource:    ReceiptActorWebKey,
			})
			if err != nil {
				t.Errorf("CreateApprovalReceipt concurrent: %v", err)
				return
			}
			mu.Lock()
			if ins {
				insertedCount++
			}
			results = append(results, r)
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if insertedCount != 1 {
		t.Fatalf("expected exactly 1 concurrent insert, got %d", insertedCount)
	}
	firstID := results[0].ID
	for _, r := range results {
		if r.ID != firstID || r.Username != results[0].Username || r.ChoiceLabel != results[0].ChoiceLabel {
			t.Fatalf("concurrent receipts disagreed: want %+v, got %+v", results[0], r)
		}
	}

	// 2. Strict session isolation: another session on the same pane/host does NOT see sess-alice's receipt.
	bobList, err := st.ListApprovalReceipts(ctx, "sess-bob", "w1:p1", "claude-sid-1", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts bob: %v", err)
	}
	if len(bobList) != 0 {
		t.Fatalf("expected 0 receipts for other session, got %+v", bobList)
	}

	// 3. Second distinct instance in same session lists chronologically.
	_, ins2, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-alice",
		OwnerID:        alice.ID,
		HostID:         hostAlice.ID,
		Pane:           "w1:p1",
		AgentSession:   "claude-sid-1",
		InstanceID:     "toolu_2",
		ChoiceLabel:    "Denied",
		UserID:         alice.ID,
		Username:       "alice",
		CreatedAt:      t2,
		EvidenceSource: ReceiptEvidenceRPC,
		Verdict:        ReceiptVerdictDenied,
		ActorSource:    ReceiptActorRPC,
	})
	if err != nil || !ins2 {
		t.Fatalf("second insert: ins=%v err=%v", ins2, err)
	}
	aliceList, err := st.ListApprovalReceipts(ctx, "sess-alice", "w1:p1", "claude-sid-1", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts alice: %v", err)
	}
	if len(aliceList) != 2 || aliceList[0].InstanceID != "toolu_race" || aliceList[1].InstanceID != "toolu_2" {
		t.Fatalf("unexpected chronological list: %+v", aliceList)
	}
	// Empty agent_session is rejected on write and returns empty slice on read.
	if _, _, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-alice",
		OwnerID:        alice.ID,
		HostID:         hostAlice.ID,
		Pane:           "w1:p1",
		AgentSession:   "",
		InstanceID:     "toolu_untagged",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       "alice",
		CreatedAt:      t2 + 1,
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	}); err == nil {
		t.Fatal("expected CreateApprovalReceipt with empty agent_session to fail")
	}
	emptyAgentSessList, err := st.ListApprovalReceipts(ctx, "sess-alice", "w1:p1", "", 30)
	if err != nil || len(emptyAgentSessList) != 0 {
		t.Fatalf("empty agent_session query must return empty slice, got (%+v, %v)", emptyAgentSessList, err)
	}
	newAgentSessList, err := st.ListApprovalReceipts(ctx, "sess-alice", "w1:p1", "claude-sid-new", 30)
	if err != nil {
		t.Fatalf("ListApprovalReceipts new agent_session: %v", err)
	}
	if len(newAgentSessList) != 0 {
		t.Fatalf("new agent_session must not see older receipts, got %+v", newAgentSessList)
	}

	// 4. 14-day retention prune deletes only expired rows.
	oldAt := now.Add(-15 * 24 * time.Hour).UnixMilli()
	_, insOld, err := st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-old",
		OwnerID:        alice.ID,
		HostID:         hostAlice.ID,
		Pane:           "w1:p1",
		AgentSession:   "claude-sid-old",
		InstanceID:     "toolu_old",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       "alice",
		CreatedAt:      oldAt,
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil || !insOld {
		t.Fatalf("old insert: ins=%v err=%v", insOld, err)
	}
	pruned, err := st.PruneApprovalReceipts(ctx, now, 14*24*time.Hour)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneApprovalReceipts = (%d, %v), want (1, nil)", pruned, err)
	}
	oldList, _ := st.ListApprovalReceipts(ctx, "sess-old", "w1:p1", "claude-sid-old", 30)
	if len(oldList) != 0 {
		t.Fatalf("expired receipt survived prune: %+v", oldList)
	}

	// 5. Cascade delete on session close.
	if err := st.DeleteApprovalReceiptsBySession(ctx, "sess-alice"); err != nil {
		t.Fatalf("DeleteApprovalReceiptsBySession: %v", err)
	}
	afterSessDel, _ := st.ListApprovalReceipts(ctx, "sess-alice", "w1:p1", "claude-sid-1", 30)
	if len(afterSessDel) != 0 {
		t.Fatalf("session receipts survived DeleteApprovalReceiptsBySession: %+v", afterSessDel)
	}

	// 6. Cascade delete on DeleteHost.
	_, _, err = st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-host-del",
		OwnerID:        alice.ID,
		HostID:         hostAlice.ID,
		Pane:           "w1:p1",
		AgentSession:   "claude-sid-h",
		InstanceID:     "toolu_h",
		ChoiceLabel:    "Allowed",
		UserID:         alice.ID,
		Username:       "alice",
		CreatedAt:      t2,
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil {
		t.Fatalf("insert host receipt: %v", err)
	}
	if err := st.DeleteHost(ctx, alice.ID, hostAlice.ID); err != nil {
		t.Fatalf("DeleteHost: %v", err)
	}
	afterHostDel, _ := st.ListApprovalReceipts(ctx, "sess-host-del", "w1:p1", "claude-sid-h", 30)
	if len(afterHostDel) != 0 {
		t.Fatalf("host receipts survived DeleteHost: %+v", afterHostDel)
	}

	// 7. Cascade delete on DeleteUserGuarded.
	_, _, err = st.CreateApprovalReceipt(ctx, ApprovalReceipt{
		SessionID:      "sess-user-del",
		OwnerID:        bob.ID,
		HostID:         0,
		Pane:           "w1:p1",
		AgentSession:   "claude-sid-u",
		InstanceID:     "toolu_u",
		ChoiceLabel:    "Allowed",
		UserID:         bob.ID,
		Username:       "bob",
		CreatedAt:      t2,
		EvidenceSource: ReceiptEvidenceLogResult,
		Verdict:        ReceiptVerdictAllowed,
		ActorSource:    ReceiptActorWebKey,
	})
	if err != nil {
		t.Fatalf("insert user receipt: %v", err)
	}
	if err := st.SetDisabled(ctx, bob.ID, true); err != nil {
		t.Fatalf("SetDisabled bob: %v", err)
	}
	if _, err := st.DeleteUserGuarded(ctx, bob.ID, admin.ID); err != nil {
		t.Fatalf("DeleteUserGuarded bob: %v", err)
	}
	afterUserDel, _ := st.ListApprovalReceipts(ctx, "sess-user-del", "w1:p1", "claude-sid-u", 30)
	if len(afterUserDel) != 0 {
		t.Fatalf("user receipts survived DeleteUserGuarded: %+v", afterUserDel)
	}
}
