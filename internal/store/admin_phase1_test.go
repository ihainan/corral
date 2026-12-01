package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestInvitesListAndRevokeStore(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })

	u, err := s.CreateUser(ctx, "admin", "Admin", "hash", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	id1, err := s.CreateInvite(ctx, "hash-1", RoleMember, "first", u.ID, now.Add(time.Hour).Unix())
	if err != nil || id1 == "" {
		t.Fatalf("CreateInvite: id=%q err=%v", id1, err)
	}
	id2, err := s.CreateInvite(ctx, "hash-2", RoleAdmin, "second", u.ID, now.Add(-time.Minute).Unix())
	if err != nil || id2 == "" {
		t.Fatalf("CreateInvite 2: id=%q err=%v", id2, err)
	}

	list, err := s.ListInvites(ctx, InviteQuery{})
	if err != nil || len(list) != 2 {
		t.Fatalf("ListInvites: len=%d err=%v", len(list), err)
	}
	if list[0].CreatedByUsername != "admin" {
		t.Fatalf("expected creator username admin, got %q", list[0].CreatedByUsername)
	}

	// Revoking expired invite fails with ErrInviteNotActive.
	if _, err := s.RevokeInvite(ctx, id2); !errors.Is(err, ErrInviteNotActive) {
		t.Fatalf("revoke expired: got %v, want ErrInviteNotActive", err)
	}
	// Revoking unknown invite fails with ErrNotFound.
	if _, err := s.RevokeInvite(ctx, "no-such-id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke unknown: got %v, want ErrNotFound", err)
	}
	// Revoking active invite succeeds and blocks redemption.
	inv, err := s.RevokeInvite(ctx, id1)
	if err != nil || inv.RevokedAt != now.Unix() {
		t.Fatalf("revoke active: inv=%+v err=%v", inv, err)
	}
	if _, err := s.RedeemInvite(ctx, "hash-1", "bob", "Bob", "pw"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("redeem revoked: got %v, want ErrNotFound", err)
	}

	// Status filter & limit checks.
	id3, err := s.CreateInvite(ctx, "hash-3", RoleMember, "active", u.ID, now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	id4, err := s.CreateInvite(ctx, "hash-4", RoleMember, "used", u.ID, now.Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemInvite(ctx, "hash-4", "carol", "Carol", "pw"); err != nil {
		t.Fatal(err)
	}
	checkStatus := func(status, wantID string) {
		t.Helper()
		got, err := s.ListInvites(ctx, InviteQuery{Status: status})
		if err != nil || len(got) != 1 || got[0].ID != wantID {
			t.Fatalf("ListInvites(status=%q): got %+v err=%v, want [%s]", status, got, err, wantID)
		}
	}
	checkStatus("unused", id3)
	checkStatus("used", id4)
	checkStatus("expired", id2)
	checkStatus("revoked", id1)

	limited, err := s.ListInvites(ctx, InviteQuery{Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Fatalf("ListInvites(limit=2): len=%d err=%v", len(limited), err)
	}
}

func TestVisitAuditBatchesBoundaryAndOrder(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()

	prevBatch := auditExportBatchSize
	auditExportBatchSize = 3
	t.Cleanup(func() { auditExportBatchSize = prevBatch })

	for i := 0; i < 10; i++ {
		if err := s.Audit(ctx, nil, "u", "host.test", "t", "127.0.0.1", nil); err != nil {
			t.Fatal(err)
		}
	}
	collect := func(limit int) ([]int64, int, int, bool, error) {
		var ids []int64
		batches := 0
		n, truncated, err := s.VisitAuditBatches(ctx, AuditQuery{}, limit, func(batch []*AuditEntry) error {
			batches++
			if len(batch) > auditExportBatchSize {
				t.Fatalf("batch len %d exceeded batchSize %d", len(batch), auditExportBatchSize)
			}
			for _, e := range batch {
				ids = append(ids, e.ID)
			}
			return nil
		})
		return ids, n, batches, truncated, err
	}

	// Exact boundary: 10 rows vs limit 10 -> not truncated, multiple batches, descending IDs.
	ids, n, batches, truncated, err := collect(10)
	if err != nil || n != 10 || len(ids) != 10 || truncated || batches < 4 {
		t.Fatalf("limit=10: n=%d len=%d batches=%d truncated=%v err=%v", n, len(ids), batches, truncated, err)
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] >= ids[i-1] {
			t.Fatalf("expected strictly descending IDs across batches, got %d after %d", ids[i], ids[i-1])
		}
	}
	// Limit + 1: 10 rows vs limit 9 -> 9 rows, truncated=true.
	ids, n, _, truncated, err = collect(9)
	if err != nil || n != 9 || len(ids) != 9 || !truncated {
		t.Fatalf("limit=9: n=%d len=%d truncated=%v err=%v", n, len(ids), truncated, err)
	}
	// Exact multiple of batchSize (6 = 2*3) with more rows remaining -> 6 rows, truncated=true.
	ids, n, _, truncated, err = collect(6)
	if err != nil || n != 6 || len(ids) != 6 || !truncated {
		t.Fatalf("limit=6: n=%d len=%d truncated=%v err=%v", n, len(ids), truncated, err)
	}
	// Limit larger than total rows -> all 10 rows, truncated=false.
	ids, n, _, truncated, err = collect(15)
	if err != nil || n != 10 || len(ids) != 10 || truncated {
		t.Fatalf("limit=15: n=%d len=%d truncated=%v err=%v", n, len(ids), truncated, err)
	}
}
